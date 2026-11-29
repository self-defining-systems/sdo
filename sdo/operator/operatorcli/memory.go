package operatorcli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/operatorcli/catalog/renderers"
	"sdo.dev/operator/operatorcli/internal/processio"
	"sdo.dev/operator/provenance"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/memory"
	"sdo.dev/operator/memory/checktransport"
	"sdo.dev/operator/memory/layout"
	"sdo.dev/operator/memory/validate"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/sdktest"
)

// MemoryUsage is the help text of the memory subcommand.
const MemoryUsage = `usage: sdo-operator memory <command> [flags]

  migrate <directory> --worktree-root <directory> [--replay on|off]
    Upgrade saved memory through startup Upkeep, publish, then audit.

commands:
  adopt-existing --root DIR [--operator-root DIR] [--code-path go|shell]
        Explicitly adopt supplied memory as an unvalidated base. Go compiles it;
        shell uses text/size/credential hygiene. SDO_CODE_PATH supplies the default.
        Records SDO-Origin: adopted-existing; later edits require the broker.
  import prepare --root DIR --worktree-root DIR --id ID
        Create a broker proposal for operator-authored memory. Edit only the
        returned checkout. Each positive corpus case needs operator.json and
        accepted.json; no captured provenance or live trust is implied.
  import publish --root DIR --worktree-root DIR --id ID --namespace NS
        --validator-image IMAGE --repository-pvc PVC --repository-mount-path DIR
        [--repository-pvc-subpath PATH] [--kubeconfig FILE] [--context NAME]
        [--operator-root DIR] [--application-namespace NS] [--healthy-baseline]
        Publish through the broker and its isolated Kubernetes validator.
  check [--replay on|off] [--repo DIR] [--json] [--decision FILE]
        Run structural, semantic, ownership, compilation and provenance checks.
        A scenario's ProbeUser.Token requires returns_token on the map's
        probe_identity procedure. It prints one token line on stdout.
        --repo (alias --root) defaults to the Git checkout containing the current directory,
        so run it from anywhere inside your checkout.
        Tests and replay run as information; their verdicts never block saving.
        Like the broker, it derives playbook fault_class and regenerates the
        playbook index from each README's first heading; never edit the index.
        SDO_CODE_PATH=shell selects text/size/credential hygiene and ownership
        without Go compilation or replay; broker launch policy is authoritative.
        SDO_ACTOR, SDO_PHASE, and SDO_BASE_COMMIT are required. Operator sources
        default to $SDO_OPERATOR_ROOT or /opt/sdo/sdo/operator. Optional recorded
        healthy snapshots come from SDO_HEALTHY_BASELINE. Publication context is
        provisioned in .git/sdo-check-context.json. Reflection must write its
        intended ReflectionResult JSON (summary, learning_decision, no_change_reason,
        proposed_artifact_ids, sdk_gaps; the returned result JSON can be written
        as is) to .git/sdo-reflection-decision.json
        or --decision FILE. The returned result must use the same decision and
        logical IDs. A provisioned reflection endpoint runs the broker-owned
        isolated check; publication reuses it only for identical candidate bytes,
        accepted base, policy and immutable toolchain. Otherwise it checks again.
        A broker memory.conflict carries the newer accepted commit,
        conflicting paths, peer incidents and validator errors. The correction
        checkout keeps your edits on the newer commit with conflict markers only
        where they collided; merge both incidents' intent there and preserve
        accepted learning before resubmitting.
        --replay (or SDO_REPLAY, default on) selects the run policy. Off skips
        all corpus requirements and replay; compilation, imports, formatting
        and authored-file hygiene remain required.
        Coverage gaps (a verified cause without a program, a skipped healthy replay,
        a recorded fault no detector reaches, a health-probe scenario on the
        default latency bound: traffic.default-latency, a map component the
        designer recorded unprobed with its reason: map.unprobed) never fail the check: they print as
        coverage_gap lines, or in the JSON coverage_gaps field. Replay outcomes and
        reasons use program.replay-observation and are retained with reflection.
        Exit 0 when clean,
        1 for diagnostics, 2 for missing inputs or infrastructure/usage errors,
        124 for an exceeded validation deadline. Report timeouts; do not retry.
  test <id> [--replay on|off] [--repo .]
        Replay one playbook on the captured cases of this incident: the same check as
        "memory check", reduced to the playbook's own replay lines and whether anything
        blocks. A playbook new in this change also shows its verdict on the incident it was written for:
        "diagnose on incident: match", "failed" (Diagnose returned NoMatch there: blocks) or "unverified"
        (the capture cannot say: does not block). At most about 1 KB.
        Each case line also gives how long every action took when it was recorded ("action 0 apply
        219.8s"): a Mitigate runs while users fail, so a slow one is a defect to rewrite.
  ls [--repo .] [--kind goal|architecture|playbook|script|detector] [--json]
        List artifacts by logical ID.
  new playbook <id> [--repo .] [--incident I]
  new detector <id> [--repo .] [--class learned|health] [--playbook ID]... [--incident I]
        Scaffold a minimal artifact that passes "memory check".
  outcomes [--repo .] [--json]
        Print the stored outcome records of every incident.`

