package operatorcli

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sdo.dev/operator/artifacts"
	"sdo.dev/operator/broker"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/settings"
	"sdo.dev/operator/lifecycle"
	"sdo.dev/operator/memory"
	"sdo.dev/operator/memory/observation"
	"sdo.dev/operator/operatorcli/catalog/renderers"
	"sdo.dev/operator/operatorcli/deploywire"
	"sdo.dev/operator/rendered"
	"sdo.dev/operator/shellpath"
	"sdo.dev/operator/toolchain"
	"sdo.dev/operator/worker_registry"
)

// Refresh runs before the builder projects diagnostics. Failure prevents launch
// of a controller compiled from stale requirements, including seeded startup.
func refreshControllerHealth(ctx context.Context, scope string, config *contracts.ControllerConfig, operatorRoot string, repository lifecycle.ProposalBroker) error {
	return withHealthRefreshDeadline(ctx, config.GetDuration().AsDuration(), func(ctx context.Context) error {
		return refreshControllerHealthOnce(ctx, scope, config, operatorRoot, repository)
	})
}

// All refresh work, including an unschedulable Job, consumes the install budget.
// Unbounded installations still have a finite judge budget. A timed-out Job and
// its proposal are retained so a restart can attach to the identical task. The
// budget holds the judge's bounded corrections: each is a judge turn and a live
// evaluation of its candidate (a compile and an evaluation of up to 5 minutes
// each), so two turns fit.
const defaultHealthRefreshTimeout = 30 * time.Minute

func withHealthRefreshDeadline(ctx context.Context, budget time.Duration, refresh func(context.Context) error) error {
	if budget <= 0 || budget > defaultHealthRefreshTimeout {
		budget = defaultHealthRefreshTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if err := refresh(ctx); err != nil {
		return fmt.Errorf("health unverified: refresh judge failed within %s: %w", budget, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("health unverified: refresh judge exceeded %s: %w", budget, err)
	}
	return nil
}

func refreshControllerHealthOnce(ctx context.Context, scope string, config *contracts.ControllerConfig, operatorRoot string, repository lifecycle.ProposalBroker) error {
	policy, err := deploywire.Settings(config)
	if err != nil {
		return err
	}
	// Frozen memory learns nothing, so the judge does not re-author health detectors.
	if policy.Components().FrozenMemory {
		return nil
	}
	shapeOf, err := healthShapeOf(config)
	if err != nil {
		return err
	}
	revision, err := memory.AcceptedHealthRevision(ctx, config.GetAppRoot(), shapeOf)
	if err != nil {
		return err
	}
	shellNeedsRefresh, err := shellHealthRefreshNeeded(ctx, config)
	if err != nil {
		return err
	}
	revision.NeedsRefresh = revision.NeedsRefresh || shellNeedsRefresh
	if !revision.NeedsRefresh {
		return nil
	}
	registry, client, workers, err := controllerAgentWorkers(config)
	if err != nil {
		return err
	}
	source, err := acceptedDeploymentSource(config.GetAppRoot())
	if err != nil {
		return err
	}
	coordinator, err := healthRefreshCoordinator(config, operatorRoot, client, repository, registry, workers)
	if err != nil {
		return err
	}
	if _, err := coordinator.RefreshHealth(ctx, lifecycle.Config{SettingsDigest: policy.DetectionDigest(), Application: config.GetApplication(), Namespace: config.GetNamespace(), DeploymentSource: source, RenderEnvironment: config.GetRenderEnvironment(), RefreshScope: scope}, revision); err != nil {
		return err
	}
	accepted, err := memory.AcceptedHealthRevision(ctx, config.GetAppRoot(), shapeOf)
	if err != nil {
		return err
	}
	shellStillMissing, err := shellHealthRefreshNeeded(ctx, config)
	if err != nil {
		return err
	}
	if accepted.NeedsRefresh || shellStillMissing {
		return fmt.Errorf("health unverified: source, objective or detectors advanced during refresh")
	}
	return nil
}

// controllerAgentWorkers is the controller's agent transport: the agent
// registry, the in-cluster client and the Kubernetes Job executor with the
// install's backend, effort, replay, code path and the policy the broker
// validates under, in the control namespace. Every agent the controller
// dispatches on its own (the health judge's refresh, an advance's deployment
// correction) runs through it.
func controllerAgentWorkers(config *contracts.ControllerConfig) (*worker_registry.Registry, kubernetes.Interface, worker_registry.KubernetesExecutor, error) {
	var registry *worker_registry.Registry
	var err error
	if config.GetAgentRegistrationDirectory() == "" {
		registry, err = worker_registry.LoadBuiltIn("", config.GetResponderImage())
	} else {
		registry, err = worker_registry.LoadDirectory(config.GetAgentRegistrationDirectory())
	}
	if err != nil {
		return nil, nil, worker_registry.KubernetesExecutor{}, err
	}
	restConfig, err := rest.InClusterConfig()
	if err != nil {
		return nil, nil, worker_registry.KubernetesExecutor{}, fmt.Errorf("agent credentials: %w", err)
	}
	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, nil, worker_registry.KubernetesExecutor{}, err
	}
	policy, err := deploywire.Settings(config)
	if err != nil {
		return nil, nil, worker_registry.KubernetesExecutor{}, err
	}
	environment := worker_registry.AgentEnvironment(policy.Agent)
	environment[settings.ReplayEnvironment] = policy.Learning.Replay
	environment = codePathWorkerEnvironment(config.GetCodePath(), environment)
	// The judge's self-check runs under the policy the broker validates with.
	telemetryPolicy, err := broker.ControllerPolicyEnvironment(config, telemetryRegistry())
	if err != nil {
		return nil, nil, worker_registry.KubernetesExecutor{}, err
	}
	for name, value := range telemetryPolicy {
		environment[name] = value
	}
	namespace := config.GetControlNamespace()
	if namespace == "" {
		namespace = config.GetNamespace()
	}
	workers := worker_registry.KubernetesExecutor{
		ToolchainImage: config.GetToolchainImage(),
		Client:         client, Namespace: namespace, Registry: registry, ServiceAccount: "sdo-responder", RepositoryPVC: config.GetRepositoryPvc(), RepositoryMountPath: config.GetRepositoryMountPath(), RepositoryPVCSubPath: config.GetRepositoryPvcSubpath(), CredentialsSecret: config.GetResponderCredentialsSecret(), HealthyBaseline: policy.Learning.HealthyBaseline, Environment: environment,
	}
	return registry, client, workers, nil
}

// healthShapeOf binds the judge refresh to the desired-state shape of the
// deployment source the accepted checkout declares in plan.yaml. A checkout
// without a plan has no source: the shape is then the effective tree's ID.
func healthShapeOf(config *contracts.ControllerConfig) (memory.ShapeOf, error) {
	source, err := acceptedDeploymentSource(config.GetAppRoot())
	if err != nil {
		return nil, err
	}
	return rendered.Source{Deployment: source, Catalog: renderers.Catalog(), Environment: config.GetRenderEnvironment()}.ShapeOf(config.GetNamespace()), nil
}

// A Go seed cannot satisfy shell onboarding merely by retaining Go provenance.
func shellHealthRefreshNeeded(ctx context.Context, config *contracts.ControllerConfig) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	source := config.GetCodePath().GetOverrides().GetDetectorSource()
	if source != "shell" && !(source == "" && config.GetCodePath().GetName() == "shell") {
		return false, nil
	}
	scripts, err := shellpath.Discover(config.GetAppRoot())
	if err != nil {
		return false, err
	}
	for _, script := range scripts {
		if script.Class == "health" {
			return false, nil
		}
	}
	return true, nil
}

