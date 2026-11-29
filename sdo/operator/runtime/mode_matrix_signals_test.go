package runtime

import (
	"context"
	"strings"
	"testing"
	"time"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
)

// promisesDetectorSignal reports what in an agent-facing answer sends the agent to wait for a detector reading.
func promisesDetectorSignal(response ToolResponse) string {
	for _, command := range response.NextCommands {
		if strings.Contains(command, "sdo detect") {
			return "next command " + command
		}
	}
	for _, text := range []string{response.Summary, response.Text} {
		for _, promise := range []string{"next: sdo detect", "waiting for traffic to recover", "sdo detect --wait 60"} {
			if strings.Contains(text, promise) {
				return "text " + promise
			}
		}
	}
	return ""
}

// No tool answer of any configuration promises a signal the configuration cannot produce: the task says whether a
// detector reading reaches the agent, and with none (mode external without clues) no answer suggests `sdo detect`
// or a wait for recovery, and `sdo detect --wait` returns at once saying no signal will come.
func TestModeMatrixPromisesNoSignalTheCompositionCannotProduce(t *testing.T) {
	for _, mode := range modeMatrix {
		t.Run(mode.name, func(t *testing.T) {
			policy := settings.Default()
			policy.Agent.Model = "synthetic"
			mode.edit(&policy)
			if err := policy.Validate(); err != nil {
				t.Fatalf("the matrix entry is not a valid settings file: %v", err)
			}
			composition := Compose(policy)
			// Expectations come from the settings file, never from the composition under test.
			paged := policy.Mode == settings.ModeExternal
			live := !paged || policy.Response.ExternalClues
			want := contracts.DetectSignal_DETECT_SIGNAL_LIVE
			if !live {
				want = contracts.DetectSignal_DETECT_SIGNAL_NONE
			}
			shape := shapeAlerts
			if paged {
				shape = shapeExternal
			}
			typed, _ := encodeMarkedTask(t, composition.View, shapedIncident(t, shape), nil)
			if typed.GetDetectSignal() != want {
				t.Fatalf("the task says detect signal %v, want %v", typed.GetDetectSignal(), want)
			}
			loop := &ResponderLoop{View: composition.View, Incidents: composition.Incidents, Request: shapedIncident(t, shape)}
			terms := loop.agentTerms(loop.Request)
			// Every answer shape the next commands distinguish.
			for _, response := range []ToolResponse{
				{Command: "detect"},
				{Command: "status"},
				{Command: "mitigate"},
				{Command: "diagnose", ProgramRuns: []ProgramRun{{MitigateCommand: "sdo mitigate restart-worker"}}},
				{Command: "check", Healthy: true},
				{Command: "apply", Error: "refused"},
			} {
				next := terms.nextCommands(response)
				if !live {
					if promise := promisesDetectorSignal(ToolResponse{NextCommands: next}); promise != "" {
						t.Fatalf("%s answer suggests %s without a detector", response.Command, promise)
					}
				}
			}
			if live && len(terms.nextCommands(ToolResponse{Command: "mitigate"})) == 0 {
				t.Fatal("with detectors, a mitigation's next step is to wait on its effect")
			}
			if fix := "fix applied; " + terms.afterFix(); !live && promisesDetectorSignal(ToolResponse{Summary: fix}) != "" {
				t.Fatalf("an applied menu fix says %q without a detector", fix)
			}
			if !paged {
				return
			}
			for _, request := range []ToolRequest{{Command: "check"}, {Command: "verify"}, {Command: "detect"}, {Command: "detect", WaitSeconds: 600}} {
				if live && request.Command == "detect" {
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				response := loop.AgentHandle(ctx, request)
				cancel()
				if promise := promisesDetectorSignal(response); !live && promise != "" {
					t.Fatalf("%s %v answers with %s without a detector: %+v", request.Command, request.WaitSeconds, promise, response)
				}
			}
		})
	}
}

// `sdo detect --wait` returns at once when no detector runs, saying no recovery signal will come.
func TestDetectWaitDoesNotBlockWithoutDetectors(t *testing.T) {
	composition := findingsComposition(t, settings.FindingsShown, settings.ModeExternal)
	loop := &ResponderLoop{View: composition.View, Incidents: composition.Incidents, Request: shapedIncident(t, shapeExternal)}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	response := loop.AgentHandle(ctx, ToolRequest{Command: "detect", WaitSeconds: 600})
	if ctx.Err() != nil {
		t.Fatal("detect --wait 600 blocked until the test's 10s deadline without a detector")
	}
	if response.Error != "" {
		t.Fatal(response.Error)
	}
	for _, want := range []string{"no recovery signal will come", "Verify the fix yourself", returnWhenFixedPaged} {
		if !strings.Contains(response.Summary, want) {
			t.Fatalf("detect --wait says %q, lacking %q", response.Summary, want)
		}
	}
	if len(response.NextCommands) != 0 {
		t.Fatalf("detect --wait suggests %v without a detector", response.NextCommands)
	}
}
