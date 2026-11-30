package sdktest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/program"
)

// checkProgram is a synthetic playbook whose Diagnose matches when its read-only
// check exits matchOn and whose Mitigate reuses that check as the Observe of an
// Ensure action with Expect 0.
type checkProgram struct {
	matchOn int32
	http    bool
}

var checkPod = sdk.ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "app", Name: "store-0"}

func (checkProgram) Spec() program.ProgramSpec { return program.ProgramSpec{ID: "setting-restore"} }

func (p checkProgram) check() program.ExternalOperation {
	if p.http {
		return program.ExternalOperation{HTTP: &program.HTTPRequest{Pod: checkPod, Container: "store", Method: "GET", URL: "http://localhost:8080/setting"}}
	}
	return program.ExternalOperation{Exec: &program.Command{Pod: checkPod, Container: "store", Args: []string{"sh", "-c", "check-setting"}}}
}

func (p checkProgram) Diagnose(_ context.Context, v program.ReadView, _ program.Bindings) (program.Verdict, error) {
	code, err := v.Observe(p.check())
	if err != nil {
		return program.Verdict{Result: program.Unknown}, nil
	}
	switch code {
	case 0:
		return program.Verdict{Result: program.NoMatch}, nil
	case p.matchOn:
		return program.Verdict{Result: program.Match, CauseClass: "config-value-wrong"}, nil
	}
	return program.Verdict{Result: program.Unknown}, nil
}

func (p checkProgram) Mitigate(context.Context, program.ReadView, program.Bindings) (program.Plan, error) {
	check := p.check()
	if p.http {
		ensure := *check.HTTP
		ensure.Method = "PUT"
		return program.Plan{Actions: []program.Action{program.EnsureHTTP{Observe: *check.HTTP, Ensure: ensure, Reason: "restore the setting"}}}, nil
	}
	return program.Plan{Actions: []program.Action{program.EnsureExec{
		Observe: *check.Exec,
		Ensure:  program.Command{Pod: checkPod, Container: "store", Args: []string{"sh", "-c", "restore-setting"}},
		Reason:  "restore the setting",
	}}}, nil
}

// A playbook whose Diagnose matches on a check exit code that Mitigate's Ensure
// action on the same check treats as a failed check can never write: the
// automatic stage and sdo mitigate both refuse its plan at fault time. The
// capture predates the playbook, so it never recorded the check's answer; the
// check must still refuse it and name the code to use.
func TestCheckPlansOnIncidentRefusesADiagnoseMatchTheEnsureCheckCallsFailed(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "open@detect.json"), []byte(`{"namespace":"app"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := CheckPlansOnIncident(checkProgram{matchOn: 3}, dir, nil)
	if err == nil || !strings.Contains(err.Error(), "program.plan-invalid") || !strings.Contains(err.Error(), "exits 3") || !strings.Contains(err.Error(), "exit 1") {
		t.Fatalf("exec check matched on 3: %v", err)
	}
	if _, err := CheckPlansOnIncident(checkProgram{matchOn: 1}, dir, nil); err != nil {
		t.Fatalf("exec check matched on the needs-change code: %v", err)
	}
	_, err = CheckPlansOnIncident(checkProgram{matchOn: 7, http: true}, dir, nil)
	if err == nil || !strings.Contains(err.Error(), "program.plan-invalid") || !strings.Contains(err.Error(), "22") {
		t.Fatalf("HTTP check matched on 7: %v", err)
	}
	if _, err := CheckPlansOnIncident(checkProgram{matchOn: program.CurlHTTPErrorExit, http: true}, dir, nil); err != nil {
		t.Fatalf("HTTP check matched on curl's HTTP error: %v", err)
	}
}
