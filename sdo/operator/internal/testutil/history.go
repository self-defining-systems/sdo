package testutil

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"sdo.dev/operator/internal/testutil/gitio"
)

// HistoryTraces lists every place a Git checkout still reveals one of the needles or one of the hidden commits, as
// an agent with a shell in it would find them: commit messages of every ref and reflog entry (`git log --all`,
// `git reflog`), every path in reachable history (`git rev-list --all --objects`), the content of every object the
// repository holds, reachable or not, packed or loose (`git cat-file --batch-all-objects`), objects recovered by
// `git fsck --lost-found`, raw files under .git (config, refs, logs, metadata), an alternates file, a remote, any
// hidden commit that resolves, and any object no ref or reflog reaches. Empty means the checkout reveals nothing.
func HistoryTraces(t testing.TB, checkout string, needles, hiddenCommits []string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	run := func(args ...string) string {
		output, err := gitio.Run(ctx, checkout, args...)
		if err != nil {
			t.Fatalf("git %v in %s: %v: %s", args, checkout, err, output)
		}
		return string(output)
	}
	var traces []string
	scan := func(where, text string) {
		for _, needle := range needles {
			if strings.Contains(text, needle) {
				traces = append(traces, where+" contains "+needle)
			}
		}
	}
	scan("git log --all", run("log", "--all", "--reflog", "--format=%H %T %P%n%an %ae %cn %ce%n%B"))
	scan("git reflog", run("reflog", "--all"))
	reachable := run("rev-list", "--all", "--reflog", "--objects")
	scan("git rev-list --all --objects", reachable)
	scan("git cat-file --batch-all-objects", run("cat-file", "--batch-all-objects", "--batch"))
	scan("git ls-files", run("ls-files", "--stage"))
	run("fsck", "--lost-found", "--no-progress")

	reached := map[string]bool{}
	for _, line := range strings.Split(reachable, "\n") {
		if id, _, _ := strings.Cut(line, " "); id != "" {
			reached[id] = true
		}
	}
	for _, id := range strings.Fields(run("cat-file", "--batch-all-objects", "--batch-check=%(objectname)")) {
		if !reached[id] {
			traces = append(traces, "object "+id+" is held but unreachable")
		}
	}
	for _, commit := range hiddenCommits {
		if output, err := gitio.Run(ctx, checkout, "cat-file", "-e", commit+"^{commit}"); err == nil {
			traces = append(traces, "hidden commit "+commit+" resolves")
		} else if strings.Contains(string(output), "fatal: not a git repository") {
			t.Fatalf("%s is not a repository: %s", checkout, output)
		}
		if output, err := gitio.Run(ctx, checkout, "show", commit); err == nil {
			traces = append(traces, "git show "+commit+" succeeds: "+firstLine(string(output)))
		}
	}
	if remotes := strings.TrimSpace(run("remote", "-v")); remotes != "" {
		traces = append(traces, "remote: "+remotes)
	}
	gitDir := strings.TrimSpace(run("rev-parse", "--absolute-git-dir"))
	if _, err := os.Stat(filepath.Join(gitDir, "objects", "info", "alternates")); err == nil {
		traces = append(traces, "alternates file exists")
	}
	if err := filepath.WalkDir(gitDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(gitDir, path)
		scan(".git/"+filepath.ToSlash(relative), string(data))
		if strings.HasPrefix(filepath.ToSlash(relative), "lost-found/") {
			traces = append(traces, "git fsck --lost-found recovered "+relative)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(traces)
	return slices.Compact(traces)
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}
