package deployment

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	"sdo.dev/operator/deployment/internal/deploymentio"
)

// RolloutTimeoutError reports that a workload did not become ready. Stalled
// is false only on positive evidence that every unready pod is still making
// progress (an init container running, a volume or image being prepared, a
// container inside its start window): only that is an infrastructure outcome
// the deployer must not answer by rewriting the plan. Anything else (pods
// that never become ready, crash loops, unschedulable pods, missing mounts,
// no pods at all) is a plan outcome reported with its concrete evidence.
type RolloutTimeoutError struct {
	Resource string
	Limit    time.Duration
	// Waited is how long the rollout was observed before the error; it is
	// shorter than Limit when the rollout was clearly stuck.
	Waited time.Duration
	// Detail is the bounded pod, condition and event evidence.
	Detail  string
	Advice  string
	Stalled bool
	// Reason names why the rollout ended; see the RolloutReason constants.
	Reason RolloutReason
	// Logs is the last output of the crashing containers' previous run,
	// rendered after the advice so the deployer can fix the cause in one round.
	Logs string
}

// RolloutReason is the typed cause of a RolloutTimeoutError.
type RolloutReason string

const (
	// RolloutReasonProgressing: every unready pod was still progressing at the limit.
	RolloutReasonProgressing RolloutReason = "progressing"
	// RolloutReasonNotProgressing: unready pods showed failure evidence (image
	// pull errors, invalid specs, unschedulable pods, crash loops, no pods).
	RolloutReasonNotProgressing RolloutReason = "not-progressing"
	// RolloutReasonInitRetryDeadline: the workload's progress deadline passed
	// while an init container was still retrying.
	RolloutReasonInitRetryDeadline RolloutReason = "init-retry-deadline-exceeded"
	// RolloutReasonContainerRetryDeadline: the same for a main container that
	// kept restarting or crash-looping.
	RolloutReasonContainerRetryDeadline RolloutReason = "container-retry-deadline-exceeded"
	// RolloutReasonJobFailed: the Job reported Failed (its backoffLimit or
	// activeDeadlineSeconds was reached); it will not run again.
	RolloutReasonJobFailed RolloutReason = "job-failed"
	// RolloutReasonJobRetryDeadline: the rollout deadline passed while the
	// Job's attempts kept failing.
	RolloutReasonJobRetryDeadline RolloutReason = "job-retry-deadline-exceeded"
	// RolloutReasonCrashLoop: a container reached Kubernetes' own give-up
	// state before the deadline: CrashLoopBackOff with an entrypoint that
	// cannot run, or with the kubelet's back-off at its cap; see crashGivenUp.
	RolloutReasonCrashLoop RolloutReason = "container-crash-loop"
)

func (e *RolloutTimeoutError) Error() string {
	detail := e.Detail
	if detail == "" {
		detail = "no pod status could be read"
	}
	if e.Stalled {
		waited := e.Waited
		if waited <= 0 {
			waited = e.Limit
		}
		message := fmt.Sprintf("workload %s did not become ready after %s (limit %s) and its pods are not progressing: %s. This is a plan problem, not a time limit", e.Resource, waited.Round(time.Second), e.Limit, detail)
		if e.Advice != "" {
			message += ": " + e.Advice
		}
		if e.Logs != "" {
			message += ". " + e.Logs
		}
		return message
	}
	return fmt.Sprintf("workload %s is still rolling out after %s (its pods are starting, none failing): %s. THE PLAN WAS FINE: this is a time limit, not a plan error. "+
		"Resubmit exactly the same plan and leave the manifests, images and init containers unchanged; the operator waits for the rollout again. Rewriting a plan after this error makes it worse", e.Resource, e.Limit, detail)
}

// InfrastructureOutcome marks a still-progressing rollout for the coordinator's
// bounded retry of the trusted step. A rollout that is not progressing is a plan outcome.
func (e *RolloutTimeoutError) InfrastructureOutcome() bool { return !e.Stalled }

