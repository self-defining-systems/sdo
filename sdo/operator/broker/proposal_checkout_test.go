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

// learnedMarker is in every file a playbook-free checkout leaves out, in the history that deleted one, and in commit
// messages of the accepted repository; the excluded playbook IDs are needles too.
const learnedMarker = "LEARNED-MARKER-7f3a"

var learnedNeedles = []string{learnedMarker, "restart-worker", "old-fix"}

// prunedCheckoutFiles are files a playbook-free checkout leaves out.
var prunedCheckoutFiles = []string{
	".sdo/playbooks/README.md", ".sdo/playbooks/restart-worker/README.md", ".sdo/playbooks/restart-worker/diagnose.go",
	".sdo/lib/helpers/helpers.go", ".sdo/corpus/restart-worker/labels.json",
	".sdo/outcomes/" + strings.Repeat("a", 64) + ".json",
	".sdo/diagnostics/detectors/learned/worker-stuck/manifest.yaml", ".sdo/diagnostics/detectors/learned/worker-stuck/detector.go",
	// A health detector that suggests an excluded playbook is left out whole.
	".sdo/diagnostics/detectors/health/queue-depth/manifest.yaml", ".sdo/diagnostics/detectors/health/queue-depth/detector.go",
}

// keptCheckoutFiles are what the agent keeps: application source and the memory that names no learned playbook.
var keptCheckoutFiles = []string{
	"app.txt", ".sdo/goal.md", ".sdo/playbooks/health-objective/README.md",
	".sdo/diagnostics/detectors/health/availability/manifest.yaml", ".sdo/diagnostics/detectors/health/availability/detector.go",
}

