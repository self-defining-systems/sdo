package runtime

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/program"
)

// The cost model of the automatic stage's way to its first write. Simulated
// time advances only for cluster reads: a snapshot costs stageSnapshotCost
// (pod reads, vantage probes, logs and usage for the detectors' inputs), and a
// live log read a playbook makes costs stageLogReadCost after the snapshot it
// reads beside. Reads of one fan-out run concurrently, so a fan-out costs its
// slowest read, not their sum; a read served from the snapshot's cycle cache
// costs nothing.
const (
	stageSnapshotCost = 2 * time.Second
	stageLogReadCost  = 3 * time.Second
)

// costClock is simulated time on the stage's critical path.
type costClock struct {
	mu  sync.Mutex
	now time.Time
	// at is when the latest snapshot completed: concurrent reads beside it
	// complete at at plus their cost, whatever order they run in.
	at time.Time
}

func (c *costClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *costClock) snapshot() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(stageSnapshotCost)
	c.at = c.now
}

func (c *costClock) read(cost time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if done := c.at.Add(cost); done.After(c.now) {
		c.now = done
	}
}

type costedProvider struct {
	SnapshotProvider
	clock *costClock
	taken int
	mu    sync.Mutex
}

func (p *costedProvider) Snapshot(ctx context.Context) (sdk.DetectionContext, error) {
	p.mu.Lock()
	p.taken++
	p.mu.Unlock()
	p.clock.snapshot()
	return p.SnapshotProvider.Snapshot(ctx)
}

// costedReadView charges each live log read.
type costedReadView struct {
	program.ReadView
	clock *costClock
}

func (v costedReadView) Logs(sdk.ObjectRef, string, time.Duration) (string, error) {
	v.clock.read(stageLogReadCost)
	return "", nil
}

// loggingRestart is the credited playbook: it reads its component's logs to
// diagnose and to plan, as learned playbooks commonly do.
type loggingRestart struct {
	componentRestart
	diagnoses *int
	mu        *sync.Mutex
}

func (p loggingRestart) Diagnose(ctx context.Context, view program.ReadView, b program.Bindings) (program.Verdict, error) {
	p.mu.Lock()
	*p.diagnoses++
	p.mu.Unlock()
	if _, err := view.Logs(sdk.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "app", Name: b.Objects[ComponentRole].Name + "-pod"}, b.Objects[ComponentRole].Name, time.Minute); err != nil {
		return program.Verdict{}, err
	}
	return p.componentRestart.Diagnose(ctx, view, b)
}

func (p loggingRestart) Mitigate(ctx context.Context, view program.ReadView, b program.Bindings) (program.Plan, error) {
	if _, err := view.Logs(sdk.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "app", Name: b.Objects[ComponentRole].Name + "-pod"}, b.Objects[ComponentRole].Name, time.Minute); err != nil {
		return program.Plan{}, err
	}
	return p.componentRestart.Mitigate(ctx, view, b)
}

// unrelatedPlaybook is a role-less learned playbook: it is diagnosed on every
// finding, reads a log of its own and does not match.
type unrelatedPlaybook struct{ id string }

func (p unrelatedPlaybook) Spec() program.ProgramSpec { return program.ProgramSpec{ID: p.id} }
func (p unrelatedPlaybook) Diagnose(_ context.Context, view program.ReadView, _ program.Bindings) (program.Verdict, error) {
	_, _ = view.Logs(sdk.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "app", Name: "web-pod"}, p.id, time.Minute)
	return program.Verdict{Result: program.NoMatch}, nil
}

// quietPlaybookDetector names the credited playbook and finds nothing: the
// stage reads it afresh before diagnosing, as any detector that names a learned
// playbook and is not firing.
type quietPlaybookDetector struct{}

func (quietPlaybookDetector) Spec() sdk.DetectorSpec {
	return sdk.DetectorSpec{ID: "fix-state", Class: sdk.DetectorClassLearned, Owner: sdk.DetectorOwnerResponder,
		Watches:  []sdk.WatchKind{{APIVersion: "apps/v1", Kind: "Deployment"}},
		Interval: 30 * time.Second, Persistence: sdk.PersistencePolicy{Firing: 1, Clearing: 1},
		Batching: sdk.BatchingPolicy{Severity: sdk.SeverityCritical}, Playbooks: []string{"fix"}, OriginatingCommit: "seed"}
}

