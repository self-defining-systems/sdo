package runtime

import (
	"fmt"
	"slices"
	"sort"
	"time"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/wire"
	"sdo.dev/operator/sdk"
)

// Detector firing telemetry is a durable, append-only record of whether and
// when each detector fired. It is operational telemetry, not operational
// memory: it never enters .sdo/, carries no benchmark labels or verdicts, and
// is derived only from the controller's own deterministic firing state.

// FiringSchemaVersion is the const rule of FiringRecord.schema_version.
var FiringSchemaVersion = wire.StringConst(&contracts.FiringRecord{}, "schema_version")

const (
	// DefaultFiringStreamBytes bounds each stream file; with one rotated
	// predecessor the stream never exceeds twice this size.
	DefaultFiringStreamBytes int64 = 4 << 20
	// maxTimelineEntries bounds the per-incident timeline kept in controller state.
	maxTimelineEntries = 64
)

type FiringEvent string

const (
	// FiringActivated: a finding reached its firing threshold.
	FiringActivated FiringEvent = "activated"
	// FiringCleared: an active finding reached its clear threshold.
	FiringCleared FiringEvent = "cleared"
	// FiringNotPersisted: a finding was flagged but disappeared before the
	// persistence policy's firing threshold, so it never activated.
	FiringNotPersisted FiringEvent = "not_persisted"
	// FiringBatched: an activated finding became part of a dispatched incident batch.
	FiringBatched FiringEvent = "batched"
)

type FiringRelation string

const (
	// RelationBeforeDispatch: the finding was part of the batch the responder received.
	RelationBeforeDispatch FiringRelation = "before_dispatch"
	// RelationAfterDispatch: the finding activated while an incident's responder was in flight.
	RelationAfterDispatch FiringRelation = "after_dispatch"
	// RelationNoIncident: no incident was open, or the finding never joined one.
	RelationNoIncident FiringRelation = "no_incident"
)

// FiringSink receives firing records. Record must be idempotent in
// FiringRecord.event_id: a controller that crashes between emitting a record and
// persisting its state replays the same transition with the same id.
type FiringSink interface {
	Record(*contracts.FiringRecord) error
}

// firingEventID derives a content-addressed firing event id from a transition's
// durable content.
func firingEventID(parts ...string) string {
	return contentAddressedID(parts...)
}

// FileFiringSink is the detector firing stream's durable sink. It is a thin
// typed wrapper over the shared durableEventStream, so it inherits that stream's
// bounded rotation, torn-line repair, content-addressed deduplication, and
// StartFresh archival.
type FileFiringSink struct {
	stream *durableEventStream
}

func NewFileFiringSink(path string, maxBytes int64) (*FileFiringSink, error) {
	stream, err := openDurableEventStream(path, maxBytes)
	if err != nil {
		return nil, err
	}
	return &FileFiringSink{stream: stream}, nil
}

func (s *FileFiringSink) Record(record *contracts.FiringRecord) error {
	payload, err := wire.MarshalFull(record)
	if err != nil {
		return err
	}
	return s.stream.append(record.GetEventId(), payload)
}

// StartFresh archives a stream left by an earlier controller lifecycle.
func (s *FileFiringSink) StartFresh() error {
	return s.stream.StartFresh()
}

// DetectorTimelineEntry summarizes one finding's firing history within the
// current incident window. It is carried in the incident closure.
type DetectorTimelineEntry struct {
	DetectorID          string
	DetectorClass       string
	Owner               string
	RuleID              string
	Fingerprint         string
	ParameterBindings   map[string]sdk.ObjectRef
	SurfacedPlaybookIDs []string
	FirstActivatedAt    time.Time
	LastSeenAt          time.Time
	ClearedAt           *time.Time
	Relation            FiringRelation
	Activations         int
}

func (entry DetectorTimelineEntry) key() string {
	return FindingStateKey(entry.DetectorID, entry.Fingerprint)
}

