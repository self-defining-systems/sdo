package lifecycleio

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/wire"
)

// The fixtures are synthetic: an incident whose agent request and result are
// each about half a megabyte, as a long incident's prepared task, program runs
// and tool calls make them, and a healthy run's finding states.

var budgetAt = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func bigText(label string, bytes int) string {
	return label + ": " + strings.Repeat("synthetic evidence line. ", bytes/25)
}

func bigFinding(i int, bytes int) *contracts.Finding {
	return &contracts.Finding{
		DetectorId: "synthetic-detector", RuleId: "synthetic.rule", Status: "active", Severity: "warn",
		Summary: fmt.Sprintf("synthetic finding %d", i), Evidence: bigText("evidence", bytes),
		PrimaryResource: &contracts.ObjectRef{Kind: "Service", Namespace: "app", Name: "web"},
		Fingerprint:     fmt.Sprintf("synthetic/%d", i),
		Metadata:        &structpb.Struct{Fields: map[string]*structpb.Value{"note": structpb.NewStringValue(bigText("metadata", bytes/4))}},
	}
}

func bigRequest(id string) *contracts.IncidentRequest {
	request := &contracts.IncidentRequest{
		SchemaVersion: "sdo.dev/v1alpha1", Application: "app", Namespace: "app", IncidentId: id,
		SourceCommit: "a1", DeployedCommit: "a1", RepositoryWorktree: "/repo", RepositoryBaseCommit: "a1",
		ResponseDeadline: timestamppb.New(budgetAt.Add(time.Hour)), CancellationToken: "token", RepairPolicy: "commit",
		PreparedAgentTask: bigText("prepared task", 300<<10), Page: "synthetic page",
	}
	for i := 0; i < 8; i++ {
		request.Findings = append(request.Findings, bigFinding(i, 24<<10))
	}
	return request
}

func bigResult(id string) *contracts.IncidentResult {
	result := &contracts.IncidentResult{
		SchemaVersion: "sdo.dev/v1alpha1", IncidentId: id, Status: "completed",
		Usage:  &contracts.UsageMetrics{},
		Timing: &contracts.TimingMetrics{StartedAt: timestamppb.New(budgetAt), CompletedAt: timestamppb.New(budgetAt.Add(time.Minute))},
	}
	for i := 0; i < 20; i++ {
		result.RepairChanges = append(result.RepairChanges, bigText("repair change", 23<<10))
	}
	return result
}

func bigClosure(id string) *contracts.IncidentClosure {
	return &contracts.IncidentClosure{
		Request: bigRequest(id), Result: bigResult(id),
		DetectedAt: timestamppb.New(budgetAt), DispatchedAt: timestamppb.New(budgetAt), ResponderCompletedAt: timestamppb.New(budgetAt), VerifiedAt: timestamppb.New(budgetAt),
	}
}

func budgetStore(t *testing.T, client *fake.Clientset, evidence bool) *ConfigMapStateStore {
	t.Helper()
	if !evidence {
		return NewConfigMapStateStore(client, "control", "state")
	}
	return NewConfigMapStateStore(client, "control", "state", filepath.Join(t.TempDir(), "evidence"))
}

