package runtime

import (
	"context"
	"testing"
)

// A paged incident has the candidate view only with external clues; the loop's source decides, not its request.
func TestExternalIncidentsHaveACandidateViewOnlyWithClues(t *testing.T) {
	if !(&ResponderLoop{Incidents: composeComponents(cluesComponents).Incidents}).hasCandidateView() {
		t.Fatal("an external incident with clues has the candidate view")
	}
	if (&ResponderLoop{Incidents: composeComponents(pagedComponents).Incidents}).hasCandidateView() {
		t.Fatal("an external incident without clues has no candidate view")
	}
	if !(&ResponderLoop{Incidents: DefaultComposition().Incidents}).hasCandidateView() {
		t.Fatal("an alert-opened incident has the candidate view")
	}
	if (*ResponderLoop)(nil).hasCandidateView() {
		t.Fatal("no loop, no view")
	}
}

func TestExternalIncidentWithCluesAndNoWriteStartsInvestigatorsAndWithoutCluesNone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		clues bool
		want  int
	}{{"clues", true, 2}, {"no clues", false, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			loop := &ResponderLoop{Incidents: composeComponents(pagedComponents).Incidents}
			if tc.clues {
				loop.Incidents = composeComponents(cluesComponents).Incidents
			}
			record := &launchRecord{}
			registry := &InvestigatorRegistry{Count: 2, Wait: immediate}
			if loop.hasCandidateView() {
				registry.begin(context.Background(), investigatorPlan{
					IncidentID: "page-1", Board: &InvestigationBoard{},
					Progressed: func() bool { return false },
					Briefs:     func(_ context.Context, max int) []investigatorBrief { return briefFixture(t)[:max] },
					Launch:     record.launch,
				})
				registry.mu.Lock()
				run := registry.runs["page-1"]
				registry.mu.Unlock()
				<-run.done
			}
			if len(record.ids) != tc.want {
				t.Fatalf("started %v, want %d", record.ids, tc.want)
			}
		})
	}
}
