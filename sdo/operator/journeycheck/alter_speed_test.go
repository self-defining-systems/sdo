package journeycheck

import (
	"context"
	"strings"
	"testing"

	"sdo.dev/operator/sdk/traffic"
)

// The altered-answers check runs one whole iteration per wrong answer, so it
// skips a wrong answer that could not differ from what the step got in either
// clean run (no list to shorten in a single object): such a run judged
// nothing and was not counted. The verdict is unchanged.
func TestAlteredAnswersSkipsWrongAnswersThatCannotChangeTheAnswer(t *testing.T) {
	s := &store{items: map[string]string{}}
	r := Run(context.Background(), config(s, scenario(true)))
	got := find(r, ItemAltered)
	if got.Status != Green || !strings.HasPrefix(got.Detail, "noticed 4 of 4 wrong answers") {
		t.Fatalf("verdict changed: %+v", got)
	}
	// Three passes, two probers twice, two clean runs, and one run per wrong
	// answer that applies: an empty create, then an empty, changed and
	// stale read. The read's object has no list to drop.
	if want := 3 + 2*2 + 2 + 1 + 3; s.next != want {
		t.Fatalf("ran %d iterations, want %d", s.next, want)
	}
}

// The second prober of the altered runs first finishes its own setup in a
// clean run, so its alterations land on the steps they name: a scenario with
// setup gets the verdict it gets without.
func TestAlteredAnswersFromTwoProbersMatchWithSetup(t *testing.T) {
	sc := scenario(true)
	sc.Setup = []traffic.Step{{Name: "ready", Endpoint: traffic.GET("/items/none", nil).Status(404)}}
	for range 5 {
		got := find(Run(context.Background(), config(&store{items: map[string]string{}}, sc)), ItemAltered)
		if got.Status != Green || !strings.HasPrefix(got.Detail, "noticed 4 of 4 wrong answers") {
			t.Fatalf("with setup: %+v", got)
		}
	}
}
