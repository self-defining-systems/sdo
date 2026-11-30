package settings

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Mode is how the controller treats incidents.
type Mode string

const (
	// ModeOperate detects, responds and learns.
	ModeOperate Mode = "operate"
	// ModeFrozen detects, responds and closes, but keeps closure evidence private and learns nothing.
	ModeFrozen Mode = "frozen"
	// ModeWatchOnly detects, opens, verifies and closes incidents but never responds (frozen memory).
	ModeWatchOnly Mode = "watch-only"
	// ModeExternal accepts external alerts only and closes on responder completion (frozen memory).
	ModeExternal Mode = "external"
)

// Modes lists every valid Mode.
var Modes = []Mode{ModeOperate, ModeFrozen, ModeWatchOnly, ModeExternal}

// AgentEfforts are the reasoning efforts a worker accepts; sdo/contracts/agent_env.json lists the same set for the
// Python workers, and a test keeps the two equal.
var AgentEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// ReasoningSummaries are the reasoning summary modes of the Codex agent CLI; sdo/contracts/agent_env.json lists the same
// set, and a test keeps the two equal.
var ReasoningSummaries = []string{"auto", "concise", "detailed", "none"}

// DefaultLifecycleTimeout is the limit of one lifecycle (detection designer or deployer) session. A from-scratch
// onboarding judge spends 13+ minutes reading before it authors (36-52 calls at 900 s timed out with
// no writes in 3 of 3 runs) and the retry needs 8-10 minutes, so one session needs generous headroom over 900 s (quality over onboarding speed).
const DefaultLifecycleTimeout = 3600 * time.Second

// DefaultMemoryCheckTimeout bounds one `sdo-operator memory check` run inside a worker.
const DefaultMemoryCheckTimeout = 300 * time.Second

// Duration is a time.Duration that is written and read as a Go duration string.
type Duration time.Duration

func (d Duration) String() string { return time.Duration(d).String() }

// MarshalYAML writes the Go duration string.
func (d Duration) MarshalYAML() (any, error) { return d.String(), nil }

// UnmarshalYAML reads a Go duration string such as "90s" or "5m".
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: a duration is a string such as \"90s\"", node.Line)
	}
	parsed, err := time.ParseDuration(node.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", node.Line, err)
	}
	*d = Duration(parsed)
	return nil
}

// Config is the operator's timing and policy configuration: how long SDO waits and how it responds. App memory
// (.sdo/) decides what counts as broken; nothing here changes a detector's verdict.
type Config struct {
	Mode       Mode       `yaml:"mode" doc:"how incidents are handled: operate (respond and learn), frozen (respond, learn nothing), watch-only (detect, open, verify and close, never respond) or external (only an external page opens an incident and the responder's return closes it; detectors, synthetic traffic and the state baseline are off unless response.external_clues keeps them as clues, and no tool claims detector health). Every mode but operate keeps memory frozen. With response.external_clues, response.playbooks, response.findings and response.page_only it selects SDO's parts in one place (docs/architecture.md, Composable configurations)"`
	Agent      Agent      `yaml:"agent"`
	Response   Response   `yaml:"response"`
	Detection  Detection  `yaml:"detection"`
	Learning   Learning   `yaml:"learning"`
	Deployment Deployment `yaml:"deployment"`
	Evidence   Evidence   `yaml:"evidence"`
	Telemetry  Telemetry  `yaml:"telemetry"`
	Source     Source     `yaml:"source"`
	Onboarding Onboarding `yaml:"onboarding"`
	Notify     Notify     `yaml:"notify"`
}

// Onboarding is what the people running the application owe SDO before it onboards.
type Onboarding struct {
	JourneysRequired bool     `yaml:"journeys_required" doc:"whether onboarding requires the user journeys SDO must support, given by the people running the application as free text (host --journeys or --journeys-file, or a journeys: list in the goal file's front matter). On, a host or operate launch without them stops before any agent runs; off, the onboarding agent discovers the journeys itself"`
	Soak             Duration `yaml:"soak" doc:"how long a new install's controller runs the committed probes on their schedule, once every opener detector has been evaluated (its window starts once SDO's probe users are provisioned, at most 10m late; a scenario that never ran for want of its probe user is skipped, never red), before its start-up period can end: the onboarding healthy run, judged like onboarding journeys --soak, with every probe's full checks run once beside it like onboarding journeys --alter; it calibrates the maxLatency of each scenario whose workload sets none (3x its slowest healthy sample, at least 1s), and is recorded once per install in the sdo-onboarding-soak ConfigMap. Its reds never open an incident; sdo-operator onboarding soak reads the record and, when red, prints the one follow-up turn for the onboarding session. 0s soaks nothing"`
}

