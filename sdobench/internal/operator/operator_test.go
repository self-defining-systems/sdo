package operator

import "testing"

func TestGetReturnsFreshInstances(t *testing.T) {
	for _, o := range All() {
		a, _ := Get(o.Name())
		b, _ := Get(o.Name())
		if a == b {
			t.Errorf("%s: Get returned the same instance twice", o.Name())
		}
		ra, ok := a.(*restartUnhealthy)
		if !ok {
			continue
		}
		ra.record("x")
		if len(b.(Reporter).Actions()) != 0 {
			t.Errorf("%s: instances share recorded actions", o.Name())
		}
	}
}