// testCheckoutExclusions mirror the playbook-free catalog's (runtime.noPlaybookCatalog, which the runtime mode matrix
// drives through a real broker).
var testCheckoutExclusions = []string{
	".sdo/playbooks/*", "!.sdo/playbooks/health-objective/", ".sdo/lib/", ".sdo/corpus/", ".sdo/outcomes/",
	".sdo/diagnostics/detectors/learned/",
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for path, content := range files {
		target := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// learnedHistoryRepository is an accepted repository whose history learned, packed and then deleted playbook memory.
func learnedHistoryRepository(t *testing.T) (accepted string, history []string) {
	t.Helper()
	accepted = filepath.Join(t.TempDir(), "accepted")
	files := map[string]string{
		"app.txt": "app\n", ".sdo/goal.md": "goal\n", ".sdo/playbooks/health-objective/README.md": "# Health objective\n",
		".sdo/diagnostics/detectors/health/availability/manifest.yaml": "id: availability\npossiblePlaybooks:\n  - health-objective\n",
		".sdo/diagnostics/detectors/health/availability/detector.go":   "package availability\n",
		".sdo/playbooks/old-fix/README.md":                             "# Old fix " + learnedMarker + "\n",
	}
	for _, path := range prunedCheckoutFiles {
		files[path] = "restart-worker " + learnedMarker + " " + path + "\n"
	}
	writeTree(t, accepted, files)
	testutil.InitGit(t, accepted)
	testutil.Git(t, accepted, "add", "-A")
	testutil.Git(t, accepted, "commit", "-qm", "learn restart-worker "+learnedMarker)
	history = append(history, testutil.Git(t, accepted, "rev-parse", "HEAD"))
	testutil.Git(t, accepted, "rm", "-rq", ".sdo/playbooks/old-fix")
	testutil.Git(t, accepted, "commit", "-qm", "retire old-fix")
	history = append(history, testutil.Git(t, accepted, "rev-parse", "HEAD"))
	testutil.Git(t, accepted, "gc", "-q")
	return accepted, history
}

func historyTestBroker(t *testing.T, exclusions []string) (*Broker, []string) {
	t.Helper()
	accepted, history := learnedHistoryRepository(t)
	b, err := New(accepted, filepath.Join(t.TempDir(), "workspaces"), func(context.Context, string, []string) error { return nil }, testObservation())
	if err != nil {
		t.Fatal(err)
	}
	b.ProposalCheckoutExclusions = exclusions
	return b, history
}

// A checkout with exclusions is a repository whose history never held the excluded files: no commit, object, path,
// ref, reflog entry, pack, alternate, remote or recoverable object reveals them, their content or their playbook IDs,
// and the accepted commits do not resolve in it. The excluded files are absent from the working tree; everything else
// is there.
func TestExcludedCheckoutHistoryRevealsNoExcludedFile(t *testing.T) {
	b, history := historyTestBroker(t, testCheckoutExclusions)
	p, err := b.CreateProposalForPhase(context.Background(), "inc-history", ProposalPhase)
	if err != nil {
		t.Fatal(err)
	}
	if p.CheckoutBase == "" || p.CheckoutBase == p.BaseCommit || p.BaseCommit != history[len(history)-1] {
		t.Fatalf("proposal bases = %+v, want the accepted head and a distinct checkout base", p)
	}
	if traces := testutil.HistoryTraces(t, p.Path, learnedNeedles, history); len(traces) > 0 {
		t.Fatalf("the incident checkout reveals excluded memory:\n%s", strings.Join(traces, "\n"))
	}
	for _, path := range prunedCheckoutFiles {
		if _, err := os.Stat(filepath.Join(p.Path, path)); !os.IsNotExist(err) {
			t.Fatalf("%s is in the responder checkout (%v)", path, err)
		}
	}
	for _, path := range keptCheckoutFiles {
		if _, err := os.Stat(filepath.Join(p.Path, path)); err != nil {
			t.Fatalf("%s is missing from the responder checkout: %v", path, err)
		}
	}
	if head := testutil.Git(t, p.Path, "rev-parse", "HEAD"); head != p.CheckoutBase {
		t.Fatalf("checkout HEAD = %s, want its base %s", head, p.CheckoutBase)
	}
	if changed, err := validate.ChangedPaths(context.Background(), p.Path, p.CheckoutBase); err != nil || len(changed) != 0 {
		t.Fatalf("a fresh checkout changed %v (%v)", changed, err)
	}
	publication, err := validate.LoadPublicationContext(context.Background(), p.Path)
	if err != nil || publication == nil || publication.BaseCommit != p.CheckoutBase {
		t.Fatalf("the checkout's own memory check context = %+v (%v), want base %s", publication, err, p.CheckoutBase)
	}
}

// Without exclusions the checkout is the full clone it always was: the accepted history is there.
func TestCheckoutWithoutExclusionsKeepsTheAcceptedHistory(t *testing.T) {
	b, history := historyTestBroker(t, nil)
	p, err := b.CreateProposalForPhase(context.Background(), "inc-full", ProposalPhase)
	if err != nil {
		t.Fatal(err)
	}
	if p.CheckoutBase != "" || p.CheckoutBaseCommit() != p.BaseCommit {
		t.Fatalf("a full checkout has a separate base: %+v", p)
	}
	traces := testutil.HistoryTraces(t, p.Path, learnedNeedles, history)
	for _, want := range []string{"git log --all contains " + learnedMarker, "hidden commit " + history[0] + " resolves"} {
		if !slices.Contains(traces, want) {
			t.Fatalf("a full checkout lacks %q: %v", want, traces)
		}
	}
}

// Publication maps the agent's work in an excluded checkout onto the real base: its commits are source, uncommitted
// app files are scratch, a new file under an excluded directory is its change, and every excluded file is untouched,
// never deleted, whether the accepted head stayed or moved meanwhile.
func TestExcludedCheckoutPublishesOntoTheRealBase(t *testing.T) {
	for _, moved := range []bool{false, true} {
		name := "head-unmoved"
		if moved {
			name = "head-moved"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			b, _ := historyTestBroker(t, testCheckoutExclusions)
			p, err := b.CreateProposalForPhase(ctx, "inc-publish", ProposalPhase)
			if err != nil {
				t.Fatal(err)
			}
			testutil.ConfigureGit(t, p.Path)
			writeTree(t, p.Path, map[string]string{"app.txt": "fixed\n"})
			testutil.Git(t, p.Path, "commit", "-qam", "fix app")
			writeTree(t, p.Path, map[string]string{"notes.txt": "scratch\n", ".sdo/lib/extra/new.go": "package extra\n"})

			changed, err := b.ChangedPaths(ctx, "inc-publish", ProposalPhase)
			if err != nil || !slices.Equal(changed, []string{".sdo/lib/extra/new.go", "app.txt"}) {
				t.Fatalf("changed paths = %v (%v), want the agent's commit and its new file", changed, err)
			}
			partition, err := b.ProposalPartition(ctx, "inc-publish", ProposalPhase)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(partition.SDO, []string{".sdo/lib/extra/new.go"}) || !slices.Equal(partition.Source, []string{"app.txt"}) || !slices.Equal(partition.Scratch, []string{"notes.txt"}) {
				t.Fatalf("partition = %+v", partition)
			}
			if scratch, err := b.UncapturedPaths(ctx, "inc-publish", ProposalPhase); err != nil || !slices.Equal(scratch, []string{"notes.txt"}) {
				t.Fatalf("uncaptured = %v (%v)", scratch, err)
			}
			if rules, err := b.SourceRuleDiagnostics(ctx, "inc-publish", ProposalPhase); err != nil || len(rules) != 0 {
				t.Fatalf("source rules = %v (%v)", rules, err)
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

			before := testutil.Git(t, b.target, "ls-tree", "-r", "HEAD")
			if moved {
				writeTree(t, b.target, map[string]string{"other.txt": "other\n"})
				testutil.Git(t, b.target, "add", "other.txt")
				testutil.Git(t, b.target, "commit", "-qm", "another publication")
				before = testutil.Git(t, b.target, "ls-tree", "-r", "HEAD")
			}
			candidate, err := b.StageCandidate(ctx, "inc-publish", Responder, ProposalPhase)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(candidate.ChangedPaths, []string{"app.txt"}) {
				t.Fatalf("published paths = %v, want only the committed source", candidate.ChangedPaths)
			}
			after := testutil.Git(t, candidate.Path, "ls-tree", "-r", candidate.Commit)
			for _, path := range prunedCheckoutFiles {
				if entry := treeLine(before, path); entry == "" || entry != treeLine(after, path) {
					t.Fatalf("%s changed on publication: %q -> %q", path, entry, treeLine(after, path))
				}
			}
			if parent := testutil.Git(t, candidate.Path, "rev-parse", candidate.Commit+"^"); parent != testutil.Git(t, b.target, "rev-parse", "HEAD") {
				t.Fatalf("the candidate's parent %s is not the accepted head", parent)
			}
			if got := testutil.Git(t, candidate.Path, "show", candidate.Commit+":app.txt"); got != "fixed" {
				t.Fatalf("published app.txt = %q", got)
			}
		})
	}
}

func treeLine(listing, path string) string {
	for _, line := range strings.Split(listing, "\n") {
		if strings.HasSuffix(line, "\t"+path) {
			return line
		}
	}
	return ""
}

// The responder checkout's working programs are carried into a reflection checkout from its own base.
func TestExcludedCheckoutCarriesWorkingPrograms(t *testing.T) {
	ctx := context.Background()
	b, _ := historyTestBroker(t, testCheckoutExclusions)
	p, err := b.CreateProposalForPhase(ctx, "inc-carry", ProposalPhase)
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, p.Path, map[string]string{".sdo/playbooks/new-fix/README.md": "# New fix\n"})
	reflection := t.TempDir()
	testutil.Git(t, reflection, "clone", "-q", b.target, ".")
	if err := b.carryWorkingPrograms(ctx, "inc-carry", reflection); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(reflection, ".sdo/playbooks/new-fix/README.md")); err != nil || string(data) != "# New fix\n" {
		t.Fatalf("carried playbook = %q (%v)", data, err)
	}
	for _, path := range prunedCheckoutFiles {
		if _, err := os.Stat(filepath.Join(reflection, path)); err != nil {
			t.Fatalf("the carry removed %s from the reflection checkout: %v", path, err)
		}
	}
}

// Exclusions shape only the responder's incident checkout: other phases keep the full tree.
func TestCheckoutExclusionsShapeOnlyIncidentProposals(t *testing.T) {
	b, _ := historyTestBroker(t, testCheckoutExclusions)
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
	b, _ := historyTestBroker(t, nil)
	b.ProposalCheckoutExclusions = []string{"src/"}
	if _, err := b.CreateProposalForPhase(context.Background(), "inc-app", ProposalPhase); err == nil {
		t.Fatal("an exclusion outside .sdo/ was accepted")
	}
}
