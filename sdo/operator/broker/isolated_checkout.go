package broker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"sdo.dev/operator/broker/internal/processio"
	"sdo.dev/operator/memory/layout"
)

// An isolated checkout is the responder's incident checkout under ProposalCheckoutExclusions. It is a new repository
// whose only commit, with no parent, holds the accepted base's tree without the excluded files, and whose object store
// holds exactly that commit's objects: no accepted commit, earlier version, pack, alternate, remote or reflog entry
// reveals what was left out. The proposal keeps the accepted commit as BaseCommit and records this commit as
// CheckoutBase; publication diffs the checkout against CheckoutBase and applies the change set onto BaseCommit, so an
// excluded file is untouched, never deleted.

// exclusionRule is one ProposalCheckoutExclusions pattern: path components that may hold path.Match globs, matching
// a path with those leading components (a file, or everything below a directory); keep re-includes.
type exclusionRule struct {
	keep  bool
	parts []string
}

func compileExclusions(exclusions []string) ([]exclusionRule, error) {
	rules := make([]exclusionRule, 0, len(exclusions))
	for _, exclusion := range exclusions {
		keep := strings.HasPrefix(exclusion, "!")
		pattern := strings.TrimSuffix(strings.TrimPrefix(exclusion, "!"), "/")
		if !layout.IsMemoryPath(pattern) || pattern == layout.Dir || strings.Contains(pattern, "..") || path.Clean(pattern) != pattern {
			return nil, fmt.Errorf("checkout exclusion %q is not below %s/", exclusion, layout.Dir)
		}
		parts := strings.Split(pattern, "/")
		for _, part := range parts {
			if _, err := path.Match(part, ""); err != nil {
				return nil, fmt.Errorf("checkout exclusion %q: %w", exclusion, err)
			}
		}
		rules = append(rules, exclusionRule{keep: keep, parts: parts})
	}
	return rules, nil
}

// excludedBy reports whether the last rule matching p leaves it out.
func excludedBy(rules []exclusionRule, p string) bool {
	parts := strings.Split(p, "/")
	excluded := false
	for _, rule := range rules {
		if len(parts) < len(rule.parts) {
			continue
		}
		matched := true
		for i, pattern := range rule.parts {
			if ok, _ := path.Match(pattern, parts[i]); !ok {
				matched = false
				break
			}
		}
		if matched {
			excluded = !rule.keep
		}
	}
	return excluded
}

// baseEntry is one file of a commit's tree.
type baseEntry struct {
	mode, kind, object, path string
}

func listTree(ctx context.Context, repository, commit string) ([]baseEntry, error) {
	out, err := runGit(ctx, repository, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	var entries []baseEntry
	for _, record := range strings.Split(string(out), "\x00") {
		if record == "" {
			continue
		}
		meta, name, ok := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("unexpected ls-tree record %q", record)
		}
		entries = append(entries, baseEntry{mode: fields[0], kind: fields[1], object: fields[2], path: name})
	}
	return entries, nil
}

// isolatedTree is the base tree without the excluded files, and without any detector package that names a playbook
// or imports a library the checkout leaves out: a detector kept beside an excluded playbook would name it.
func (b *Broker) isolatedTree(ctx context.Context, base string, rules []exclusionRule) ([]baseEntry, error) {
	entries, err := listTree(ctx, b.target, base)
	if err != nil {
		return nil, err
	}
	var kept []baseEntry
	var playbooks, libraries []string
	for _, entry := range entries {
		if !excludedBy(rules, entry.path) {
			kept = append(kept, entry)
			continue
		}
		parts := strings.Split(entry.path, "/")
		if len(parts) > 3 && layout.ValidPlaybookID(parts[2]) {
			switch parts[0] + "/" + parts[1] {
			case layout.PlaybooksDir:
				playbooks = append(playbooks, parts[2])
			case layout.LibrariesDir:
				libraries = append(libraries, parts[2])
			}
		}
	}
	if len(playbooks) == 0 && len(libraries) == 0 {
		return kept, nil
	}
	var detectorBlobs []string
	for _, entry := range kept {
		if detectorPackage(entry.path) != "" && entry.kind == "blob" {
			detectorBlobs = append(detectorBlobs, entry.object)
		}
	}
	contents, err := readBlobs(ctx, b.target, detectorBlobs)
	if err != nil {
		return nil, err
	}
	referring := map[string]bool{}
	for _, entry := range kept {
		if pkg := detectorPackage(entry.path); pkg != "" && namesExcluded(contents[entry.object], playbooks, libraries) {
			referring[pkg] = true
		}
	}
	return slices.DeleteFunc(kept, func(entry baseEntry) bool { return referring[detectorPackage(entry.path)] }), nil
}