const (
	maxRolloutPods   = 6
	maxRolloutDetail = 1800
	maxRolloutEvents = 5
	// A rollout is only checked for a clear stall after rolloutCheckAfter and
	// then every rolloutCheckEvery; the thresholds below are pod ages.
	rolloutCheckAfter = 30 * time.Second
	rolloutCheckEvery = 15 * time.Second
	// startWindow is how long a started, restart-free container may stay
	// unready before that is no longer evidence of progress.
	startWindow     = 90 * time.Second
	scheduleGrace   = 60 * time.Second
	mountGrace      = 90 * time.Second
	imagePullGrace  = 2 * time.Minute
	crashLoopRepeat = 3
	// crashLoopGiveUp is the restart count at which a container in
	// CrashLoopBackOff waits out the kubelet's capped back-off: the kubelet
	// waits 10s, 20s, 40s, 80s and 160s before restarts 1 to 5 and then its
	// 5-minute maximum (sdk.DefaultSelfHealHold), so CrashLoopBackOff after the
	// 5th restart means about 5 minutes of identical failures and Kubernetes
	// itself has stopped retrying quickly.
	crashLoopGiveUp  = 5
	maxCrashLogs     = 2
	crashLogLines    = 20
	maxCrashLogBytes = 1500
)

func (b CommandBackend) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return deploymentio.Now()
}

// readRollout reads the workload's pods and their warning events once with a
// fresh short context.
func (b CommandBackend) readRollout(resourceID string, workload []byte) (pods, events []byte, ok bool) {
	parts := strings.Split(resourceID, "/")
	var object struct {
		Spec struct {
			Selector struct {
				MatchLabels map[string]string `json:"matchLabels"`
			} `json:"selector"`
		} `json:"spec"`
	}
	if json.Unmarshal(workload, &object) != nil || len(object.Spec.Selector.MatchLabels) == 0 {
		return nil, nil, false
	}
	pairs := make([]string, 0, len(object.Spec.Selector.MatchLabels))
	for key, value := range object.Spec.Selector.MatchLabels {
		pairs = append(pairs, key+"="+value)
	}
	sort.Strings(pairs)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pods, err := b.run(ctx, b.kubectl(), b.kubectlArgs("get", "pods", "--namespace", parts[1], "--selector", strings.Join(pairs, ","), "--output=json"), nil)
	if err != nil {
		return nil, nil, false
	}
	// Events are best effort: pod conditions alone still classify the rollout.
	events, _ = b.run(ctx, b.kubectl(), b.kubectlArgs("get", "events", "--namespace", parts[1], "--field-selector", "type=Warning", "--output=json"), nil)
	return pods, events, true
}

// rolloutTimeout builds the typed error at the deadline from the last
// observed workload object.
func (b CommandBackend) rolloutTimeout(ctx context.Context, resourceID string, limit time.Duration, workload []byte) error {
	if failed := b.jobFailure(resourceID, workload, limit, limit, true); failed != nil {
		return failed
	}
	failure := &RolloutTimeoutError{Resource: resourceID, Limit: limit, Waited: limit, Reason: RolloutReasonNotProgressing}
	pods, events, ok := b.readRollout(resourceID, workload)
	if !ok {
		return failure
	}
	assessment := assessRollout(resourceID, pods, events, b.now(), b.rolloutInputsFor(ctx, resourceID, workload, limit, limit))
	failure.Detail, failure.Stalled, failure.Advice = assessment.Detail, !assessment.Progressing, assessment.Advice
	failure.Reason = assessment.reason()
	if failure.Stalled {
		failure.Logs = b.crashLogs(resourceID, pods)
	}
	return failure
}