// Source is the one branch of the application repository SDO commits to and deploys from.
type Source struct {
	PollInterval Duration `yaml:"poll_interval" doc:"how often the controller looks for a branch head SDO did not write (an engineer's push), to deploy and verify it"`
}

// Agent selects and bounds the agent workers.
type Agent struct {
	Provider           string   `yaml:"provider" doc:"agent provider of every worker: codex or claude"`
	Model              string   `yaml:"model" doc:"agent model of every worker (required)"`
	Effort             string   `yaml:"effort" doc:"reasoning effort of every worker: low, medium, high, xhigh or max"`
	ReasoningSummary   string   `yaml:"reasoning_summary" doc:"reasoning summaries Codex workers record in their rollouts: auto, concise, detailed or none (auto and concise record readable summaries)"`
	LifecycleTimeout   Duration `yaml:"lifecycle_timeout" doc:"limit of one lifecycle session (detection designer or deployer)"`
	MemoryCheckTimeout Duration `yaml:"memory_check_timeout" doc:"limit of one memory check a worker runs on its checkout"`
	CodePath           string   `yaml:"code_path" doc:"programming-model plugin set: go or shell"`
	CodePathOverrides  string   `yaml:"code_path_overrides" doc:"CodePathOverrides as a JSON object (for example {\"response_stages\":[\"agent\"]}); empty selects the code path's own seams"`
	Recording          bool     `yaml:"recording" doc:"whether the proxy every agent Kubernetes call goes through records those calls (the agent-cluster recording that memory.AgentWrites reads). Off by default and a candidate for removal: with it off the proxy still forwards, forces the responder field manager and applies the incident mutation fence, but keeps no history, so Recovered is timed from SDO's own plan writes and the controller's observed settle, the closing turn carries no recorded-changes list and learns on any success closure, and an exec or raw write by the agent moves no clock"`
	ExtraEnv           []string `yaml:"extra_env" doc:"extra NAME=VALUE environment of every agent worker the controller launches (responders, standby, reflection and closing turn, health refresh, lifecycle agents)"`
}

// Detection is the operator timing detectors and closure apply. It never says what is broken (accepted memory does);
// it is stamped into every detector observation and bound into the operability report's subject (DetectionDigest).
type Detection struct {
	SelfHealHold         Duration `yaml:"self_heal_hold" doc:"how long a Kubernetes condition without a give-up signal must hold before it opens an incident; carried in every detector observation and bound into the operability report"`
	StabilityWindow      Duration `yaml:"stability_window" doc:"how long the alert set (opening alerts and user tests that failed during the incident) must stay clear after SDO's last write settled before the incident counts as recovered"`
	DriftBatchWindow     Duration `yaml:"drift_batch_window" doc:"batch window for unexplained drift"`
	RequestMetricsShadow bool     `yaml:"request_metrics_shadow" doc:"shadow mode of the request-metrics detector: its per-operation findings are recorded as clues in sdo detect and the evidence sink but never open or hold an incident. Off by default: a failing operation or route in real user traffic opens an incident"`
}

// DefaultSelfHealHold is written here, not referenced from the SDK, because the contracts module cannot depend on
// the SDK; a test in the operator module keeps it equal to sdk.DefaultSelfHealHold.
const DefaultSelfHealHold = 5 * time.Minute

