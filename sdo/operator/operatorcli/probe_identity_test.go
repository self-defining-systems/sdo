package operatorcli

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"sdo.dev/operator/install"
	"sdo.dev/operator/memoryhost/hostio"
)

// One probe identity has one seed. Before any install a host command uses the
// checkout's seed; once a controller is installed for the namespace, every
// host command provisions probe users with the seed that controller uses, so
// no second seed resets the controller's passwords.
func TestHostCommandsProvisionProbeUsersWithTheInstalledControllersSeed(t *testing.T) {
	ctx := context.Background()
	checkout := filepath.Join(t.TempDir(), ".git", "sdo-probe-identity", "seed")
	control := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app-sdo", Labels: map[string]string{install.ControllerNamespaceLabel: "true", install.ApplicationNamespaceLabel: "app"}}}

	client := fake.NewSimpleClientset()
	before, installed, err := hostProbeIdentitySeed(ctx, client, "app", checkout)
	checkoutSeed, loadErr := hostio.LoadProbeIdentitySeed(checkout)
	if err != nil || loadErr != nil || installed != "" || !bytes.Equal(before, checkoutSeed) {
		t.Fatalf("before install: seed from %q, err %v %v; want the checkout's", installed, err, loadErr)
	}

	client = fake.NewSimpleClientset(control)
	if _, _, err := hostProbeIdentitySeed(ctx, client, "app", checkout); err == nil || !strings.Contains(err.Error(), "app-sdo") {
		t.Fatalf("an installed controller that published no seed must stop the command, not fall back to the checkout's: %v", err)
	}

	controllerSeed := hostio.ProbeIdentitySeedPath(t.TempDir())
	if err := hostio.PublishProbeIdentitySeed(ctx, client, "app-sdo", controllerSeed); err != nil {
		t.Fatal(err)
	}
	want, err := hostio.LoadProbeIdentitySeed(controllerSeed)
	if err != nil {
		t.Fatal(err)
	}
	got, installed, err := hostProbeIdentitySeed(ctx, client, "app", checkout)
	if err != nil || installed != "app-sdo" || !bytes.Equal(got, want) {
		t.Fatalf("after install: seed from %q, err %v; want the controller's", installed, err)
	}
	if hostio.ProbeUserPassword(got, "sdoprobe-writer") == hostio.ProbeUserPassword(checkoutSeed, "sdoprobe-writer") {
		t.Fatal("the fixture's two seeds must differ")
	}
}
