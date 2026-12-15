package run

import (
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
)

func TestPackSlotsAndRateDefault(t *testing.T) {
	s := Suite{Base: Config{Pack: &apppack.Pack{Name: "demo"}}, Parallel: 2}
	slots := s.Slots()
	if len(slots) != 2 || slots[0].Namespace != "demo1" || slots[1].Namespace != "demo2" {
		t.Fatalf("slots: %+v", slots)
	}
	if got := (Suite{Parallel: 1}).Slots()[0].Namespace; got != "shop1" {
		t.Fatalf("default slot %q", got)
	}
	c := Config{Fault: "f", Operator: "o", Pack: &apppack.Pack{}}
	if err := c.defaults(); err != nil || c.Rate != 0 {
		t.Fatalf("pack run keeps the journeys rate: rate=%v err=%v", c.Rate, err)
	}
	c = Config{Fault: "f", Operator: "o"}
	if err := c.defaults(); err != nil || c.Rate != 20 {
		t.Fatalf("shop run rate=%v err=%v", c.Rate, err)
	}
}
