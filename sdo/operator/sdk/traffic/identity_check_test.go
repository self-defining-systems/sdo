package traffic

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// A step that checks a real client identity's credential health only reads:
// a write marked ChecksIdentity is refused when it is built, so a probe never
// rotates, extends or otherwise changes anyone's credential. Coverage names
// the identities the scenario checks.
func TestChecksIdentityOnlyReadsAndIsReportedAsCoverage(t *testing.T) {
	read := GET("/users", Params{"username": Const("build-bot")}).JSONEquals("0.state", "active").ChecksIdentity("build-bot")
	if _, err := read.Build(t.Context(), rand.New(rand.NewPCG(1, 1)), State{}); err != nil {
		t.Fatal(err)
	}
	write := POST("/users/build-bot/tokens/rotate", nil).ChecksIdentity("build-bot")
	if _, err := write.Build(t.Context(), rand.New(rand.NewPCG(1, 1)), State{}); err == nil {
		t.Fatal("a write that checks an identity must be refused")
	}
	if _, err := POST("/search", nil).Reads().ChecksIdentity("build-bot").Build(t.Context(), rand.New(rand.NewPCG(1, 1)), State{}); err != nil {
		t.Fatalf("a POST that changes nothing (Reads) may check an identity: %v", err)
	}
	scenario := Scenario{ID: "identities", Target: Target{Service: "web", Port: 80}, Steps: []Step{{Name: "bot", Endpoint: read}}}
	if got := scenario.Coverage().IdentityChecks; !slices.Equal(got, []string{"build-bot"}) {
		t.Fatalf("identity checks = %v", got)
	}
}
