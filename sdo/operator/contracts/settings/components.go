package settings

import (
	"fmt"
	"slices"
)

// IncidentEntry is how an incident is opened and closed.
type IncidentEntry string

const (
	// IncidentsDetected: detector openers open incidents, a page joins or opens one, and an incident closes when its
	// alert set has recovered.
	IncidentsDetected IncidentEntry = "detected"
	// IncidentsPaged: only an external page opens an incident, and the responder's return closes it.
	IncidentsPaged IncidentEntry = "paged"
)

// DetectorRole is what the accepted detectors do.
type DetectorRole string

const (
	// DetectorsOpen: detectors run, open, join and close incidents.
	DetectorsOpen DetectorRole = "open"
	// DetectorsClues: detectors, synthetic traffic and the state baseline run, but their findings are clues that
	// never open, join or close an incident.
	DetectorsClues DetectorRole = "clues"
	// DetectorsOff: no detector, synthetic traffic or state baseline runs.
	DetectorsOff DetectorRole = "off"
)

// Components is the typed choice of SDO's swappable parts that a configuration makes. It is derived from the
// configuration in one place (Config.Components) so the runtime's composition root never reinterprets mode strings
// or booleans; every other reader receives the parts it builds.
type Components struct {
	// Incidents is how incidents enter and leave.
	Incidents IncidentEntry
	// Detectors is what the accepted detectors do.
	Detectors DetectorRole
	// Responds is false in watch-only mode: incidents are detected and verified, never responded to.
	Responds bool
	// LearnedPlaybooks is response.playbooks learned or listed: learned playbooks reach the response.
	LearnedPlaybooks bool
	// ListedPlaybooks is response.playbooks listed: the agent sees every learned playbook in an unranked listing and
	// nothing applies one automatically.
	ListedPlaybooks bool
	// FindingsVisible is response.findings shown.
	FindingsVisible bool
	// BuiltinRestoreAuto is response.builtin_restore_auto.
	BuiltinRestoreAuto bool
	// FrozenMemory is true when the broker learns nothing (every mode but operate).
	FrozenMemory bool
	// PlainResponder is response.page_only: the responder is a plain agent on the incident page, with no sdo
	// commands, skills, memory checkout, closing or cleanup turn.
	PlainResponder bool
}

// Components is the composition the configuration selects. The configuration must be valid.
func (c Config) Components() Components {
	components := Components{
		Incidents: IncidentsDetected, Detectors: DetectorsOpen, Responds: c.Mode != ModeWatchOnly,
		LearnedPlaybooks: c.Response.Playbooks != PlaybooksNone, ListedPlaybooks: c.Response.Playbooks == PlaybooksListed, FindingsVisible: c.Response.Findings != FindingsHidden,
		BuiltinRestoreAuto: c.Response.BuiltinRestoreAuto, FrozenMemory: c.Mode != ModeOperate, PlainResponder: c.Response.PageOnly,
	}
	if c.Mode == ModeExternal {
		components.Incidents, components.Detectors = IncidentsPaged, DetectorsOff
		if c.Response.ExternalClues {
			components.Detectors = DetectorsClues
		}
	}
	return components
}

// AutomaticStage reports whether the deterministic stage has inputs: detector findings to diagnose, and a playbook
// it may apply automatically (a learned one unless they are only listed, or the built-in source restore when
// builtin_restore_auto is on).
func (c Components) AutomaticStage() bool {
	return c.Incidents == IncidentsDetected && c.Responds && !c.ListedPlaybooks && (c.LearnedPlaybooks || c.BuiltinRestoreAuto)
}

type componentProblem struct{ key, reason string }

// componentProblems are the combinations of components that cannot work.
func (c Config) componentProblems() []componentProblem {
	var problems []componentProblem
	components := c.Components()
	if !components.LearnedPlaybooks && c.Mode == ModeOperate && c.Learning.ClosingTurn {
		problems = append(problems, componentProblem{"response.playbooks", fmt.Sprintf(
			"%s conflicts with mode %s and learning.closing_turn on, which learn playbooks the response never uses; use a frozen mode or turn the closing turn off",
			PlaybooksNone, ModeOperate)})
	}
	if components.ListedPlaybooks && components.BuiltinRestoreAuto {
		problems = append(problems, componentProblem{"response.builtin_restore_auto", fmt.Sprintf(
			"on conflicts with response.playbooks %s, which runs no automatic stage to apply the built-in restore in; turn it off", PlaybooksListed)})
	}
	if selection, err := c.Agent.CodePathSelection(); err == nil && selection != nil {
		if stages := selection.GetOverrides().GetResponseStages(); slices.Contains(stages, "deterministic") && !components.AutomaticStage() {
			problems = append(problems, componentProblem{"agent.code_path_overrides", fmt.Sprintf(
				"response stage deterministic has no inputs with %s", components.automaticStageGap())})
		}
	}
	return problems
}

// automaticStageGap names why AutomaticStage is false.
func (c Components) automaticStageGap() string {
	switch {
	case c.Incidents != IncidentsDetected:
		return "paged incidents (mode " + string(ModeExternal) + ")"
	case !c.Responds:
		return "mode " + string(ModeWatchOnly)
	case c.ListedPlaybooks:
		return "response.playbooks " + PlaybooksListed
	default:
		return "response.playbooks " + PlaybooksNone + " and response.builtin_restore_auto off"
	}
}