// timelineSummary derives the three analysis booleans from a timeline.
func timelineSummary(timeline []DetectorTimelineEntry) (before bool, after bool, onlyHealth bool) {
	incident := false
	for _, entry := range timeline {
		if entry.DetectorClass == string(sdk.DetectorClassHealth) {
			continue
		}
		incident = true
		switch entry.Relation {
		case RelationBeforeDispatch:
			before = true
		case RelationAfterDispatch:
			after = true
		}
	}
	return before, after, len(timeline) > 0 && !incident
}

func sortTimeline(timeline []DetectorTimelineEntry) {
	sort.SliceStable(timeline, func(left int, right int) bool {
		if !timeline[left].FirstActivatedAt.Equal(timeline[right].FirstActivatedAt) {
			return timeline[left].FirstActivatedAt.Before(timeline[right].FirstActivatedAt)
		}
		return timeline[left].key() < timeline[right].key()
	})
}

func cloneTimeline(timeline []DetectorTimelineEntry) []DetectorTimelineEntry {
	if len(timeline) == 0 {
		return nil
	}
	result := make([]DetectorTimelineEntry, len(timeline))
	for index, entry := range timeline {
		entry.ParameterBindings = cloneBindings(entry.ParameterBindings)
		entry.SurfacedPlaybookIDs = append([]string{}, entry.SurfacedPlaybookIDs...)
		if entry.ClearedAt != nil {
			clearedAt := *entry.ClearedAt
			entry.ClearedAt = &clearedAt
		}
		result[index] = entry
	}
	return result
}

func cloneBindings(bindings map[string]sdk.ObjectRef) map[string]sdk.ObjectRef {
	result := make(map[string]sdk.ObjectRef, len(bindings))
	for role, resource := range bindings {
		result[role] = resource
	}
	return result
}

// SetFiringSink attaches the detector firing telemetry sink.
func (c *Controller) SetFiringSink(sink FiringSink) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.firingSink = sink
}

// RestoredFromState reports whether AttachStateStore restored durable state, as
// opposed to starting a new controller lifecycle.
func (c *Controller) RestoredFromState() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stateRestored
}

// recordFiring emits telemetry for the transitions one detector's evaluation
// produced and maintains the incident timeline. It runs after batching
// decisions so a finding that joined an open incident is classified correctly.
func (c *Controller) recordFiring(spec sdk.DetectorSpec, now time.Time, findings []sdk.Finding, changes FindingChanges) {
	pages := c.symptomKeys(findings, changes)
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.pageSymptomsLocked(spec.ID, now, findings, changes, pages)

	automaticOwnsRepair := len(changes.Transitions) > 0 && c.pendingStageCapacityLocked() &&
		playbookWrote(c.awaitingAutomaticRecoveryLocked()) && c.learnedPassAllowedLocked()
	var openingKeys []string
	if automaticOwnsRepair {
		openingKeys = c.currentIncidentRequest.OpeningKeys
	}
	at := now.UTC()
	for _, finding := range findings {
		if finding.Status != sdk.FindingActive {
			continue
		}
		if index := c.timelineIndexLocked(spec.ID, FindingFingerprint(finding)); index >= 0 &&
			c.timeline[index].ClearedAt == nil {
			c.timeline[index].LastSeenAt = at
		}
	}
	for _, transition := range changes.Transitions {
		fingerprint := FindingFingerprint(transition.Finding)
		// The opening diagnosis already saw the initial opening alerts.
		changed := transition.Event == FiringCleared || transition.Event == FiringActivated &&
			(transition.Sequence > 1 || !slices.Contains(openingKeys, findingKey(transition.Finding)))
		if changed && automaticOwnsRepair {
			c.queueLearnedPassLocked()
		}
		incidentID, relation := c.classifyFindingLocked(spec.ID, transition.Finding)
		index := c.timelineIndexLocked(spec.ID, fingerprint)
		switch transition.Event {
		case FiringActivated:
			if index >= 0 {
				entry := &c.timeline[index]
				entry.ClearedAt = nil
				entry.LastSeenAt = at
				entry.Activations++
				entry.ParameterBindings = cloneBindings(transition.Finding.ParameterBindings)
				if entry.Relation != RelationBeforeDispatch {
					entry.Relation = relation
				}
				relation = entry.Relation
			} else {
				c.addTimelineEntryLocked(spec, transition.Finding, at, relation)
			}
		case FiringCleared:
			if index >= 0 {
				clearedAt := at
				c.timeline[index].ClearedAt = &clearedAt
				relation = c.timeline[index].Relation
			}
		}
		c.emitFiringLocked(transition.Event, spec.ID, transition.Finding, at, incidentID, relation,
			transition.FiringCount, transition.ClearCount,
			firingEventID(spec.ID, fingerprint, string(transition.Event), fmt.Sprint(transition.Sequence)))
	}
}