// detectorPackage is the detector directory a path is in, or "".
func detectorPackage(p string) string {
	rest, ok := strings.CutPrefix(p, layout.DetectorsDir+"/")
	if !ok {
		return ""
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 3 {
		return ""
	}
	return layout.DetectorsDir + "/" + parts[0] + "/" + parts[1]
}

// namesExcluded reports whether text names one of the playbook IDs as a whole word or imports one of the libraries.
func namesExcluded(text string, playbooks, libraries []string) bool {
	word := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' }
	for _, id := range playbooks {
		for start := 0; ; {
			index := strings.Index(text[start:], id)
			if index < 0 {
				break
			}
			index += start
			end := index + len(id)
			if (index == 0 || !word(text[index-1])) && (end == len(text) || !word(text[end])) {
				return true
			}
			start = index + 1
		}
	}
	for _, library := range libraries {
		if strings.Contains(text, "/lib/"+library) {
			return true
		}
	}
	return false
}

// readBlobs returns the content of each blob by object ID.
func readBlobs(ctx context.Context, repository string, objects []string) (map[string]string, error) {
	contents := map[string]string{}
	if len(objects) == 0 {
		return contents, nil
	}
	var out bytes.Buffer
	if err := processio.RunGitStream(ctx, repository, nil, strings.NewReader(strings.Join(objects, "\n")+"\n"), &out, "cat-file", "--batch"); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(&out)
	for range objects {
		header, err := reader.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("read blob header: %w", err)
		}
		fields := strings.Fields(header)
		if len(fields) != 3 {
			return nil, fmt.Errorf("unexpected cat-file header %q", header)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, fmt.Errorf("unexpected cat-file header %q", header)
		}
		data := make([]byte, size+1)
		if _, err := io.ReadFull(reader, data); err != nil {
			return nil, fmt.Errorf("read blob %s: %w", fields[0], err)
		}
		contents[fields[0]] = string(data[:size])
	}
	return contents, nil
}

// isolatedCheckout creates checkout as an isolated repository for base and returns its only commit. scratch is a
// broker-private directory beside the checkout for the transfer pack and the index the tree is written from.
func (b *Broker) isolatedCheckout(ctx context.Context, scratch, checkout, base string) (string, error) {
	rules, err := compileExclusions(b.ProposalCheckoutExclusions)
	if err != nil {
		return "", err
	}
	entries, err := b.isolatedTree(ctx, base, rules)
	if err != nil {
		return "", err
	}
	format, err := gitText(ctx, b.target, "rev-parse", "--show-object-format")
	if err != nil {
		return "", err
	}
	if _, err := runGit(ctx, "", "init", "--quiet", "--object-format="+format, checkout); err != nil {
		return "", err
	}
	for _, setting := range [][2]string{{"gc.autoDetach", "false"}, {"maintenance.autoDetach", "false"}} {
		if _, err := runGit(ctx, checkout, "config", "--local", setting[0], setting[1]); err != nil {
			return "", err
		}
	}
	// Only the kept blobs cross, as one self-contained pack (pack-objects without --thin never deltas against an
	// object outside it); a submodule entry (a commit) names an object of another repository.
	var blobs []string
	seen := map[string]bool{}
	var index strings.Builder
	for _, entry := range entries {
		if entry.kind == "blob" && !seen[entry.object] {
			seen[entry.object] = true
			blobs = append(blobs, entry.object)
		}
		fmt.Fprintf(&index, "%s %s\t%s\x00", entry.mode, entry.object, entry.path)
	}
	if len(blobs) > 0 {
		pack := filepath.Join(scratch, "checkout.pack")
		if err := writeFileFrom(pack, func(out io.Writer) error {
			return processio.RunGitStream(ctx, b.target, nil, strings.NewReader(strings.Join(blobs, "\n")+"\n"), out, "pack-objects", "--stdout", "-q")
		}); err != nil {
			return "", err
		}
		defer os.Remove(pack)
		in, err := os.Open(pack)
		if err != nil {
			return "", err
		}
		err = processio.RunGitStream(ctx, checkout, nil, in, io.Discard, "index-pack", "--stdin")
		in.Close()
		if err != nil {
			return "", err
		}
	}
	indexFile := filepath.Join(scratch, "checkout.index")
	defer os.Remove(indexFile)
	env := []string{"GIT_INDEX_FILE=" + indexFile}
	if err := processio.RunGitStream(ctx, checkout, env, strings.NewReader(index.String()), io.Discard, "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	tree, err := runGitEnv(ctx, checkout, env, "write-tree")
	if err != nil {
		return "", err
	}
	date, err := gitText(ctx, b.target, "show", "-s", "--format=%cI", base)
	if err != nil {
		return "", err
	}
	commitEnv := append(brokerGitEnv(), "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	commit, err := runGitEnv(ctx, checkout, commitEnv, "commit-tree", strings.TrimSpace(string(tree)), "-m", isolatedCheckoutMessage)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(commit))
	if _, err := runGit(ctx, checkout, "checkout", "--quiet", "--detach", id); err != nil {
		return "", err
	}
	return id, nil
}

const isolatedCheckoutMessage = "Incident checkout\n\nThe application and operational memory this incident starts from.\n"

func writeFileFrom(name string, write func(io.Writer) error) error {
	file, err := os.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := write(file); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