const (
	memoryActorEnv          = "SDO_ACTOR"
	memoryPhaseEnv          = "SDO_PHASE"
	memoryRepairVerifiedEnv = "SDO_REPAIR_VERIFIED"
	memoryIncidentEnv       = "SDO_INCIDENT_ID"
	memoryOperatorEnv       = "SDO_OPERATOR_ROOT"

	exitClean       = 0
	exitDiagnostics = 1
	exitInfra       = 2
	exitTimeout     = 124
)

// RunMemory runs "sdo-operator memory <args>" and returns the process exit
// code. getenv supplies SDO_ACTOR, SDO_PHASE, and the other defaults; nil
// reads the process environment through the CLI adapter.
func RunMemory(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if getenv == nil {
		getenv = processio.Environment
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, MemoryUsage)
		return exitInfra
	}
	var code int
	var err error
	switch args[0] {
	case "migrate":
		err = memoryMigrate(ctx, args[1:], getenv, stdout)
	case "adopt-existing":
		err = memoryAdoptExisting(ctx, args[1:], getenv, stdout)
	case "import":
		err = memoryImport(ctx, args[1:], getenv, stdout)
	case "check":
		code, err = memoryCheck(ctx, args[1:], getenv, stdout)
	case "test":
		code, err = memoryTest(ctx, args[1:], getenv, stdout)
	case "ls":
		err = memoryList(args[1:], stdout)
	case "new":
		err = memoryNew(ctx, args[1:], getenv, stdout)
	case "outcomes":
		err = memoryOutcomes(ctx, args[1:], stdout)
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, MemoryUsage)
		return exitClean
	default:
		err = fmt.Errorf("unknown memory command %q (migrate, adopt-existing, import, check, test, ls, new, outcomes); see sdo-operator memory --help", args[0])
	}
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(stdout, MemoryUsage)
		return exitClean
	}
	var failure *validate.Failure
	if errors.As(err, &failure) {
		for _, diagnostic := range failure.Diagnostics {
			fmt.Fprintln(stdout, diagnosticLine(diagnostic))
		}
		return exitDiagnostics
	}
	if err != nil {
		fmt.Fprintln(stderr, "sdo-operator memory:", err)
		if errors.Is(err, context.DeadlineExceeded) {
			return exitTimeout
		}
		return exitInfra
	}
	return code
}

