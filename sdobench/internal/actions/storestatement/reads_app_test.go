package storestatement

import "testing"

// Its check runs in the store's pod, so the window never samples it.
func TestActiveReadsApp(t *testing.T) {
	if !(storeStatement{}).Spec().ActiveReadsApp {
		t.Fatal("ActiveReadsApp not set")
	}
}
