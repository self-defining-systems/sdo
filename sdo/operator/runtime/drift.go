package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"

	"sdo.dev/operator/sdk"
	"sdo.dev/operator/sdk/program"
)

const maxDriftFields = 12

type DriftClassifier struct{}

type DriftControllerConfig struct {
	Inventory bool

	Events interface{ TakeObjectChanges() []ObjectChange }
	Source interface {
		AcceptedManifests(context.Context, string, string) ([]*unstructured.Unstructured, error)
	}
	Client      kubernetes.Interface
	View        func(sdk.DetectionContext) program.ReadView
	BatchWindow time.Duration
}

func (c *Controller) ConfigureDrift(config DriftControllerConfig) {
	c.drift = &config
	c.adoptionNeeded = config.Source != nil && config.Client != nil
}

func (c *Controller) processDrift(ctx context.Context, now time.Time, snapshot sdk.DetectionContext, changes []ObjectChange) {
	if c.drift == nil || c.drift.View == nil {
		return
	}
	view := c.drift.View(snapshot)
	classifier := DriftClassifier{}
	defer c.clearRestoredDrift(now, view, changes)
	for _, change := range changes {
		object := change.New
		if object == nil {
			object = change.Old
		}
		if object != nil {
			ref := sdk.ObjectRef{APIVersion: object.GetAPIVersion(), Kind: object.GetKind(), Namespace: object.GetNamespace(), Name: object.GetName()}
			if ref.Namespace != view.Namespace() && !driftRefAllowed(view, ref) {
				if scopedRefDeclared(view, ref) {
					c.retryDrift(now, change, errScopedObservationPending)
				}
				continue
			}
		}
		event, err := classifier.Classify(ctx, change, view, now)
		if err != nil {
			if abandoned := c.retryDrift(now, change, err); abandoned != nil && c.OnError != nil {
				c.OnError(abandoned)
			}
			if c.OnError != nil {
				c.OnError(err)
			}
		} else {
			c.driftRetryCleared(change)
		}
		if event != nil && c.drift.Inventory && sourceInventoryKind(object) && event.Source == "absent from accepted source" {
			continue
		}
		if event == nil {
			continue
		}
		c.appendDriftEvent(*event)
		if event.Classification == sdk.DriftUnexplained {
			c.queueUnexplainedFinding(now, *event)
		}
	}

}

// appendDriftEvent adds an event to the bounded history. It keeps what was seen
// healthy for the object: a new write does not change what that content was.
func (c *Controller) appendDriftEvent(event sdk.DriftEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, earlier := range c.driftEvents {
		if earlier.Ref == event.Ref && earlier.HealthyContent != "" {
			event.HealthyContent, event.HealthyContentSince = earlier.HealthyContent, earlier.HealthyContentSince
		}
	}
	c.driftEvents = append(c.driftEvents, event)
	if len(c.driftEvents) > 40 {
		c.driftEvents = append([]sdk.DriftEvent(nil), c.driftEvents[len(c.driftEvents)-40:]...)
	}
}

func safeDriftText(value string) string {
	words := strings.Fields(value)
	for index, word := range words {
		path := strings.Trim(word, `"'(),;`)
		if filepath.IsAbs(path) {
			words[index] = "[path]"
		}
	}
	return bounded(strings.Join(words, " "))
}