// stuckRollout reports a rollout whose pods are clearly not going to become
// ready, so the observer stops waiting for the full limit.
func (b CommandBackend) stuckRollout(ctx context.Context, resourceID string, limit, waited time.Duration, workload []byte) error {
	pods, events, ok := b.readRollout(resourceID, workload)
	if !ok {
		return nil
	}
	assessment := assessRollout(resourceID, pods, events, b.now(), b.rolloutInputsFor(ctx, resourceID, workload, limit, waited))
	if !assessment.Stuck {
		return nil
	}
	return &RolloutTimeoutError{Resource: resourceID, Limit: limit, Waited: waited, Detail: assessment.Detail, Advice: assessment.Advice, Stalled: true, Reason: assessment.reason(), Logs: b.crashLogs(resourceID, pods)}
}

type containerStatus struct {
	Name         string `json:"name"`
	Ready        bool   `json:"ready"`
	RestartCount int    `json:"restartCount"`
	State        struct {
		Waiting *struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"waiting"`
		Running *struct {
			StartedAt time.Time `json:"startedAt"`
		} `json:"running"`
		Terminated *terminatedState `json:"terminated"`
	} `json:"state"`
	LastState struct {
		Terminated *terminatedState `json:"terminated"`
	} `json:"lastState"`
}

type terminatedState struct {
	ExitCode   int       `json:"exitCode"`
	Reason     string    `json:"reason"`
	Message    string    `json:"message"`
	FinishedAt time.Time `json:"finishedAt"`
}

type podCondition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

type podObject struct {
	Metadata struct {
		Name              string    `json:"name"`
		CreationTimestamp time.Time `json:"creationTimestamp"`
	} `json:"metadata"`
	Status struct {
		Phase                 string            `json:"phase"`
		Conditions            []podCondition    `json:"conditions"`
		InitContainerStatuses []containerStatus `json:"initContainerStatuses"`
		ContainerStatuses     []containerStatus `json:"containerStatuses"`
	} `json:"status"`
}

type rolloutEvent struct {
	Reason         string `json:"reason"`
	Message        string `json:"message"`
	Count          int    `json:"count"`
	InvolvedObject struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"involvedObject"`
}

// rolloutAssessment is the classification of one observation of a workload's
// pods. Progressing requires positive evidence for every unready pod. Stuck
// is the stricter "no point waiting any longer" verdict.
type rolloutAssessment struct {
	Detail      string
	Advice      string
	Progressing bool
	Stuck       bool
	// RetryKind is "init" or "container" when the verdict is Stuck only
	// because containers of that kind were still retrying past the progress
	// deadline; empty otherwise.
	RetryKind string
	// CrashLoop is true when a container reached Kubernetes' give-up state
	// (crashGivenUp) before the deadline.
	CrashLoop bool
}

func (a rolloutAssessment) reason() RolloutReason {
	switch {
	case a.Progressing:
		return RolloutReasonProgressing
	case a.CrashLoop:
		return RolloutReasonCrashLoop
	case a.RetryKind == retryInit:
		return RolloutReasonInitRetryDeadline
	case a.RetryKind == retryContainer:
		return RolloutReasonContainerRetryDeadline
	default:
		return RolloutReasonNotProgressing
	}
}

const (
	retryInit      = "init"
	retryContainer = "container"
)

// rolloutInputs is what the pods alone cannot say: how long the rollout has
// been observed, the deadline init-container retries are allowed to run to,
// and which Jobs of the same or an earlier apply phase are still running.
type rolloutInputs struct {
	Waited      time.Duration
	Deadline    time.Duration
	RunningJobs []string
	// Job is true when the workload is itself a Job: its failed attempts are
	// retried by the Job controller, so an exit is not yet a failure.
	Job bool
}

type jobsInFlightKey struct{}

// withJobsInFlight carries the Jobs applied in the current or an earlier phase
// that have not completed; a workload's init containers may legitimately wait
// for them.
func withJobsInFlight(ctx context.Context, ids []string) context.Context {
	return context.WithValue(ctx, jobsInFlightKey{}, ids)
}

func (b CommandBackend) rolloutInputsFor(ctx context.Context, resourceID string, workload []byte, limit, waited time.Duration) rolloutInputs {
	in := b.rolloutInputs(ctx, workload, limit, waited)
	in.Job = strings.HasPrefix(resourceID, "Job/")
	return in
}

// rolloutInputs reads the live state the init-container rule depends on: the
// workload's progress deadline (capped by the observation limit) and whether
// any in-flight Job is still running.
func (b CommandBackend) rolloutInputs(ctx context.Context, workload []byte, limit, waited time.Duration) rolloutInputs {
	in := rolloutInputs{Waited: waited, Deadline: limit}
	var object struct {
		Spec struct {
			ProgressDeadlineSeconds *int64 `json:"progressDeadlineSeconds"`
		} `json:"spec"`
	}
	if json.Unmarshal(workload, &object) == nil && object.Spec.ProgressDeadlineSeconds != nil && *object.Spec.ProgressDeadlineSeconds > 0 {
		if d := time.Duration(*object.Spec.ProgressDeadlineSeconds) * time.Second; d < limit {
			in.Deadline = d
		}
	}
	ids, _ := ctx.Value(jobsInFlightKey{}).([]string)
	for _, id := range ids {
		parts := strings.Split(id, "/")
		if len(parts) != 3 {
			continue
		}
		readCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		output, err := b.run(readCtx, b.kubectl(), b.kubectlArgs("get", "job", parts[2], "--namespace", parts[1], "--output=json"), nil)
		cancel()
		var job batchv1.Job
		if err != nil || json.Unmarshal(output, &job) != nil || JobRolloutComplete(&job) {
			continue
		}
		failed := false
		for _, c := range job.Status.Conditions {
			failed = failed || (c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue)
		}
		if !failed {
			in.RunningJobs = append(in.RunningJobs, id)
		}
	}
	return in
}

// podVerdict is what one unready pod's evidence says.
type podVerdict struct {
	progress string // positive evidence of progress, empty if none
	stuck    bool
	retry    string // stuck is only containers of this kind retrying past the deadline
	crash    bool   // a container reached Kubernetes' give-up state (crashGivenUp)
	advice   []string
	notes    []string
}

func podReady(pod podObject) bool {
	if pod.Status.Phase != "Running" || len(pod.Status.ContainerStatuses) == 0 {
		return false
	}
	for _, status := range pod.Status.ContainerStatuses {
		if !status.Ready {
			return false
		}
	}
	return true
}

func hasEvent(events []rolloutEvent, reasons ...string) bool {
	for _, event := range events {
		for _, reason := range reasons {
			if event.Reason == reason {
				return true
			}
		}
	}
	return false
}

const (
	adviceSchedule  = "the pod cannot be scheduled: fix its resource requests, nodeSelector/affinity/tolerations or the PersistentVolumeClaim and storageClass it needs"
	adviceMount     = "a volume cannot be mounted: every ConfigMap, Secret and PVC the pod mounts must be defined in the plan with that exact name and keys"
	advicePull      = "the image cannot be pulled: use the image reference the build produced, with a valid name and tag"
	adviceConfig    = "the container cannot be created: fix its env valueFrom/ConfigMap/Secret references, command or securityContext"
	adviceCrash     = "the container keeps crashing: read its exit code and fix the command, environment, config or the dependency host/port it connects to"
	adviceProbe     = "the container runs but never reports ready: fix the readinessProbe port, path and timing, or the configuration the app needs to start serving"
	adviceCannotRun = "the container's entrypoint cannot run (exit 126/127 or a start error: a missing binary, shared library or execute permission in the runtime image): fix the image's runtime stage or the command"
	adviceNoPods    = "the controller cannot create pods: fix the ServiceAccount, namespace, quota or pod security settings named in the events"
)

// A container that has run proves the pod passed volume setup.
func podHasStartedContainer(pod podObject) bool {
	for _, statuses := range [][]containerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for _, status := range statuses {
			if status.State.Running != nil || status.State.Terminated != nil || status.LastState.Terminated != nil {
				return true
			}
		}
	}
	return false
}

