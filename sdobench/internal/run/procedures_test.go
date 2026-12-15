package run

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

type procFault struct{ ps []template.Procedure }

func (f procFault) Procedures() []template.Procedure { return f.ps }

type cmdOp struct {
	operator.Operator
	cmds []operator.Exec
	ok   bool
}

func (o cmdOp) PodCommands() ([]operator.Exec, bool) { return o.cmds, o.ok }

// TestProcedureUses: a declared procedure counts as used when an in-pod command ran
// in its workload (any kind spelling, a pod of it), in its container, and matches;
// without a command log the use is unknown, not "not used".
func TestProcedureUses(t *testing.T) {
	f := procFault{ps: []template.Procedure{
		{Name: "migrate", Workload: "deploy/tools", Container: "toolbox", Command: `rake\s+db:migrate(\s|$)`},
		{Name: "clear", Workload: "deploy/tools", Command: `cache:clear`},
		{Name: "check", Workload: "sts/store", Container: "store", Command: `store check`},
	}}
	at := time.Unix(200, 0)
	op := cmdOp{ok: true, cmds: []operator.Exec{
		{Time: at.Add(-time.Second), Target: "deployment/tools", Container: "toolbox", Command: "gitlab-rake db:migrate:status"},
		{Time: at, Target: "deployment/tools", Container: "toolbox", Command: "gitlab-rake db:migrate"},
		{Time: at, Target: "deployment/other", Command: "gitlab-rake cache:clear"},
		{Time: at, Target: "statefulset/store", Container: "sidecar", Command: "store check"},
	}}
	got := procedureUses(f, op)
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	if !got[0].Known || !got[0].Used || !got[0].At.Equal(at) || got[0].Command != "gitlab-rake db:migrate" {
		t.Errorf("migrate: %+v", got[0])
	}
	if got[1].Used {
		t.Errorf("clear ran in another workload: %+v", got[1])
	}
	if got[2].Used {
		t.Errorf("check ran in another container: %+v", got[2])
	}
	if u := procedureUses(f, cmdOp{}); len(u) != 3 || u[0].Known || u[0].Used {
		t.Errorf("no command log: %+v", u)
	}
	if u := procedureUses(struct{}{}, op); u != nil {
		t.Errorf("a fault without procedures records none: %+v", u)
	}

	var b bytes.Buffer
	writeProcedures(&b, []Record{{Fault: "f", Operator: "codex", Valid: true, Procedures: got}, {Fault: "f", Operator: "noop", Valid: true, Procedures: got}})
	out := b.String()
	if !strings.Contains(out, "migrate: used at") || !strings.Contains(out, "clear: not used") || strings.Contains(out, "noop") {
		t.Errorf("report:\n%s", out)
	}
}
