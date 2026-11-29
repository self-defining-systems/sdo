package runtime

import (
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/program"
)

// NewResponderLoop is the default composition's responder loop, for tests. A test of another composition builds its
// loop with that composition's ResponderLoop or sets the loop's Incidents.
func NewResponderLoop(request IncidentRequest, programs program.ProgramRegistry, provider SnapshotProvider, detectors []sdk.Detector, executor PlanExecutor, maxBatches int) *ResponderLoop {
	loop, err := DefaultComposition().ResponderLoop(request, programs, provider, detectors, executor, maxBatches, ResponderLoopOptions{})
	if err != nil {
		panic(err)
	}
	return loop
}