func assessPod(pod podObject, events []rolloutEvent, now time.Time, in rolloutInputs) podVerdict {
	var v podVerdict
	age := now.Sub(pod.Metadata.CreationTimestamp)
	unscheduled, scheduleMessage := false, ""
	for _, c := range pod.Status.Conditions {
		if c.Type == "PodScheduled" && c.Status == "False" {
			unscheduled, scheduleMessage = true, c.Reason+": "+c.Message
		}
	}
	mountFailing := !podHasStartedContainer(pod) && hasEvent(events, "FailedMount", "FailedAttachVolume", "FailedCreatePodSandBox")
	if unscheduled {
		v.notes = append(v.notes, "not scheduled ("+clip(scheduleMessage, 200)+")")
		v.advice = append(v.advice, adviceSchedule)
		v.stuck = age >= scheduleGrace
		return v
	}
	if pod.Status.Phase == "Pending" && len(pod.Status.ContainerStatuses) == 0 && len(pod.Status.InitContainerStatuses) == 0 {
		v.notes = append(v.notes, "Pending with no container statuses")
		if hasEvent(events, "FailedScheduling") {
			v.advice = append(v.advice, adviceSchedule)
			v.stuck = age >= scheduleGrace
		} else if mountFailing {
			v.advice = append(v.advice, adviceMount)
			v.stuck = age >= mountGrace
		}
		return v
	}
	for _, s := range pod.Status.InitContainerStatuses {
		switch {
		case s.State.Running != nil && s.RestartCount == 0:
			v.progress = "init " + s.Name + " running"
		case containerRetrying(s):
			v.retryContainer(retryInit, s, in)
		}
	}
	for _, s := range pod.Status.ContainerStatuses {
		if s.Ready {
			continue
		}
		if (pod.Status.Phase != "Failed" || in.Job) && containerRetrying(s) {
			v.retryContainer(retryContainer, s, in)
			continue
		}
		switch {
		case s.State.Waiting != nil:
			reason := s.State.Waiting.Reason
			switch reason {
			case "PodInitializing", "ContainerCreating", "":
				if mountFailing {
					v.advice = append(v.advice, adviceMount)
					v.stuck = v.stuck || age >= mountGrace
				} else if v.progress == "" {
					v.progress = s.Name + " " + strings.ToLower(reason) + " (no failure events)"
				}
			case "ErrImagePull", "ImagePullBackOff":
				v.advice = append(v.advice, advicePull)
				v.stuck = v.stuck || age >= imagePullGrace
			case "InvalidImageName":
				v.advice = append(v.advice, advicePull)
				v.stuck = true
			case "CreateContainerConfigError", "CreateContainerError", "RunContainerError":
				v.advice = append(v.advice, adviceConfig)
				v.stuck = v.stuck || age >= 30*time.Second
			default:
				v.advice = append(v.advice, adviceCrash)
			}
		case s.State.Terminated != nil:
			if s.State.Terminated.ExitCode != 0 {
				v.advice = append(v.advice, adviceCrash)
				v.stuck = true
			}
		case s.State.Running != nil:
			if s.RestartCount > 0 && s.LastState.Terminated != nil {
				v.advice = append(v.advice, adviceCrash)
				v.stuck = v.stuck || s.RestartCount >= crashLoopRepeat
			} else if s.RestartCount == 0 && now.Sub(s.State.Running.StartedAt) < startWindow {
				if v.progress == "" {
					v.progress = s.Name + " started " + now.Sub(s.State.Running.StartedAt).Round(time.Second).String() + " ago, still within its start window"
				}
			} else {
				v.advice = append(v.advice, adviceProbe)
			}
		}
	}
	if len(v.advice) > 0 {
		// Any failure evidence outweighs another container's progress.
		v.progress = ""
	}
	return v
}

