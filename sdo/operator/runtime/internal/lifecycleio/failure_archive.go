package lifecycleio

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/wire"
)

const FailedClosureDataKey = "failed-closure.json"

func failedClosureName(payload []byte) string {
	return fmt.Sprintf("sdo-failed-closure-%x", sha256.Sum256(payload))[:63]
}

// archiveFailures is the outbox's storage edge. A successful Save guarantees
// each record is separately durable before the controller advances its state.
// The main ConfigMap never accumulates unbounded incident history.
//
// A record of any size is archived. One over the ConfigMap budget is kept in
// full in the evidence store under its digest (ArchiveEvidenceAnnotation), and
// its ConfigMap holds a copy fitted to the budget that names what it shortened
// (ArchiveElidedAnnotation). A long incident's agent request and result reach
// megabytes, and a record that failed to archive failed every Save after it.
func (s *ConfigMapStateStore) archiveFailures(ctx context.Context, records []*contracts.FailedIncidentClosure) error {
	configMaps := s.client.CoreV1().ConfigMaps(s.namespace)
	for _, record := range records {
		id := record.GetFailure().GetIncidentId()
		if id == "" || record.GetClosure().GetRequest().GetIncidentId() != id {
			return fmt.Errorf("failed closure archive incident mismatch")
		}
		full, err := wire.Canonical(record)
		if err != nil {
			return fmt.Errorf("encode failed closure: %w", err)
		}
		name := failedClosureName(full)
		payload, annotations, err := s.fitArchive(record, full)
		if err != nil {
			return fmt.Errorf("archive failed closure %q: %w", id, err)
		}
		if err := checkBudget("failed closure archive", payload, record); err != nil {
			return err
		}
		_, err = configMaps.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: s.namespace, Labels: map[string]string{"sdo.dev/closure-archive": "failed"}, Annotations: annotations}, Data: map[string]string{FailedClosureDataKey: string(payload)}}, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			prior, getErr := configMaps.Get(ctx, name, metav1.GetOptions{})
			if getErr != nil {
				return fmt.Errorf("read failed closure archive: %w", getErr)
			}
			if prior.Data[FailedClosureDataKey] != string(payload) {
				return fmt.Errorf("failed closure archive for %q has different evidence", id)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("archive failed closure %q: %w", id, err)
		}
	}
	return nil
}

const (
	// ArchiveEvidenceAnnotation names the SHA-256 of the full failed-closure record in the evidence store.
	ArchiveEvidenceAnnotation = "sdo.dev/closure-evidence-sha256"
	// ArchiveElidedAnnotation lists the fields a fitted archive shortened, with their original sizes.
	ArchiveElidedAnnotation = "sdo.dev/closure-elided"
)

// fitArchive returns the archive payload for a record whose canonical encoding is full: full itself when it
// fits, else the full record kept by digest in the evidence store (when the store has one) and a fitted copy.
func (s *ConfigMapStateStore) fitArchive(record *contracts.FailedIncidentClosure, full []byte) ([]byte, map[string]string, error) {
	if len(full) <= MaxConfigMapBytes {
		return full, nil, nil
	}
	annotations := map[string]string{}
	if s.evidenceRoot != "" {
		digest := fmt.Sprintf("%x", sha256.Sum256(full))
		if err := s.writeEvidence(digest, full); err != nil {
			return nil, nil, fmt.Errorf("keep full record: %w", err)
		}
		annotations[ArchiveEvidenceAnnotation] = digest
	}
	_, payload, elided, err := fitDocument(record, MaxConfigMapBytes)
	if err != nil {
		return nil, nil, err
	}
	annotations[ArchiveElidedAnnotation] = strings.Join(elided, ", ")
	return payload, annotations, nil
}
