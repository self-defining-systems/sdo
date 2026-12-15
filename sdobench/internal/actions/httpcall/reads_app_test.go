package httpcall

import "testing"

// Its check GETs the app, so the window never samples it.
func TestActiveReadsApp(t *testing.T) {
	if !(httpCall{}).Spec().ActiveReadsApp {
		t.Fatal("ActiveReadsApp not set")
	}
}
