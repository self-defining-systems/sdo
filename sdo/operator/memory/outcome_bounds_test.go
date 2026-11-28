package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/timestamppb"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/wire"
	"sdo.dev/operator/memory/layout"
)

// pathDense is agent prose made of physical memory paths, each of which the
// logical rewrite lengthens (".sdo/" becomes "memory:").
func pathDense(limit int) string {
	text := strings.Repeat(".sdo/goal.md ", limit/len(".sdo/goal.md ")+1)
	return text[:limit]
}

// An outcome whose agent prose is at its contract bound and names memory
// files is still storable: the storage edge rewrites those paths to logical
// references, and a rewrite that lengthens a string must fit it back to the
// bound the proto declares instead of making the broker refuse the document.
func TestAnOutcomeAtItsAgentTextBoundsIsStorableWhenItNamesMemoryFiles(t *testing.T) {
	record := &contracts.OutcomeRecord{
		SchemaVersion: 1, IncidentId: "synthetic-incident", Classification: "failed",
		AgentFindings: []*contracts.IncidentFinding{{
			Kind: "observation", Statement: pathDense(300), SeenIn: pathDense(200), Reasoning: pathDense(300),
		}},
		AgentChanges: []*contracts.AgentChange{{Summary: pathDense(300), Target: pathDense(200), At: timestamppb.Now()}},
	}
	if err := wire.Validate(record); err != nil {
		t.Fatalf("fixture must be valid before storage: %v", err)
	}
	stored, err := NewJSONStore(t.TempDir()).Put(context.Background(), record)
	if err != nil {
		t.Fatalf("the broker refused an outcome valid before storage: %v", err)
	}
	finding := stored.Record.GetAgentFindings()[0]
	if strings.Contains(finding.GetReasoning(), ".sdo/") || !strings.HasPrefix(finding.GetReasoning(), "memory:goal.md") {
		t.Fatalf("stored reasoning is not logical: %q", finding.GetReasoning())
	}
	if n := utf8.RuneCountInString(finding.GetReasoning()); n != 300 || !strings.HasSuffix(finding.GetReasoning(), wire.TruncationMark) {
		t.Fatalf("stored reasoning has %d characters (%q), want 300 ending in the truncation mark", n, finding.GetReasoning())
	}
}

// The class: for every contract message, a string at its declared bound that
// names memory files still satisfies that bound after the logical rewrite, in
// a scalar, a list item or a map value. The bounds come from the proto rules.
func TestTheLogicalRewriteKeepsEveryBoundedContractStringWithinItsBound(t *testing.T) {
	checked := 0
	protoregistry.GlobalTypes.RangeMessages(func(messageType protoreflect.MessageType) bool {
		descriptor := messageType.Descriptor()
		if !strings.HasPrefix(string(descriptor.FullName()), "sdodev.contracts.") {
			return true
		}
		message := messageType.New()
		filled := false
		for i := range descriptor.Fields().Len() {
			field := descriptor.Fields().Get(i)
			maxRunes, _ := wire.StringBound(field)
			if maxRunes == 0 || (field.IsMap() && field.MapValue().Kind() != protoreflect.StringKind) || (!field.IsMap() && field.Kind() != protoreflect.StringKind) {
				continue
			}
			value := protoreflect.ValueOfString(pathDense(int(maxRunes)))
			switch {
			case field.IsList():
				message.Mutable(field).List().Append(value)
			case field.IsMap():
				message.Mutable(field).Map().Set(protoreflect.ValueOfString("key").MapKey(), value)
			default:
				message.Set(field, value)
			}
			filled = true
		}
		if !filled {
			return true
		}
		checked++
		LogicalizeMessage(message.Interface())
		err := protovalidate.Validate(proto.Message(message.Interface()))
		var failure *protovalidate.ValidationError
		if errors.As(err, &failure) {
			for _, violation := range failure.Violations {
				if rule := violation.Proto.GetRuleId(); strings.HasSuffix(rule, ".max_len") || strings.HasSuffix(rule, ".max_bytes") {
					t.Errorf("%s: %s after the logical rewrite", descriptor.FullName(), violation.Proto.GetMessage())
				}
			}
		}
		return true
	})
	if checked == 0 {
		t.Fatal("no contract message declares a bounded string")
	}
}

// An outcome an earlier build stored in another spelling (its keys sorted) is
// the same outcome: writing the same record again is no conflict.
func TestRewritingTheSameOutcomeStoredInAnotherSpellingIsNoConflict(t *testing.T) {
	record := &contracts.OutcomeRecord{SchemaVersion: 1, IncidentId: "synthetic-incident", Classification: "failed"}
	document, err := wire.Canonical(record)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	directory := filepath.Join(root, layout.OutcomesDir)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, layout.OutcomeFileName(record.GetIncidentId())), document, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewJSONStore(root).Put(context.Background(), record); err != nil {
		t.Fatalf("the same record in another spelling conflicted: %v", err)
	}
}
