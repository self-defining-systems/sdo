package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	kclock "k8s.io/utils/clock"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"sdo.dev/operator/broker"
	"sdo.dev/operator/builder"
	"sdo.dev/operator/contracts/wire"
	"sdo.dev/operator/install"
	"sdo.dev/operator/runtime/internal/lifecycleio"
	"sdo.dev/operator/sdk/inputs"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"google.golang.org/protobuf/proto"
	"sdo.dev/operator/contracts/settings"

	"k8s.io/apimachinery/pkg/types"

	"sdo.dev/operator/apihistory"
	contractsv1alpha1 "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/core"
	"sdo.dev/operator/evaluation"
	"sdo.dev/operator/journeycheck"
	"sdo.dev/operator/memory"
	"sdo.dev/operator/memory/appmap"
	"sdo.dev/operator/memory/observation"
	"sdo.dev/operator/memoryhost"
	"sdo.dev/operator/memoryhost/hostio"
	"sdo.dev/operator/notify"
	"sdo.dev/operator/onboarding"
	"sdo.dev/operator/render"
	"sdo.dev/operator/rendered"
	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/appstate"
	"sdo.dev/operator/sdk/program"
	"sdo.dev/operator/sdk/sdktest"
	"sdo.dev/operator/sdk/servicehealth"
	"sdo.dev/operator/sdk/traffic"
	"sdo.dev/operator/sdk/vantage"
	"sdo.dev/operator/shellpath"
	"sdo.dev/operator/telemetry"
	"sdo.dev/operator/toolchain"
	"sdo.dev/operator/worker_registry"
)

type RuntimeOptions struct {
	// Clock controls driver timers and observer timestamps; nil uses production time.
	Clock             kclock.WithTickerAndDelayedExecution
	ShellReportReader shellpath.Reader

	GenericCapture *core.GenericCapture
	Programs       program.ProgramRegistry
	Args           []string
	Stdout         io.Writer
	Stderr         io.Writer
	Provider       SnapshotProvider
	// Client, when set, replaces the kubeconfig clients of the long-running
	// controller (observation, state, dispatch, and leader election), so the
	// production wiring can run against a fake API server.
	Client kubernetes.Interface
	// Traffic injects synthetic transport for embedded tests. Installed controllers use Manager.
	Traffic ProberAPI
	// MetadataClient replaces the Secret metadata transport in embedded runs.
	// When Client is supplied without it, Secrets remain unobserved.
	MetadataClient rest.Interface
	// PlanExecConfig reuses controller credentials for ordinary pod exec.
	PlanExecConfig *rest.Config
	// StateBaselineStartTimeout bounds the state tracker's RBAC probes and
	// initial sync; zero means defaultStateBaselineStartTimeout.
	StateBaselineStartTimeout time.Duration
	// NativeBroker supplies the Go-owned closure path in tests and embedded runs.
	NativeBroker *NativeIncidentBroker
	// InformerSync paces informer sync retries; the zero value selects the defaults.
	InformerSync InformerSyncPolicy
	// Dispatcher, when set, replaces the Kubernetes Job dispatcher so tests
	// can observe what the controller dispatches without a worker cluster.
	Dispatcher Dispatcher
	// Wired, when set, receives the controller once it is fully wired and before
	// its loop starts, so an embedded simulation can attach sinks and reconfigure
	// memory. Production never sets it.
	Wired func(*Controller)
	// AcceptedScope replaces the read of the observation scope and commit from
	// the accepted repository (a git process); nil reads it with git.
	AcceptedScope func(ctx context.Context, root string) (sdk.ObservationScope, string, error)
	// PlanGit replaces the git process edge of the accepted-manifest source.
	PlanGit func(ctx context.Context, root string, args ...string) ([]byte, error)
	// InformerResync schedules informer resyncs. Zero disables them; a
	// simulation on virtual time sets a positive interval so reflector timers
	// stay inside its bubble.
	InformerResync time.Duration
	// Renderers is the deployment-renderer catalog the controller reads
	// desired state through. Nil means no renderers are wired.
	Renderers *render.Catalog
	// Telemetry is the application-telemetry adapter registry metric sources
	// open through. Nil means no adapters are wired, so any bound source is refused.
	Telemetry *telemetry.Registry
	// RepairDeployer builds the trusted deployment of a responder's accepted
	// source repair for a typed launch. Nil is refused for launches that need
	// one (not frozen memory, not shell detectors).
	RepairDeployer RepairDeployerFactory
	// Settings is the operator configuration of an embedded run without a typed
	// launch; nil runs settings.Default(). A typed launch reads its own
	// (ControllerConfig.settings_path) and refuses this one.
	Settings *settings.Config
	// LeaseDuration shortens leader election in embedded runs that restart the
	// controller; zero is the production lease.
	LeaseDuration time.Duration
	// Notifiers builds the incident notification routes (webhook, Kubernetes
	// Events) from the notify section. The composition root supplies it so
	// the runtime links no transport; nil sends no notification.
	Notifiers notify.Factory
}

// Controller-internal constants: none is operator configuration.
const (
	controllerLeaseName     = "sdo-controller"
	defaultLeaseDuration    = 60 * time.Second
	maintenancePollInterval = time.Second
	resumeSyncTimeout       = time.Minute
	syntheticTrafficWarmup  = 5 * time.Second
)

const defaultStateBaselineStartTimeout = 30 * time.Second

// Run launches the stable controller; accepted code executes in the memory host.
// renderers is the deployment-renderer catalog and registry the application-
// telemetry adapter registry; nil wires none. repairs is the source repair
// deployment factory and notifiers the incident notification factory the
// composition root supplies.
func Run(renderers *render.Catalog, registry *telemetry.Registry, repairs RepairDeployerFactory, notifiers notify.Factory) {
	broker.RunValidationChild(registry)
	ctx, stop := terminationContext(context.Background())
	err := RunWithOptions(ctx, nil, RuntimeOptions{Renderers: renderers, Telemetry: registry, RepairDeployer: repairs, Notifiers: notifiers})
	code := runExitCode(ctx, err)
	stop()
	if code == ExitTerminated {
		os.Exit(code)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		if errors.Is(err, memory.ErrHealthRefreshRequired) {
			os.Exit(memory.HealthRefreshExitCode)
		}
		os.Exit(code)
	}
}

// ExitTerminated is the exit status of a controller stopped by SIGTERM
// (128+15): the pod ends Failed, so the Job's pod failure policy and backoff
// treat the stop like any lost pod and the installer does not read it as a
// finished bounded run. A run that ended by itself (--duration,
// --exit-after-closure) exits 0.
const ExitTerminated = 143

// runExitCode is the status for a RunWithOptions result. ctx is the
// termination context: it is done only when a signal asked the process to stop.
func runExitCode(ctx context.Context, err error) int {
	if ctx.Err() != nil && (err == nil || errors.Is(err, context.Canceled)) {
		return ExitTerminated
	}
	if err != nil {
		return 1
	}
	return 0
}

// terminationContext is the controller process's lifetime: SIGTERM (pod
// deletion, Job suspend) cancels it, RunWithOptions stops its work and its
// deferred Release clears the leader Lease before the process exits.
func terminationContext(parent context.Context) (context.Context, context.CancelFunc) {
	return lifecycleio.TerminationContext(parent)
}

