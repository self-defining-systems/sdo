package settings_test

import (
	"strings"
	"testing"

	"sdo.dev/operator/contracts/settings"
)

func componentConfig(edit func(*settings.Config)) settings.Config {
	cfg := settings.Default()
	cfg.Agent.Model = "m"
	edit(&cfg)
	return cfg
}

// Every supported combination is one settings file; the derived components are the only reading of mode,
// external_clues, playbooks, findings and page_only.
func TestComponentsOfEverySupportedCombination(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*settings.Config)
		want settings.Components
	}{
		{"defaults", func(*settings.Config) {}, settings.Components{
			Incidents: settings.IncidentsDetected, Detectors: settings.DetectorsOpen, Responds: true, LearnedPlaybooks: true, FindingsVisible: true, BuiltinRestoreAuto: true}},
		{"detectors off", func(c *settings.Config) { c.Mode = settings.ModeExternal }, settings.Components{
			Incidents: settings.IncidentsPaged, Detectors: settings.DetectorsOff, Responds: true, LearnedPlaybooks: true, FindingsVisible: true, BuiltinRestoreAuto: true, FrozenMemory: true}},
		{"detectors as clues", func(c *settings.Config) { c.Mode, c.Response.ExternalClues = settings.ModeExternal, true }, settings.Components{
			Incidents: settings.IncidentsPaged, Detectors: settings.DetectorsClues, Responds: true, LearnedPlaybooks: true, FindingsVisible: true, BuiltinRestoreAuto: true, FrozenMemory: true}},
		{"playbooks off", func(c *settings.Config) { c.Mode, c.Response.Playbooks = settings.ModeFrozen, settings.PlaybooksNone }, settings.Components{
			Incidents: settings.IncidentsDetected, Detectors: settings.DetectorsOpen, Responds: true, FindingsVisible: true, BuiltinRestoreAuto: true, FrozenMemory: true}},
		{"both off", func(c *settings.Config) { c.Mode, c.Response.Playbooks = settings.ModeExternal, settings.PlaybooksNone }, settings.Components{
			Incidents: settings.IncidentsPaged, Detectors: settings.DetectorsOff, Responds: true, FindingsVisible: true, BuiltinRestoreAuto: true, FrozenMemory: true}},
		{"findings hidden", func(c *settings.Config) { c.Response.Findings = settings.FindingsHidden }, settings.Components{
			Incidents: settings.IncidentsDetected, Detectors: settings.DetectorsOpen, Responds: true, LearnedPlaybooks: true, BuiltinRestoreAuto: true}},
		{"watch-only", func(c *settings.Config) { c.Mode = settings.ModeWatchOnly }, settings.Components{
			Incidents: settings.IncidentsDetected, Detectors: settings.DetectorsOpen, LearnedPlaybooks: true, FindingsVisible: true, BuiltinRestoreAuto: true, FrozenMemory: true}},
		{"playbooks listed, not auto-applied", func(c *settings.Config) {
			c.Mode, c.Response.Playbooks, c.Response.BuiltinRestoreAuto = settings.ModeFrozen, settings.PlaybooksListed, false
		}, settings.Components{
			Incidents: settings.IncidentsDetected, Detectors: settings.DetectorsOpen, Responds: true, LearnedPlaybooks: true, ListedPlaybooks: true, FindingsVisible: true, FrozenMemory: true}},
		{"page only", func(c *settings.Config) { c.Response.PageOnly, c.Response.Investigators = true, 0 }, settings.Components{
			Incidents: settings.IncidentsDetected, Detectors: settings.DetectorsOpen, Responds: true, LearnedPlaybooks: true, FindingsVisible: true, BuiltinRestoreAuto: true, PlainResponder: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := componentConfig(tc.edit)
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			if got := cfg.Components(); got != tc.want {
				t.Fatalf("Components() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDefaultsKeepPlaybooksLearnedAndFindingsShown(t *testing.T) {
	defaults := settings.Default()
	if defaults.Response.Playbooks != settings.PlaybooksLearned || defaults.Response.Findings != settings.FindingsShown {
		t.Fatalf("defaults changed: playbooks %q findings %q", defaults.Response.Playbooks, defaults.Response.Findings)
	}
}

func TestComponentCombinationsThatCannotWorkAreRefused(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		edit      func(*settings.Config)
	}{
		{"unknown playbooks value", "response.playbooks", func(c *settings.Config) { c.Response.Playbooks = "some" }},
		{"unknown findings value", "response.findings", func(c *settings.Config) { c.Response.Findings = "partial" }},
		{"playbooks off while learning", "response.playbooks", func(c *settings.Config) { c.Response.Playbooks = settings.PlaybooksNone }},
		{"deterministic stage with detectors off", "agent.code_path_overrides", func(c *settings.Config) {
			c.Mode, c.Agent.CodePathOverrides = settings.ModeExternal, `{"response_stages":["deterministic","agent"]}`
		}},
		{"deterministic stage in watch-only", "agent.code_path_overrides", func(c *settings.Config) {
			c.Mode, c.Agent.CodePathOverrides = settings.ModeWatchOnly, `{"response_stages":["deterministic","agent"]}`
		}},
		{"listed playbooks with the built-in restore applied automatically", "response.builtin_restore_auto", func(c *settings.Config) {
			c.Response.Playbooks = settings.PlaybooksListed
		}},
		{"deterministic stage with listed playbooks", "agent.code_path_overrides", func(c *settings.Config) {
			c.Response.Playbooks, c.Response.BuiltinRestoreAuto = settings.PlaybooksListed, false
			c.Agent.CodePathOverrides = `{"response_stages":["deterministic","agent"]}`
		}},
		{"deterministic stage with no playbook to apply", "agent.code_path_overrides", func(c *settings.Config) {
			c.Mode, c.Response.Playbooks, c.Response.BuiltinRestoreAuto = settings.ModeFrozen, settings.PlaybooksNone, false
			c.Agent.CodePathOverrides = `{"response_stages":["deterministic","agent"]}`
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := componentConfig(tc.edit).Validate()
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("Validate = %v, want a %s error", err, tc.key)
			}
		})
	}
	// Playbooks off is valid in operate mode once nothing is learned.
	cfg := componentConfig(func(c *settings.Config) { c.Response.Playbooks, c.Learning.ClosingTurn = settings.PlaybooksNone, false })
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	// The built-in source restore keeps the deterministic stage's inputs with playbooks off.
	cfg = componentConfig(func(c *settings.Config) {
		c.Mode, c.Response.Playbooks = settings.ModeFrozen, settings.PlaybooksNone
		c.Agent.CodePathOverrides = `{"response_stages":["deterministic","agent"]}`
	})
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	// Listed playbooks are learned from like learned ones: operate mode keeps its closing turn.
	cfg = componentConfig(func(c *settings.Config) {
		c.Response.Playbooks, c.Response.BuiltinRestoreAuto = settings.PlaybooksListed, false
	})
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

// Detected incidents with learned playbooks the agent sees but nothing applies automatically: the arm "playbooks
// available, not auto-applied". No automatic stage runs.
func TestListedPlaybooksRunNoAutomaticStage(t *testing.T) {
	listed := componentConfig(func(c *settings.Config) {
		c.Response.Playbooks, c.Response.BuiltinRestoreAuto = settings.PlaybooksListed, false
	})
	if listed.Components().AutomaticStage() {
		t.Fatal("listed playbooks must not run the automatic stage")
	}
	if !componentConfig(func(*settings.Config) {}).Components().AutomaticStage() {
		t.Fatal("the default keeps the automatic stage")
	}
}
