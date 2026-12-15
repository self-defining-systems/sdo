package onboard

import (
	"fmt"
	"slices"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// Probe is one churn action fired once with the fault in place and once
// without it, on the same copy, with the same observation window.
type Probe struct {
	Trigger    string `json:"trigger"`     // as it goes in `triggers:` ("pod-restart component")
	Action     string `json:"action"`      // the resolved action ("pod-restart deploy/api")
	Bad        int    `json:"bad_seconds"` // fault in place
	BadWithout int    `json:"bad_seconds_without_fault"`
	// Again: bad seconds of the confirming probe (an action that set the
	// fault off is fired once more; both must).
	Again   *int   `json:"bad_seconds_again,omitempty"`
	SetsOff bool   `json:"sets_off"`
	Detail  string `json:"detail,omitempty"` // what the action did, with the fault in place
	Error   string `json:"error,omitempty"`
}

// TriggerSet is what `fault admit` (or `fault triggers`) measured about which
// ordinary operations set the fault off.
type TriggerSet struct {
	// HeldBad: bad seconds while the fault was held with no churn, over the
	// same observation window as a probe.
	HeldBad int `json:"bad_seconds_without_churn"`
	// QuietBad: bad seconds over the same span on the healthy copy (no
	// fault, no churn): the host's own noise.
	QuietBad int  `json:"bad_seconds_quiet"`
	Latent   bool `json:"latent"`
	// Observe is the observation window of every probe, seconds from the
	// action's start.
	Observe float64 `json:"observe_seconds"`
	Probes  []Probe `json:"probes,omitempty"`
	// Triggers is the set, ready for the entry's `triggers:`.
	Triggers []string `json:"triggers"`
	Error    string   `json:"error,omitempty"`
}

// SetsOff decides whether a churn action set the fault off: users saw at
// least MinBadSeconds more bad seconds with the fault in place than with the
// same action on the healthy app, and a quarter more than that (a probe is a
// single pair of measurements, so its noise band is a fixed floor, the same
// "a blip is not an incident" floor the trials use, widened for actions that
// hurt users by themselves).
func SetsOff(bad, without int) bool {
	return bad-without >= max(MinBadSeconds, (without+3)/4)
}

// Latent decides whether the fault hurts users without any trigger: held
// with no churn, users saw no more bad seconds than on the quiet, healthy
// copy over the same span (by SetsOff's band).
func Latent(heldBad, quietBad int) bool { return !SetsOff(heldBad, quietBad) }

// Finish fills Latent and Triggers from the measurements.
func (t *TriggerSet) Finish() {
	t.Latent = Latent(t.HeldBad, t.QuietBad)
	t.Triggers = []string{}
	if !t.Latent {
		t.Triggers = []string{template.TriggerAlways}
		return
	}
	for _, p := range t.Probes {
		p := p
		if p.Error == "" && p.SetsOff && !slices.Contains(t.Triggers, p.Trigger) {
			t.Triggers = append(t.Triggers, p.Trigger)
		}
	}
}

// Summary is one line for the admission's check list.
func (t *TriggerSet) Summary() string {
	if t == nil {
		return "not measured"
	}
	if t.Error != "" && len(t.Probes) == 0 && Latent(t.HeldBad, t.QuietBad) {
		return "not measured: " + t.Error
	}
	if !t.Latent {
		return fmt.Sprintf("not latent: %d bad s with the fault held and no churn (%d on the quiet copy)", t.HeldBad, t.QuietBad)
	}
	var parts []string
	for _, p := range t.Probes {
		s := fmt.Sprintf("%s %d vs %d", p.Action, p.Bad, p.BadWithout)
		if p.Again != nil {
			s = fmt.Sprintf("%s %d and %d vs %d", p.Action, p.Bad, *p.Again, p.BadWithout)
		}
		if p.Error != "" {
			s = p.Action + " error: " + p.Error
		} else if p.SetsOff {
			s += " SETS OFF"
		}
		parts = append(parts, s)
	}
	set := "nothing in the vocabulary sets it off"
	if len(t.Triggers) > 0 {
		set = "set off by " + strings.Join(t.Triggers, ", ")
	}
	return fmt.Sprintf("latent (%d bad s held without churn, %d on the quiet copy); %s (bad s with vs without the fault: %s)", t.HeldBad, t.QuietBad, set, strings.Join(parts, "; "))
}

// SetOff reports whether some churn action sets the fault off.
func (t *TriggerSet) SetOff() bool {
	return t != nil && t.Latent && len(t.Triggers) > 0
}