func RunWithOptions(ctx context.Context, detectors []sdk.Detector, options RuntimeOptions) (runErr error) {
	clock := options.Clock
	if clock == nil {
		clock = lifecycleio.Clock()
	}
	// The typed launch path fills options.Client itself; that is still a
	// production client and must receive the metadata transport below.
	clientInjected := options.Client != nil
	args := options.Args
	if args == nil {
		args = os.Args[1:]
	}
	stdout := options.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := options.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	var launchConfig *contractsv1alpha1.ControllerConfig
	policy := settings.Default()
	if options.Settings != nil {
		policy = *options.Settings
	}
	if len(args) > 0 && args[0] == LaunchConfigFlag {
		// Launch from one typed ControllerConfig the launcher mounted, instead
		// of a hand-mirrored flag list. The config expands to this controller's
		// own flags through the single in-tree mapping, so the flag parsing and
		// validation below stay the one source of flag semantics.
		if len(args) < 2 {
			return fmt.Errorf("%s requires a controller config path", LaunchConfigFlag)
		}
		config, err := LoadControllerConfig(args[1])
		if err != nil {
			return err
		}
		launchConfig = config
		if options.NativeBroker != nil {
			return errors.New("native broker was supplied twice")
		}
		if options.Settings != nil {
			return errors.New("operator configuration was supplied twice")
		}
		// Every timing and policy value: the record the parent wrote at its start.
		if policy, err = settings.Read(config.GetSettingsPath()); err != nil {
			return err
		}
		native, client, err := nativeBrokerFromLaunch(ctx, config, policy, options.Client, options.RepairDeployer, options.Telemetry)
		if err != nil {
			return err
		}
		options.NativeBroker, options.Client = native, client
		args = append(controllerConfigToArgs(config), args[2:]...)
	}
	if len(args) > 0 && args[0] == "--evaluate-once" {
		return evaluateOnce(ctx, detectors, args[1:], stdout, stderr, options.Provider, options.Client, options.Traffic, clock, options.Renderers, options.Telemetry)
	}

	flags := flag.NewFlagSet("sdo-controller", flag.ContinueOnError)
	flags.SetOutput(stderr)
	namespace := flags.String("namespace", "", "Kubernetes namespace to observe")
	controlNamespace := flags.String(
		"control-namespace",
		"",
		"namespace holding the controller's Lease, state, maintenance ConfigMap, and responder Jobs; defaults to --namespace",
	)
	appRoot := flags.String("app-root", "", "accepted application repository root")
	application := flags.String("application", "", "application identity; defaults to repository directory name")
	sourceCommit := flags.String("source-commit", "", "source repository commit; defaults to git HEAD")
	deployedCommit := flags.String("deployed-commit", "", "deployed commit; defaults to source commit")
	responderImage := flags.String("responder-image", "", "responder container image for job mode")
	agentRegistrationDirectory := flags.String("agent-registration-directory", "", "directory of strict ProtoJSON agent registrations; defaults to the built-in manifests in the controller image, launched with --responder-image")
	responderAgentID := flags.String("responder-agent-id", "", "registered agent ID for incident response; defaults to the one agent registered for incident requests")
	repositoryPVC := flags.String("repository-pvc", "", "application repository PVC for job mode")
	repositoryMountPath := flags.String("repository-mount-path", "/workspace", "shared repository PVC mount root for job mode")
	repositoryPVCSubPath := flags.String("repository-pvc-subpath", "", "optional shared repository PVC subPath for job mode")
	credentialsSecret := flags.String("responder-credentials-secret", "", "Codex credentials Secret for job mode")
	telemetryPath := flags.String(
		"firing-telemetry-path",
		"",
		"detector firing telemetry JSONL stream; defaults to <repository-mount-path>/.sdo-runtime/telemetry/detector-firings.jsonl "+
			"in job mode and to disabled in local mode; \"off\" disables it",
	)
	lifecyclePath := flags.String(
		"lifecycle-telemetry-path",
		"",
		"incident lifecycle telemetry JSONL stream; defaults to <repository-mount-path>/.sdo-runtime/telemetry/lifecycle-events.jsonl "+
			"in job mode and to disabled in local mode; \"off\" disables it",
	)
	duration := flags.Duration("duration", 0, "bounded controller duration; zero runs until cancellation")
	memoryHostBinary := flags.String("memory-host-binary", "", "validated host binary")
	memoryHostDigest := flags.String("memory-host-digest", "", "validated host digest")
	identity := flags.String("identity", defaultIdentity(), "unique leader-election identity")
	exitAfterClosure := flags.Bool("exit-after-closure", false, "exit after one closure is durably acknowledged")
	maintenanceConfigMap := flags.String(
		"maintenance-configmap", MaintenanceConfigMapName, "maintenance ConfigMap in the control namespace",
	)
	toolchainImage := flags.String("toolchain-image", "", "trusted controller image supplying Go to workers (required in job mode)")
	scriptImage := flags.String("script-image", "", "fixed script-tools image; defaults to the trusted toolchain image")
	telemetryEnvironment := flags.String(
		"telemetry-environment", "",
		"telemetry environment document: the sources the operator provides, their credential directory and the pinning mode",
	)
	if err := flags.Parse(args); err != nil {
		return err
	}

	selection, err := policy.Agent.CodePathSelection()
	if err != nil {
		return err
	}
	selectedPathConfig := codePathConfigFromContract(selection)
	// The composition root: every swappable part the settings select. With
	// the detector source unwired there are no detectors, synthetic traffic
	// or state baseline.
	composition := Compose(policy)
	frozenMemory, forceReflection := composition.FrozenMemory(), policy.Learning.ForceReflection
	syntheticTraffic, stateBaseline := composition.ObservesWorkload(), composition.ObservesWorkload()
	leaseDuration := options.LeaseDuration
	if leaseDuration <= 0 {
		leaseDuration = defaultLeaseDuration
	}
	codePathRegistry := NewCodePathRegistry()
	selectedCodePath, err := codePathRegistry.Resolve(selectedPathConfig)
	if err != nil {
		return err
	}
	if selectedCodePath.Selection.Coverage == "none" {
		options.Programs = nil
	}
	detectors = composition.Detectors(detectors)
	// Every program registry the response uses goes through the playbook catalog, at each place it is built or swapped.
	playbooks := composition.Playbooks
	options.Programs = playbooks.Programs(options.Programs)
	var hostManager *memoryhost.Manager
	// initialTelemetrySources are the launch revision's accepted telemetry
	// bindings as its memory host reported them.
	var initialTelemetrySources []byte
	if launchConfig != nil {
		hostManager = memoryhost.NewManager(30 * time.Second)
		defer hostManager.Close()
		if err := hostManager.Publish(ctx, sdktest.Snapshot{NamespaceName: *namespace}); err != nil {
			return err
		}
		child, err := hostio.Launch(hostio.LaunchConfig{Namespace: *namespace, ProtectedNamespace: hostProtectedNamespace(*controlNamespace, *namespace), DisableSyntheticTraffic: !syntheticTraffic, ProbeIdentitySeed: hostio.ProbeIdentitySeedPath(*repositoryMountPath), Binary: *memoryHostBinary, Digest: *memoryHostDigest, Commit: launchConfig.GetControllerRevision(), MemoryBytes: 512 << 20, Output: stderr})
		if err != nil {
			return err
		}
		defer child.Close()
		readyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		ready, err := child.Ready(readyCtx)
		cancel()
		if err != nil {
			return err
		}
		if ready.GetMemoryCommit() != launchConfig.GetControllerRevision() || ready.GetBinaryDigest() != *memoryHostDigest {
			return errors.New("memory host identity mismatch")
		}
		if err := hostManager.Prepare(ctx, child); err != nil {
			return err
		}
		if err := hostManager.Activate(ctx, child, launchConfig.GetControllerRevision(), *memoryHostDigest); err != nil {
			return err
		}
		remote, err := NewRemoteMemory(ready, hostManager)
		if err != nil {
			return err
		}
		hostio.SetRecovery(hostManager, hostio.LaunchConfig{Namespace: *namespace, ProtectedNamespace: hostProtectedNamespace(*controlNamespace, *namespace), DisableSyntheticTraffic: !syntheticTraffic, ProbeIdentitySeed: hostio.ProbeIdentitySeedPath(*repositoryMountPath), Binary: *memoryHostBinary, Digest: *memoryHostDigest, Commit: launchConfig.GetControllerRevision(), MemoryBytes: 512 << 20, Output: stderr})
		detectors, options.Programs, initialTelemetrySources = composition.Detectors(remote.Detectors), playbooks.Programs(remote.Programs), remote.TelemetrySources
	}
	if frozenMemory && forceReflection {
		return errors.New("frozen memory conflicts with force reflection")
	}
	if options.NativeBroker != nil {
		options.NativeBroker.FrozenMemory = frozenMemory
		if options.NativeBroker.Repository != nil {
			options.NativeBroker.Repository.ProposalCheckoutExclusions = composition.View.CheckoutExclusions()
		}
	}
	if options.NativeBroker != nil && forceReflection {
		options.NativeBroker.ForceReflection = true
	}

	if *controlNamespace == "" {
		*controlNamespace = *namespace
	}
	if !namespacePattern.MatchString(*controlNamespace) {
		return fmt.Errorf("invalid control namespace %q", *controlNamespace)
	}
	if *namespace == "" || *appRoot == "" {
		return fmt.Errorf("namespace and app-root are required")
	}
	jobDispatch := options.Dispatcher == nil
	if jobDispatch {
		if err := toolchain.ValidateImage(*toolchainImage); err != nil {
			return err
		}
	}
	if jobDispatch && (*repositoryPVC == "" || *credentialsSecret == "") {
		return fmt.Errorf("repository-pvc and responder-credentials-secret are required in job mode")
	}
	if jobDispatch && *agentRegistrationDirectory == "" && *responderImage == "" {
		return fmt.Errorf("responder-image is required for the built-in agent registrations")
	}
	if jobDispatch && options.NativeBroker == nil {
		return errors.New("job controller requires the Go incident broker")
	}
	var registeredWorkers *worker_registry.Registry
	if jobDispatch {
		var registryErr error
		if *agentRegistrationDirectory == "" {
			registeredWorkers, registryErr = worker_registry.LoadBuiltIn("", *responderImage)
		} else {
			registeredWorkers, registryErr = worker_registry.LoadDirectory(*agentRegistrationDirectory)
		}
		if registryErr != nil {
			return fmt.Errorf("load agent registry: %w", registryErr)
		}
		if *responderAgentID == "" {
			if *responderAgentID, registryErr = registeredWorkers.AgentFor(&contractsv1alpha1.IncidentRequest{}); registryErr != nil {
				return fmt.Errorf("select responder agent: %w", registryErr)
			}
		}
		incidentTask, registryErr := registeredWorkers.TaskType(*responderAgentID, &contractsv1alpha1.IncidentRequest{})
		if registryErr != nil {
			return fmt.Errorf("select responder agent: %w", registryErr)
		}
		registration, registryErr := registeredWorkers.Resolve(*responderAgentID, incidentTask)
		if registryErr != nil {
			return fmt.Errorf("select responder agent: %w", registryErr)
		}
		if registration.GetKubernetesJob() == nil {
			return fmt.Errorf("responder agent %q must use Kubernetes Job launch", *responderAgentID)
		}
		if *responderImage == "" {
			*responderImage = registration.GetKubernetesJob().GetImage()
		}
	}
	resolvedRoot, err := filepath.Abs(*appRoot)
	if err != nil {
		return fmt.Errorf("resolve app root: %w", err)
	}
	if *application == "" {
		*application = filepath.Base(resolvedRoot)
	}
	resolvedSourceCommit, resolvedDeployedCommit, err := resolveRepositoryCommits(
		resolvedRoot,
		*sourceCommit,
		*deployedCommit,
	)
	if err != nil {
		return err
	}
	shellReader := options.ShellReportReader
	if selectedCodePath.Selection.DetectorSource == "shell" {
		if shellReader == nil {
			shellReader = shellpath.HTTPReader{URL: shellpath.RunnerURL(*controlNamespace)}
		}
		codePathRegistry.detectors["shell"] = ShellDetectorSource{Reader: shellReader}
		selectedCodePath, err = codePathRegistry.Resolve(selectedPathConfig)
		if err != nil {
			return err
		}
	}
	detectors, err = selectedCodePath.Detectors.Detectors(ctx, DetectorSourceRequest{RepositoryRoot: resolvedRoot, Namespace: *namespace, CompiledDetectors: detectors})
	if err != nil {
		return err
	}
	clients, err := newControllerClients(*namespace, options.Client, clientInjected, core.NewKubernetesClient)
	if err != nil {
		return err
	}
	bootstrapProvider, leaseClient, stateClient := clients.snapshot, clients.lease, clients.state
	planExecConfig, genericCapture, err := initializePlanTransports(options, clientInjected, *namespace)
	if err != nil {
		return err
	}
	stateStartTimeout := options.StateBaselineStartTimeout
	if stateStartTimeout <= 0 {
		stateStartTimeout = defaultStateBaselineStartTimeout
	}
	elector := NewLeaseElectorWithClock(leaseClient, *controlNamespace, controllerLeaseName, *identity, leaseDuration, clock)
	// Startup reads retry on transient API errors, as the steady loop does.
	retryStartup := func(call func() error) error {
		return retryTransient(ctx, clock, func(err error) { fmt.Fprintf(stderr, "transient API error at startup, retrying: %v\n", err) }, call)
	}
	for {
		leader, acquireErr := elector.TryAcquireOrRenew(ctx)
		if acquireErr != nil {
			if !transientAPIError(acquireErr) || ctx.Err() != nil {
				return fmt.Errorf("acquire controller leadership: %w", acquireErr)
			}
			fmt.Fprintf(stderr, "transient API error acquiring leadership, retrying: %v\n", acquireErr)
		}
		if leader {
			break
		}
		select {
		case <-ctx.Done():
			return nil
		case <-clock.After(leaseDuration / 3):
		}
	}
	defer func() {
		releaseCtx, cancelRelease := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelRelease()
		if err := elector.Release(releaseCtx); err != nil {
			fmt.Fprintln(stderr, err)
		}
	}()
	renewalCtx, cancelRenewal := context.WithCancel(ctx)
	renewalInterval := leaseDuration / 3
	if renewalInterval <= 0 {
		renewalInterval = time.Second
	}
	if renewalInterval > 5*time.Second {
		renewalInterval = 5 * time.Second
	}
	renewalErrors, renewalDone := maintainLeadership(renewalCtx, elector, renewalInterval, clock)
	// Registered after the Release defer, so it runs first: no renewal is in
	// flight when the Lease is released.
	defer func() {
		cancelRenewal()
		<-renewalDone
	}()
	stateConfigMapName := ""
	if *controlNamespace == *namespace {
		stateConfigMapName = controllerStateConfigMap
	}
	ceiling, err := observation.CeilingFromEnvironment()
	if err != nil {
		return err
	}
	acceptedScope := options.AcceptedScope
	if acceptedScope == nil {
		acceptedScope = observation.Accepted
	}
	scope, scopeCommit, err := acceptedScope(ctx, resolvedRoot)
	if err != nil {
		return err
	}
	if err = scope.Within(ceiling); err != nil {
		return err
	}
	startupObservations := NewStartupObservations()
	kubernetesCache, err := NewKubernetesCache(KubernetesCacheConfig{
		AcceptedScope: func(ctx context.Context) (sdk.ObservationScope, string, error) {
			return acceptedScope(ctx, resolvedRoot)
		}, GenericCapture: genericCapture, Scope: scope, Ceiling: ceiling, Generation: scopeCommit, Namespace: *namespace, Client: bootstrapProvider.Client, StateConfigMapName: stateConfigMapName, TrackDrift: true, SelfHealHold: time.Duration(policy.Detection.SelfHealHold), StartupObservations: startupObservations, Clock: clock.Now, TimerClock: clock, ResyncPeriod: options.InformerResync,
	}, detectors)
	if err != nil {
		return fmt.Errorf("create Kubernetes informer cache: %w", err)
	}
	defer kubernetesCache.Stop()
	trafficWorkloads := TrafficWorkloadNames(detectors)
	proberAPI := options.Traffic
	if hostManager != nil {
		proberAPI = MemoryTraffic{RPC: hostManager}
	}
	var trafficObserver *TrafficObserver
	if syntheticTraffic && hostManager != nil {
		trafficObserver = &TrafficObserver{api: proberAPI, workloads: append([]string(nil), trafficWorkloads...), notify: func() { kubernetesCache.Notify(traffic.Watch) }, interval: DefaultTrafficPollInterval}
	} else if syntheticTraffic {
		trafficObserver = NewTrafficObserver(proberAPI, trafficWorkloads, func() { kubernetesCache.Notify(traffic.Watch) }, 0)
	}
	if trafficObserver != nil {
		trafficObserver.Clock = clock
	}
	// Service reachability is a routing probe, not a synthetic workload, so
	// it runs whenever a prober exists and a detector consumes it.
	var reachabilityObserver *ServiceReachabilityObserver
	if proberAPI != nil {
		dialer, ok := proberAPI.(ReachabilityDialer)
		if !ok {
			return errors.New("traffic transport lacks host reachability RPC")
		}
		reachabilityObserver = NewServiceReachabilityObserver(ServiceReachabilityConfig{Clock: clock,
			Prober: dialer, Snapshots: kubernetesCache,
			Identity: servicehealth.ProberIdentity{Namespace: *controlNamespace, Labels: map[string]string{"app.kubernetes.io/name": "sdo-controller"}},
			Notify:   func() { kubernetesCache.Notify(servicehealth.ReachabilityWatch) },
		})
		defer reachabilityObserver.Stop()
	}

	var snapshotProvider SnapshotProvider = kubernetesCache
	// Each cluster's reachability baseline is controller state below the
	// lane-private repository mount, never shared accepted memory.
	var reachabilityReference *ReachabilityReference
	if trafficObserver != nil || reachabilityObserver != nil {
		reachabilityReference, err = loadReachabilityBaseline(ctx, *repositoryMountPath, resolvedRoot, resolvedSourceCommit, func(err error) { fmt.Fprintln(stderr, err) })
		if err != nil {
			return err
		}
		snapshotProvider = TrafficSnapshotProvider{Base: kubernetesCache, Observer: trafficObserver, Reachability: reachabilityObserver, Reference: reachabilityReference}
	}
	if trafficObserver != nil {
		defer trafficObserver.Stop()
	}
	telemetrySources, err := loadTelemetrySources(options.Telemetry, *telemetryEnvironment)
	if err != nil {
		return err
	}
	protectedNamespace := ""
	if *controlNamespace != *namespace {
		protectedNamespace = *controlNamespace
	}
	podReadBaseline := NewPodReadBaseline(DefaultStateSettle)
	// Restore text is captured with each promoted store baseline and kept
	// beside it in memory.
	storePayloads := &StorePayloads{Run: TypedPlanClient{Client: bootstrapProvider.Client, ExecConfig: planExecConfig, ProtectedNamespace: protectedNamespace}.StoreCommand}
	podReadBaseline.Payloads = storePayloads
	vantageBaseline := NewVantageBaseline(DefaultStateSettle)
	appStateObserver := NewAppStateObserver(NewAppStateStore(DefaultStateSettle), clock, clock.Now)
	observations := detectorObservations{AppState: appStateObserver, Client: bootstrapProvider.Client, Clock: clock.Now, Telemetry: telemetrySources, ExecConfig: planExecConfig, ProtectedNamespace: protectedNamespace, PodReadBaseline: podReadBaseline,
		VantageBaseline: vantageBaseline, VantageImage: lifecycleio.Getenv("SDO_VANTAGE_IMAGE")}
	snapshotProvider, metricsObserver, err := observations.compose(snapshotProvider, detectors, initialTelemetrySources)
	if err != nil {
		return err
	}
	telemetryContext, err := telemetrySources.context(initialTelemetrySources)
	if err != nil {
		return err
	}
	replayMode, err := settings.Replay(policy.Learning.Replay)
	if err != nil {
		return err
	}
	jobEnvironment, err := responderJobEnvironment(launchConfig, policy, options.Telemetry)
	if err != nil {
		return err
	}
	jobEnvironment[settings.ReplayEnvironment] = replayMode
	if codePathCustomized(selectedPathConfig) {
		jobEnvironment["SDO_CODE_PATH"] = selectedCodePath.Selection.Name
		jobEnvironment["SDO_AGENT_GUIDANCE"] = selectedCodePath.Selection.AgentGuidance
		jobEnvironment["SDO_MEMORY_VALIDATION"] = "go"
		if selectedCodePath.Selection.MemoryValidation != "go" {
			jobEnvironment["SDO_MEMORY_VALIDATION"] = "shell"
		}
	}
	if options.NativeBroker != nil {
		options.NativeBroker.CodePath = selectedPathConfig
		options.NativeBroker.ShellReader = shellReader
	}
	maps.Copy(jobEnvironment, composition.AgentStateEnvironment(*controlNamespace))
	agentSeal, err := composition.AgentSeal(*controlNamespace, *namespace)
	if err != nil {
		return err
	}
	if launchConfig != nil {
		if options.NativeBroker != nil {
			options.NativeBroker.Programs = options.Programs
		}
		if err := attachNativeReflector(options.NativeBroker, launchConfig, policy, agentSeal, bootstrapProvider.Client, registeredWorkers, options.Telemetry); err != nil {
			return err
		}
	}
	var stateTracker *StateTracker
	if stateBaseline {
		metadataClient := options.MetadataClient
		if metadataClient == nil && !clientInjected {
			metadataClient, err = core.NewKubernetesMetadataClient()
			if err != nil {
				return fmt.Errorf("create Secret metadata client: %w", err)
			}
		}
		stateTracker = NewStateTracker(StateTrackerConfig{Scope: scope, Ceiling: ceiling, Client: bootstrapProvider.Client, MetadataClient: metadataClient, Namespace: *namespace, Settle: DefaultStateSettle, ResyncPeriod: options.InformerResync})
		kubernetesCache.scopedTracker = stateTracker
		defer stateTracker.Stop()
	}
	deploymentSource, err := acceptedDeploymentSource(resolvedRoot)
	if err != nil {
		return err
	}
	// Desired state includes the accepted deployment's image pins, read from
	// the broker's evidence ledger (not a flag): the workloads run the digest
	// the deployer applied, so the source tag alone would read as drift.
	planSource := GitPlanSource{Repository: resolvedRoot, Deployment: deploymentSource, Catalog: options.Renderers, Git: options.PlanGit, Pins: acceptedImagePins(options.NativeBroker), Target: deploymentTarget(options.NativeBroker)}.WithCache()
	primitiveProber, _ := proberAPI.(PrimitiveProber)
	var memoryCatalogMu sync.RWMutex
	removalClient, err := newUnexplainedRemovalClient(planExecConfig, genericCapture, *controlNamespace)
	if err != nil {
		return err
	}
	scriptJobImage := *scriptImage
	if scriptJobImage == "" {
		scriptJobImage = *toolchainImage
	}
	if scriptJobImage == "" {
		scriptJobImage = *responderImage
	}
	if !clientInjected && *scriptImage != "" {
		go prewarmScriptImage(ctx, bootstrapProvider.Client, *controlNamespace, lifecycleio.Getenv("SDO_CONTROLLER_NODE"), *scriptImage, slog.Default())
	}
	var controller *Controller
	dispatcher := options.Dispatcher
	if dispatcher == nil {
		if !clientInjected {
			if err := toolchain.Seed(ctx, *repositoryMountPath, *toolchainImage); err != nil {
				return fmt.Errorf("prepare responder toolchain before dispatch: %w", err)
			}
		}
		var catalog memory.CatalogReader
		if options.NativeBroker != nil {
			catalog = memory.OpenCatalogReader(resolvedRoot)
			if selectedCodePath.Selection.DetectorSource == "shell" {
				catalog = memory.OpenShellCatalogReader(resolvedRoot)
			}
		}
		apiProxyImage := *responderImage
		if launchConfig != nil {
			apiProxyImage = launchConfig.GetToolchainImage()
		}
		// buildLoop is a responder loop for request; LoopFactory also makes it the controller's live one.
		buildLoop := func(request IncidentRequest) *ResponderLoop {
			memoryCatalogMu.RLock()
			defer memoryCatalogMu.RUnlock()
			agentSees := newAgentDetectors(composition.Playbooks, detectors)
			loop, err := composition.ResponderLoop(request, options.Programs, snapshotProvider, detectors, PlanExecutor{
				Client: GenericPlanClient{TypedPlanClient: TypedPlanClient{Client: bootstrapProvider.Client, ExecConfig: planExecConfig, ProtectedNamespace: protectedNamespace, ScriptImage: scriptJobImage, ScriptNamespace: *controlNamespace, ScriptNode: lifecycleio.Getenv("SDO_CONTROLLER_NODE"), ScriptRepositoryMount: *repositoryMountPath, ScriptRepositoryPVC: *repositoryPVC, ScriptRepositorySubPath: *repositoryPVCSubPath}, Objects: genericCapture}, Source: planSource,

				Now: clock.Now, Sleep: func(ctx context.Context, delay time.Duration) error { return waitOnClock(ctx, clock, delay) }, Rollouts: KubernetesPlanRollouts{Client: bootstrapProvider.Client, Clock: clock}, Verifier: PlanHealthVerifier{Detectors: detectors, Provider: snapshotProvider, Timeout: time.Duration(policy.Response.VerificationTimeout), PollInterval: time.Second}, Observer: kubernetesCache,
			}, policy.Response.MaxLoops, ResponderLoopOptions{})
			if err != nil {
				panic(err)
			}
			if len(TrafficWorkloadNames(detectors)) > 0 {
				loop.Traffic = proberAPI
			}
			loop.WorkingProgramRoot, loop.AcceptedRepository = request.RepositoryWorktree, resolvedRoot
			// Backups live on the repository volume beside the other
			// controller state, outside the published .sdo/ tree.
			loop.Executor.Stores = &StoreAccess{Read: loop.gitRead(), Repository: resolvedRoot, Snapshot: snapshotProvider, Backups: FileBackupStore{Root: filepath.Join(*repositoryMountPath, ".sdo-runtime", "backups")}, Payloads: storePayloads}
			if policy.Response.Menu {
				loop.MenuConfig = productionResponderMenu()
				loop.MenuConfig.Unexplained = func(ctx context.Context) (UnexplainedRemovalAssessment, error) {
					if controller == nil {
						return UnexplainedRemovalAssessment{}, fmt.Errorf("controller is unavailable")
					}
					assessment, err := controller.unexplainedRemovalAssessment(request.IncidentID, *controlNamespace)
					if err != nil {
						return assessment, err
					}
					if removalClient == nil {
						for _, removal := range assessment.Removals {
							assessment.Blockers = append(assessment.Blockers, UnexplainedRemovalBlocker{FindingFingerprint: removal.FindingFingerprint, Ref: removal.Ref, Reason: RemovalUnavailable})
						}
						assessment.Removals = nil
					}
					return assessment, nil
				}
				loop.MenuConfig.RemoveUnexplained = func(ctx context.Context, selected UnexplainedRemoval, client PlanLifecycleClient, ref sdk.ObjectRef, uid types.UID, rv string) error {
					if removalClient == nil {
						return fmt.Errorf("removal-only client is unavailable")
					}
					return controller.removeUnexplained(ctx, request.IncidentID, *controlNamespace, selected, removalClient, ref, uid, rv)
				}
			}
			loop.VerifyClosure = func(ctx context.Context) ToolResponse {
				if controller == nil {
					return ToolResponse{Command: "verify", Error: "controller verification is unavailable"}
				}
				return controller.cachedResponderVerification(ctx, request.IncidentID, 0)
			}
			loop.WaitClosure = func(ctx context.Context, wait time.Duration) ToolResponse {
				return controller.cachedResponderVerification(ctx, request.IncidentID, wait)
			}
			loop.IncidentStatus = func() *apihistory.IncidentVerified { return controller.incidentVerificationWarning(request.IncidentID) }
			loop.RecoveryWaiting = func() string { return controller.recoveryWaitingLine(request.IncidentID) }
			loop.AlertProgress = func() bool { return controller.alertSetProgressed(request.IncidentID) }
			loop.Finish = func(finish FinishRequest) FinishAnswer { return controller.answerFinish(request.IncidentID, finish) }
			if options.NativeBroker != nil {
				gate, err := controller.incidentGate(request.IncidentID)
				if err != nil {
					loop.gateError = err
				} else {
					loop.MutationGate = gate
				}
			}
			loop.CachedFindings = func() ToolResponse { return agentSees.tool(controller.cachedFindingView(request.IncidentID)) }
			loop.ExternalReceipts = externalReceiptsSource(policy.Agent.Recording, *repositoryMountPath, request.IncidentID, controller.clock)
			loop.VerifyResult = func(ctx context.Context, result IncidentResult) ToolResponse {
				if controller == nil {
					return ToolResponse{Command: "verify", Error: "controller verification is unavailable"}
				}
				return controller.responderResultVerification(ctx, request.IncidentID, &result)
			}
			loop.CurrentEvidence = func() *IncidentRequest {
				if controller == nil {
					return nil
				}
				controller.mu.Lock()
				defer controller.mu.Unlock()
				return agentSees.evidence(cloneIncidentRequest(controller.currentIncidentRequest))
			}
			loop.DiagnosisDeadline = time.Duration(policy.Response.DiagnosisDeadline)
			if controller != nil {
				loop.IncidentSources = controller.IncidentSources
			}
			loop.Telemetry = func() ApplicationTelemetry {
				telemetryView := ApplicationTelemetry{Metrics: metricsObserver.API()}
				telemetryView.Sources = metricsSources(telemetryView.Metrics)
				if known, ok := telemetryView.Metrics.(interface{ TraceReader() telemetry.TraceReader }); ok {
					telemetryView.Traces = known.TraceReader()
				}
				if client := bootstrapProvider.Client; client != nil {
					telemetryView.PodLogs = func(ctx context.Context, namespace, pod string, options *corev1.PodLogOptions) (io.ReadCloser, error) {
						return client.CoreV1().Pods(namespace).GetLogs(pod, options).Stream(ctx)
					}
				}
				return telemetryView
			}
			loop.BuiltinRestoreAuto = policy.Response.BuiltinRestoreAuto
			if options.NativeBroker != nil {
				if policy.Agent.Recording {
					loop.RecoverySessionRoot = options.NativeBroker.SessionRoot
				}
				if replayMode != "off" {
					loop.CorpusSessionRoot = options.NativeBroker.SessionRoot
				}
			}
			loop.ReadView = func(snapshot sdk.DetectionContext) program.ReadView {
				return LiveReadView{Carrier: inputs.New(snapshot), Context: ctx, Client: clients.incidentRead, DatabaseExecConfig: planExecConfig, ProtectedNamespace: protectedNamespace, Prober: primitiveProber,
					Source: planSource, SourceCommit: request.SourceCommit, RenderCommit: request.renderedRevision(), Baseline: request.StateChanges, BaselineSource: baselineOf(stateTracker)}
			}
			return loop
		}
		if options.NativeBroker != nil {
			options.NativeBroker.LiveCheck = NewLivePlaybookCheck(buildLoop, *namespace, func() bool { return controller != nil && controller.IncidentOpen() })
		}
		dispatcher = KubernetesJobDispatcher{
			AcceptedRepository: resolvedRoot,
			OnUsageProblem:     func(err error) { fmt.Fprintln(stderr, "responder usage dropped:", err) },
			CoverageProvider:   selectedCodePath.Coverage,
			APIProxyImage:      apiProxyImage,
			Recording:          policy.Agent.Recording,
			Investigators:      investigatorRegistry(policy.Response.Investigators, time.Duration(policy.Response.InvestigatorDelay)),
			ToolchainImage:     *toolchainImage,
			Client:             bootstrapProvider.Client, Namespace: *controlNamespace, Registry: registeredWorkers, AgentID: *responderAgentID,
			ServiceAccount: "sdo-responder", RepositoryPVC: *repositoryPVC,
			RepositoryMountPath: *repositoryMountPath, RepositoryPVCSubPath: *repositoryPVCSubPath,
			CredentialsSecret: *credentialsSecret, PollInterval: time.Second,
			Environment: jobEnvironment,
			Catalog:     catalog, Outcomes: memory.OpenReader(resolvedRoot), RequireMemorySnapshot: options.NativeBroker != nil,
			View: composition.View,
			Seal: agentSeal,
			LoopFactory: func(request IncidentRequest) *ResponderLoop {
				loop := buildLoop(request)
				controller.mu.Lock()
				controller.responderLoop = loop
				controller.mu.Unlock()
				return loop
			},
		}
	}
	// A standby pool wraps the Kubernetes Job dispatcher; an injected dispatcher has none.
	jobDispatcher, isJobDispatcher := dispatcher.(KubernetesJobDispatcher)
	if !clientInjected && jobDispatch && isJobDispatcher && policy.Response.Standby && standbyEnabled(jobEnvironment) {
		d := jobDispatcher
		standbyEnvironment := standbyWorkerEnvironment(jobEnvironment)
		pool := worker_registry.NewStandbyPool(worker_registry.KubernetesExecutor{Recording: d.Recording, APIProxyImage: d.APIProxyImage, ToolchainImage: d.ToolchainImage, Client: d.Client, Namespace: d.Namespace, Registry: d.Registry, ServiceAccount: d.ServiceAccount, RepositoryPVC: d.RepositoryPVC, RepositoryMountPath: d.RepositoryMountPath, RepositoryPVCSubPath: d.RepositoryPVCSubPath, CredentialsSecret: d.CredentialsSecret, Environment: standbyEnvironment, CapturedCorpusReadOnly: true, Seal: d.Seal, IsolatedMemory: d.View.isolatesMemory()}, d.AgentID, *application)
		standbyCtx, stopStandby := context.WithCancel(renewalCtx)
		if err := pool.Start(standbyCtx); err != nil {
			stopStandby()
			slog.Warn("responder_standby_unavailable", "error", err)
		} else {
			defer func() { stopStandby(); pool.Wait() }()
			d.Standby = pool
			dispatcher = d
		}
	}

	// Detectors and plan verification read through the same capped runtime view.
	liveView := func(snapshot sdk.DetectionContext) program.ReadView {
		return LiveReadView{Carrier: inputs.New(snapshot), Context: ctx, Client: bootstrapProvider.Client, DatabaseExecConfig: planExecConfig, ProtectedNamespace: protectedNamespace, Prober: primitiveProber, Source: planSource, SourceCommit: resolvedSourceCommit, RenderCommit: resolvedDeployedCommit, MemoryRevision: func() string {
			if controller != nil {
				return controller.CurrentAcceptedCommit()
			}
			return resolvedSourceCommit
		}, RenderRevision: func() string {
			if controller != nil {
				return controller.CurrentRenderedRevision()
			}
			return resolvedDeployedCommit
		}, BaselineSource: baselineOf(stateTracker)}
	}
	snapshotProvider = ReadSnapshotProvider{Base: snapshotProvider, View: liveView}
	start := clock.Now().UTC()
	corpusSessionRoot := ""
	if options.NativeBroker != nil {
		corpusSessionRoot = options.NativeBroker.SessionRoot
	}
	controller, err = NewController(ControllerConfig{Telemetry: telemetryContext, StartupObservations: startupObservations,
		CodePath: selectedPathConfig, CodePathRegistry: codePathRegistry,
		Application: *application, Namespace: *namespace,
		SourceCommit: resolvedSourceCommit, DeployedCommit: resolvedDeployedCommit,
		RepositoryWorktree: resolvedRoot, CorpusSessionRoot: corpusSessionRoot,
		BatchDebounce:        500 * time.Millisecond,
		ConfirmationInterval: time.Second,
		// The submit gate confirms a clearing finding on 3 fresh evaluations
		// over at least 2 s instead of waiting for the detector's interval;
		// closure keeps the health judge's clear persistence.
		GateConfirmation: GateConfirmationPolicy{Evaluations: 3, Window: 2 * time.Second, Interval: time.Second},
	}.WithSettings(policy).WithComposition(composition), detectors, snapshotProvider, dispatcher, start)
	if err != nil {
		return err
	}
	// Registered before the run context's cancel, so it runs after it: the
	// caller may remove the repository mount once this function returns.
	defer controller.Wait()
	// Accepted-map reads (openers, closure verification) share the plan
	// source's git edge.
	controller.gitRead = lifecycleio.GitOutput
	if options.PlanGit != nil {
		controller.gitRead = options.PlanGit
	}
	if composition.DriftDetection() {
		controller.ConfigureDrift(DriftControllerConfig{Inventory: true, Events: kubernetesCache, Source: planSource, Client: bootstrapProvider.Client, BatchWindow: time.Duration(policy.Detection.DriftBatchWindow),
			View: func(snapshot sdk.DetectionContext) program.ReadView {
				if cycle, ok := snapshot.(*CycleReadView); ok {
					return cycle
				}
				return NewCycleReadView(LiveReadView{Carrier: inputs.New(snapshot), Context: ctx, Client: bootstrapProvider.Client, DatabaseExecConfig: planExecConfig, ProtectedNamespace: protectedNamespace, Prober: primitiveProber,
					Source: planSource, SourceCommit: controller.CurrentAcceptedCommit(), RenderCommit: controller.CurrentRenderedRevision(), BaselineSource: baselineOf(stateTracker)})
			},
		})
	}
	// The inbox opens every incident in external mode and is the page in
	// detector mode (page.go); watch-only ignores it.
	controller.ExternalIncidents = func(ctx context.Context) (*ExternalIncident, error) {
		alert, err := lifecycleio.ReadExternalIncident(ctx, bootstrapProvider.Client, *controlNamespace)
		if errors.Is(err, lifecycleio.ErrInvalidAlert) {
			return nil, fmt.Errorf("%w: %w", ErrInvalidExternalIncident, err)
		}
		if err != nil || alert == nil {
			return nil, err
		}
		return &ExternalIncident{ID: alert.Id, Namespace: alert.Namespace, Message: alert.Message}, nil
	}
	if options.NativeBroker != nil {
		controller.incidentGate = func(incidentID string) (*apihistory.MutationGate, error) {
			gate, err := memory.IncidentMutationGate(*repositoryMountPath, incidentID)
			if err == nil {
				gate.ScriptJobStopped = func(name string) bool {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cancel()
					return scriptJobStopped(ctx, bootstrapProvider.Client, *controlNamespace, name)
				}
			}
			return gate, err
		}

		if err := attachNativeBroker(controller, options.NativeBroker); err != nil {
			return err
		}
	} else if jobDispatch {
		return errors.New("job controller requires the Go incident broker")
	}

	var activation *memoryActivation
	if hostManager != nil {
		operatorRoot := builder.DefaultOperatorRoot()
		activation = &memoryActivation{manager: hostManager, active: launchConfig.GetControllerRevision(), results: make(chan memoryCandidate, 1), notify: make(chan struct{}, 1)}
		activation.build = func(buildCtx context.Context, commit string) memoryCandidate {
			started := clock.Now()
			workspace, artifact, err := builder.BuildAcceptedMemoryHost(buildCtx, builder.Config{ApplicationRoot: resolvedRoot, OperatorRoot: operatorRoot}, commit)
			if err != nil {
				return memoryCandidate{commit: commit, err: err}
			}
			child, err := hostio.Launch(hostio.LaunchConfig{Namespace: *namespace, ProtectedNamespace: hostProtectedNamespace(*controlNamespace, *namespace), DisableSyntheticTraffic: !syntheticTraffic, ProbeIdentitySeed: hostio.ProbeIdentitySeedPath(*repositoryMountPath), Binary: artifact.Path, Digest: artifact.Digest, Commit: commit, MemoryBytes: 512 << 20, Output: stderr})
			if err != nil {
				_ = workspace.Close()
				return memoryCandidate{commit: commit, err: err}
			}
			readyCtx, cancelReady := context.WithTimeout(buildCtx, 30*time.Second)
			defer cancelReady()
			if _, err = child.Ready(readyCtx); err != nil {
				_ = child.Close()
				_ = workspace.Close()
				return memoryCandidate{commit: commit, err: err}
			}
			return memoryCandidate{host: child, commit: commit, digest: artifact.Digest, close: func() { _ = workspace.Close() }, binary: artifact.Path, started: started}
		}
		activation.install = func(activateCtx context.Context, candidate memoryCandidate) error {
			fresh, err := kubernetesCache.Snapshot(activateCtx)
			if err != nil {
				return err
			}
			if err = hostManager.Publish(activateCtx, fresh); err != nil {
				return err
			}
			ready, err := candidate.host.Ready(activateCtx)
			if err != nil {
				return err
			}
			remote, err := NewRemoteMemory(ready, hostManager)
			if err != nil {
				return err
			}
			remote.Detectors = composition.Detectors(remote.Detectors)
			if err := core.ValidateDetectors(remote.Detectors); err != nil {
				return err
			}
			var next SnapshotProvider = TrafficSnapshotProvider{Base: kubernetesCache, Observer: trafficObserver, Reachability: reachabilityObserver}
			next, nextMetrics, err := observations.compose(next, remote.Detectors, remote.TelemetrySources)
			if err != nil {
				return err
			}
			if remote.Telemetry, err = observations.Telemetry.context(remote.TelemetrySources); err != nil {
				return err
			}
			// Detectors keep reading through the same capped runtime view after a swap.
			next = ReadSnapshotProvider{Base: next, View: liveView}
			if err = hostManager.Activate(activateCtx, candidate.host, candidate.commit, candidate.digest); err != nil {
				return err
			}
			trafficWorkloads = TrafficWorkloadNames(remote.Detectors)
			if trafficObserver != nil {
				trafficObserver.Reconfigure(trafficWorkloads)
			}
			if err = controller.ReconfigureMemory(remote, next, clock.Now().UTC()); err != nil {
				return err
			}
			memoryCatalogMu.Lock()
			detectors, options.Programs, snapshotProvider, metricsObserver = remote.Detectors, playbooks.Programs(remote.Programs), next, nextMetrics
			memoryCatalogMu.Unlock()
			_ = json.NewEncoder(stdout).Encode(map[string]any{"memory_host_activation": candidate.commit, "binary_digest": candidate.digest, "activation_latency_ms": clock.Now().Sub(candidate.started).Milliseconds(), "controller_revision": launchConfig.GetControllerRevision()})
			hostio.SetRecovery(hostManager, hostio.LaunchConfig{Namespace: *namespace, ProtectedNamespace: hostProtectedNamespace(*controlNamespace, *namespace), DisableSyntheticTraffic: !syntheticTraffic, ProbeIdentitySeed: hostio.ProbeIdentitySeedPath(*repositoryMountPath), Binary: candidate.binary, Digest: candidate.digest, Commit: candidate.commit, MemoryBytes: 512 << 20, Output: stderr})
			return nil
		}
		defer activation.close()
		controller.memoryRefresh = func(refreshCtx context.Context) (bool, error) {
			ready, err := activation.refresh(refreshCtx, controller.CurrentAcceptedCommit())
			if err != nil || !ready {
				return ready, err
			}
			identity, identityErr := hostManager.Identity(refreshCtx)
			if identityErr != nil {
				return false, identityErr
			}
			if identity.GetMemoryCommit() != activation.acceptedCommit() || identity.GetBinaryDigest() != activation.acceptedDigest(*memoryHostDigest) {
				return false, errors.New("active host does not match accepted memory")
			}
			if options.NativeBroker != nil {
				launch := proto.Clone(launchConfig).(*contractsv1alpha1.ControllerConfig)
				launch.ControllerRevision = activation.acceptedCommit()
				launch.ControllerArtifactDigest = activation.acceptedDigest(*memoryHostDigest)
				fingerprint, err := options.NativeBroker.Repository.DiagnosticsFingerprint(refreshCtx, launch.ControllerRevision)
				if err != nil {
					return false, err
				}
				launch.DiagnosticsFingerprint = fingerprint
				if err = completeNativeRolloutHandoffs(refreshCtx, *options.NativeBroker, launch, resolvedRoot); err != nil {
					return false, err
				}
			}
			return true, nil
		}
	}
	controller.invalidateSourceCache = planSource.InvalidateCache
	controller.syncDeploymentReceipt(ctx)
	if stateBaseline {
		controller.Baseline = stateTracker
	}
	if trafficObserver != nil {
		controller.config.StartupWarmupSettled = trafficObserver.WarmupSettled
		trafficObserver.UseUserTests(controller.userTests)
		trafficObserver.UseLatencyBounds(controller.latencyBounds)
	}
	// Promoted store baselines are controller state below the repository
	// mount, so a restart (an accepted upgrade among them) keeps them.
	podReadBaseline.Restore(&StoreBaselineState{Path: StoreBaselineStatePath(*repositoryMountPath)}, func(err error) { fmt.Fprintln(stderr, err) })
	controller.PodReadBaseline = podReadBaseline
	controller.VantageBaseline = vantageBaseline
	controller.AppState = appStateObserver.Store()
	controller.config.AppStateChanges = appStateObserver.Store()
	controller.Helpers = KubernetesHelperCleaner{
		Client: bootstrapProvider.Client, Namespaces: []string{*namespace, *controlNamespace},
	}
	if launchConfig != nil && selectedCodePath.Selection.DetectorSource != "shell" {
		controller.CheckHealth = acceptedHealthGuard(resolvedRoot, launchConfig.GetControllerRevision(), planSource.ShapeOf(*namespace), frozenMemory)
	}
	controller.CanAct = elector.IsLeader
	controller.GuardAction = elector.GuardContext
	stateStore := lifecycleio.NewConfigMapStateStore(stateClient, *controlNamespace, controllerStateConfigMap, filepath.Join(*repositoryMountPath, ".sdo-runtime", "controller-evidence"))
	if err := retryStartup(func() error { return controller.AttachStateStore(ctx, stateStore) }); err != nil {
		return fmt.Errorf("restore controller state: %w", err)
	}
	if err := retryStartup(func() error {
		return controller.AttachInstallStartup(ctx, lifecycleio.NewInstallStartupStore(stateClient, *controlNamespace))
	}); err != nil {
		return fmt.Errorf("load install start-up record: %w", err)
	}
	var journeyCheck JourneyCheck
	if checker, ok := proberAPI.(interface {
		JourneyCheck(context.Context) (journeycheck.Report, error)
	}); ok && syntheticTraffic {
		journeyCheck = checker.JourneyCheck
	}
	if err := retryStartup(func() error {
		return controller.AttachOnboardingSoak(ctx, lifecycleio.NewOnboardingSoakStore(stateClient, *controlNamespace), journeyCheck)
	}); err != nil {
		return fmt.Errorf("load onboarding soak record: %w", err)
	}
	if launchConfig != nil {
		// Host commands (onboarding journeys, onboarding check) provision the
		// probe users with this seed, never a second one.
		if err := retryStartup(func() error {
			return hostio.PublishProbeIdentitySeed(ctx, stateClient, *controlNamespace, hostio.ProbeIdentitySeedPath(*repositoryMountPath))
		}); err != nil {
			return fmt.Errorf("publish probe-identity seed: %w", err)
		}
	}
	var acknowledgement *contractsv1alpha1.NamespaceOnboarding
	err = retryStartup(func() (loadErr error) {
		acknowledgement, loadErr = onboarding.Load(ctx, bootstrapProvider.Client, *controlNamespace, *namespace)
		return loadErr
	})
	if err != nil {
		return err
	}
	if err := controller.SetNamespaceOnboarding(acknowledgement); err != nil {
		return err
	}
	if err := retryStartup(func() error {
		return controller.AttachPendingOnboarding(ctx, bootstrapProvider.Client, *controlNamespace)
	}); err != nil {
		return fmt.Errorf("load namespace onboarding evidence: %w", err)
	}
	snapshotProvider = controller.provider
	if launchConfig != nil {
		controller.discardRestoredHealthObservations(start)
	}
	if err := attachFiringTelemetry(controller, *telemetryPath, jobDispatch, *repositoryMountPath); err != nil {
		fmt.Fprintln(stderr, err)
	}
	if err := attachLifecycleTelemetry(controller, *lifecyclePath, jobDispatch, *repositoryMountPath); err != nil {
		fmt.Fprintln(stderr, err)
	}
	if err := attachNotifications(ctx, controller, options.Notifiers, notify.Target{Settings: policy.Notify, Client: stateClient, ControlNamespace: *controlNamespace}, clock); err != nil {
		fmt.Fprintln(stderr, err)
	}
	if *exitAfterClosure && controller.LastAcknowledgedIncidentID() != "" {
		return nil
	}
	if err := ClosureFailureError(controller); err != nil && *exitAfterClosure {
		return err
	}
	iteration := 0
	encoder := &lockedEncoder{enc: json.NewEncoder(stdout)}
	controller.OnError = func(err error) { fmt.Fprintln(stderr, err) }
	controller.OnClosureFailed = func(failure ClosureFailure) {
		document, err := wire.Canonical(closureFailureContract(&failure))
		if err == nil {
			err = encoder.Encode(map[string]any{"controller_closure_failed": json.RawMessage(document)})
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
		}
	}
	controller.now = clock.Now
	if options.Wired != nil {
		options.Wired(controller)
	}
	controller.OnEvaluation = func(findings []sdk.Finding) {
		if err := encoder.Encode(map[string]any{
			"controller_iteration": iteration,
			"evaluated_detectors":  controller.evaluationDetectorIDs(),
			"returncode":           0,
			"findings":             findings,
		}); err != nil {
			fmt.Fprintln(stderr, err)
		}
		iteration++
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if *duration > 0 {
		cancel()
		runCtx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}
	appStateObserver.Start(runCtx)
	defer appStateObserver.Stop()
	if options.NativeBroker != nil {
		if err := options.NativeBroker.PruneIncidentSessions(clock.Now().UTC()); err != nil {
			fmt.Fprintf(stderr, "prune retained incident sessions: %v\n", err)
		}
		go func() {
			ticker := clock.NewTicker(24 * time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-runCtx.Done():
					return
				case now := <-ticker.C():
					if err := options.NativeBroker.PruneIncidentSessions(now.UTC()); err != nil {
						fmt.Fprintf(stderr, "prune retained incident sessions: %v\n", err)
					}
				}
			}
		}()
	}
	maintenance := MaintenanceWatcher{Clock: clock,
		Client: bootstrapProvider.Client, Namespace: *controlNamespace, Name: *maintenanceConfigMap,
	}
	var desired MaintenanceState
	err = retryStartup(func() (readErr error) {
		desired, readErr = maintenance.Read(runCtx)
		return readErr
	})
	if err != nil {
		return err
	}
	if lifted, ok, liftErr := maintenance.LiftOrphanedRepairPause(runCtx, desired); liftErr != nil {
		fmt.Fprintf(stderr, "maintenance: %v\n", liftErr)
	} else if ok {
		if err := encoder.Encode(map[string]any{"orphaned_repair_pause_lifted": desired.Generation, "maintenance_generation": lifted.Generation}); err != nil {
			fmt.Fprintln(stderr, err)
		}
		desired = lifted
	}
	// applied is the mode the controller currently operates under. It lags
	// desired only while a resume is waiting for a fresh application cache.
	applied := desired
	if err := encoder.Encode(desired.Record()); err != nil {
		fmt.Fprintln(stderr, err)
	}
	if metricsObserver != nil {
		if err := encoder.Encode(map[string]any{"metrics": metricsObserver.Summary()}); err != nil {
			fmt.Fprintln(stderr, err)
		}
	}
	// startTraffic makes sure the prober runs, clears its observations, and
	// begins the warm-up for a first sample of every scenario in the
	// background; it returns without waiting for it.
	startTraffic := func() {
		if hostManager != nil && syntheticTraffic {
			if err := (MemoryTraffic{RPC: hostManager}).Start(runCtx); err != nil {
				fmt.Fprintf(stderr, "memory traffic startup: %v\n", err)
			}
		}
		if trafficObserver == nil {
			if len(trafficWorkloads) > 0 {
				if err := encoder.Encode(map[string]any{
					"synthetic_traffic": "disabled", "synthetic_traffic_workloads": trafficWorkloads,
				}); err != nil {
					fmt.Fprintln(stderr, err)
				}
			}
			return
		}
		started := clock.Now()
		resetErr := trafficObserver.Reset(runCtx)
		trafficObserver.Start(runCtx)
		// One read so the first evaluation sees the prober's windows.
		trafficObserver.Poll(runCtx)
		// The warm-up never holds start-up: the reset path, the main loop and
		// every detector run while the probes qualify. A scenario that has not
		// qualified is a pending probe (traffic detectors report no finding for
		// it) and the start-up period holds its openers until the warm-up
		// concludes. The conclusion is logged when it comes.
		trafficObserver.BeginWarmup(runCtx, syntheticTrafficWarmup, func(warm bool) {
			record := map[string]any{
				"synthetic_traffic": trafficObserver.Summary(), "synthetic_traffic_warm": warm,
				"synthetic_traffic_warmup_ms": clock.Since(started).Milliseconds(),
			}
			if resetErr != nil {
				record["synthetic_traffic_error"] = resetErr.Error()
			}
			if err := encoder.Encode(record); err != nil {
				fmt.Fprintln(stderr, err)
			}
		})
		if err := encoder.Encode(map[string]any{
			"synthetic_traffic": "warming", "synthetic_traffic_startup_ms": clock.Since(started).Milliseconds(),
		}); err != nil {
			fmt.Fprintln(stderr, err)
		}
	}
	stopTraffic := func() {
		if hostManager != nil {
			if err := (MemoryTraffic{RPC: hostManager}).Stop(runCtx); err != nil {
				fmt.Fprintf(stderr, "memory traffic stop: %v\n", err)
			}
		}
		if trafficObserver != nil {
			trafficObserver.Stop()
		}
		if reachabilityObserver != nil {
			reachabilityObserver.Stop()
		}
	}
	// startReachability begins fresh dial rounds; a maintenance window may
	// have redeployed the application, so earlier samples are dropped.
	startReachability := func() {
		if reachabilityObserver == nil {
			return
		}
		reachabilityObserver.Reset()
		reachabilityObserver.Start(runCtx)
		if err := encoder.Encode(map[string]any{"service_reachability": "started"}); err != nil {
			fmt.Fprintln(stderr, err)
		}
	}
	// startState begins observing the application's configuration, in
	// parallel with the traffic warm-up, so the first quiet evaluation
	// becomes its healthy baseline. The returned wait joins it and logs the
	// outcome. It never fails operation: without it incidents simply carry
	// no state changes. A tracker that is already observing, for example
	// through a baseline-preserving pause, is left alone.
	startState := func() (wait func()) {
		if stateTracker == nil || stateTracker.Running() {
			return func() {}
		}
		started := clock.Now()
		done := make(chan error, 1)
		go func() {
			startCtx, cancelStart := context.WithTimeout(runCtx, stateStartTimeout)
			defer cancelStart()
			done <- stateTracker.Start(startCtx)
		}()
		return func() {
			err := <-done
			record := map[string]any{"state_baseline_startup_ms": clock.Since(started).Milliseconds()}
			if err != nil {
				record["state_baseline_error"] = err.Error()
			} else if unobserved := stateTracker.UnobservedKinds(); len(unobserved) > 0 {
				record["state_baseline_unobserved_kinds"] = unobserved
			}
			if err := encoder.Encode(record); err != nil {
				fmt.Fprintln(stderr, err)
			}
		}
	}
	stopState := func() {
		if stateTracker != nil {
			// A redeploy replaces the application's configuration baseline.
			stateTracker.Stop()
			stateTracker.Reset()
		}
	}
	// startupStage logs how long one blocking step of start-up or resume took,
	// so a slow start names its stage.
	startupBegan := clock.Now()
	startupStage := func(name string) (end func()) {
		began := clock.Now()
		return func() {
			if err := encoder.Encode(map[string]any{"startup_stage": name, "ms": clock.Since(began).Milliseconds()}); err != nil {
				fmt.Fprintln(stderr, err)
			}
		}
	}
	syncPolicy := options.InformerSync
	if err := syncPolicy.Validate(); err != nil {
		return err
	}
	syncRetried := func(phase string) func(int, error) {
		return func(attempt int, err error) {
			record := map[string]any{"informer_sync_retry": phase, "attempt": attempt, "error": err.Error()}
			var unsynced *InformerSyncError
			if errors.As(err, &unsynced) {
				record["kinds"] = unsynced.Kinds
			}
			if encodeErr := encoder.Encode(record); encodeErr != nil {
				fmt.Fprintln(stderr, encodeErr)
			}
		}
	}
	// observeApplication is the one path that brings observation of the
	// application up: informers, state baseline, synthetic traffic and
	// reachability. Startup and every resume from a pause go through it, so a
	// component the unpaused start establishes cannot be missed by a
	// controller that began life paused or whose pause kept only part of it
	// running. informersCurrent says the informer stores were kept current
	// through the interval (a generation acknowledgement or a baseline
	// preserving pause), and each component starts only if it is not running.
	observeApplication := func(syncCtx context.Context, informersCurrent bool) error {
		var err error
		endStage := startupStage("informer_sync")
		if informersCurrent {
			err = kubernetesCache.ObserveRunning(runCtx, syncCtx)
		} else {
			err = kubernetesCache.Observe(runCtx, syncCtx)
		}
		endStage()
		if err != nil {
			return err
		}
		waitState := startState()
		endStage = startupStage("traffic_start")
		startTraffic()
		endStage()
		endStage = startupStage("reachability_start")
		startReachability()
		endStage()
		waitState()
		return nil
	}
	// acceptBaseline runs the reachability baseline gate. It never fails the
	// controller: a baseline it cannot measure is an unavailable state that
	// later passes measure again.
	acceptBaseline := func(gate func(context.Context, *Controller, string, string, bool, *ServiceReachabilityObserver, SnapshotProvider, *ReachabilityReference, []sdk.Detector)) {
		if composition.HealthyBaseline() && launchConfig != nil && options.NativeBroker != nil {
			gate(runCtx, controller, resolvedRoot, *repositoryMountPath, policy.Learning.HealthyBaseline, reachabilityObserver, snapshotProvider, reachabilityReference, detectors)
		}
	}
	persistControllerState := func() {
		if err := controller.PersistState(ctx); err != nil {
			fmt.Fprintf(stderr, "persist controller state: %v\n", err)
		}
	}
	if err := controller.requireAdoptedHealth(runCtx); err != nil {
		return err
	}
	if !desired.Paused {
		// A sync that fails is transient and retried until it succeeds; Do
		// returns an error only when the run is ending.
		if err := syncPolicy.Do(runCtx, 0, func(syncCtx context.Context) error {
			return observeApplication(syncCtx, false)
		}, syncRetried("startup")); err != nil {
			return nil
		}
		endStage := startupStage("reachability_baseline")
		acceptBaseline(acceptStartupReachabilityBaseline)
		endStage()
		endStage = startupStage("first_evaluation")
		if err := retryStartup(func() error { return controller.Step(runCtx, clock.Now().UTC(), nil) }); err != nil {
			if runCtx.Err() != nil {
				return nil
			}
			return err
		}
		endStage()
	}
	if err := retryStartup(func() error { return controller.retireExpiredIncident(runCtx, lifecycleio.Now().UTC()) }); err != nil {
		return err
	}
	persistControllerState()
	// A controller launched during a maintenance pause must still complete its rollout handoff: the pause keeps
	// the closure acknowledgment waiting on it, so deferring it until resume restarts the controller in a loop.
	// The handoff verifies the build's provenance against the accepted tree, not an evaluation.
	if options.NativeBroker != nil {
		if err := retryStartup(func() error {
			return completeNativeRolloutHandoffs(ctx, *options.NativeBroker, launchConfig, resolvedRoot)
		}); err != nil {
			return err
		}
	}
	if err := retryStartup(func() error { return executeStartupEffects(runCtx, controller, desired.Paused) }); err != nil {
		if runCtx.Err() != nil {
			return nil
		}
		return err
	}
	maintenanceChanges := maintenance.Watch(runCtx, desired, maintenancePollInterval, controller.OnError)
	resets := install.ResetRequests{Client: bootstrapProvider.Client, Namespace: *controlNamespace}
	resetRequests := watchResets(runCtx, resets, clock, maintenancePollInterval, controller.OnError)
	// Serving: the state baseline, informers and first evaluation are done and
	// the loop below reads reset requests. The traffic warm-up may still run
	// (synthetic_traffic_warmup_ms logs its end).
	if err := encoder.Encode(map[string]any{
		"controller_serving": true, "startup_ms": clock.Since(startupBegan).Milliseconds(),
		"traffic_warmup_settled": trafficObserver == nil || trafficObserver.WarmupSettled(),
	}); err != nil {
		fmt.Fprintln(stderr, err)
	}
	// A pause is a barrier the declaring side waits on: once the loop observes
	// nothing and every in-flight pass drained, the generation it stopped under
	// is acknowledged. A failed acknowledgement is retried while paused.
	pauseAcker := MaintenanceAcker{Client: bootstrapProvider.Client, Namespace: *controlNamespace}
	acknowledgedPause := ""
	acknowledgePause := func() {
		if !applied.Paused || applied.Generation == "" || applied.Generation == acknowledgedPause {
			return
		}
		controller.DrainObservation()
		if err := pauseAcker.Acknowledge(runCtx, applied.Generation); err != nil {
			if runCtx.Err() == nil {
				controller.reportBrokerError("acknowledge maintenance pause", err)
			}
			return
		}
		acknowledgedPause = applied.Generation
	}
	pausePending := func() bool {
		return applied.Paused && applied.Generation != "" && applied.Generation != acknowledgedPause
	}
	acknowledgePause()
	// resume re-establishes observation of the application namespace with a
	// fresh informer generation and evaluates every detector once. The mode
	// record precedes that evaluation so observers can correlate it.
	resume := func() error {
		wasPaused := applied.Paused
		preserved := wasPaused && applied.PreserveBaseline
		// Informers keep running through a generation-only acknowledgement and
		// through a baseline-preserving pause of a process that was already
		// observing; a controller launched inside that pause has none running.
		// An unsynced informer reads as an empty namespace, so the resume waits
		// for the sync and retries it; Do returns an error only when the run is ending.
		if err := syncPolicy.Do(runCtx, resumeSyncTimeout, func(syncCtx context.Context) error {
			if wasPaused {
				return observeApplication(syncCtx, preserved)
			}
			return kubernetesCache.ObserveRunning(runCtx, syncCtx)
		}, syncRetried("resume")); err != nil {
			return nil
		}
		acceptBaseline(acceptStartupReachabilityBaseline)
		kubernetesCache.TakeEvents()
		if wasPaused && !preserved {
			kubernetesCache.TakeObjectChanges()
		}
		applied = desired
		if err := encoder.Encode(applied.Record()); err != nil {
			fmt.Fprintln(stderr, err)
		}
		evaluate := controller.EvaluateAll
		if wasPaused {
			evaluate = controller.ResumeObservation
		}
		if err := evaluate(runCtx, clock.Now().UTC()); err != nil {
			if runCtx.Err() != nil {
				return nil
			}
			return err
		}
		persistControllerState()
		if options.NativeBroker != nil {
			if err := completeNativeRolloutHandoffs(ctx, *options.NativeBroker, launchConfig, resolvedRoot); err != nil {
				return err
			}
		}
		if err := executePendingEffects(runCtx, controller); err != nil {
			if runCtx.Err() != nil {
				return nil
			}
			return err
		}
		return nil
	}
	// survive keeps an API error that clears on its own from ending the
	// controller: the failed pass is retried after a backoff, with every detector
	// due again. Errors a retry cannot fix still leave Run.
	var stepBackoff transientBackoff
	var spin wakeSpinGuard
	var retryAt time.Time
	survive := func(err error) error {
		if err == nil {
			stepBackoff.reset()
			retryAt = time.Time{}
			return nil
		}
		// Leadership that lapsed because a renewal failed is regained by the
		// renewal loop; a Lease another holder took ends the run through
		// renewalErrors.
		if runCtx.Err() != nil || !transientAPIError(err) && !errors.Is(err, ErrLeadershipInactive) {
			return err
		}
		fmt.Fprintf(stderr, "transient API error, retrying: %v\n", err)
		retryAt = clock.Now().Add(stepBackoff.next())
		controller.scheduler.ExpediteAll(retryAt)
		return nil
	}
	afterCompletion := func() error {
		persistControllerState()
		if err := survive(executeStartupEffects(runCtx, controller, applied.Paused)); err != nil && runCtx.Err() == nil {
			return err
		}
		return nil
	}
	for {
		if *exitAfterClosure && controller.LastAcknowledgedIncidentID() != "" {
			return nil
		}
		if runCtx.Err() == nil && controller.takeReadyDispatchWork(clock.Now().UTC()) {
			if err := afterCompletion(); err != nil {
				return err
			}
			continue
		}
		if applied == desired && !applied.Paused {
			acceptBaseline(retryReachabilityBaseline)
		}
		var delay time.Duration
		var wake time.Time
		wakeReason := ""
		switch {
		case applied != desired:
			// A resume is waiting for the application namespace to become observable.
			delay = 2 * time.Second
		case applied.Paused:
			delay = time.Hour
			if wake := controller.PausedWake(); !wake.IsZero() {
				delay = wake.Sub(clock.Now())
			}
			if pausePending() && delay > time.Second {
				delay = time.Second
			}
		default:
			wake, wakeReason = controller.nextWake()
			delay = wake.Sub(clock.Now())
			if retry := reachabilityReference.retryAt(); !retry.IsZero() && retry.Sub(clock.Now()) < delay {
				delay, wake, wakeReason = retry.Sub(clock.Now()), retry, "reachability retry"
			}
		}
		if !retryAt.IsZero() && retryAt.Sub(clock.Now()) < delay {
			delay, wake, wakeReason = retryAt.Sub(clock.Now()), retryAt, "transient error retry"
		}
		if delay < 0 {
			delay = 0
		}
		timer := clock.NewTimer(delay)
		select {
		case <-runCtx.Done():
			stopTimerForRuntimeEvent(runCtx, timer)
			return nil
		case <-memoryActivationNotifications(activation):
			stopTimerForRuntimeEvent(runCtx, timer)
			if err := survive(executePendingEffects(runCtx, controller)); err != nil {
				return err
			}
			persistControllerState()
		case generation, ok := <-resetRequests:
			if stopTimerForRuntimeEvent(runCtx, timer) || !ok {
				return nil
			}
			incidentID, err := controller.ResetIncidents(runCtx, clock.Now().UTC())
			if err != nil {
				controller.reportBrokerError("reset incidents", err)
				continue
			}
			persistControllerState()
			if err := encoder.Encode(map[string]any{"controller_reset": generation, "reset_incident_id": incidentID}); err != nil {
				fmt.Fprintln(stderr, err)
			}
			if err := resets.Acknowledge(runCtx, generation); err != nil {
				controller.reportBrokerError("acknowledge reset", err)
			}
		case change, ok := <-maintenanceChanges:
			if stopTimerForRuntimeEvent(runCtx, timer) || !ok {
				return nil
			}
			desired = change
			if desired.Paused {
				// A redeploying application would fail synthetic requests;
				// resume starts again from empty windows.
				stopTraffic()
				if !desired.PreserveBaseline {
					stopState()
					kubernetesCache.Stop()
					kubernetesCache.TakeEvents()
					kubernetesCache.TakeObjectChanges()
				}
				applied = desired
				if err := encoder.Encode(applied.Record()); err != nil {
					fmt.Fprintln(stderr, err)
				}
				acknowledgePause()
				continue
			}
			if err := survive(resume()); err != nil {
				return err
			}
		case <-kubernetesCache.Notifications():
			if stopTimerForRuntimeEvent(runCtx, timer) {
				return nil
			}
			if applied.Paused {
				kubernetesCache.TakeEvents()
				if !applied.PreserveBaseline {
					kubernetesCache.TakeObjectChanges()
				}
				continue
			}
			events := kubernetesCache.TakeEvents()
			if reachabilityObserver != nil && slices.ContainsFunc(events, func(event sdk.WatchKind) bool { return event.APIVersion == "v1" && event.Kind == "Pod" }) {
				reachabilityObserver.Wake()
			}
			if err := survive(controller.StepEvents(runCtx, clock.Now().UTC(), events)); err != nil {
				if runCtx.Err() != nil {
					return nil
				}
				return err
			}
			persistControllerState()
			if err := survive(executePendingEffects(runCtx, controller)); err != nil {
				if runCtx.Err() != nil {
					return nil
				}
				return err
			}
		case completion := <-controller.results:
			if stopTimerForRuntimeEvent(runCtx, timer) {
				return nil
			}
			controller.handleDispatchCompletion(completion, clock.Now().UTC())
			if err := afterCompletion(); err != nil {
				return err
			}
		case completion := <-controller.workspaceResults:
			if stopTimerForRuntimeEvent(runCtx, timer) {
				return nil
			}
			controller.handleWorkspaceCompletion(completion)
			if err := afterCompletion(); err != nil {
				return err
			}
		case completion := <-controller.closureResults:
			if stopTimerForRuntimeEvent(runCtx, timer) {
				return nil
			}
			controller.handleClosureCompletion(completion)
			persistControllerState()
			if err := ClosureFailureError(controller); err != nil && *exitAfterClosure {
				return err
			}
			if err := survive(executeStartupEffects(runCtx, controller, applied.Paused)); err != nil {
				if runCtx.Err() != nil {
					return nil
				}
				return err
			}
		case completion := <-controller.acknowledgmentResults:
			if stopTimerForRuntimeEvent(runCtx, timer) {
				return nil
			}
			controller.handleAcknowledgmentCompletion(completion)
			driveErr := survive(controller.driveQueuedReflections(runCtx, controller.clock()))
			persistControllerState()
			if driveErr != nil {
				return driveErr
			}
			if err := survive(executeStartupEffects(runCtx, controller, applied.Paused)); err != nil {
				if runCtx.Err() != nil {
					return nil
				}
				return err
			}
			if *exitAfterClosure && completion.err == nil && !controller.reflectionWorkOpen() {
				return nil
			}
		case completion := <-controller.reflectionResults:
			if stopTimerForRuntimeEvent(runCtx, timer) {
				return nil
			}
			controller.handleReflectionCompletion(completion)
			driveErr := survive(controller.driveQueuedReflections(runCtx, controller.clock()))
			persistControllerState()
			if driveErr != nil {
				return driveErr
			}
			if *exitAfterClosure && completion.err == nil && !controller.reflectionWorkOpen() {
				return nil
			}
		case renewErr := <-renewalErrors:
			if stopTimerForRuntimeEvent(runCtx, timer) {
				return nil
			}
			return renewErr
		case <-controller.ClosurePrepared():
			// Evidence gathered off this loop is ready: make the pass that
			// freezes the closure now, not at the next detector deadline.
			if stopTimerForRuntimeEvent(runCtx, timer) {
				return nil
			}
			if applied != desired || applied.Paused {
				continue
			}
			if err := survive(controller.Step(runCtx, clock.Now().UTC(), nil)); err != nil {
				if runCtx.Err() != nil {
					return nil
				}
				return err
			}
			persistControllerState()
			if err := survive(executePendingEffects(runCtx, controller)); err != nil {
				if runCtx.Err() != nil {
					return nil
				}
				return err
			}
		case <-timer.C():
			if stopTimerForRuntimeEvent(runCtx, timer) {
				return nil
			}
			if applied != desired {
				if err := survive(resume()); err != nil {
					return err
				}
				continue
			}
			if applied.Paused {
				acknowledgePause()
				if err := survive(executePausedEffects(runCtx, controller)); err != nil {
					if runCtx.Err() != nil {
						return nil
					}
					return err
				}
				continue
			}
			if err := spin.pass(clock.Now(), delay, wake, wakeReason); err != nil {
				return err
			}
			if err := survive(controller.Step(runCtx, clock.Now().UTC(), nil)); err != nil {
				if runCtx.Err() != nil {
					return nil
				}
				return err
			}
			persistControllerState()
			if err := survive(executePendingEffects(runCtx, controller)); err != nil {
				if runCtx.Err() != nil {
					return nil
				}
				return err
			}
		}
	}
}