// retryContainer records one restarting container. Kubernetes retries it with
// backoff, and it fails until what it depends on exists, so it is not yet
// progressed, never stuck, while a Job of the same or an earlier phase runs and
// until the progress deadline after that. Pull, spec and scheduling failures
// are not exits and keep their fast paths.
func (v *podVerdict) retryContainer(kind string, s containerStatus, in rolloutInputs) {
	label := s.Name
	if kind == retryInit {
		label = "init " + s.Name
	}
	if cannotRun, givenUp := crashGivenUp(s, in); givenUp {
		v.stuck, v.crash = true, true
		if cannotRun {
			v.advice = append(v.advice, adviceCannotRun)
		} else {
			v.advice = append(v.advice, adviceCrash)
		}
		v.notes = append(v.notes, label+" crash-looping ("+lastExit(s)+")")
		return
	}
	switch {
	case len(in.RunningJobs) > 0:
		if v.progress == "" {
			v.progress = label + " retrying (" + lastExit(s) + ") while Job " + in.RunningJobs[0] + " is still running"
		}
	case in.Waited < in.Deadline:
		if v.progress == "" {
			v.progress = label + " retrying (" + lastExit(s) + ") within the " + in.Deadline.Round(time.Second).String() + " progress deadline"
		}
	default:
		v.stuck = true
		if v.retry == "" || kind == retryInit {
			v.retry = kind
		}
		v.advice = append(v.advice, "deadline exceeded while "+strings.TrimPrefix(kind+" ", retryContainer+" ")+"container "+s.Name+" was retrying ("+lastExit(s)+"): fix its command, environment or the dependency it waits for")
	}
}