func archivedClosures(t *testing.T, client *fake.Clientset) []string {
	t.Helper()
	list, err := client.CoreV1().ConfigMaps("control").List(context.Background(), metav1.ListOptions{LabelSelector: "sdo.dev/closure-archive=failed"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, item := range list.Items {
		names = append(names, item.Name)
		if size := len(item.Data[FailedClosureDataKey]); size > MaxConfigMapBytes {
			t.Fatalf("failed closure archive %s holds %d bytes, over the %d byte budget", item.Name, size, MaxConfigMapBytes)
		}
	}
	return names
}

// A failed closure of any size is archived: the archive ConfigMap holds a copy
// fitted to the budget that says what it left out, and the full record is kept
// in the evidence store under the digest the archive names. Before, a never
// closed incident's reset produced a 1.5 MB record, every Save failed on it and
// the controller crash-looped on restart.
func TestFailedClosureOfAnySizeIsArchivedWithItsFullRecordByDigest(t *testing.T) {
	for _, evidence := range []bool{true, false} {
		t.Run(fmt.Sprintf("evidence=%v", evidence), func(t *testing.T) {
			client := fake.NewSimpleClientset()
			store := budgetStore(t, client, evidence)
			record := &contracts.FailedIncidentClosure{Closure: bigClosure("incident-1"), Failure: &contracts.ClosureFailure{IncidentId: "incident-1", Attempts: 1, MaxAttempts: 1, LastError: bigText("reset", 64<<10), Permanent: true}}
			full, err := wire.Canonical(record)
			if err != nil {
				t.Fatal(err)
			}
			if len(full) <= MaxConfigMapBytes {
				t.Fatalf("fixture must exceed the budget to prove anything, got %d bytes", len(full))
			}
			state := &contracts.ControllerState{Version: "sdo.controller/v1", FailedClosures: []*contracts.FailedIncidentClosure{record}}
			if _, err := store.Save(context.Background(), state, ""); err != nil {
				t.Fatalf("save with an oversized failed closure: %v", err)
			}
			names := archivedClosures(t, client)
			if len(names) != 1 {
				t.Fatalf("archives = %v", names)
			}
			archive, err := client.CoreV1().ConfigMaps("control").Get(context.Background(), names[0], metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if archive.Annotations[ArchiveElidedAnnotation] == "" {
				t.Fatalf("a fitted archive must record what it left out: %v", archive.Annotations)
			}
			stored := &contracts.FailedIncidentClosure{}
			if err := wire.Unmarshal([]byte(archive.Data[FailedClosureDataKey]), stored); err != nil {
				t.Fatalf("fitted archive does not decode: %v", err)
			}
			if stored.GetFailure().GetIncidentId() != "incident-1" || stored.GetClosure().GetRequest().GetIncidentId() != "incident-1" {
				t.Fatalf("fitted archive lost its identity: %v / %v", stored.GetFailure().GetIncidentId(), stored.GetClosure().GetRequest().GetIncidentId())
			}
			digest := archive.Annotations[ArchiveEvidenceAnnotation]
			if !evidence {
				if digest != "" {
					t.Fatalf("no evidence store, yet the archive names evidence %q", digest)
				}
				return
			}
			kept, err := os.ReadFile(filepath.Join(store.evidenceRoot, digest+".json"))
			if err != nil {
				t.Fatalf("full record not kept by digest: %v", err)
			}
			if string(kept) != string(full) {
				t.Fatal("evidence store does not hold the full record")
			}
			// Archiving is idempotent: a retried Save finds the same archive.
			if _, err := store.Save(context.Background(), state, ""); err != nil && err != ErrStateConflict {
				t.Fatalf("retried archive: %v", err)
			}
			if again := archivedClosures(t, client); len(again) != 1 {
				t.Fatalf("archives after retry = %v", again)
			}
		})
	}
}

// Controller state of any size is saved and loaded exactly: what does not fit
// the ConfigMap is kept by digest in the evidence store, the ConfigMap holds a
// copy fitted to the budget, and Load restores the full document. Restart
// therefore never fails on size.
func TestControllerStateOfAnySizeRoundTripsThroughTheStore(t *testing.T) {
	client := fake.NewSimpleClientset()
	store := budgetStore(t, client, true)
	state := &contracts.ControllerState{
		Version: "sdo.controller/v1", IncidentOpen: true,
		IncidentRequest: bigRequest("incident-2"), IncidentResult: bigResult("incident-2"),
		PendingClosure: bigClosure("incident-2"),
		DispatchError:  bigText("dispatch", 200<<10),
		FindingStates:  map[string]*contracts.FindingState{},
	}
	for i := 0; i < 400; i++ {
		state.FindingStates[fmt.Sprintf("synthetic-detector\x00synthetic/%d", i)] = &contracts.FindingState{DetectorId: "synthetic-detector", Finding: bigFinding(i, 2<<10), FiringCount: 1}
	}
	full, err := encodeControllerState(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(full) <= 2*MaxConfigMapBytes {
		t.Fatalf("fixture must far exceed the budget to prove anything, got %d bytes", len(full))
	}
	revision, err := store.Save(context.Background(), state, "")
	if err != nil {
		t.Fatalf("save oversized state: %v", err)
	}
	stored, err := client.CoreV1().ConfigMaps("control").Get(context.Background(), "state", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if size := len(stored.Data[StateDataKey]); size > MaxConfigMapBytes {
		t.Fatalf("state ConfigMap holds %d bytes, over the budget", size)
	}
	reader := NewConfigMapStateStore(client, "control", "state", store.evidenceRoot)
	loaded, loadedRevision, err := reader.Load(context.Background())
	if err != nil {
		t.Fatalf("restart load: %v", err)
	}
	if loadedRevision != revision || !proto.Equal(loaded, state) {
		t.Fatal("restart did not restore the full controller state")
	}
	// The next save from the restored state is a no-op, then a change saves.
	if next, err := reader.Save(context.Background(), loaded, loadedRevision); err != nil || next != revision {
		t.Fatalf("unchanged save = %q, %v", next, err)
	}
	loaded.StepCount++
	if _, err := reader.Save(context.Background(), loaded, loadedRevision); err != nil {
		t.Fatalf("save after restart: %v", err)
	}
}

// inflate sets every field of message, to depth levels of nesting: strings and
// bytes of size bytes, lists and maps of two elements, so a field added to a
// persisted document later is inflated too. google.protobuf.Any is left empty:
// its JSON needs a registered type.
func inflate(message protoreflect.Message, depth int, size int) {
	fields := message.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		if field.Message() != nil && field.Message().FullName() == "google.protobuf.Any" {
			continue
		}
		scalar := func(kind protoreflect.Kind, n int) (protoreflect.Value, bool) {
			switch kind {
			case protoreflect.StringKind:
				return protoreflect.ValueOfString(fmt.Sprintf("%d", n) + strings.Repeat("x", size)), true
			case protoreflect.BytesKind:
				return protoreflect.ValueOfBytes([]byte(strings.Repeat("y", size))), true
			case protoreflect.BoolKind:
				return protoreflect.ValueOfBool(true), true
			case protoreflect.EnumKind:
				values := field.Enum().Values()
				return protoreflect.ValueOfEnum(values.Get(values.Len() - 1).Number()), true
			case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
				return protoreflect.ValueOfInt32(1), true
			case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
				return protoreflect.ValueOfInt64(1), true
			case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
				return protoreflect.ValueOfUint32(1), true
			case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
				return protoreflect.ValueOfUint64(1), true
			case protoreflect.FloatKind:
				return protoreflect.ValueOfFloat32(1), true
			case protoreflect.DoubleKind:
				return protoreflect.ValueOfFloat64(1), true
			}
			return protoreflect.Value{}, false
		}
		switch {
		case field.IsMap():
			if depth == 0 {
				continue
			}
			entries := message.Mutable(field).Map()
			for n := 0; n < 2; n++ {
				key := protoreflect.ValueOfString(fmt.Sprintf("key-%d", n)).MapKey()
				switch field.MapKey().Kind() {
				case protoreflect.StringKind:
				case protoreflect.BoolKind:
					key = protoreflect.ValueOfBool(n == 1).MapKey()
				default:
					value, _ := scalar(field.MapKey().Kind(), n)
					key = value.MapKey()
				}
				if field.MapValue().Message() != nil {
					value := entries.NewValue()
					inflate(value.Message(), depth-1, size)
					entries.Set(key, value)
				} else if value, ok := scalar(field.MapValue().Kind(), n); ok {
					entries.Set(key, value)
				}
			}
		case field.IsList():
			if depth == 0 {
				continue
			}
			list := message.Mutable(field).List()
			for n := 0; n < 2; n++ {
				if field.Message() != nil {
					value := list.NewElement()
					inflate(value.Message(), depth-1, size)
					list.Append(value)
				} else if value, ok := scalar(field.Kind(), n); ok {
					list.Append(value)
				}
			}
		case field.Message() != nil:
			if depth == 0 {
				continue
			}
			inflate(message.Mutable(field).Message(), depth-1, size)
		default:
			if value, ok := scalar(field.Kind(), 0); ok {
				message.Set(field, value)
			}
		}
	}
}

// Ratchet: every field of every document the controller persists to a
// ConfigMap, including fields added later, is bounded by the store. Each
// document is inflated far past the budget through reflection and must fit it.
// A field the fit cannot shorten fails here, before it can make a Save, and so
// a restart, fail on size.
func TestEveryPersistedControllerDocumentFieldFitsTheBudget(t *testing.T) {
	for _, document := range []proto.Message{&contracts.ControllerState{}, &contracts.FailedIncidentClosure{}} {
		name := string(document.ProtoReflect().Descriptor().FullName())
		t.Run(name, func(t *testing.T) {
			inflate(document.ProtoReflect(), 4, 2<<10)
			full, err := wire.CanonicalUnvalidated(document)
			if err != nil {
				t.Fatal(err)
			}
			if len(full) <= 2*MaxConfigMapBytes {
				t.Fatalf("inflated %s is only %d bytes", name, len(full))
			}
			_, payload, elided, err := fitDocument(document, MaxConfigMapBytes)
			if err != nil {
				t.Fatalf("%s of %d bytes cannot be fitted: %v", name, len(full), err)
			}
			if len(payload) > MaxConfigMapBytes || len(elided) == 0 {
				t.Fatalf("fitted %s is %d bytes, elided %v", name, len(payload), elided)
			}
		})
	}
}