// attachFiringTelemetry connects the durable detector firing stream. Telemetry
// is observational, so a stream that cannot be opened is reported and skipped
// rather than stopping the controller.
func attachFiringTelemetry(controller *Controller, path string, defaultEnabled bool, mountPath string) error {
	if path == "off" || (path == "" && !defaultEnabled) {
		return nil
	}
	if path == "" {
		path = filepath.Join(mountPath, ".sdo-runtime", "telemetry", "detector-firings.jsonl")
	}
	sink, err := NewFileFiringSink(path, DefaultFiringStreamBytes)
	if err != nil {
		return fmt.Errorf("detector firing telemetry disabled: %w", err)
	}
	if !controller.RestoredFromState() {
		if err := sink.StartFresh(); err != nil {
			return fmt.Errorf("detector firing telemetry disabled: %w", err)
		}
	}
	controller.SetFiringSink(sink)
	return nil
}

// attachLifecycleTelemetry connects the durable incident lifecycle stream. Like
// the firing stream it is observational, so a stream that cannot be opened is
// reported and skipped rather than stopping the controller.
func attachLifecycleTelemetry(controller *Controller, path string, defaultEnabled bool, mountPath string) error {
	if path == "off" || (path == "" && !defaultEnabled) {
		return nil
	}
	if path == "" {
		path = filepath.Join(mountPath, ".sdo-runtime", "telemetry", "lifecycle-events.jsonl")
	}
	sink, err := NewFileLifecycleSink(path, DefaultLifecycleStreamBytes)
	if err != nil {
		return fmt.Errorf("incident lifecycle telemetry disabled: %w", err)
	}
	if !controller.RestoredFromState() {
		if err := sink.StartFresh(); err != nil {
			return fmt.Errorf("incident lifecycle telemetry disabled: %w", err)
		}
	}
	controller.SetLifecycleSink(sink)
	return nil
}