// parseFlags parses flags that may follow positional arguments, as in
// "new playbook <id> --incident X", and returns the positionals.
func parseFlags(flags *flag.FlagSet, args []string) ([]string, error) {
	flags.SetOutput(io.Discard)
	var positional []string
	for {
		if err := flags.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, shortFlagError(flags, err)
		}
		args = flags.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

// shortFlagError is a flag parse error as one line: the error, the command's
// flags and the help hint, never the whole usage.
func shortFlagError(flags *flag.FlagSet, err error) error {
	var names []string
	flags.VisitAll(func(f *flag.Flag) { names = append(names, "--"+f.Name) })
	return fmt.Errorf("%s: %w; flags: %s; see sdo-operator memory --help", flags.Name(), err, strings.Join(names, " "))
}

// repoFlag registers a memory command's checkout flag as --repo, the name the
// onboarding commands use, with --root as an alias for existing callers.
func repoFlag(flags *flag.FlagSet, usage string) *string {
	root := new(string)
	flags.StringVar(root, "repo", "", usage)
	flags.StringVar(root, "root", "", "alias of --repo")
	return root
}

// checkoutRoot resolves a memory command's --repo. An empty root means the Git checkout containing the current
// directory, so an agent working in a subdirectory of its isolated checkout needs no flag.
func checkoutRoot(root string) (string, error) {
	if root != "" {
		return absRoot(root)
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for current := dir; ; current = filepath.Dir(current) {
		if _, err := os.Stat(filepath.Join(current, ".git")); err == nil {
			return current, nil
		}
		if filepath.Dir(current) == current {
			return "", fmt.Errorf("no Git checkout contains %s: run from inside the checkout or pass --repo DIR", dir)
		}
	}
}

func absRoot(root string) (string, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", fmt.Errorf("root: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("root %s is not a directory", absolute)
	}
	return absolute, nil
}

func marshalJSON(message proto.Message) ([]byte, error) {
	return protojson.MarshalOptions{UseProtoNames: true, EmitDefaultValues: true, Multiline: true}.Marshal(message)
}

func writeJSON(stdout io.Writer, message proto.Message) error {
	encoded, err := marshalJSON(message)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s\n", encoded)
	return err
}

// stampCheck names the commit the check ran on and the operator build, so a
// result can be traced to the exact code it judged.
func stampCheck(ctx context.Context, report *contracts.MemoryCheckReport, root string) *contracts.MemoryCheckReport {
	report.Commit = processio.HeadCommit(ctx, root)
	report.Dirty = processio.Dirty(ctx, root)
	report.OperatorBuild = provenance.OperatorBuild()
	return report
}

func checkedLabel(report *contracts.MemoryCheckReport) string {
	label := report.GetCommit()
	if label == "" {
		label = "no commit"
	}
	if report.GetDirty() {
		label += " plus uncommitted changes"
	}
	return label
}

func memoryCheck(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) (int, error) {
	flags := flag.NewFlagSet("memory check", flag.ContinueOnError)
	replayFlag := flags.String("replay", getenv(settings.ReplayEnvironment), "replay policy: on or off")
	decisionPath := flags.String("decision", "", "ReflectionDecision JSON; defaults to .git/sdo-reflection-decision.json")
	root := repoFlag(flags, "repository checkout to validate (default: the Git checkout containing the current directory)")
	asJSON := flags.Bool("json", false, "print a MemoryCheckReport as ProtoJSON")
	accepted := flags.Bool("accepted", false, "audit a clean accepted checkout without publication context")
	positional, err := parseFlags(flags, args)
	if err != nil {
		return exitInfra, err
	}
	if len(positional) != 0 {
		return exitInfra, fmt.Errorf("check takes no arguments, got %q", positional)
	}
	replay, err := settings.Replay(*replayFlag)
	if err != nil {
		return exitInfra, err
	}
	absolute, err := checkoutRoot(*root)
	if err != nil {
		return exitInfra, err
	}
	if *accepted {
		if _, err := processio.AcceptedHead(ctx, absolute); err != nil {
			return exitInfra, err
		}
		acceptedPolicy, err := memoryTelemetryPolicy(getenv, "")
		if err != nil {
			return exitInfra, err
		}
		audited, cleanup, err := acceptedAuditTree(ctx, absolute)
		if err != nil {
			return exitInfra, err
		}
		defer cleanup()
		diagnostics, err := validate.CheckAccepted(ctx, validate.Request{Telemetry: acceptedPolicy, TelemetryRegistry: telemetryRegistry(), Root: audited, OperatorRoot: operatorRootDefault(getenv), Replay: replay, CodePath: memoryValidationCodePath(getenv), PlanCatalogs: planCatalogs(), Renderers: renderers.Catalog()}, validate.CompileCandidate)
		if err != nil {
			return exitInfra, err
		}
		if *asJSON {
			if err := writeJSON(stdout, stampCheck(ctx, &contracts.MemoryCheckReport{Root: absolute, Diagnostics: validate.ProtoDiagnostics(diagnostics)}, absolute)); err != nil {
				return exitInfra, err
			}
		} else {
			for _, d := range diagnostics {
				fmt.Fprintln(stdout, diagnosticLine(d))
			}
		}
		if len(diagnostics) > 0 {
			return exitDiagnostics, nil
		}
		return exitClean, nil
	}
	actor, phase, base := getenv(memoryActorEnv), getenv(memoryPhaseEnv), getenv("SDO_BASE_COMMIT")
	publication, err := validate.LoadPublicationContext(ctx, absolute)
	if err != nil {
		return exitInfra, err
	}
	if publication == nil && getenv(memoryIncidentEnv) != "" {
		publication = &validate.PublicationContext{BaseCommit: base, IncidentID: getenv(memoryIncidentEnv)}
	}
	var decision *contracts.ReflectionDecision
	if phase == string(validate.ReflectionPhase) {
		decision, err = validate.LoadCheckedReflectionDecision(ctx, absolute, *decisionPath)
		if err != nil {
			var failure *validate.Failure
			if !errors.As(err, &failure) {
				return exitInfra, err
			}
			if *asJSON {
				if err := writeJSON(stdout, stampCheck(ctx, &contracts.MemoryCheckReport{
					Diagnostics: validate.ProtoDiagnostics(failure.Diagnostics), Root: absolute, Actor: actor, Phase: phase, Base: base,
				}, absolute)); err != nil {
					return exitInfra, err
				}
			} else {
				for _, diagnostic := range failure.Diagnostics {
					fmt.Fprintln(stdout, diagnosticLine(diagnostic))
				}
			}
			return exitDiagnostics, nil
		}
	}

	// Reflection workers use the broker's complete isolated check when a trusted
	// endpoint is provisioned. Missing endpoints never silently claim a pass.
	if directory := getenv("SDO_MEMORY_CHECK_DIR"); directory != "" && phase == string(validate.ReflectionPhase) {
		report, err := checktransport.Check(ctx, directory, decision)
		if err != nil {
			return exitInfra, err
		}
		if *asJSON {
			if err := writeJSON(stdout, stampCheck(ctx, report, absolute)); err != nil {
				return exitInfra, err
			}
		} else {
			for _, d := range report.GetDiagnostics() {
				fmt.Fprintln(stdout, d.GetRule()+": "+d.GetMessage())
			}
		}
		if len(report.GetDiagnostics()) != 0 {
			return exitDiagnostics, nil
		}
		return exitClean, nil
	}

	// Mirror the broker: authored memory whitespace is normalized in place.
	if base != "" {
		paths, err := validate.ChangedPaths(ctx, absolute, base)
		if err != nil {
			return exitInfra, err
		}
		if _, err := validate.NormalizeAuthoredWhitespace(absolute, paths); err != nil {
			return exitInfra, err
		}
		if _, err := validate.NormalizeAuthoredPlaybooks(absolute, paths, getenv(memoryIncidentEnv)); err != nil {
			return exitInfra, err
		}
		if _, err := normalizeCorpusForReplay(absolute, paths, replay); err != nil {
			return exitInfra, err
		}
	}
	var replayNotes []sdktest.MitigationReplayResult
	var coverageGaps []validate.Diagnostic
	var ceiling sdk.ObservationScope
	appNamespace := ""
	if publication != nil {
		ceiling = publication.ObservationCeiling
		appNamespace = publication.ApplicationNamespace
	}
	telemetryPolicy, err := memoryTelemetryPolicy(getenv, appNamespace)
	if err != nil {
		return exitInfra, err
	}
	diagnostics, err := validate.Check(ctx, validate.Request{
		Telemetry: telemetryPolicy, TelemetryRegistry: telemetryRegistry(),
		Replay: replay, CodePath: memoryValidationCodePath(getenv), PlanCatalogs: planCatalogs(), Renderers: renderers.Catalog(),
		ObservationCeiling: ceiling, ApplicationNamespace: appNamespace,
		MitigationReplayNotes: &replayNotes, CoverageGaps: &coverageGaps,
		Root: absolute, Base: base, CaptureDirectory: getenv("SDO_CAPTURED_CORPUS_DIR"), IncidentID: getenv(memoryIncidentEnv), Actor: validate.Actor(actor), Phase: validate.Phase(phase), Publication: publication, Decision: decision,
		OperatorRoot: operatorRootDefault(getenv), HealthyBaseline: getenv("SDO_HEALTHY_BASELINE"),
		RepairVerified: reflectionRepairVerifier(getenv),
	}, validate.CompileCandidate)
	if err != nil {
		return exitInfra, err
	}
	if *asJSON {
		report := &contracts.MemoryCheckReport{MitigationReplayNotes: validate.ProtoMitigationReplayNotes(replayNotes), Diagnostics: validate.ProtoDiagnostics(diagnostics), CoverageGaps: validate.ProtoDiagnostics(coverageGaps), Root: absolute, Actor: actor, Phase: phase, Base: base}
		stampCheck(ctx, report, absolute)
		if err := writeJSON(stdout, report); err != nil {
			return exitInfra, err
		}
	} else {
		for _, diagnostic := range diagnostics {
			fmt.Fprintln(stdout, diagnosticLine(diagnostic))
		}
		for _, gap := range coverageGaps {
			fmt.Fprintln(stdout, "coverage_gap "+diagnosticLine(gap))
		}
		for _, note := range replayNotes {
			fmt.Fprintf(stdout, "program=%s case=%s mitigation_replay=%s%s\n", note.ProgramID, note.CaseID, note.Status, applyTimes(note.Effects))
		}
	}
	if len(diagnostics) > 0 {
		return exitDiagnostics, nil
	}
	return exitClean, nil
}

// reflectionRepairVerifier is the controller's closure fact for this
// reflection launch (SDO_REPAIR_VERIFIED), so the worker's check agrees with the
// broker's publication gate. Unset keeps the check's default.
func reflectionRepairVerifier(getenv func(string) string) func(*contracts.OutcomeRecord) bool {
	verified, err := strconv.ParseBool(getenv(memoryRepairVerifiedEnv))
	if err != nil {
		return nil
	}
	return func(*contracts.OutcomeRecord) bool { return verified }
}

func operatorRootDefault(getenv func(string) string) string {
	if root := getenv(memoryOperatorEnv); root != "" {
		return root
	}
	return "/opt/sdo/sdo/operator"
}

// diagnosticLine formats "path:line: rule: message (hint)", omitting the parts
// a diagnostic does not have.
func diagnosticLine(d validate.Diagnostic) string {
	var line strings.Builder
	if d.Path != "" {
		line.WriteString(d.Path)
		if d.Line > 0 {
			fmt.Fprintf(&line, ":%d", d.Line)
		}
		line.WriteString(": ")
	}
	fmt.Fprintf(&line, "%s: %s", d.Rule, d.Message)
	if d.Hint != "" {
		fmt.Fprintf(&line, " (%s)", d.Hint)
	}
	return line.String()
}

var listKinds = []string{"goal", "architecture", "playbook", "script", "detector", "program"}

func memoryList(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("memory ls", flag.ContinueOnError)
	root := repoFlag(flags, "repository checkout (default: the Git checkout containing the current directory)")
	kind := flags.String("kind", "", "only list this kind: "+strings.Join(listKinds, ", "))
	asJSON := flags.Bool("json", false, "print a MemoryListing as ProtoJSON")
	positional, err := parseFlags(flags, args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return fmt.Errorf("ls takes no arguments, got %q", positional)
	}
	if *kind != "" && !containsString(listKinds, *kind) {
		return fmt.Errorf("unknown kind %q (%s)", *kind, strings.Join(listKinds, ", "))
	}
	absolute, err := checkoutRoot(*root)
	if err != nil {
		return err
	}
	tree, err := layout.ReadTree(absolute)
	if err != nil {
		return err
	}
	listing := &contracts.MemoryListing{Artifacts: []*contracts.MemoryArtifact{}}
	add := func(kindName, id, path, class string) {
		if *kind == "" || *kind == kindName {
			listing.Artifacts = append(listing.Artifacts, &contracts.MemoryArtifact{Kind: kindName, Id: id, Path: path, DetectorClass: class})
		}
	}
	if tree.Goal != nil {
		add("goal", "", layout.GoalFile, "")
	}
	if tree.Architecture != nil {
		add("architecture", "", layout.ArchitectureFile, "")
	}
	for _, detector := range tree.Detectors {
		add("detector", detector.Manifest.ID, layout.DetectorManifestPath(detector.Class, detector.Manifest.ID), string(detector.Class))
	}
	for _, playbook := range tree.Playbooks {
		readme, err := layout.PlaybookPath(playbook.ID)
		if err != nil {
			return err
		}
		add("playbook", playbook.ID, readme, "")
		if len(playbook.Programs) > 0 {
			add("program", playbook.ID, layout.PlaybookDir(playbook.ID), "")
		}
		for _, script := range playbook.Scripts {
			add("script", playbook.ID+"/"+script.Name, layout.PlaybookScriptPath(playbook.ID, script.Name), "")
		}
	}
	if *asJSON {
		return writeJSON(stdout, listing)
	}
	for _, artifact := range listing.Artifacts {
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", artifact.Kind, artifact.Id, artifact.Path)
	}
	return nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func memoryOutcomes(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("memory outcomes", flag.ContinueOnError)
	root := repoFlag(flags, "repository checkout (default: the Git checkout containing the current directory)")
	asJSON := flags.Bool("json", false, "print MemoryOutcomes as ProtoJSON")
	positional, err := parseFlags(flags, args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return fmt.Errorf("outcomes takes no arguments, got %q", positional)
	}
	absolute, err := checkoutRoot(*root)
	if err != nil {
		return err
	}
	reader := memory.OpenReader(absolute)
	stored, skipped, err := memory.ListOutcomes(ctx, reader, "memory outcomes")
	if err != nil {
		return err
	}
	outcomes := &contracts.MemoryOutcomes{Outcomes: []*contracts.OutcomeRecord{}}
	for _, outcome := range stored {
		outcomes.Outcomes = append(outcomes.Outcomes, outcome.Record)
	}
	if *asJSON {
		return writeJSON(stdout, outcomes)
	}
	for _, record := range outcomes.Outcomes {
		fmt.Fprintf(stdout, "%s\t%s\n", record.GetIncidentId(), record.GetClassification())
	}
	for _, note := range skipped {
		fmt.Fprintf(stdout, "unreadable\t%s\t%s\n", note.Name, note.Reason)
	}
	return nil
}

func memoryValidationCodePath(getenv func(string) string) string {
	mode := getenv("SDO_MEMORY_VALIDATION")
	if mode == "" {
		return getenv("SDO_CODE_PATH")
	}
	if mode == "hygiene" {
		return "shell"
	}
	return mode
}

func normalizeCorpusForReplay(root string, paths []string, replay string) ([]string, error) {
	if replay == "off" {
		return nil, nil
	}
	return validate.NormalizeCapturedCorpus(root, paths)
}

// ownIncidentLines is the playbook's own-incident replay verdict as "memory test" prints it: one line for a
// non-blocking verdict (match or unverified, which the check records as a coverage gap) and one per blocking
// diagnostic (a definite failure). Nothing for a playbook that is not new in this change.
func ownIncidentLines(report *contracts.MemoryCheckReport, id string) []string {
	path := layout.PlaybookDir(id)
	var lines []string
	for _, gap := range report.GetCoverageGaps() {
		if gap.GetPath() != path {
			continue
		}
		switch gap.GetRule() {
		case validate.RuleOwnIncidentReplay:
			lines = append(lines, "  diagnose on incident: "+gap.GetMessage())
		case validate.RuleMatchesRecovered:
			lines = append(lines, "  "+gap.GetMessage())
		}
	}
	for _, diagnostic := range report.GetDiagnostics() {
		if diagnostic.GetRule() == validate.RuleOwnIncidentReplay && diagnostic.GetPath() == path {
			lines = append(lines, "  diagnose on incident: "+diagnostic.GetMessage()+" (blocks publication)")
		}
	}
	return lines
}

// replayCaseLine is one captured case's replay verdict, plus how long each of its actions took when
// it was recorded, so the author sees a Mitigate that is slow while users fail.
func replayCaseLine(note *contracts.MitigationReplayNote) string {
	return fmt.Sprintf("  case %s: mitigation replay %s", note.GetCaseId(), strings.ToLower(strings.TrimPrefix(note.GetStatus().String(), "STATUS_"))) + applyTimes(note.GetEffects())
}

// applyTimes renders the recorded apply time of each action as "; action N apply S.Ss".
func applyTimes(effects []string) string {
	line := ""
	for _, effect := range effects {
		rest, ok := strings.CutPrefix(effect, sdktest.ApplyTimeEffectPrefix)
		if !ok {
			continue
		}
		action, millis, ok := strings.Cut(rest, ":")
		ms, err := strconv.ParseInt(millis, 10, 64)
		if !ok || err != nil {
			continue
		}
		line += fmt.Sprintf("; action %s apply %.1fs", action, float64(ms)/1000)
	}
	return line
}

// memoryTest is "memory check" read for one playbook: its replay verdicts per captured case and whether anything blocks
// publication. It runs the same check, so it cannot disagree with the broker's, and prints at most a few short lines.
func memoryTest(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) (int, error) {
	flags := flag.NewFlagSet("memory test", flag.ContinueOnError)
	replayFlag := flags.String("replay", getenv(settings.ReplayEnvironment), "replay policy: on or off")
	root := repoFlag(flags, "repository checkout to validate (default: the Git checkout containing the current directory)")
	positional, err := parseFlags(flags, args)
	if err != nil {
		return exitInfra, err
	}
	if len(positional) != 1 || !layout.ValidPlaybookID(positional[0]) {
		return exitInfra, fmt.Errorf("test takes one playbook ID, got %q", positional)
	}
	id := positional[0]
	var report bytes.Buffer
	code, err := memoryCheck(ctx, []string{"--json", "--repo", *root, "--replay", *replayFlag}, getenv, &report)
	if err != nil {
		return code, err
	}
	checked := &contracts.MemoryCheckReport{}
	if err := protojson.Unmarshal(report.Bytes(), checked); err != nil {
		return exitInfra, fmt.Errorf("read memory check report: %w", err)
	}
	fmt.Fprintf(stdout, "playbook %s\n", id)
	fmt.Fprintf(stdout, "  checked %s\n", checkedLabel(checked))
	for _, line := range ownIncidentLines(checked, id) {
		fmt.Fprintln(stdout, line)
	}
	replayed := 0
	for _, note := range checked.GetMitigationReplayNotes() {
		if note.GetProgramId() == id {
			replayed++
			fmt.Fprintln(stdout, replayCaseLine(note))
		}
	}
	if replayed == 0 {
		fmt.Fprintln(stdout, "  no captured case replays this playbook yet")
	}
	if blocking := checked.GetDiagnostics(); len(blocking) > 0 {
		fmt.Fprintf(stdout, "  blocking: %d problem(s); run memory check for the list\n", len(blocking))
		return exitDiagnostics, nil
	}
	fmt.Fprintln(stdout, "  blocking: none")
	return exitClean, nil
}