// crashGivenUp reports a container in CrashLoopBackOff, the kubelet's own
// signal that it terminated and is being restarted with back-off, that
// Kubernetes will not heal by retrying. cannotRun is an entrypoint the runtime
// could not run (exit 126 or 127, or a StartError/ContainerCannotRun
// termination): no dependency appearing later changes that, so its first
// back-off is the give-up, even while a Job runs. Any other exit is given up
// once the back-off reached its cap (crashLoopGiveUp restarts) with no Job of
// the same or an earlier phase still running; before that, the container may
// still be waiting for a dependency that is starting.
func crashGivenUp(s containerStatus, in rolloutInputs) (cannotRun, givenUp bool) {
	if s.State.Waiting == nil || s.State.Waiting.Reason != "CrashLoopBackOff" {
		return false, false
	}
	if t := s.LastState.Terminated; t != nil && s.RestartCount > 0 {
		if t.ExitCode == 126 || t.ExitCode == 127 || t.Reason == "StartError" || t.Reason == "ContainerCannotRun" {
			return true, true
		}
	}
	return false, s.RestartCount >= crashLoopGiveUp && len(in.RunningJobs) == 0
}

// containerRetrying reports a container that exited non-zero and is being
// retried by the kubelet, whether sampled terminated, in backoff or running again.
func containerRetrying(s containerStatus) bool {
	if s.State.Terminated != nil {
		return s.State.Terminated.ExitCode != 0
	}
	if s.State.Waiting != nil && s.State.Waiting.Reason == "CrashLoopBackOff" {
		return true
	}
	return s.RestartCount > 0 && s.LastState.Terminated != nil && s.LastState.Terminated.ExitCode != 0
}

// lastExit names an init container's last exit code and message.
func lastExit(s containerStatus) string {
	t := s.State.Terminated
	if t == nil {
		t = s.LastState.Terminated
	}
	if t == nil {
		return "no exit recorded"
	}
	text := fmt.Sprintf("last exit %d %s", t.ExitCode, t.Reason)
	if t.Message != "" {
		text += ": " + clip(strings.TrimSpace(t.Message), 120)
	}
	return text
}