// attachNotifications starts the incident notification queue for the routes
// the configuration selects. Like telemetry it is observational: routes that
// cannot be built are reported and the controller runs without them.
func attachNotifications(ctx context.Context, controller *Controller, factory notify.Factory, target notify.Target, clock notify.Clock) error {
	if factory == nil {
		return nil
	}
	routes, err := factory(target)
	if err != nil {
		return fmt.Errorf("incident notifications disabled: %w", err)
	}
	if len(routes) == 0 {
		return nil
	}
	queue := notify.NewQueue(clock, routes...)
	go queue.Run(ctx)
	controller.SetNotifier(queue, controllerStateLocation(target.ControlNamespace))
	return nil
}

func stopTimerForRuntimeEvent(ctx context.Context, timer kclock.Timer) bool {
	if !timer.Stop() {
		select {
		case <-timer.C():
		default:
		}
	}
	return ctx.Err() != nil
}

func maintainLeadership(
	ctx context.Context,
	elector *LeaseElector,
	interval time.Duration,
	clock kclock.WithTicker,
) (<-chan error, <-chan struct{}) {
	clock = timerClock(clock)
	errors := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := clock.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C():
				// One attempt may take a third of the Lease, so an API server
				// or process that is merely slow still renews before expiry
				// (client-go's renew deadline is two thirds of the Lease).
				attemptTimeout := max(interval/2, elector.leaseDuration/3)
				if attemptTimeout <= 0 {
					attemptTimeout = time.Second
				}
				attemptCtx, cancelAttempt := context.WithTimeout(ctx, attemptTimeout)
				leader, err := elector.TryAcquireOrRenew(attemptCtx)
				cancelAttempt()
				if err != nil {
					// A renewal that fails on a transient API error is retried
					// even after the Lease expired locally: the controller
					// stops acting meanwhile (the guard refuses effects), and
					// only a Lease another holder took, or an error retrying
					// cannot fix, ends the process.
					if elector.IsLeader() || transientAPIError(err) {
						continue
					}
					errors <- fmt.Errorf("renew controller leadership before Lease expiry: %w", err)
					return
				}
				if !leader {
					errors <- ErrLeadershipLost
					return
				}
			}
		}
	}()
	return errors, done
}

var namespacePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

func resolveRepositoryCommits(repository string, sourceCommit string, deployedCommit string) (string, string, error) {
	resolvedSource := strings.TrimSpace(sourceCommit)
	if resolvedSource == "" {
		output, err := lifecycleio.GitCombined(context.Background(), repository, "rev-parse", "HEAD")
		if err != nil {
			return "", "", fmt.Errorf("resolve source commit: %w: %s", err, strings.TrimSpace(string(output)))
		}
		resolvedSource = strings.TrimSpace(string(output))
	}
	resolvedDeployed := strings.TrimSpace(deployedCommit)
	if resolvedDeployed == "" {
		resolvedDeployed = resolvedSource
	}
	if resolvedSource == "" || resolvedDeployed == "" {
		return "", "", fmt.Errorf("source and deployed commits are required")
	}
	return resolvedSource, resolvedDeployed, nil
}

type evaluationDispatcher struct{}

func (evaluationDispatcher) Dispatch(context.Context, IncidentRequest) (IncidentResult, error) {
	return IncidentResult{}, fmt.Errorf("evaluate-once does not dispatch incidents")
}

// evaluateOnceWarmupBudget is the least time a one-shot evaluation waits for the
// prober to warm; accepted workloads that need longer extend it.
const evaluateOnceWarmupBudget = 30 * time.Second