// DetectionDigest is the sha256 of the canonical detection section: the settings that change what an accepted
// detector decides. Operability report subjects carry it, so a report made under one hold never binds to another.
func (c Config) DetectionDigest() string {
	data, err := yaml.Marshal(c.Detection)
	if err != nil {
		panic(fmt.Sprintf("settings: marshal detection: %v", err))
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// The values of response.after_playbook.
const (
	AfterPlaybookAgent = "agent"
	AfterPlaybookWait  = "wait"
)

// The values of response.playbooks.
const (
	PlaybooksLearned = "learned"
	PlaybooksListed  = "listed"
	PlaybooksNone    = "none"
)

// The values of response.findings.
const (
	FindingsShown  = "shown"
	FindingsHidden = "hidden"
)

// Response bounds and shapes the incident response.
type Response struct {
	Timeout              Duration `yaml:"timeout" doc:"how long one responder session may work on an incident; when it passes before Recovered, SDO starts a fresh session on the same incident (it never escalates). The reflection deadline derives from it"`
	VerificationTimeout  Duration `yaml:"verification_timeout" doc:"how long the independent verification of a repair may take"`
	MaxLoops             int      `yaml:"max_loops" doc:"mitigation rounds the responder agent may use per incident (the automatic stage's one apply does not count)"`
	DiagnosisDeadline    Duration `yaml:"diagnosis_deadline" doc:"shared deadline of candidate diagnosis in the automatic stage"`
	StageBudget          Duration `yaml:"stage_budget" doc:"scheduling bound of one automatic-stage pass; a follow-up pass before responder handoff may take up to twice this"`
	RepairPolicy         string   `yaml:"repair_policy" doc:"the evidence the controller requires for a responder repair: commit (a source repair is committed through the broker; production) or recorded-actions (live cluster repairs are recorded as actions without a source commit; benchmark runs)"`
	AfterPlaybook        string   `yaml:"after_playbook" doc:"what happens when a learned playbook applied and the alert set did not recover within the stage's bound: agent (dispatch the agent, told what the playbook did, as soon as the stage sees it cannot recover, such as once its writes settled and every applied playbook's own diagnose no longer matches while an alert still fails) or wait (keep waiting for recovery up to after_playbook_wait, then dispatch the agent). SDO never escalates. When recovery holds, no agent runs in any setting; recovery is judged on the incident's whole alert set (opening alerts plus joined user tests), so a joined test still failing at the bound dispatches the agent"`
	AfterPlaybookWait    Duration `yaml:"after_playbook_wait" doc:"how long after_playbook: wait keeps waiting for the alert set to recover after the playbook applied, capped by the response timeout; under agent it caps the estimated wait after the playbook's last write"`
	DispatchPrepareBound Duration `yaml:"dispatch_prepare_bound" doc:"how long a transient failure to prepare the responder's task (a Git, IO or Kubernetes API error) is retried with backoff before that dispatch ends, capped by the response timeout; a permanent failure (unreadable operational memory, a task over budget) ends it at once. An ended dispatch is followed by a fresh, paced session while the incident's alerts fail"`
	Standby              bool     `yaml:"standby" doc:"pre-start a responder worker; false forces cold Jobs"`
	Menu                 bool     `yaml:"menu" doc:"offer the responder its tool menu"`
	BuiltinRestoreAuto   bool     `yaml:"builtin_restore_auto" doc:"let the automatic stage apply the built-in source-restore playbook when its diagnosis matches: put back a non-SDO departure from accepted source, made before the onset, whose content the install was not seen healthy with, on a component on a failing path or on the opening condition's own component at any path position, dependency hops included; off, it is only offered like any playbook and the responder decides"`
	Permissive           bool     `yaml:"permissive" doc:"broad lane repair permissions excluding Secret and credential APIs"`
	PermissiveNamespaces []string `yaml:"permissive_namespaces" doc:"additional lane namespaces the permissive responder may repair"`
	CleanupTurns         int      `yaml:"cleanup_turns" doc:"how many times the responder's session is asked, after Recovered, to keep or remove the app-file edits it left uncaptured; edits still left after that are discarded and recorded as source_repair_uncaptured. 0 asks no cleanup turn"`
	PageOnly             bool     `yaml:"page_only" doc:"the responder is a plain agent that gets only the incident page: no sdo commands on its PATH, no skills, no memory checkout, no investigators, no closing or cleanup turn, and no learning from the incident. SDO still detects, pages and verifies as usual. For comparing SDO's page alone against SDO's tools and memory; response.findings and response.playbooks instead shape what a responder with sdo commands sees"`
	ExternalClues        bool     `yaml:"external_clues" doc:"with mode external: keep the detectors, synthetic traffic and state baseline running as clues (sdo detect shows the candidate view and investigators may start from it). Their findings never open, join or close an external incident: the caller opens it, the responder's completion closes it, sdo check and verify keep no detector authority, and the task still carries no detector source. Default off: an external controller observes nothing"`
	Playbooks            string   `yaml:"playbooks" doc:"which learned playbooks the incident response uses: learned (the accepted .sdo/playbooks programs feed the automatic stage, sdo menu, diagnose, mitigate and verify, the task's memory snapshot and the responder's checkout), listed (the same playbooks reach the agent, and sdo menu also lists every playbook by name with its own description, unranked, but nothing applies them automatically: no automatic stage runs, so builtin_restore_auto must be off; for comparing playbooks the agent may use against playbooks SDO applies) or none (no learned program, playbook note or reference reaches the automatic stage or the agent: the response has no deterministic stage unless builtin_restore_auto keeps the built-in source restore, the incident checkout is a fresh one-commit repository without learned playbooks, libraries, corpus cases, outcomes or learned detectors, whose history never held them, and publication leaves those files untouched; the memory snapshot carries no playbook; and the agent's API proxy seals the control namespace as for hidden findings, so it needs a control namespace apart from the application's). Designer-owned health objectives still detect. With learned and mode external, sdo menu also lists every playbook by name with its own description, unranked, because a page carries no findings to rank them by. none needs memory that learns nothing: a mode other than operate, or learning.closing_turn off. See also response.findings"`
	Findings             string   `yaml:"findings" doc:"what the agent sees of SDO's detector findings: shown or hidden (the task, every sdo tool output, the menu and the closing turn carry no finding, page text rendered from findings, detector history or playbook coverage, and no investigator starts; the agent learns only that an incident is open in its namespace and investigates with live reads; a page from the inbox is kept). Detection, incident opening, the automatic stage and closure are unchanged. With mode external the task carries no detector source, whichever findings it shows. See also response.playbooks, and response.page_only for a responder with no sdo commands at all. Hidden also keeps the agent out of SDO's own stores: its API proxy seals the control namespace, only the proxy holds the Pod's token, and past outcomes leave its checkout, so hidden needs a control namespace apart from the application's"`
	Investigators        int      `yaml:"investigators" doc:"how many read-only investigator sessions SDO starts when the responder has made no progress SDO can see by investigator_delay (no known write, no alert of the set cleared, recovery not verified): one per top candidate node with non-routine evidence, each testing one hypothesis and writing a report the responder reads with sdo investigations. They never fix or close an incident and are stopped before the closing turn. 0 starts none"`
	InvestigatorDelay    Duration `yaml:"investigator_delay" doc:"how long after its first tool call the responder may work without progress (a known write, a cleared alert or verified recovery) before investigators start; a fix faster than this costs nothing. Measured fast fixes land in 25-60 s, so the 60s default starts them only for the slow incidents"`
	StartupBound         Duration `yaml:"startup_bound" doc:"how long a new install waits for SDO to see its application healthy (2 min with no opener firing) before detectors can open incidents. Pages can start the responder during startup. 0s turns the start-up period off"`
}

// Learning governs what the operator keeps from incidents.
type Learning struct {
	Replay             string `yaml:"replay" doc:"replay and corpus capture: on or off"`
	ReflectionGuidance string `yaml:"reflection_guidance" doc:"the agent's learning instructions: baseline learns from each confirmed cause; generalize compares related incident signatures and parameterizes a shared playbook; generalize-spec favors predicates visible in resource spec or status. None changes the detector SDK or the validator"`
	ForceReflection    bool   `yaml:"force_reflection" doc:"always dispatch reflection after a verified closure (not with a frozen mode)"`
	ClosingTurn        bool   `yaml:"closing_turn" doc:"whether a closed incident is learned from: the responder session's closing turn and cleanup turns, and Go's corpus capture. Off: detection, response, verification and the committed outcome are unchanged, but the incident's work ends when its outcome is acknowledged and nothing is learned (the ledger's reflection_skipped_reason is closing_turn_off); a committed source repair is still deployed. For runs whose learning is discarded (a benchmark arm that measures a fixed memory)"`
	ClosingEffort      string `yaml:"closing_effort" doc:"reasoning effort of the closing and cleanup turns (low, medium, high, xhigh or max); empty runs them at agent.effort. The closing turn resumes the responder's session, so a lower effort keeps its context and prompt cache"`
	ClosingModel       string `yaml:"closing_model" doc:"model of the closing and cleanup turns; empty runs them at agent.model. A different model resumes the same session but starts a fresh prompt cache"`
	HealthyBaseline    bool   `yaml:"healthy_baseline" doc:"opt-in detector gate: a proposal that changes learned detector source is replayed against healthy snapshots a runner recorded with sdo-operator baseline-write (one sdktest.Snapshot JSON per file, outside the accepted repository); a detector that fires on one fails validation, and a missing baseline fails closed. It never reads benchmark verdicts"`
}

// Deployment bounds deployment attempts and the policy they run under.
type Deployment struct {
	MaxAttempts    int              `yaml:"max_attempts" doc:"deployer correction rounds after its first task, and architecture and health-judge rounds"`
	BuildTimeout   Duration         `yaml:"build_timeout" doc:"deadline of one source image build"`
	BuildBudget    Duration         `yaml:"build_budget" doc:"deadline of all source image builds of one deployment attempt"`
	RolloutTimeout Duration         `yaml:"rollout_timeout" doc:"how long to wait for each applied workload to finish rolling out"`
	Policy         DeploymentPolicy `yaml:"policy" doc:"install-time deployment policy as a JSON object (registry allowlist, scope blocking and grants)"`
}

// DeploymentPolicy is the install-time deployment policy.
type DeploymentPolicy struct {
	AllowedRegistries   []string `yaml:"allowed_registries" json:"allowed_registries"`
	ScopeBlocking       bool     `yaml:"scope_blocking" json:"scope_blocking"`
	GrantedNamespaces   []string `yaml:"granted_namespaces" json:"granted_namespaces"`
	GrantedClusterKinds []string `yaml:"granted_cluster_kinds" json:"granted_cluster_kinds"`
}

// Evidence is the run's evidence sink.
type Evidence struct {
	HostPath string `yaml:"host_path" doc:"node directory that receives run evidence (writable by uid 65532); outlives the control namespace"`
	Volume   string `yaml:"volume" doc:"evidence sink as a Kubernetes VolumeSource JSON; excludes host_path"`
	RunID    string `yaml:"run_id" doc:"run directory inside the evidence sink (empty: the control namespace)"`
}

// Telemetry is the application telemetry the operator provides.
type Telemetry struct {
	Profile string   `yaml:"profile" doc:"application telemetry profile: a built-in name (prometheus-default, none), a YAML or JSON file, or an inline JSON document"`
	Sources []string `yaml:"sources" doc:"operator-provided external Prometheus-compatible metrics sources as ID=URL; the first becomes the default when the profile has none"`
}

// Notify is how SDO tells the people on call about incident transitions: an
// incident opened (with its opening alerts), a user test or failing user
// traffic joined an open incident, a late page, and the incident closed. Each
// transition is sent once; delivery never blocks detection or incident
// handling, and a failed delivery is logged and counted.
type Notify struct {
	Events           bool     `yaml:"events" doc:"whether each incident notification is also written as a Kubernetes Event (reason SDOAlertFiring, SDOAlertResolved, SDOIncidentOpened, SDOIncidentClosed, SDOMonitorDegraded or SDOMonitorRestored) on the sdo-controller-state ConfigMap in the control namespace, so kubectl get events shows it"`
	WebhookURL       string   `yaml:"webhook_url" doc:"absolute http or https URL each incident notification is POSTed to as one small JSON document (docs/architecture.md, Incident notifications); empty sends none. The URL must not carry credentials: use webhook_token_file"`
	WebhookTokenFile string   `yaml:"webhook_token_file" doc:"absolute path, inside the controller, of a file whose trimmed content is sent as Authorization: Bearer with every webhook POST, read at each delivery; empty sends no Authorization header. The installer requires a key of the credentials Secret, which the controller mounts at /sdo/credentials (for example /sdo/credentials/NOTIFY_WEBHOOK_TOKEN)"`
	WebhookTimeout   Duration `yaml:"webhook_timeout" doc:"limit of one webhook POST"`
	WebhookAttempts  int      `yaml:"webhook_attempts" doc:"how many times one notification is POSTed before it is dropped and counted as failed (1-20); retries back off from 1s, doubling to 30s. A 4xx answer other than 408 and 429 is not retried"`
}

// WebhookEnabled reports whether notifications are POSTed to a webhook.
func (n Notify) WebhookEnabled() bool { return n.WebhookURL != "" }

func (n Notify) problems(bad func(key, format string, args ...any)) {
	if n.WebhookURL != "" {
		parsed, err := url.Parse(n.WebhookURL)
		switch {
		case err != nil:
			bad("notify.webhook_url", "%v", err)
		case parsed.Scheme != "http" && parsed.Scheme != "https":
			bad("notify.webhook_url", "%q must be an absolute http or https URL", n.WebhookURL)
		case parsed.Host == "":
			bad("notify.webhook_url", "%q names no host", n.WebhookURL)
		case parsed.User != nil:
			bad("notify.webhook_url", "must not carry credentials; use notify.webhook_token_file")
		}
	}
	if n.WebhookTokenFile != "" {
		if n.WebhookURL == "" {
			bad("notify.webhook_token_file", "requires notify.webhook_url")
		}
		if !path.IsAbs(n.WebhookTokenFile) {
			bad("notify.webhook_token_file", "%q must be an absolute path", n.WebhookTokenFile)
		}
	}
	if n.WebhookTimeout <= 0 {
		bad("notify.webhook_timeout", "%s must be positive", n.WebhookTimeout)
	}
	if n.WebhookAttempts < 1 || n.WebhookAttempts > 20 {
		bad("notify.webhook_attempts", "%d must be between 1 and 20", n.WebhookAttempts)
	}
}

// Default is the only place operator defaults are written.
func Default() Config {
	return Config{
		Mode: ModeOperate,
		Agent: Agent{
			Provider: "codex", Effort: "medium", ReasoningSummary: "auto", LifecycleTimeout: Duration(DefaultLifecycleTimeout),
			MemoryCheckTimeout: Duration(DefaultMemoryCheckTimeout), CodePath: "go",
		},
		Response: Response{
			Timeout: Duration(30 * time.Minute), VerificationTimeout: Duration(5 * time.Minute), MaxLoops: 10,
			DiagnosisDeadline: Duration(10 * time.Second), StageBudget: Duration(45 * time.Second), RepairPolicy: "commit",
			AfterPlaybook: AfterPlaybookAgent, AfterPlaybookWait: Duration(5 * time.Minute), DispatchPrepareBound: Duration(2 * time.Minute),
			CleanupTurns: 2, InvestigatorDelay: Duration(60 * time.Second), Standby: true, Menu: true, StartupBound: Duration(30 * time.Minute),
			BuiltinRestoreAuto: true, Playbooks: PlaybooksLearned, Findings: FindingsShown,
		},
		Detection: Detection{
			SelfHealHold: Duration(DefaultSelfHealHold), StabilityWindow: Duration(15 * time.Second), DriftBatchWindow: Duration(20 * time.Second), RequestMetricsShadow: false,
		},
		Learning: Learning{Replay: "on", ReflectionGuidance: "baseline", ClosingTurn: true},
		Deployment: Deployment{
			MaxAttempts: 3, BuildTimeout: Duration(DefaultBuildTimeout), BuildBudget: Duration(DefaultBuildBudget),
			RolloutTimeout: Duration(DefaultRolloutTimeout),
		},
		Telemetry:  Telemetry{Profile: "prometheus-default"},
		Source:     Source{PollInterval: Duration(30 * time.Second)},
		Onboarding: Onboarding{JourneysRequired: true, Soak: Duration(5 * time.Minute)},
		Notify:     Notify{Events: true, WebhookTimeout: Duration(5 * time.Second), WebhookAttempts: 5},
	}
}

// ownedWorkerEnvironment are worker variables another setting or the installer owns; agent.extra_env cannot set them.
var ownedWorkerEnvironment = map[string]string{
	"SDO_OBSERVATION_CEILING": "the installer",
	"SDO_REQUEST_CONFIGMAP":   "the controller",
	"SDO_RESULT_CONFIGMAP":    "the controller",
	"SDO_NAMESPACE":           "the controller",
	"SDO_CONTROLLER_STATE":    "the controller",
}

// workerEnvName is the shape of an agent.extra_env name: workers read upper-case variables only.
var workerEnvName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// Validate is the only place a configuration value is checked: ranges, enums and cross-field rules.
func (c Config) Validate() error {
	var problems []error
	bad := func(key, format string, args ...any) {
		problems = append(problems, fmt.Errorf("%s: %s", key, fmt.Sprintf(format, args...)))
	}
	oneOf := func(key, value string, allowed ...string) {
		if !slices.Contains(allowed, value) {
			bad(key, "%q is not one of %s", value, strings.Join(allowed, ", "))
		}
	}
	positive := func(key string, d Duration) {
		if d <= 0 {
			bad(key, "%s must be positive", d)
		}
	}
	if !slices.Contains(Modes, c.Mode) {
		bad("mode", "%q is not one of %v", c.Mode, Modes)
	}
	oneOf("agent.provider", c.Agent.Provider, "codex", "claude")
	if strings.TrimSpace(c.Agent.Model) == "" {
		bad("agent.model", "a model is required")
	}
	oneOf("agent.effort", c.Agent.Effort, AgentEfforts...)
	if c.Learning.ClosingEffort != "" {
		oneOf("learning.closing_effort", c.Learning.ClosingEffort, AgentEfforts...)
	}
	oneOf("agent.reasoning_summary", c.Agent.ReasoningSummary, ReasoningSummaries...)
	positive("agent.lifecycle_timeout", c.Agent.LifecycleTimeout)
	positive("agent.memory_check_timeout", c.Agent.MemoryCheckTimeout)
	oneOf("agent.code_path", c.Agent.CodePath, "go", "shell")
	if _, err := c.Agent.CodePathSelection(); err != nil {
		bad("agent.code_path_overrides", "%v", err)
	}
	for _, value := range c.Agent.ExtraEnv {
		name, content, found := strings.Cut(value, "=")
		if !found || !workerEnvName.MatchString(name) || strings.ContainsAny(content, "\r\n") {
			bad("agent.extra_env", "%q is not NAME=VALUE", value)
		}
		if owner, owned := ownedWorkerEnvironment[name]; owned {
			bad("agent.extra_env", "%s is set by %s", name, owner)
		}
	}
	if c.Response.Timeout < Duration(time.Second) {
		bad("response.timeout", "%s must be at least 1s", c.Response.Timeout)
	}
	if c.Response.VerificationTimeout < Duration(time.Second) {
		bad("response.verification_timeout", "%s must be at least 1s", c.Response.VerificationTimeout)
	}
	if c.Response.MaxLoops < 1 {
		bad("response.max_loops", "%d must be at least 1", c.Response.MaxLoops)
	}
	positive("response.diagnosis_deadline", c.Response.DiagnosisDeadline)
	positive("response.stage_budget", c.Response.StageBudget)
	if c.Response.CleanupTurns < 0 {
		bad("response.cleanup_turns", "%d must not be negative", c.Response.CleanupTurns)
	}
	if c.Response.PageOnly && c.Response.Investigators != 0 {
		bad("response.page_only", "investigators must be 0 (a page-only responder has no sdo commands to read their reports)")
	}
	if c.Response.Investigators < 0 || c.Response.Investigators > 4 {
		bad("response.investigators", "%d must be between 0 and 4", c.Response.Investigators)
	}
	positive("response.investigator_delay", c.Response.InvestigatorDelay)
	if c.Onboarding.Soak < 0 {
		bad("onboarding.soak", "%s must not be negative", c.Onboarding.Soak)
	}
	if c.Response.StartupBound < 0 {
		bad("response.startup_bound", "%s must not be negative", c.Response.StartupBound)
	}
	positive("source.poll_interval", c.Source.PollInterval)
	oneOf("response.repair_policy", c.Response.RepairPolicy, "commit", "recorded-actions")
	oneOf("response.after_playbook", c.Response.AfterPlaybook, AfterPlaybookAgent, AfterPlaybookWait)
	positive("response.after_playbook_wait", c.Response.AfterPlaybookWait)
	positive("response.dispatch_prepare_bound", c.Response.DispatchPrepareBound)
	positive("detection.self_heal_hold", c.Detection.SelfHealHold)
	positive("detection.stability_window", c.Detection.StabilityWindow)
	positive("detection.drift_batch_window", c.Detection.DriftBatchWindow)
	oneOf("learning.replay", c.Learning.Replay, "on", "off")
	oneOf("learning.reflection_guidance", c.Learning.ReflectionGuidance, "baseline", "generalize", "generalize-spec")
	if c.Response.ExternalClues && c.Mode != ModeExternal {
		bad("response.external_clues", "requires mode %s, not %s", ModeExternal, c.Mode)
	}
	oneOf("response.playbooks", c.Response.Playbooks, PlaybooksLearned, PlaybooksListed, PlaybooksNone)
	oneOf("response.findings", c.Response.Findings, FindingsShown, FindingsHidden)
	for _, problem := range c.componentProblems() {
		bad(problem.key, "%s", problem.reason)
	}
	if c.Mode != ModeOperate && c.Learning.ForceReflection {
		bad("learning.force_reflection", "conflicts with mode %s, which keeps memory frozen", c.Mode)
	}
	if c.Learning.ForceReflection && !c.Learning.ClosingTurn {
		bad("learning.force_reflection", "conflicts with learning.closing_turn off, which learns nothing")
	}
	if c.Deployment.MaxAttempts < 1 {
		bad("deployment.max_attempts", "%d must be at least 1", c.Deployment.MaxAttempts)
	}
	positive("deployment.build_timeout", c.Deployment.BuildTimeout)
	positive("deployment.build_budget", c.Deployment.BuildBudget)
	positive("deployment.rollout_timeout", c.Deployment.RolloutTimeout)
	if c.Deployment.BuildTimeout > c.Deployment.BuildBudget {
		bad("deployment.build_timeout", "%s cannot exceed the build budget %s", c.Deployment.BuildTimeout, c.Deployment.BuildBudget)
	}
	if policy := c.Deployment.Policy; !policy.ScopeBlocking && (len(policy.GrantedNamespaces) > 0 || len(policy.GrantedClusterKinds) > 0) {
		bad("deployment.policy", "grants require scope_blocking")
	}
	if c.Evidence.HostPath != "" && c.Evidence.Volume != "" {
		bad("evidence", "use one of host_path and volume")
	}
	if c.Evidence.HostPath == "" && c.Evidence.Volume == "" && c.Evidence.RunID != "" {
		bad("evidence.run_id", "requires an evidence sink (host_path or volume)")
	}
	c.Notify.problems(bad)
	for _, source := range c.Telemetry.Sources {
		if id, endpoint, ok := strings.Cut(source, "="); !ok || id == "" || endpoint == "" {
			bad("telemetry.sources", "%q must be ID=URL", source)
		}
	}
	return errors.Join(problems...)
}

// YAML is the canonical document of the configuration.
func (c Config) YAML() ([]byte, error) {
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(c); err != nil {
		return nil, err
	}
	return buffer.Bytes(), encoder.Close()
}

// overlayYAML applies a document onto the configuration: keys the document sets replace, keys it omits stay.
// Unknown keys are an error.
func overlayYAML(c *Config, data []byte) error {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(c); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// Read loads a resolved configuration file (the sdo-config ConfigMap's document): defaults, then the file, validated.
func Read(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %s: %w", path, err)
	}
	cfg := Default()
	if err := overlayYAML(&cfg, data); err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, cfg.Validate()
}

// Resolve layers the sources: Default(), then each file in order, then the SDO_<SECTION>_<KEY> variables of environ
// (KEY=VALUE lines, as os.Environ). It does not validate: callers apply their own last overrides, then call Validate.
func Resolve(files []string, environ []string) (Config, error) {
	cfg := Default()
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("read config %s: %w", path, err)
		}
		if err := overlayYAML(&cfg, data); err != nil {
			return Config{}, fmt.Errorf("config %s: %w", path, err)
		}
	}
	if err := overlayEnvironment(&cfg, environ); err != nil {
		return Config{}, err
	}
	return cfg, nil
}