func describeStatus(prefix string, c containerStatus) string {
	var b strings.Builder
	b.WriteString(prefix + c.Name)
	switch {
	case c.State.Waiting != nil:
		reason := c.State.Waiting.Reason
		if reason == "" {
			reason = "waiting"
		}
		fmt.Fprintf(&b, " waiting (%s)", reason)
		if c.State.Waiting.Message != "" {
			fmt.Fprintf(&b, " %s", clip(c.State.Waiting.Message, 120))
		}
	case c.State.Terminated != nil:
		fmt.Fprintf(&b, " terminated (exit %d %s)", c.State.Terminated.ExitCode, c.State.Terminated.Reason)
	case c.State.Running != nil:
		fmt.Fprintf(&b, " running (ready=%t)", c.Ready)
	default:
		b.WriteString(" not started")
	}
	if c.RestartCount > 0 {
		fmt.Fprintf(&b, " restarts=%d", c.RestartCount)
		if t := c.LastState.Terminated; t != nil {
			fmt.Fprintf(&b, " last exit %d %s", t.ExitCode, t.Reason)
		}
	}
	return b.String()
}

func assessRollout(resourceID string, podsJSON, eventsJSON []byte, now time.Time, in rolloutInputs) rolloutAssessment {
	var list struct {
		Items []podObject `json:"items"`
	}
	if json.Unmarshal(podsJSON, &list) != nil {
		return rolloutAssessment{}
	}
	var eventList struct {
		Items []rolloutEvent `json:"items"`
	}
	_ = json.Unmarshal(eventsJSON, &eventList)
	workload := resourceID[strings.LastIndex(resourceID, "/")+1:]
	podNames := map[string]bool{}
	for _, pod := range list.Items {
		podNames[pod.Metadata.Name] = true
	}
	podEvents := map[string][]rolloutEvent{}
	var controllerEvents []rolloutEvent
	for _, event := range eventList.Items {
		switch {
		case event.InvolvedObject.Kind == "Pod" && podNames[event.InvolvedObject.Name]:
			podEvents[event.InvolvedObject.Name] = append(podEvents[event.InvolvedObject.Name], event)
		case event.InvolvedObject.Kind != "Pod" && strings.HasPrefix(event.InvolvedObject.Name, workload):
			controllerEvents = append(controllerEvents, event)
		}
	}
	if len(list.Items) == 0 {
		a := rolloutAssessment{Detail: "no pods exist for the workload"}
		if len(controllerEvents) > 0 {
			a.Detail += "; " + eventLines(controllerEvents)
		}
		a.Advice = adviceNoPods
		a.Stuck = hasEvent(controllerEvents, "FailedCreate")
		return a
	}
	result := rolloutAssessment{Progressing: true}
	retryOnly, retryKind := true, ""
	advice := map[string]bool{}
	lines := []string{}
	var shownEvents []rolloutEvent
	for i, pod := range list.Items {
		if i == maxRolloutPods {
			lines = append(lines, fmt.Sprintf("... %d more pods", len(list.Items)-i))
			break
		}
		parts := []string{}
		for _, c := range pod.Status.Conditions {
			if c.Status == "False" && (c.Type == "PodScheduled" || c.Type == "Initialized" || c.Type == "ContainersReady") && c.Reason != "" {
				parts = append(parts, fmt.Sprintf("condition %s=False (%s)", c.Type, c.Reason))
			}
		}
		for _, c := range pod.Status.InitContainerStatuses {
			parts = append(parts, describeStatus("init ", c))
		}
		for _, c := range pod.Status.ContainerStatuses {
			parts = append(parts, describeStatus("", c))
		}
		verdict := assessPod(pod, podEvents[pod.Metadata.Name], now, in)
		if podReady(pod) {
			parts = append(parts, "ready")
		} else {
			parts = append(parts, verdict.notes...)
			if verdict.progress == "" {
				result.Progressing = false
			}
			if verdict.stuck {
				result.Stuck = true
				result.CrashLoop = result.CrashLoop || verdict.crash
				if verdict.retry == "" {
					retryOnly = false
				} else if retryKind != retryInit {
					retryKind = verdict.retry
				}
			}
			if len(verdict.advice) == 0 && verdict.progress == "" {
				// No failure evidence and no progress either: an unready pod with nothing to wait for.
				verdict.advice = []string{"the pod shows no sign of starting: check its events and conditions"}
			}
			for _, a := range verdict.advice {
				if !advice[a] {
					advice[a] = true
					if result.Advice != "" {
						result.Advice += "; "
					}
					result.Advice += a
				}
			}
		}
		shownEvents = append(shownEvents, podEvents[pod.Metadata.Name]...)
		lines = append(lines, fmt.Sprintf("pod %s phase=%s %s", pod.Metadata.Name, pod.Status.Phase, strings.Join(parts, ", ")))
	}
	detail := strings.Join(lines, "; ")
	if text := eventLines(shownEvents); text != "" {
		detail += "; events: " + text
	}
	if runes := []rune(detail); len(runes) > maxRolloutDetail {
		detail = string(runes[:maxRolloutDetail]) + "..."
	}
	result.Detail = detail
	if result.Stuck && retryOnly {
		result.RetryKind = retryKind
	}
	return result
}

