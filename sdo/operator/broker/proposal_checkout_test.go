package broker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sdo.dev/operator/internal/testutil"
	"sdo.dev/operator/memory/validate"
)

// prunedCheckoutFiles are memory files a responder checkout leaves out with the exclusions below.
var prunedCheckoutFiles = []string{
	".sdo/playbooks/README.md", ".sdo/playbooks/restart-worker/README.md", ".sdo/playbooks/restart-worker/diagnose.go",
	".sdo/lib/helpers/helpers.go", ".sdo/corpus/case-1/labels.yaml",
}

var testCheckoutExclusions = []string{".sdo/playbooks/*", "!.sdo/playbooks/health-objective/", ".sdo/lib/", ".sdo/corpus/"}

func sparseTestBroker(t *testing.T) *Broker {
	t.Helper()
	root := t.TempDir()
	accepted := filepath.Join(root, "accepted")
	files := map[string]string{"app.txt": "app\n", ".sdo/playbooks/health-objective/README.md": "objective\n", ".sdo/goal.md": "goal\n"}
	for _, path := range prunedCheckoutFiles {
		files[path] = "learned " + path + "\n"
	}
	for path, content := range files {
		target := filepath.Join(accepted, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	testutil.InitGit(t, accepted)
	testutil.Git(t, accepted, "add", "-A")
	testutil.Git(t, accepted, "commit", "-qm", "seed")
	b, err := New(accepted, filepath.Join(root, "workspaces"), func(context.Context, string, []string) error { return nil }, testObservation())
	if err != nil {
		t.Fatal(err)
	}
	b.ProposalCheckoutExclusions = testCheckoutExclusions
	return b
}

// A responder checkout with exclusions leaves the excluded memory files out of its working tree; publication treats
// them as untouched, never deleted: through an agent commit inside the sparse checkout, beside a new file the agent
// writes under an excluded directory, in the changed paths, the partition, the source change and the frozen patch.
func TestExcludedCheckoutFilesAreUntouchedByPublication(t *testing.T) {
	ctx := context.Background()
	b := sparseTestBroker(t)
	p, err := b.CreateProposalForPhase(ctx, "inc-sparse", ProposalPhase)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range prunedCheckoutFiles {
		if _, err := os.Stat(filepath.Join(p.Path, path)); !os.IsNotExist(err) {
			t.Fatalf("%s is in the responder checkout (%v)", path, err)
		}
	}
	for _, path := range []string{"app.txt", ".sdo/playbooks/health-objective/README.md", ".sdo/goal.md"} {
		if _, err := os.Stat(filepath.Join(p.Path, path)); err != nil {
			t.Fatalf("%s is missing from the responder checkout: %v", path, err)
		}
	}
	if changed, err := validate.ChangedPaths(ctx, p.Path, p.BaseCommit); err != nil || len(changed) != 0 {
		t.Fatalf("a fresh sparse checkout changed %v (%v)", changed, err)
	}

	testutil.ConfigureGit(t, p.Path)
	if err := os.WriteFile(filepath.Join(p.Path, "app.txt"), []byte("fixed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.Git(t, p.Path, "commit", "-qam", "fix app")
	if err := os.MkdirAll(filepath.Join(p.Path, ".sdo/lib/extra"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Path, ".sdo/lib/extra/new.go"), []byte("package extra\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	committed := strings.Fields(testutil.Git(t, p.Path, "ls-tree", "-r", "--name-only", "HEAD"))
	for _, path := range prunedCheckoutFiles {
		if !slices.Contains(committed, path) {
			t.Fatalf("the agent's commit dropped %s: %v", path, committed)
		}
	}
	changed, err := validate.ChangedPaths(ctx, p.Path, p.BaseCommit)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(changed, []string{".sdo/lib/extra/new.go", "app.txt"}) {
		t.Fatalf("changed paths = %v, want only the agent's commit and its new file", changed)
	}
	partition, err := b.ProposalPartition(ctx, "inc-sparse", ProposalPhase)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(partition.SDO, []string{".sdo/lib/extra/new.go"}) || !slices.Equal(partition.Source, []string{"app.txt"}) || len(partition.Scratch) != 0 {
		t.Fatalf("partition = %+v", partition)
	}
	patchFile, cleanup, err := b.proposalPatch(ctx, p, p.Path, changed)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	patch, err := os.ReadFile(patchFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(patch), "deleted file") {
		t.Fatalf("the frozen patch deletes a pruned file:\n%s", patch)
	}
	for _, path := range prunedCheckoutFiles {
		if strings.Contains(string(patch), path) {
			t.Fatalf("the frozen patch names pruned %s:\n%s", path, patch)
		}
	}
}

// Exclusions shape only the responder's incident checkout: other phases keep the full tree.
func TestCheckoutExclusionsShapeOnlyIncidentProposals(t *testing.T) {
	b := sparseTestBroker(t)
	p, err := b.CreateProposalForPhase(context.Background(), "inc-initial", InitialPhase)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range prunedCheckoutFiles {
		if _, err := os.Stat(filepath.Join(p.Path, path)); err != nil {
			t.Fatalf("initial checkout lacks %s: %v", path, err)
		}
	}
}

// Only operational memory can be left out: the agent repairs app source, so it sees all of it.
func TestCheckoutExclusionsOutsideMemoryAreRefused(t *testing.T) {
	b := sparseTestBroker(t)
	b.ProposalCheckoutExclusions = []string{"src/"}
	if _, err := b.CreateProposalForPhase(context.Background(), "inc-app", ProposalPhase); err == nil {
		t.Fatal("an exclusion outside .sdo/ was accepted")
	}
}