// classifyFindingLocked relates a finding to the open incident, if any.
func (c *Controller) classifyFindingLocked(detectorID string, finding sdk.Finding) (string, FiringRelation) {
	if c.currentIncidentRequest == nil || (!c.incidentOpen && !c.earlyReportPendingLocked()) {
		return "", RelationNoIncident
	}
	incidentID := c.currentIncidentRequest.IncidentID
	key := FindingStateKey(detectorID, FindingFingerprint(finding))
	if _, late := c.lateJoinedKeys[key]; late {
		return incidentID, RelationAfterDispatch
	}
	for _, existing := range c.currentIncidentRequest.Findings {
		if FindingStateKey(existing.DetectorID, FindingFingerprint(existing)) == key {
			return incidentID, RelationBeforeDispatch
		}
	}
	if !c.incidentDispatchedAt.IsZero() {
		return incidentID, RelationAfterDispatch
	}
	return incidentID, RelationNoIncident
}

// noteBatchedLocked marks findings that became part of an incident's batch.
// Activation records carry the relation known at activation time, usually
// no_incident because the batcher debounces; this settles it. A finding that
// joins after the responder launched stays after_dispatch: joining the open
// incident does not make it part of the dispatched request.
func (c *Controller) noteBatchedLocked(incidentID string, findings []sdk.Finding) {
	relation := RelationBeforeDispatch
	if !c.incidentDispatchedAt.IsZero() {
		relation = RelationAfterDispatch
	}
	for _, finding := range findings {
		fingerprint := FindingFingerprint(finding)
		if relation == RelationAfterDispatch {
			c.markLateJoinedLocked(FindingStateKey(finding.DetectorID, fingerprint))
		}
		spec := c.detectorSpecs[finding.DetectorID]
		if spec.ID == "" {
			spec.ID = finding.DetectorID
			spec.Class = sdk.DetectorClassLearned
			spec.Owner = sdk.DetectorOwnerResponder
		}
		if index := c.timelineIndexLocked(finding.DetectorID, fingerprint); index >= 0 {
			c.timeline[index].Relation = relation
		}
		firing := 0
		if state, ok := c.tracker.states[FindingStateKey(finding.DetectorID, fingerprint)]; ok {
			firing = state.FiringCount
		}
		c.emitFiringLocked(FiringBatched, spec.ID, finding, c.evaluationAt, incidentID, relation,
			firing, 0, firingEventID(incidentID, finding.DetectorID, fingerprint, string(FiringBatched)))
	}
}

func (c *Controller) markLateJoinedLocked(key string) {
	if c.lateJoinedKeys == nil {
		c.lateJoinedKeys = map[string]struct{}{}
	}
	c.lateJoinedKeys[key] = struct{}{}
}

func lateJoinedFromTimeline(timeline []DetectorTimelineEntry) map[string]struct{} {
	keys := map[string]struct{}{}
	for _, key := range afterDispatchKeys(timeline) {
		keys[key] = struct{}{}
	}
	return keys
}

// afterDispatchKeys lists, sorted, the finding keys that first activated
// while the incident's responder was in flight.
func afterDispatchKeys(timeline []DetectorTimelineEntry) []string {
	var keys []string
	for _, entry := range timeline {
		if entry.Relation == RelationAfterDispatch {
			keys = append(keys, entry.key())
		}
	}
	sort.Strings(keys)
	return slices.Compact(keys)
}