// openControllerBroker builds the controller's broker from its typed launch
// config, with the same bounded validation subprocess the native incident
// broker uses.
func openControllerBroker(config *contracts.ControllerConfig) (lifecycle.ProposalBroker, error) {
	repository, err := newControllerBroker(config)
	if err != nil {
		return nil, err
	}
	return repository, nil
}

// newControllerBroker is openControllerBroker's concrete broker, for callers
// that need more than proposals (the upstream advance).
func newControllerBroker(config *contracts.ControllerConfig) (*broker.Broker, error) {
	if err := toolchain.ValidateImage(config.GetToolchainImage()); err != nil {
		return nil, err
	}
	policy, err := deploywire.Settings(config)
	if err != nil {
		return nil, err
	}
	validation := broker.SubprocessValidator{}
	if policy.Learning.HealthyBaseline {
		validation.HealthyBaseline = filepath.Join(config.GetRepositoryMountPath(), ".sdo-baseline/healthy")
	}
	ceiling, err := observation.CeilingFromEnvironment()
	if err != nil {
		return nil, err
	}
	telemetry, err := broker.ControllerTelemetry(config, telemetryRegistry())
	if err != nil {
		return nil, err
	}
	return broker.New(config.GetAppRoot(), config.GetBrokerWorktreeRoot(), selectMemoryValidator(config.GetCodePath(), validation.Validator()), broker.ObservationPolicy{SettingsDigest: policy.DetectionDigest(), Telemetry: telemetry, Replay: policy.Learning.Replay, CodePath: memoryCodePath(config.GetCodePath()), Ceiling: ceiling, ApplicationNamespace: config.GetNamespace()})
}

// healthRefreshCoordinator is the Coordinator of a health refresh: the judge's
// candidate is verified against the accepted deployment, so it carries the
// launch's trusted deployer and independent verifier, the same ones a source
// repair deploys with.
func healthRefreshCoordinator(config *contracts.ControllerConfig, operatorRoot string, client kubernetes.Interface, repository lifecycle.ProposalBroker, registry *worker_registry.Registry, workers lifecycle.WorkerExecutor) (lifecycle.Coordinator, error) {
	identity, err := deploywire.IdentityOf(config)
	if err != nil {
		return lifecycle.Coordinator{}, err
	}
	deployer, err := identity.Deployer(client, deploywire.TargetOf(config), config.GetRenderEnvironment(), config.GetDeploymentPolicy())
	if err != nil {
		return lifecycle.Coordinator{}, fmt.Errorf("health refresh deployer: %w", err)
	}
	apply, err := deploywire.TelemetryApplier(config, client)
	if err != nil {
		return lifecycle.Coordinator{}, err
	}
	return lifecycle.Coordinator{
		Broker: repository, Bootstrap: artifacts.BootstrapStore{}, Registry: registry, Renderers: renderers.Catalog(), Workers: workers,
		// The judge's backends are deployed under the policy its candidate
		// was validated under before the detectors are judged.
		TelemetryApply: apply, Readiness: deployer, Verifier: deploywire.Verifier(config, operatorRoot, &deployer),
	}, nil
}