func evaluateOnce(
	ctx context.Context,
	detectors []sdk.Detector,
	args []string,
	stdout io.Writer,
	stderr io.Writer,
	provider SnapshotProvider,
	client kubernetes.Interface,
	trafficAPI ProberAPI,
	clock kclock.WithTicker,
	renderers *render.Catalog,
	registry *telemetry.Registry,
) error {
	clock = timerClock(clock)
	flags := flag.NewFlagSet("sdo-controller-evaluate-once", flag.ContinueOnError)
	flags.SetOutput(stderr)
	namespace := flags.String("namespace", "", "Kubernetes namespace to observe")
	application := flags.String("application", "", "application identity")
	appRoot := flags.String("app-root", "", "accepted application repository root")
	sourceDriftAcknowledgement := flags.String("source-drift-acknowledgement", "", "installer onboarding acknowledgement ProtoJSON file for the read-only source inventory check")
	sourceDriftReport := flags.String("source-drift-report", "", "read-only accepted-source inventory check; write full JSON to this path and print a summary")
	acceptSeed := flags.Bool("accept-seed", false, "reject a seed unless its incident-opening signals evaluate clear")
	hostBinary := flags.String("memory-host-binary", "", "validated memory host binary")
	hostDigest := flags.String("memory-host-digest", "", "validated memory host digest")
	memoryCommit := flags.String("memory-commit", "", "accepted memory revision")
	repositoryMount := flags.String("repository-mount-path", "/workspace", "shared repository volume root; its .sdo-runtime holds the probe-identity seed the controller's probes use")
	telemetryEnvironment := flags.String("telemetry-environment", "", "telemetry environment document for metric and alert health evaluation")
	classesFlag := flags.String("classes", "", "comma-separated detector classes to evaluate (default: every class)")
	pinsFile := flags.String("image-pins", "", "JSON rendered.ReceiptPins of the deployment under verification: desired state reads return the images it applied")
	settingsFile := flags.String("settings", "", "operator configuration the evaluation runs under (the sdo-config mount or the controller's record); empty runs the defaults")
	outsideCluster := flags.Bool("outside-cluster", false, "this process runs outside the cluster: detectors that dial in-cluster Service names are left out and reported unavailable (evaluation.OutsideClusterReason)")
	warmupLimit := flags.Duration("warmup-limit", 0, "the most the evaluation waits for the probers to warm before judging what they observed; 0 waits what the accepted workloads declare")
	watch := flags.Duration("watch", 0, "after the warm-up, judge again every interval and print one verdict per line until cancelled (a detector error is that detector's unavailable entry); 0 evaluates once")
	writeSoak := flags.Int("write-soak", 0, "with --watch, each pass re-runs the probes' write scenarios this many times, so the lists other probes read keep changing while the detectors judge")
	if err := flags.Parse(args); err != nil {
		return err
	}
	policy := settings.Default()
	if *settingsFile != "" {
		var err error
		if policy, err = settings.Read(*settingsFile); err != nil {
			return err
		}
	}
	if *namespace == "" {
		return fmt.Errorf("namespace is required")
	}
	classes, err := evaluation.ParseClasses(*classesFlag)
	if err != nil {
		return err
	}
	var pins rendered.PinProvider
	if *pinsFile != "" {
		data, err := os.ReadFile(*pinsFile)
		if err != nil {
			return fmt.Errorf("read --image-pins: %w", err)
		}
		var receipt rendered.ReceiptPins
		if err := json.Unmarshal(data, &receipt); err != nil {
			return fmt.Errorf("decode --image-pins: %w", err)
		}
		pins = receipt
	}
	// designerSources are the accepted revision's telemetry bindings, reported
	// by the memory host built from --app-root (none for injected detectors).
	var designerSources []byte
	if *acceptSeed && *sourceDriftReport != "" {
		return errors.New("seed acceptance cannot use source-drift-report: inventory is not detector health evidence")
	}
	if *application == "" {
		*application = *namespace
	}
	if provider == nil {
		manager := memoryhost.NewManager(30 * time.Second)
		defer manager.Close()
		if err := manager.Publish(ctx, sdktest.Snapshot{NamespaceName: *namespace}); err != nil {
			return err
		}
		child, err := hostio.Launch(hostio.LaunchConfig{Namespace: *namespace, ProbeIdentitySeed: hostio.ProbeIdentitySeedPath(*repositoryMount), Binary: *hostBinary, Digest: *hostDigest, Commit: *memoryCommit, MemoryBytes: 512 << 20, Output: stderr})
		if err != nil {
			return err
		}
		defer child.Close()
		readyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		ready, err := child.Ready(readyCtx)
		cancel()
		if err != nil {
			return err
		}
		if err = manager.Prepare(ctx, child); err != nil {
			return err
		}
		if err = manager.Activate(ctx, child, *memoryCommit, *hostDigest); err != nil {
			return err
		}
		remote, err := NewRemoteMemory(ready, manager)
		if err != nil {
			return err
		}
		detectors, designerSources = remote.Detectors, remote.TelemetrySources
		trafficAPI = MemoryTraffic{RPC: manager}
		if err := (MemoryTraffic{RPC: manager}).Start(ctx); err != nil {
			return err
		}
		defer (MemoryTraffic{RPC: manager}).Stop(ctx)
	}
	if provider == nil {
		kubernetesProvider, err := core.NewKubernetesSnapshotProvider(*namespace)
		if err != nil {
			return fmt.Errorf("create Kubernetes snapshot provider: %w", err)
		}
		kubernetesProvider.SelfHealHold = time.Duration(policy.Detection.SelfHealHold)
		if *appRoot != "" {
			scope, revision, err := observation.Accepted(ctx, *appRoot)
			if err != nil {
				return err
			}
			ceiling, err := observation.CeilingFromEnvironment()
			if err != nil {
				return err
			}
			if err = scope.Within(ceiling); err != nil {
				return err
			}
			kubernetesProvider.Scope = scope
			kubernetesProvider.Ceiling = ceiling
			kubernetesProvider.Generation = revision
		}
		provider = kubernetesProvider
		client = kubernetesProvider.Client
	}
	detectors = detectorsOfClasses(detectors, classes)
	readClient := client
	var readSource PlanSource
	readCommit := ""
	if *appRoot != "" {
		revision, _, err := resolveRepositoryCommits(*appRoot, "", "")
		if err != nil {
			return err
		}
		readCommit = revision
		deploymentSource, err := acceptedDeploymentSource(*appRoot)
		if err != nil {
			return err
		}
		readSource = (GitPlanSource{Repository: *appRoot, Deployment: deploymentSource, Catalog: renderers, Pins: pins}).WithCache()
	}
	if *sourceDriftReport != "" {
		if *appRoot == "" || readClient == nil {
			return errors.New("source-drift-report requires app-root and a Kubernetes read client")
		}
		deploymentSource, err := acceptedDeploymentSource(*appRoot)
		if err != nil {
			return err
		}
		source := (GitPlanSource{Repository: *appRoot, Deployment: deploymentSource, Catalog: renderers}).WithCache()
		inventory, err := source.AcceptedInventory(ctx, readCommit, *namespace)
		if err != nil {
			return err
		}
		cache, err := NewKubernetesCache(KubernetesCacheConfig{Namespace: *namespace, Client: readClient, TrackDrift: true}, nil)
		if err != nil {
			return err
		}
		cache.Start(ctx)
		defer cache.Stop()
		if err := cache.WaitForSync(ctx); err != nil {
			return err
		}
		index := NewSourceInventoryFrom(*namespace, readCommit, inventory)
		if *sourceDriftAcknowledgement != "" {
			data, err := os.ReadFile(*sourceDriftAcknowledgement)
			if err != nil {
				return err
			}
			record, err := onboarding.Decode(data, *namespace)
			if err != nil {
				return err
			}
			if err := index.SetNamespaceOnboarding(record); err != nil {
				return err
			}
		}
		return WriteSourceInventoryReport(stdout, *sourceDriftReport, index, cache.SourceDriftObjects())
	}
	verificationDetectors := detectors
	// Deployment-time evaluation runs before any controller measured this
	// cluster, so it judges reachability without a recorded baseline.
	trafficProvider := TrafficSnapshotProvider{Base: provider}
	var unavailable []evaluation.UnavailableDetector
	if *outsideCluster {
		var inside []sdk.Detector
		for _, detector := range detectors {
			if ConsumesServiceReachability([]sdk.Detector{detector}) {
				unavailable = append(unavailable, evaluation.UnavailableDetector{DetectorID: detector.Spec().ID, Reason: evaluation.OutsideClusterReason + "it dials in-cluster Service names"})
				continue
			}
			inside = append(inside, detector)
		}
		detectors = inside
	}
	if workloads := TrafficWorkloadNames(detectors); len(workloads) > 0 {
		if trafficAPI == nil {
			return errors.New("traffic health evaluation requires the active memory host")
		}
		observer := NewTrafficObserver(trafficAPI, workloads, nil, 0)
		observer.Clock = clock
		observer.Ceiling = *warmupLimit
		// The wait is bounded by what the accepted workloads declare they need
		// (minimum samples at their rate), never below the base budget. When
		// the bound expires the detectors judge what was observed and report
		// a typed pending reason naming the scenarios that lacked samples. A
		// prober that cannot be read is unavailable, named per detector.
		observer.AwaitWarm(ctx, evaluateOnceWarmupBudget)
		// A workload whose declared warm-up is longer than this bounded
		// evaluation may wait never fills here, so it would stay pending on
		// every repeat. It is the controller's to judge: a clue (a coverage
		// note) here, never a gating pending verdict.
		if slow := observer.Unfillable(); len(slow) > 0 {
			var runnable []sdk.Detector
			for _, detector := range detectors {
				if consumer, ok := detector.(traffic.Consumer); ok && slices.ContainsFunc(consumer.TrafficWorkloads(), func(name string) bool { return slices.Contains(slow, name) }) {
					unavailable = append(unavailable, evaluation.UnavailableDetector{DetectorID: detector.Spec().ID, Clue: true, Reason: "its workload declares a warm-up longer than this bounded evaluation (" + observer.Ceiling.String() + "); the controller judges it"})
					continue
				}
				runnable = append(runnable, detector)
			}
			detectors = runnable
		}
		if failure := observer.Failure(); failure != "" {
			// Those detectors are not run: judging them without a window is an
			// error, and the verdict is that they could not be observed.
			var runnable []sdk.Detector
			for _, detector := range detectors {
				if consumer, ok := detector.(traffic.Consumer); ok && len(consumer.TrafficWorkloads()) > 0 {
					unavailable = append(unavailable, evaluation.UnavailableDetector{DetectorID: detector.Spec().ID, Reason: "traffic prober unavailable: " + failure})
					continue
				}
				runnable = append(runnable, detector)
			}
			detectors = runnable
		} else {
			trafficProvider.Observer = observer
			if *watch > 0 {
				// A watch judges the live application for as long as it runs: the
				// windows it judges must keep following the prober, or the samples
				// of the warm-up age out and a break is never seen.
				observer.Start(ctx)
				defer observer.Stop()
			}
		}
	}
	if ConsumesServiceReachability(detectors) {
		dialer, ok := trafficAPI.(ReachabilityDialer)
		if !ok {
			return errors.New("service reachability requires the active memory host")
		} else {
			// Gather the gate's history now: Failures rounds, a second apart,
			// judged by the same observer and detector as the controller.
			reachability := NewServiceReachabilityObserver(ServiceReachabilityConfig{Clock: clock,
				Prober: dialer, Snapshots: provider,
				Interval: evaluateOnceReachabilityInterval,
			})
			if err := reachability.Collect(ctx); err != nil {
				return fmt.Errorf("collect service reachability: %w", err)
			}
			trafficProvider.Reachability = reachability
			if *watch > 0 {
				reachability.Start(ctx)
				defer reachability.Stop()
			}
		}
	}
	if trafficProvider.Observer != nil || trafficProvider.Reachability != nil {
		provider = trafficProvider
	}
	telemetrySources, err := loadTelemetrySources(registry, *telemetryEnvironment)
	if err != nil {
		return err
	}
	// Without a credential source a declared pod read reports unavailable.
	execConfig, _ := responderPlanExecConfig()
	// App-state readers carry their state only through the observer the
	// controller runs; a one-shot evaluation runs it too and waits for each
	// reader's first read, so a reader detector is judged on what it read.
	var appState *AppStateObserver
	if readers, _ := appstate.Split(detectors); len(readers) > 0 {
		appState = NewAppStateObserver(NewAppStateStore(DefaultStateSettle), clock, clock.Now)
	}
	provider, _, err = detectorObservations{AppState: appState, Client: client, Clock: clock.Now, RequireMetrics: true, Telemetry: telemetrySources, ExecConfig: execConfig}.compose(provider, detectors, designerSources)
	if err != nil {
		return err
	}
	if appState != nil {
		appState.Start(ctx)
		defer appState.Stop()
		awaitAppStateReads(ctx, appState, detectors, evaluateOnceWarmupBudget, clock)
	}
	if probes, _ := vantage.Probes(detectors); len(probes) > 0 {
		awaitVantageHelpers(ctx, provider, evaluateOnceWarmupBudget, func(d time.Duration) { _ = waitOnClock(ctx, clock, d) })
	}
	provider = ReadSnapshotProvider{Base: provider, View: func(snapshot sdk.DetectionContext) program.ReadView {
		probe, _ := trafficAPI.(PrimitiveProber)
		if readClient == nil && readSource == nil && probe == nil {
			return program.ReadFrom(snapshot)
		}
		return LiveReadView{Carrier: inputs.New(snapshot), Context: ctx, Client: readClient, Prober: probe, Source: readSource, SourceCommit: readCommit}
	}}
	start := clock.Now().UTC()
	once := ControllerConfig{
		Application: *application, Namespace: *namespace,
		SourceCommit: "evaluation", DeployedCommit: "evaluation",
		RepositoryWorktree: ".",
	}.WithSettings(policy)
	if *appRoot != "" {
		once.SourceCommit, once.DeployedCommit, once.RepositoryWorktree = readCommit, readCommit, *appRoot
	}
	// One evaluation never dispatches, so it has no start-up period.
	once.StartupBound = 0
	controller, err := NewController(once, detectors, provider, evaluationDispatcher{}, start)
	if err != nil {
		return err
	}
	var workloads []appmap.Workload
	if *appRoot != "" {
		controller.gitRead = lifecycleio.GitOutput
		workloads = memory.MapWorkloads(*appRoot)
	}
	openingDetectors := controller.verificationOpeners(verificationDetectors, workloads)
	openingWorkloads := map[string]bool{}
	for _, detector := range verificationDetectors {
		if workload := traffic.ScenarioSLOWorkload(detector); workload != "" && openingDetectors[detector.Spec().ID] {
			openingWorkloads[workload] = true
		}
	}
	for i := range unavailable {
		// An entry already a clue (a workload this evaluation cannot fill)
		// stays one, opener or not.
		unavailable[i].Clue = unavailable[i].Clue || !openingDetectors[unavailable[i].DetectorID]
	}
	findings := make([]sdk.Finding, 0)
	var controllerErrors []error
	controller.now = clock.Now
	controller.OnEvaluation = func(sample []sdk.Finding) { findings = append([]sdk.Finding{}, sample...) }
	controller.OnError = func(err error) {
		if !errors.As(err, new(*detectorEvaluationError)) {
			controllerErrors = append(controllerErrors, err)
		}
	}
	// judge steps the controller once and reports the verdict. A detector
	// error is that detector's unavailable entry, so the others stay judged;
	// only incident openers can hold the verdict. A
	// one-shot evaluation fails on any other controller error.
	judge := func(now time.Time, watching bool) (evaluation.Verdict, error) {
		controllerErrors = nil
		if err := controller.Step(ctx, now, nil); err != nil {
			return evaluation.Verdict{}, err
		}
		unavailableNow := append([]evaluation.UnavailableDetector(nil), unavailable...)
		if len(controllerErrors) > 0 && !watching {
			return evaluation.Verdict{}, fmt.Errorf("health detector evaluation failed: %w", controllerErrors[0])
		}
		// A detector runs on its own interval, so its latest evaluation (this
		// pass or an earlier one) is what it currently reports.
		latest := map[string]DetectorEvaluation{}
		var order []string
		for _, observed := range controller.history {
			if _, seen := latest[observed.DetectorID]; !seen {
				order = append(order, observed.DetectorID)
			}
			latest[observed.DetectorID] = observed
		}
		observations := controller.history
		if watching {
			observations = nil
		}
		for _, id := range order {
			if watching {
				observations = append(observations, latest[id])
			}
			if latest[id].Status == DetectorEvaluationError {
				unavailableNow = append(unavailableNow, evaluation.UnavailableDetector{DetectorID: id, Reason: latest[id].Error, Clue: !openingDetectors[id]})
			}
		}
		status := evaluation.Clear
		var unconfirmed []evaluation.DetectorState
		for _, observed := range observations {
			if observed.Status == DetectorEvaluationPending && openingDetectors[observed.DetectorID] {
				status = evaluation.Pending
			}
			if observed.Status == DetectorEvaluationPending || observed.Reason != "" {
				unconfirmed = append(unconfirmed, evaluation.DetectorState{DetectorID: observed.DetectorID, EvaluatedAt: observed.EvaluatedAt, Status: string(observed.Status), Fingerprints: observed.Fingerprints, Error: observed.Error, Reason: observed.Reason, Clue: !openingDetectors[observed.DetectorID]})
			}
		}
		for _, item := range unavailableNow {
			if !item.Clue {
				status = evaluation.Unavailable
				break
			}
		}
		exercised := 0
		var environmentWait time.Duration
		if trafficProvider.Observer != nil {
			for name, window := range trafficProvider.Observer.Windows() {
				exercised += window.ExistingRecordsExercised()
				if openingWorkloads[name] {
					environmentWait = max(environmentWait, window.IdentityWait())
				}
			}
		}
		var clueFindings []int
		for i, finding := range findings {
			if finding.Status != sdk.FindingActive {
				continue
			}
			if controller.opens(finding) {
				status = evaluation.Firing
			} else {
				clueFindings = append(clueFindings, i)
			}
		}
		return evaluation.Verdict{Status: status, Findings: findings, ClueFindings: clueFindings, Unavailable: unavailableNow, DetectorStates: unconfirmed, Progress: progressWhenWatching(watching, controller), ExistingRecordsExercised: exercised, StartedAt: now.UTC(), EnvironmentWait: environmentWait}, nil
	}
	if *watch > 0 {
		// The provider warmed above; each pass judges the live application
		// again and prints its verdict on a line, until cancelled.
		encoder := json.NewEncoder(stdout)
		for {
			verdict, err := judge(clock.Now(), true)
			if err != nil {
				return err
			}
			if err := encoder.Encode(verdict); err != nil {
				return err
			}
			if trafficAPI != nil {
				if err := soakWrites(ctx, trafficAPI, *writeSoak, stderr); err != nil && ctx.Err() == nil {
					fmt.Fprintln(stderr, "write soak:", err)
				}
			}
			if err := waitOnClock(ctx, clock, *watch); err != nil {
				return nil
			}
		}
	}
	verdict, err := judge(start, false)
	if err != nil {
		return err
	}
	verdict.StartedAt = time.Time{}
	if err := json.NewEncoder(stdout).Encode(verdict); err != nil {
		return err
	}
	if *acceptSeed && verdict.Status != evaluation.Clear {
		return fmt.Errorf("seed acceptance rejected: status %s; %d detector finding(s); unavailable: %v", verdict.Status, len(verdict.Findings), verdict.Unavailable)
	}
	return nil
}