// Classify admits changed declared SDO fields, post-acceptance additions and reviewed source-absent kinds.
// Neither admission path judges whether unexplained drift is a fault.
func (c DriftClassifier) Classify(ctx context.Context, change ObjectChange, view program.ReadView, now time.Time) (*sdk.DriftEvent, error) {
	object := change.New
	if object == nil {
		object = change.Old
	}
	if object == nil || change.Initial || view == nil {
		return nil, nil
	}
	ref := sdk.ObjectRef{APIVersion: object.GetAPIVersion(), Kind: object.GetKind(), Namespace: object.GetNamespace(), Name: object.GetName()}
	if !driftRefAllowed(view, ref) || ref.Name == "" {
		return nil, nil
	}
	// Foreign admission is independent of field-manager attribution. Restrict
	// it to reviewed effect-bearing kinds and suppress controller churn.
	if foreignDriftCandidate(change) {
		diff, err := declaredSourceDiff(view, ref)
		if err != nil {
			return nil, fmt.Errorf("compare %s/%s with accepted source: %w", ref.Kind, ref.Name, err)
		}
		if diff.SourceAbsent {
			if !diff.Changed && change.New != nil {
				return nil, nil
			}
			paths := make([]string, 0)
			for path := range flattenDriftObject(change.New) {
				paths = append(paths, path)
			}
			sort.Strings(paths)
			manager, operation, managerAt := changedDriftManager(change, paths, "unknown")
			event := &sdk.DriftEvent{Ref: ref, Source: "absent from accepted source", Manager: manager, Operation: operation, ManagerAt: managerAt,
				ObservedAt: now.UTC(), Classification: sdk.DriftUnexplained,
				Fields: []sdk.DriftField{{Path: "spec", Old: foreignDriftSpec(change.Old), New: foreignDriftSpec(change.New)}},
			}
			return event, nil
		}

		if (sdk.ObservationTarget{Kind: ref.Kind}).Cluster() && diff.Changed {
			return &sdk.DriftEvent{Ref: ref, Source: "accepted scoped configuration", ObservedAt: now.UTC(), Classification: sdk.DriftUnexplained, Fields: scopedDriftFields(change)}, nil
		}
	}
	owner := change.Old
	if owner == nil {
		owner = change.New
	}
	owned := ownedDriftPaths(owner, sdk.DeployerFieldManager)
	if change.Adoption {
		owned = flattenDriftPaths(change.Old)
	}
	before := flattenDriftObject(change.Old)
	after := flattenDriftObject(change.New)
	// Status/resource-version churn cannot introduce configuration drift. Avoid
	// source rendering (an API dry run) for these frequent watch updates.
	if reflect.DeepEqual(before, after) {
		return nil, nil
	}
	paths := make([]string, 0)
	for path := range before {
		if !reflect.DeepEqual(before[path], after[path]) && ownsDriftPath(owned, path) {
			paths = append(paths, path)
		}
	}
	for path := range after {
		if _, exists := before[path]; !exists && ownsDriftPath(owned, path) {
			paths = append(paths, path)
		}
	}
	// A deletion cannot introduce fields, so only the deleted object's own
	// absence is left to judge. Absence is an observation: accepted source
	// still declaring the object makes the deletion drift, whoever owned its
	// fields. Surviving objects still need addition checks even when the
	// deployer owns none of their changed paths.
	if len(paths) == 0 && change.New == nil {
		diff, err := declaredSourceDiff(view, ref)
		if err != nil {
			return nil, fmt.Errorf("compare %s/%s with accepted source: %w", ref.Kind, ref.Name, err)
		}
		if !diff.MissingButInSource() {
			return nil, nil
		}
		manager, operation, managerAt := changedDriftManager(change, nil, "unknown")
		return &sdk.DriftEvent{Ref: ref, Source: "differs from accepted manifest", Manager: manager, Operation: operation, ManagerAt: managerAt, ObservedAt: now.UTC(), Classification: sdk.DriftUnexplained,
			Fields: []sdk.DriftField{{Path: "metadata.name", Old: ref.Name, Source: ref.Name, New: "absent"}}}, nil
	}
	// Comparison, rather than deployer ownership, owns the additions policy.
	// A writer can add effect-bearing fields that the deployer never owned.
	diff, err := declaredSourceDiff(view, ref)
	if err != nil {
		return nil, fmt.Errorf("compare %s/%s with accepted source: %w", ref.Kind, ref.Name, err)
	}
	if !diff.Changed || diff.SourceAbsent {
		return nil, nil
	}
	sourceValues := map[string]any{}
	if sourceObject, _, err := diff.Sides(); err == nil && sourceObject != nil {
		source := &unstructured.Unstructured{Object: sourceObject}
		sourceValues = flattenDriftObject(source)
		if change.New != nil {
			added, additionErr := sourceDriftAdditions(view, ref, change.New, source)
			if additionErr != nil {
				return nil, additionErr
			}
			seen := map[string]bool{}
			for _, path := range paths {
				seen[path] = true
			}
			for _, path := range added {
				if !seen[path] && !reflect.DeepEqual(before[path], after[path]) {
					paths = append(paths, path)
				}
			}
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	sort.Strings(paths)
	manager, operation, managerAt := changedDriftManager(change, paths, sdk.DeployerFieldManager)
	event := &sdk.DriftEvent{Ref: ref, Fields: make([]sdk.DriftField, 0, min(len(paths), maxDriftFields)), Source: "differs from accepted manifest", Manager: manager, Operation: operation, ManagerAt: managerAt, ObservedAt: now.UTC(), Classification: sdk.DriftUnexplained}
	for _, path := range paths[:min(len(paths), maxDriftFields)] {
		event.Fields = append(event.Fields, sdk.DriftField{Path: path, Old: renderDriftValue(path, before[path]), Source: renderDriftValue(path, sourceValues[path]), New: renderDriftValue(path, after[path])})
	}
	if change.Adoption {
		return event, nil
	}
	return event, nil
}

// The allowlist grows only with an impact argument and controller-churn tests.
func foreignDriftCandidate(change ObjectChange) bool {
	object := change.New
	if object == nil {
		if change.Old == nil || !(sdk.ObservationTarget{Kind: change.Old.GetKind()}).Cluster() {
			return false
		}
		object = change.Old
	}
	if !foreignDriftKind(object) {
		return false
	}
	if metav1.GetControllerOf(object) != nil {
		return false
	}
	return change.Old == nil || change.New == nil || foreignDriftSpec(change.Old) != foreignDriftSpec(change.New)
}

func foreignDriftKind(object *unstructured.Unstructured) bool {
	return object != nil && (object.GetAPIVersion() == "networking.k8s.io/v1" && object.GetKind() == "NetworkPolicy" || object.GetAPIVersion() == "admissionregistration.k8s.io/v1" && (object.GetKind() == "MutatingWebhookConfiguration" || object.GetKind() == "ValidatingWebhookConfiguration"))
}

func foreignDriftSpec(object *unstructured.Unstructured) string {
	if object == nil {
		return ""
	}
	value := object.Object["spec"]
	if (sdk.ObservationTarget{Kind: object.GetKind()}).Cluster() {
		value = object.Object["webhooks"]
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func flattenDriftObject(object *unstructured.Unstructured) map[string]any {
	result := map[string]any{}
	if object == nil {
		return result
	}
	var walk func(string, any)
	walk = func(path string, value any) {
		switch typed := value.(type) {
		case map[string]any:
			for key, child := range typed {
				next := key
				if path != "" {
					next = path + "." + key
				}
				walk(next, child)
			}
		case []any:
			for index, child := range typed {
				walk(fmt.Sprintf("%s[%d]", path, index), child)
			}
		default:
			result[path] = typed
		}
	}
	for key, value := range comparableFields(object.Object) {
		walk(key, value)
	}
	return result
}

func flattenDriftPaths(object *unstructured.Unstructured) map[string]bool {
	paths := map[string]bool{}
	for path := range flattenDriftObject(object) {
		paths[path] = true
	}
	return paths
}

func renderDriftValue(path string, value any) string {
	if value == nil {
		return ""
	}
	if strings.HasPrefix(path, "data.") || strings.HasPrefix(path, "binaryData.") {
		return digestJSON(value)
	}
	if value, ok := value.(string); ok {
		return safeDriftText(value)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return bounded(string(encoded))
}

func ownedDriftPaths(object *unstructured.Unstructured, manager string) map[string]bool {
	owned := map[string]bool{}
	if object == nil {
		return owned
	}
	for _, entry := range object.GetManagedFields() {
		if entry.Manager != manager || entry.Operation != metav1.ManagedFieldsOperationApply || entry.FieldsV1 == nil {
			continue
		}
		var fields map[string]any
		if json.Unmarshal(entry.FieldsV1.Raw, &fields) == nil {
			walkOwnedFields(fields, object.Object, "", owned)
		}
	}
	return owned
}

func walkOwnedFields(fields map[string]any, object any, path string, owned map[string]bool) {
	if len(fields) == 0 && path != "" {
		owned[path] = true
		return
	}
	for key, raw := range fields {
		child, _ := raw.(map[string]any)
		switch {
		case strings.HasPrefix(key, "f:"):
			name := strings.TrimPrefix(key, "f:")
			next := name
			if path != "" {
				next = path + "." + name
			}
			current, _ := object.(map[string]any)
			walkOwnedFields(child, current[name], next, owned)
		case strings.HasPrefix(key, "k:"):
			var selector map[string]any
			if json.Unmarshal([]byte(strings.TrimPrefix(key, "k:")), &selector) != nil {
				continue
			}
			items, _ := object.([]any)
			for index, item := range items {
				candidate, _ := item.(map[string]any)
				matches := true
				for name, expected := range selector {
					if fmt.Sprint(candidate[name]) != fmt.Sprint(expected) {
						matches = false
					}
				}
				if matches {
					walkOwnedFields(child, item, fmt.Sprintf("%s[%d]", path, index), owned)
				}
			}
		}
	}
}

func ownsDriftPath(owned map[string]bool, path string) bool {
	for candidate := range owned {
		if path == candidate || strings.HasPrefix(path, candidate+".") || strings.HasPrefix(path, candidate+"[") {
			return true
		}
	}
	return false
}

func changedDriftManager(change ObjectChange, paths []string, fallback string) (string, string, *time.Time) {
	if change.New == nil {
		return "unknown", "delete", nil
	}
	old := map[string]metav1.ManagedFieldsEntry{}
	if change.Old != nil {
		for _, entry := range change.Old.GetManagedFields() {
			if entry.FieldsV1 != nil {
				old[entry.Manager+"/"+string(entry.Operation)] = entry
			}
		}
	}
	for _, entry := range change.New.GetManagedFields() {
		prior := old[entry.Manager+"/"+string(entry.Operation)]
		if entry.FieldsV1 == nil || entry.Manager == sdk.DeployerFieldManager || prior.FieldsV1 != nil && string(prior.FieldsV1.Raw) == string(entry.FieldsV1.Raw) && reflect.DeepEqual(prior.Time, entry.Time) {
			continue
		}
		owned := ownedDriftPathsForEntry(change.New, entry)
		for _, path := range paths {
			if ownsDriftPath(owned, path) {
				if entry.Time != nil {
					at := entry.Time.Time.UTC()
					return entry.Manager, string(entry.Operation), &at
				}
				return entry.Manager, string(entry.Operation), nil
			}
		}
	}
	for _, entry := range change.New.GetManagedFields() {
		if entry.Manager == sdk.DeployerFieldManager && entry.Time != nil {
			at := entry.Time.Time.UTC()
			return entry.Manager, string(entry.Operation), &at
		}
	}
	if fallback == "unknown" {
		return "unknown", "", nil
	}
	return fallback, string(metav1.ManagedFieldsOperationApply), nil
}

func ownedDriftPathsForEntry(object *unstructured.Unstructured, entry metav1.ManagedFieldsEntry) map[string]bool {
	owned := map[string]bool{}
	var fields map[string]any
	if entry.FieldsV1 != nil && json.Unmarshal(entry.FieldsV1.Raw, &fields) == nil {
		walkOwnedFields(fields, object.Object, "", owned)
	}
	return owned
}

func (c *Controller) queueUnexplainedFinding(now time.Time, event sdk.DriftEvent) {
	encoded, _ := json.Marshal(event)
	finding := sdk.Finding{DetectorID: "drift.unexplained", RuleID: "unexplained", Status: sdk.FindingActive, Severity: sdk.SeverityLatent,
		Summary: "unexplained drift; in the app namespace restore accepted-source differences unless positive evidence shows intended drift, then verify", Evidence: bounded(string(encoded)), PrimaryResource: event.Ref, ParameterBindings: map[string]sdk.ObjectRef{"resource": event.Ref}, Metadata: map[string]any{"drift_event": event}}
	finding.Fingerprint = fmt.Sprintf("%s/%x", FindingFingerprint(finding), sha256.Sum256([]byte(driftEventKey(event))))
	c.observeUnexplainedDrift(now, finding)
	// Drift is a clue: it joins an incident before launch and is otherwise
	// read live; it never opens an incident.
	c.attachBeforeLaunch([]sdk.Finding{finding}, false)
}

// Record activation before attaching to the moving incident so an
// after-dispatch activation is seen exactly once.
func (c *Controller) observeUnexplainedDrift(now time.Time, finding sdk.Finding) {
	findings := []sdk.Finding{finding}
	for _, state := range c.tracker.Snapshot() {
		if state.DetectorID == finding.DetectorID && state.Active && FindingFingerprint(state.Finding) != FindingFingerprint(finding) {
			findings = append(findings, state.Finding)
		}
	}
	c.tracker.SetPolicy(finding.DetectorID, 1, 1, 0)
	changes := c.tracker.Observe(now, finding.DetectorID, findings)
	// Raising the clue compared the object with accepted source just now.
	c.markDriftClueChecked(FindingStateKey(finding.DetectorID, FindingFingerprint(finding)), now)
	c.recordEvaluation(finding.DetectorID, now, findings, nil)
	c.recordFiring(sdk.DetectorSpec{ID: finding.DetectorID, Class: sdk.DetectorClassLearned, Owner: sdk.DetectorOwnerResponder}, now, findings, changes)
}

func driftRefAllowed(view program.ReadView, ref sdk.ObjectRef) bool {
	if ref.Namespace == view.Namespace() {
		return true
	}
	scoped, ok := view.(interface{ ScopedRefAllowed(sdk.ObjectRef) bool })
	return ok && scoped.ScopedRefAllowed(ref)
}

func scopedDriftFields(change ObjectChange) []sdk.DriftField {
	before, after := flattenDriftObject(change.Old), flattenDriftObject(change.New)
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	ordered := []string{}
	for k := range keys {
		if !reflect.DeepEqual(before[k], after[k]) {
			ordered = append(ordered, k)
		}
	}
	sort.Strings(ordered)
	fields := []sdk.DriftField{}
	for _, k := range ordered {
		if len(fields) == maxDriftFields {
			break
		}
		a, _ := json.Marshal(before[k])
		b, _ := json.Marshal(after[k])
		fields = append(fields, sdk.DriftField{Path: k, Old: bounded(string(a)), New: bounded(string(b))})
	}
	return fields
}

// driftRetryPolicy is the schedule of a change whose classification could not
// complete: each failure doubles the wait from First to Max, and the change is
// abandoned Bound after its first failure (the controller names it and stops).
var driftRetryPolicy = boundedRetry{First: 2 * time.Second, Max: 30 * time.Second, Bound: 2 * time.Minute}

// errScopedObservationPending is the cause of retrying a declared scoped
// target that is not yet observed.
var errScopedObservationPending = errors.New("scoped observation is not available yet")

// deferredDrift is a change waiting out its backoff, with the oldest
// pre-image seen for the object.
type deferredDrift struct {
	change ObjectChange
	due    time.Time
}

func driftChangeKey(change ObjectChange) string {
	object := change.New
	if object == nil {
		object = change.Old
	}
	if object == nil {
		return ""
	}
	return object.GetAPIVersion() + "/" + object.GetKind() + "/" + object.GetNamespace() + "/" + object.GetName()
}

// retryDrift schedules change for another classification after its backoff,
// keeping the oldest pre-image. A permanent cause (classifyPermanent) is not
// retried: the caller has reported it. When the change's bound has passed it
// is dropped and the returned error says so.
func (c *Controller) retryDrift(now time.Time, change ObjectChange, cause error) error {
	key := driftChangeKey(change)
	if key == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if classifyPermanent(cause) {
		c.forgetDriftRetryLocked(key)
		return nil
	}
	next, exhausted := c.driftRetries.failed(key, now)
	if exhausted {
		delete(c.driftDeferred, key)
		return fmt.Errorf("drift_classification_abandoned: %s after %s: %w", key, driftRetryPolicy.Bound, cause)
	}
	if queued, ok := c.driftDeferred[key]; ok {
		change.Old = queued.change.Old
	}
	if c.driftDeferred == nil {
		c.driftDeferred = map[string]deferredDrift{}
	}
	c.driftDeferred[key] = deferredDrift{change: change, due: next}
	return nil
}

// driftRetryCleared forgets a change that classified.
func (c *Controller) driftRetryCleared(change ObjectChange) {
	key := driftChangeKey(change)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forgetDriftRetryLocked(key)
}

func (c *Controller) forgetDriftRetryLocked(key string) {
	c.driftRetries.cleared(key)
	delete(c.driftDeferred, key)
}

// dueDriftRetries adds the deferred changes whose backoff has passed to the
// changes the step took. A change observed again meanwhile keeps its newer
// state and takes the retained pre-image.
func (c *Controller) dueDriftRetries(now time.Time, taken []ObjectChange) []ObjectChange {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, deferred := range c.driftDeferred {
		if deferred.due.After(now) {
			continue
		}
		delete(c.driftDeferred, key)
		merged := false
		for i := range taken {
			if driftChangeKey(taken[i]) == key {
				taken[i].Old = deferred.change.Old
				merged = true
			}
		}
		if !merged {
			taken = append(taken, deferred.change)
		}
	}
	return taken
}

// driftRetryWake returns the earliest deferred retry when it is before next.
func (c *Controller) driftRetryWake(next time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, deferred := range c.driftDeferred {
		if next.IsZero() || deferred.due.Before(next) {
			next = deferred.due
		}
	}
	return next
}

func scopedRefDeclared(view any, ref sdk.ObjectRef) bool {
	t := sdk.ObservationTarget{APIVersion: ref.APIVersion, Kind: ref.Kind, Namespace: ref.Namespace}
	if t.Cluster() {
		t.Name = ref.Name
	}
	for _, status := range sdk.ScopedSource(view).ObservationStatuses() {
		if status.Target == t {
			return true
		}
	}
	return false
}

// driftClueRecheck bounds how often an active unexplained-drift clue on an
// object that did not change is compared with accepted source again.
const driftClueRecheck = time.Minute

func (c *Controller) markDriftClueChecked(key string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.driftClueChecked == nil {
		c.driftClueChecked = map[string]time.Time{}
	}
	c.driftClueChecked[key] = now
}

// clearRestoredDrift clears every active unexplained-drift clue whose drifted
// fields match accepted source again, however it was raised (a live drift
// event, a restart's restored state) and whether or not an incident is open.
// A clue has no scheduled detector to clear it, so this is its clear path.
// The object's own configuration change prompts the comparison at once; a
// restore the controller did not see as a change is found on a bounded
// recheck. Source-inventory clues are recomputed and cleared by
// observeSourceInventory; closure rechecks the incident's clues itself.
func (c *Controller) clearRestoredDrift(now time.Time, view program.ReadView, changes []ObjectChange) {
	touched := map[sdk.ObjectRef]bool{}
	for _, change := range changes {
		if change.Old != nil && change.New != nil && reflect.DeepEqual(flattenDriftObject(change.Old), flattenDriftObject(change.New)) {
			continue
		}
		for _, object := range []*unstructured.Unstructured{change.Old, change.New} {
			if object != nil {
				touched[sdk.ObjectRef{APIVersion: object.GetAPIVersion(), Kind: object.GetKind(), Namespace: object.GetNamespace(), Name: object.GetName()}] = true
			}
		}
	}
	active := map[string]bool{}
	for key, state := range c.tracker.Snapshot() {
		if state.DetectorID != "drift.unexplained" || !state.Active || inventoryFinding(state.Finding) {
			continue
		}
		active[key] = true
		c.mu.Lock()
		checked, known := c.driftClueChecked[key]
		c.mu.Unlock()
		due := !known || now.Sub(checked) >= driftClueRecheck || touched[state.Finding.PrimaryResource] && checked.Before(now)
		if !due {
			continue
		}
		c.markDriftClueChecked(key, now)
		events := driftEventsForFindings(nil, []sdk.Finding{state.Finding})
		diff, err := declaredSourceDiff(view, state.Finding.PrimaryResource)
		if err != nil || len(events) != 1 || !sourceDriftRestored(diff, events) {
			continue
		}
		changes := c.tracker.ObserveBinding(now, state.Finding, false)
		c.batcher.RemoveKeys(changes.Cleared)
		c.recordFiring(sdk.DetectorSpec{ID: state.DetectorID, Class: sdk.DetectorClassLearned, Owner: sdk.DetectorOwnerResponder}, now, nil, changes)
		delete(active, key)
	}
	c.mu.Lock()
	for key := range c.driftClueChecked {
		if !active[key] {
			delete(c.driftClueChecked, key)
		}
	}
	c.mu.Unlock()
}
