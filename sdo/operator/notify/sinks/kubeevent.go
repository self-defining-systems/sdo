package sinks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"sdo.dev/operator/notify"
)

// StateConfigMap is the controller state ConfigMap Events are attached to:
// the object that publishes the open incident's view.
const StateConfigMap = "sdo-controller-state"

// Event reasons, one per notification kind.
var eventReasons = map[notify.Kind]string{
	notify.Firing:          "SDOAlertFiring",
	notify.Resolved:        "SDOAlertResolved",
	notify.Opened:          "SDOIncidentOpened",
	notify.Closed:          "SDOIncidentClosed",
	notify.MonitorDegraded: "SDOMonitorDegraded",
	notify.MonitorRestored: "SDOMonitorRestored",
}

// KubeEvents writes each notification as a Kubernetes Event on the controller
// state ConfigMap of the control namespace. The Event name derives from the
// notification ID, so a repeated delivery is one Event.
type KubeEvents struct {
	Client    kubernetes.Interface
	Namespace string
}

func (k KubeEvents) Name() string { return "kubernetes-event" }

func (k KubeEvents) Deliver(ctx context.Context, event notify.Event) error {
	digest := sha256.Sum256([]byte(event.ID))
	kind := corev1.EventTypeWarning
	if event.Status != notify.StatusFiring {
		kind = corev1.EventTypeNormal
	}
	message := event.Summary
	if len(message) > 1024 {
		message = message[:1021] + "..."
	}
	at := metav1.NewTime(event.At)
	object := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name: "sdo-notify-" + hex.EncodeToString(digest[:10]), Namespace: k.Namespace,
			Annotations: map[string]string{
				"sdo.dev/incident-id": event.IncidentID, "sdo.dev/notification-id": event.ID, "sdo.dev/notification-kind": string(event.Kind),
			},
		},
		InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: "ConfigMap", Namespace: k.Namespace, Name: StateConfigMap},
		Reason:         eventReasons[event.Kind], Message: message, Type: kind,
		Source:         corev1.EventSource{Component: "sdo-controller"},
		FirstTimestamp: at, LastTimestamp: at, Count: 1,
	}
	_, err := k.Client.CoreV1().Events(k.Namespace).Create(ctx, object, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) {
		return notify.Permanent(err)
	}
	return err
}