// eventLines renders the last few distinct warning events.
func eventLines(events []rolloutEvent) string {
	seen := map[string]bool{}
	lines := []string{}
	for i := len(events) - 1; i >= 0 && len(lines) < maxRolloutEvents; i-- {
		line := events[i].Reason + ": " + clip(strings.TrimSpace(events[i].Message), 160)
		if !seen[line] {
			seen[line] = true
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, " | ")
}

func clip(s string, max int) string {
	if runes := []rune(s); len(runes) > max {
		return string(runes[:max]) + "..."
	}
	return s
}

// crashLogs reads the last log lines of up to maxCrashLogs unready containers
// that exited non-zero, from their previous (crashed) run, so the failure
// carries the cause the exit code alone does not name. Logs are best effort:
// a container whose log cannot be read is skipped.
func (b CommandBackend) crashLogs(resourceID string, podsJSON []byte) string {
	var list struct {
		Items []podObject `json:"items"`
	}
	if json.Unmarshal(podsJSON, &list) != nil {
		return ""
	}
	namespace := strings.Split(resourceID, "/")[1]
	var sections []string
	for _, pod := range list.Items {
		if podReady(pod) {
			continue
		}
		for _, statuses := range [][]containerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
			for _, s := range statuses {
				if len(sections) == maxCrashLogs {
					return strings.Join(sections, " ")
				}
				if s.Ready || !containerRetrying(s) {
					continue
				}
				args := []string{"logs", pod.Metadata.Name, "--namespace", namespace, "--container=" + s.Name, fmt.Sprintf("--tail=%d", crashLogLines)}
				if s.State.Terminated == nil {
					args = append(args, "--previous")
				}
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				output, err := b.run(ctx, b.kubectl(), b.kubectlArgs(args...), nil)
				cancel()
				text := strings.TrimSpace(string(output))
				if err != nil || text == "" {
					continue
				}
				if len(text) > maxCrashLogBytes {
					cut := len(text) - maxCrashLogBytes
					for cut < len(text) && !utf8.RuneStart(text[cut]) {
						cut++
					}
					text = "..." + text[cut:]
				}
				sections = append(sections, fmt.Sprintf("Last log lines of pod %s container %s (previous run, %s): %s", pod.Metadata.Name, s.Name, lastExit(s), text))
			}
		}
	}
	return strings.Join(sections, " ")
}