// arrivedAfterDispatchLocked reports whether a finding first activated while
// the open incident's responder was in flight.
func (c *Controller) arrivedAfterDispatchLocked(finding sdk.Finding) bool {
	if _, late := c.lateJoinedKeys[FindingStateKey(finding.DetectorID, FindingFingerprint(finding))]; late {
		return true
	}
	index := c.timelineIndexLocked(finding.DetectorID, FindingFingerprint(finding))
	return index >= 0 && c.timeline[index].Relation == RelationAfterDispatch
}

// pruneTimelineLocked drops entries that cleared before this incident opened
// and did not join its batch; they are unrelated blips.
func (c *Controller) pruneTimelineLocked(batch []sdk.Finding) {
	inBatch := make(map[string]struct{}, len(batch))
	for _, finding := range batch {
		inBatch[FindingStateKey(finding.DetectorID, FindingFingerprint(finding))] = struct{}{}
	}
	kept := c.timeline[:0]
	for _, entry := range c.timeline {
		if _, ok := inBatch[entry.key()]; ok || entry.ClearedAt == nil {
			kept = append(kept, entry)
		}
	}
	c.timeline = kept
}

func (c *Controller) timelineIndexLocked(detectorID string, fingerprint string) int {
	for index := range c.timeline {
		if c.timeline[index].DetectorID == detectorID && c.timeline[index].Fingerprint == fingerprint {
			return index
		}
	}
	return -1
}

func (c *Controller) addTimelineEntryLocked(
	spec sdk.DetectorSpec, finding sdk.Finding, at time.Time, relation FiringRelation,
) {
	if len(c.timeline) >= maxTimelineEntries {
		// Prefer evicting the oldest cleared entry over an active one.
		victim := 0
		for index, entry := range c.timeline {
			if entry.ClearedAt != nil {
				victim = index
				break
			}
		}
		c.timeline = append(c.timeline[:victim], c.timeline[victim+1:]...)
	}
	c.timeline = append(c.timeline, DetectorTimelineEntry{
		DetectorID: spec.ID, DetectorClass: string(spec.Class), Owner: string(spec.Owner),
		RuleID: finding.RuleID, Fingerprint: FindingFingerprint(finding),
		ParameterBindings:   cloneBindings(finding.ParameterBindings),
		SurfacedPlaybookIDs: append([]string{}, finding.Playbooks...),
		FirstActivatedAt:    at, LastSeenAt: at, Relation: relation, Activations: 1,
	})
}

func (c *Controller) emitFiringLocked(
	event FiringEvent, detectorID string, finding sdk.Finding, at time.Time, incidentID string,
	relation FiringRelation, firingCount int, clearCount int, eventID string,
) {
	if c.firingSink == nil {
		return
	}
	spec := c.detectorSpecs[detectorID]
	policy := c.tracker.policy(detectorID)
	record := &contracts.FiringRecord{
		SchemaVersion: FiringSchemaVersion, EventId: eventID, Event: string(event), RecordedAt: contractTimestamp(at),
		EvaluationIteration: int32(c.evaluationIteration),
		Application:         c.config.Application, Namespace: c.config.Namespace,
		DetectorId: detectorID, DetectorClass: string(spec.Class), Owner: string(spec.Owner),
		RuleId: finding.RuleID, Fingerprint: FindingFingerprint(finding), Severity: string(finding.Severity),
		ParameterBindings: bindingsContract(finding.ParameterBindings),
		SurfacedPlaybooks: append([]string{}, finding.Playbooks...),
		FiringCount:       int32(firingCount), FiringThreshold: int32(policy.Firing),
		ClearCount: int32(clearCount), ClearThreshold: int32(policy.Clearing),
		IncidentId: incidentID, DispatchRelation: string(relation),
	}
	if err := c.firingSink.Record(record); err != nil && c.OnError != nil {
		c.OnError(fmt.Errorf("record detector firing: %w", err))
	}
}
