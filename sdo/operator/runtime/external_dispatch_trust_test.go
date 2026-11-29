package runtime

import (
	"context"
	"testing"

	"sdo.dev/operator/memory"
	"sdo.dev/operator/worker_registry/registrytest"
)

type forbiddenDispatchTrust struct{ memory.Reader }

func (forbiddenDispatchTrust) List(context.Context) ([]memory.Outcome, error) {
	panic("dispatch scanned Go program trust")
}

// A paged incident's dispatch walks no outcome for program trust or credits: its source owns no findings to rank.
// The source decides, whatever the request carries.
func TestPagedDispatchDoesNotScanGoProgramTrust(t *testing.T) {
	paged := externalGoldenRequest(t)
	paged.ExternalMessage, paged.Findings, paged.DetectorHistory = "investigate", nil, nil
	for _, request := range []IncidentRequest{markedIncident(t), paged} {
		page := request.ExternalMessage
		composition := composeComponents(pagedComponents)
		dispatcher := KubernetesJobDispatcher{Registry: registrytest.BuiltIn(t), Outcomes: forbiddenDispatchTrust{}, View: composition.View,
			LoopFactory: func(request IncidentRequest) *ResponderLoop {
				loop, err := composition.ResponderLoop(request, nil, staticProvider{}, nil, PlanExecutor{}, 2, ResponderLoopOptions{})
				if err != nil {
					t.Fatal(err)
				}
				return loop
			}}
		if _, err := dispatcher.PrepareDispatch(context.Background(), request); err != nil {
			t.Fatalf("page text %q: %v", page, err)
		}
	}
}
