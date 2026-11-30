package sdktest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"sdo.dev/operator/sdk/program"
)

// observationProbeBudget bounds the whole probe of one program on one capture.
const observationProbeBudget = 3 * time.Second

// observationProbeCodes are the exit codes a probed check answers. 126 and
// above are the shell's own failures (not executable, not found, signals).
const observationProbeCodes = 126

// checkObservationContract refuses a program whose Diagnose matches on a check
// exit code that Mitigate's Ensure action on the same check treats as a failed
// check. On the fault the plan then fails before Ensure runs, so neither the
// automatic stage nor sdo mitigate ever writes, and the recovered state the
// live check sees (the check exits Expect) never shows it. The incident capture
// predates the playbook and holds no answer for its check, so each unrecorded
// observation is answered with every probe code in turn; a code Diagnose
// matches on is given to Mitigate too, and its plan's Ensure actions on a check
// Diagnose ran are classified with the host's ObservationNeedsChange.
func checkObservationContract(m program.Mitigator, c CorpusCase) error {
	diagnoser, ok := m.(program.Diagnoser)
	if !ok || program.ValidateBindings(m.Spec(), c.Bindings) != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), observationProbeBudget)
	defer cancel()
	for code := int32(0); code < observationProbeCodes && ctx.Err() == nil; code++ {
		diagnose := &probedObserveView{ReplayReadView: &ReplayReadView{Snapshot: c.Open, Calls: c.PhaseRecordings("open")}, code: code}
		verdict := program.RunDiagnose(ctx, diagnoser, diagnose, c.Bindings, observationProbeBudget)
		if len(diagnose.probed) == 0 {
			return nil
		}
		if verdict.Result != program.Match {
			continue
		}
		mitigate := &probedObserveView{ReplayReadView: &ReplayReadView{Snapshot: c.Open, Calls: c.PhaseRecordings("open")}, code: code}
		plan, err := replayMitigationOn(m, mitigate.ReplayReadView, mitigate, c.Bindings)
		if err != nil {
			continue
		}
		for _, action := range plan.Actions {
			needs, expect, ok := program.NeedsChangeCode(action)
			if !ok || code == expect || code == needs || !diagnose.ran(ensureObservation(action)) {
				continue
			}
			return observationContractError(action, code, needs, expect)
		}
	}
	return nil
}

func ensureObservation(action program.Action) program.ExternalOperation {
	switch a := action.(type) {
	case program.EnsureExec:
		return program.ExternalOperation{Exec: &a.Observe}
	case *program.EnsureExec:
		return program.ExternalOperation{Exec: &a.Observe}
	case program.EnsureHTTP:
		return program.ExternalOperation{HTTP: &a.Observe}
	case *program.EnsureHTTP:
		return program.ExternalOperation{HTTP: &a.Observe}
	}
	return program.ExternalOperation{}
}

func observationContractError(action program.Action, code, needs, expect int32) error {
	kind, fix := "EnsureExec", fmt.Sprintf("make the check exit %d when the change is needed and match on exit %d in Diagnose (program.NeedsChangeCode returns it)", needs, needs)
	if op := ensureObservation(action); op.HTTP != nil {
		kind, fix = "EnsureHTTP", fmt.Sprintf("match on curl exit %d (program.CurlHTTPErrorExit, an HTTP error status) in Diagnose", needs)
	}
	return fmt.Errorf("program.plan-invalid: Diagnose matches when its check exits %d, but Mitigate reuses that check as the Observe of %s{Expect: %d}, which runs Ensure only on exit %d and fails on exit %d as a check that did not run, so the playbook never writes on the incident it matches: %s",
		code, kind, expect, needs, code, fix)
}

// probedObserveView answers each unrecorded Observe with code and remembers it.
type probedObserveView struct {
	*ReplayReadView
	code   int32
	probed []json.RawMessage
}

func (v *probedObserveView) Observe(o program.ExternalOperation) (int32, error) {
	code, err := v.ReplayReadView.Observe(o)
	var unrecorded *UnrecordedError
	if !errors.As(err, &unrecorded) {
		return code, err
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return 0, err
	}
	v.probed = append(v.probed, raw)
	return v.code, nil
}

func (v *probedObserveView) ran(o program.ExternalOperation) bool {
	raw, err := json.Marshal(o)
	if err != nil {
		return false
	}
	for _, probed := range v.probed {
		if sameJSON(probed, raw) {
			return true
		}
	}
	return false
}