// awaitAppStateReads waits until every reader has finished a read (success or
// recorded failure) or the budget ends; a reader still silent then reports
// unavailable through its detector.
func awaitAppStateReads(ctx context.Context, observer *AppStateObserver, detectors []sdk.Detector, budget time.Duration, clock kclock.WithTicker) {
	readers, _ := appstate.Split(detectors)
	for waited := time.Duration(0); waited < budget; waited += 100 * time.Millisecond {
		results := observer.Store().Results()
		done := true
		for _, reader := range readers {
			if _, ok := results[reader.Spec().ID]; !ok {
				done = false
			}
		}
		if done || waitOnClock(ctx, clock, 100*time.Millisecond) != nil {
			return
		}
	}
}

// detectorsOfClasses keeps the detectors of the given classes; no classes keeps
// every detector.
func detectorsOfClasses(detectors []sdk.Detector, classes []sdk.DetectorClass) []sdk.Detector {
	if len(classes) == 0 {
		return detectors
	}
	kept := make([]sdk.Detector, 0, len(detectors))
	for _, detector := range detectors {
		if slices.Contains(classes, detector.Spec().Class) {
			kept = append(kept, detector)
		}
	}
	return kept
}

func defaultIdentity() string {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		hostname = "sdo-controller"
	}
	return hostname + "-" + strconv.Itoa(os.Getpid())
}