func (quietPlaybookDetector) Detect(context.Context, sdk.DetectionContext) ([]sdk.Finding, error) {
	return nil, nil
}

type stageLatency struct {
	firstWrite time.Duration // zero when nothing was written
	elapsed    time.Duration // stage start to its return
	snapshots  int
	diagnoses  int // of the credited playbook
}

// measureStage runs the automatic stage with unrelated learned playbooks beside
// the credited one (or none when credited is false) under the cost model.
func measureStage(t *testing.T, unrelated int, credited bool) stageLatency {
	t.Helper()
	var keys ProgramCredits
	if credited {
		keys = credits("fix", keyedSymptom, "api")
	}
	world, stage, state := keyedStageLoop(t, keys)
	loop := stage.NewLoop(state.Request)
	clock := &costClock{now: time.Unix(1_800_000_000, 0)}
	loop.Now = clock.Now
	loop.CorpusSessionRoot = t.TempDir()
	provider := &costedProvider{SnapshotProvider: world, clock: clock}
	loop.Provider = provider
	replay := loop.ReadView
	loop.ReadView = func(v sdk.DetectionContext) program.ReadView {
		return costedReadView{ReadView: replay(v), clock: clock}
	}
	loop.Detectors = append(loop.Detectors, quietPlaybookDetector{})
	var mu sync.Mutex
	result := stageLatency{}
	fix := loggingRestart{componentRestart: componentRestart{id: "fix"}, diagnoses: &result.diagnoses, mu: &mu}
	diagnosers, mitigators := []program.Diagnoser{fix}, []program.Mitigator{fix}
	for i := range unrelated {
		diagnosers = append(diagnosers, unrelatedPlaybook{id: fmt.Sprintf("unrelated-%02d", i)})
	}
	registry, err := program.NewRegistry(diagnosers, mitigators)
	if err != nil {
		t.Fatal(err)
	}
	loop.Programs = registry
	var firstWrite time.Time
	world.client.PrependReactor("*", "deployments", func(action ktesting.Action) (bool, kruntime.Object, error) {
		if action.GetSubresource() == "" && (action.GetVerb() == "update" || action.GetVerb() == "patch") && firstWrite.IsZero() {
			firstWrite = clock.Now()
			provider.mu.Lock()
			result.snapshots = provider.taken
			provider.mu.Unlock()
		}
		return false, nil, nil
	})
	started := clock.Now()
	if _, err := stage.Run(context.Background(), state); err != nil {
		t.Fatal(err)
	}
	result.elapsed = clock.Now().Sub(started)
	if !firstWrite.IsZero() {
		result.firstWrite = firstWrite.Sub(started)
	} else {
		provider.mu.Lock()
		result.snapshots = provider.taken
		provider.mu.Unlock()
	}
	return result
}

// Latency ratchet: with a matching learned playbook the stage writes after one
// snapshot and one fan-out of diagnoses (2 s + 3 s under the cost model),
// however many other learned playbooks are diagnosed beside it. The opening
// snapshot serves the playbook detectors' fresh reading, the opening diagnosis
// and the plan; the credited playbook's log is read once. Before, the stage
// took a snapshot for the detectors, another for the opening diagnosis and a
// third to diagnose and plan the match, reading its log again: 12 s.
func TestStageFirstWriteLatencyRatchet(t *testing.T) {
	for _, unrelated := range []int{0, 27} {
		got := measureStage(t, unrelated, true)
		t.Logf("%d learned playbooks: stage start -> first write %v (%d snapshots, %d diagnoses of the match)", unrelated+1, got.firstWrite, got.snapshots, got.diagnoses)
		if got.firstWrite == 0 {
			t.Fatalf("%d learned playbooks: the credited playbook did not write", unrelated+1)
		}
		if want := stageSnapshotCost + stageLogReadCost; got.firstWrite > want {
			t.Fatalf("%d learned playbooks: stage start -> first write = %v, want at most one snapshot and one diagnosis fan-out (%v)", unrelated+1, got.firstWrite, want)
		}
	}
}