// executeStartupEffects keeps restored responder work pending during a pause.
func executeStartupEffects(ctx context.Context, controller *Controller, paused bool) error {
	if paused {
		return executePausedEffects(ctx, controller)
	}
	return executePendingEffects(ctx, controller)
}

// executePausedEffects finishes already-started closure work, including report
// grace, without observing the application or starting responder work.
func executePausedEffects(ctx context.Context, controller *Controller) (err error) {
	if err := controller.stepPaused(ctx, controller.clock()); err != nil {
		return err
	}
	defer func() {
		if errors.Is(err, ErrEffectNotDurable) {
			err = nil
		}
	}()
	if closure, ok := controller.PendingClosureEffect(); ok {
		if err := controller.ExecuteClosureEffect(ctx, closure); err != nil {
			return fmt.Errorf("execute persisted closure effect: %w", err)
		}
		return nil
	}
	if acknowledgment, ok := controller.PendingClosureAcknowledgmentEffect(); ok {
		if err := controller.ExecuteClosureAcknowledgmentEffect(ctx, acknowledgment); err != nil {
			return fmt.Errorf("execute persisted closure acknowledgment effect: %w", err)
		}
		return nil
	}
	return nil
}

func executePendingEffects(ctx context.Context, controller *Controller) (err error) {
	if err := controller.requireAdoptedHealth(ctx); err != nil {
		return err
	}
	// Completions pump effects without a detector Step. Recheck the deadline
	// here too, before retrying a prepared workspace or responder request.
	if err := controller.retireExpiredIncident(ctx, controller.clock()); err != nil {
		return err
	}
	// A failed state write leaves effects pending for the next successful save.
	defer func() {
		if errors.Is(err, ErrEffectNotDurable) {
			err = nil
		}
	}()
	if effect, ok := controller.PendingWorkspaceEffect(); ok {
		if err := controller.ExecuteWorkspaceEffect(ctx, effect); err != nil {
			return fmt.Errorf("execute persisted workspace effect: %w", err)
		}
		return nil
	}
	// The dispatch's task is frozen and saved before a worker can start.
	if prepared, err := controller.PrepareDispatchStep(ctx); err != nil {
		return fmt.Errorf("prepare responder dispatch: %w", err)
	} else if prepared {
		if err := controller.PersistState(ctx); err != nil {
			return fmt.Errorf("persist prepared responder dispatch: %w", err)
		}
	}
	effect, ok := controller.PendingDispatchEffect()
	if ok {
		if err := controller.ExecuteDispatchEffect(ctx, effect); err != nil {
			return fmt.Errorf("execute persisted dispatch effect: %w", err)
		}
		return nil
	}
	if closure, ok := controller.PendingClosureEffect(); ok {
		if err := controller.ExecuteClosureEffect(ctx, closure); err != nil {
			return fmt.Errorf("execute persisted closure effect: %w", err)
		}
		return nil
	}
	if acknowledgment, ok := controller.PendingClosureAcknowledgmentEffect(); ok {
		if err := controller.ExecuteClosureAcknowledgmentEffect(ctx, acknowledgment); err != nil {
			return fmt.Errorf("execute persisted closure acknowledgment effect: %w", err)
		}
		return nil
	}
	return nil
}

// Existing responder-env configuration also provides a cold-only rollout switch.
func standbyEnabled(environment map[string]string) bool {
	return environment["SDO_RESPONDER_STANDBY"] != "0"
}

// hostProtectedNamespace is the control namespace when it differs from the
// application's; an empty control namespace defaults to the application's.
func hostProtectedNamespace(control, application string) string {
	if control == "" || control == application {
		return ""
	}
	return control
}

func progressWhenWatching(watching bool, controller *Controller) []evaluation.DetectorProgress {
	if !watching {
		return nil
	}
	return controller.DetectorProgress()
}

// lockedEncoder serializes JSON records written from the main loop and from
// background stages such as the traffic warm-up.
type lockedEncoder struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func (e *lockedEncoder) Encode(v any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.enc.Encode(v)
}

// attachNativeBroker gives the controller the Go incident broker. SetIncidentBroker wires the
// source gate and the branch head poller only for a *NativeIncidentBroker.
func attachNativeBroker(c *Controller, native *NativeIncidentBroker) error {
	return c.SetIncidentBroker(native)
}