// Latency ratchet: with no match the stage hands off after the same one
// snapshot and one fan-out. Before, it took two snapshots: 7 s.
func TestStageNoMatchLatencyRatchet(t *testing.T) {
	for _, unrelated := range []int{0, 27} {
		got := measureStage(t, unrelated, false)
		t.Logf("%d learned playbooks, no match: stage start -> hand-off %v (%d snapshots)", unrelated+1, got.elapsed, got.snapshots)
		if got.firstWrite != 0 {
			t.Fatal("the stage wrote without a credited match")
		}
		if want := stageSnapshotCost + stageLogReadCost; got.elapsed > want {
			t.Fatalf("%d learned playbooks, no match: stage start -> hand-off = %v, want at most %v", unrelated+1, got.elapsed, want)
		}
	}
}

// slowChangingPlaybook takes longer than a diagnosis deadline in simulated
// time, and the cluster changes meanwhile: the credited component is
// restarted by someone else, so the credited playbook no longer matches.
type slowChangingPlaybook struct {
	clock *fakeClock
	world *sameWriteWorld
	once  *sync.Once
}

func (p slowChangingPlaybook) Spec() program.ProgramSpec {
	return program.ProgramSpec{ID: "slow-unrelated"}
}
func (p slowChangingPlaybook) Diagnose(ctx context.Context, _ program.ReadView, _ program.Bindings) (program.Verdict, error) {
	p.once.Do(func() {
		p.clock.Advance(DefaultDiagnosisDeadline + time.Second)
		deployment, err := p.world.client.Tracker().Get(appsv1.SchemeGroupVersion.WithResource("deployments"), "app", "api")
		if err != nil {
			panic(err)
		}
		changed := deployment.(*appsv1.Deployment).DeepCopy()
		changed.Spec.Template.Annotations = map[string]string{"kubectl.kubernetes.io/restartedAt": "elsewhere"}
		if err := p.world.client.Tracker().Update(appsv1.SchemeGroupVersion.WithResource("deployments"), changed, "app"); err != nil {
			panic(err)
		}
	})
	return program.Verdict{Result: program.NoMatch}, nil
}

// The first turn plans on the opening diagnosis only while it is fresh. An
// opening older than one diagnosis deadline is read again before anything is
// planned, and a match that no longer holds live is not applied.
func TestStageRereadsAStaleOpeningBeforeItWrites(t *testing.T) {
	world, stage, state := keyedStageLoop(t, credits("fix", keyedSymptom, "api"))
	loop := stage.NewLoop(state.Request)
	clock := &fakeClock{}
	clock.Advance(time.Hour)
	loop.Now = clock.Now
	provider := &countingProvider{SnapshotProvider: world}
	loop.Provider = provider
	fix := componentRestart{id: "fix"}
	registry, err := program.NewRegistry([]program.Diagnoser{fix, slowChangingPlaybook{clock: clock, world: world, once: &sync.Once{}}}, []program.Mitigator{fix})
	if err != nil {
		t.Fatal(err)
	}
	loop.Programs = registry
	report, err := stage.Run(context.Background(), state)
	if err != nil {
		t.Fatal(err)
	}
	if got := world.restarts.Load(); got != 0 {
		t.Fatalf("the stage wrote %d times on a stale opening diagnosis", got)
	}
	// The opening, the fresh read before planning, and the observation the
	// stage takes when a match no longer holds.
	if got := provider.snapshots.Load(); got != 3 {
		t.Fatalf("snapshots = %d, want the opening one, a fresh one before planning and the observation after the lost match", got)
	}
	if len(report.Mitigations) != 1 || report.Mitigations[0].SkipReason != "diagnose_no_longer_matches" {
		t.Fatalf("the stale match must be diagnosed again and skipped: %v", report.Mitigations)
	}
}
