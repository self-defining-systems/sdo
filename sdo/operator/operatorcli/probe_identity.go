package operatorcli

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"sdo.dev/operator/install"
	"sdo.dev/operator/memoryhost/hostio"
)

// checkoutProbeIdentitySeed is where a checkout keeps the probe-identity seed
// host commands use before any controller is installed for its application.
func checkoutProbeIdentitySeed(repo string) string {
	return filepath.Join(repo, ".git", "sdo-probe-identity", "seed")
}

// hostProbeIdentitySeed is the seed a host command provisions the probe users
// of namespace with. The probe users have one seed: once a controller is
// installed for namespace it is the seed that controller published
// (installed names its control namespace), so the command never resets the
// controller's passwords to another seed; before any install it is the
// checkout's seed at checkoutSeed, created when absent. An installed
// controller that has not published its seed stops the command.
func hostProbeIdentitySeed(ctx context.Context, client kubernetes.Interface, namespace, checkoutSeed string) (seed []byte, installed string, err error) {
	controls, err := client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: install.ApplicationNamespaceLabel + "=" + namespace})
	if err != nil {
		return nil, "", fmt.Errorf("find the SDO controller installed for %s, whose probe-identity seed the probe users must keep: %w", namespace, err)
	}
	// A controller installed into the application namespace itself has no
	// labelled control namespace.
	candidates := []string{namespace}
	var labelled []string
	for _, control := range controls.Items {
		if control.Name != namespace {
			candidates, labelled = append(candidates, control.Name), append(labelled, control.Name)
		}
	}
	for _, control := range candidates {
		published, found, err := hostio.PublishedProbeIdentitySeed(ctx, client, control)
		if err != nil {
			return nil, "", err
		}
		if !found {
			continue
		}
		if seed != nil {
			return nil, "", fmt.Errorf("SDO controllers in %s and %s both published a probe-identity seed for %s; uninstall one", installed, control, namespace)
		}
		seed, installed = published, control
	}
	if seed != nil {
		return seed, installed, nil
	}
	if len(labelled) > 0 {
		return nil, "", fmt.Errorf("the SDO controller installed for %s in %s has published no probe-identity seed (Secret %s); wait until it has started, or restart a controller older than this sdo-operator, so the probe users keep its passwords", namespace, strings.Join(labelled, ", "), hostio.ProbeIdentitySecret)
	}
	seed, err = hostio.LoadProbeIdentitySeed(checkoutSeed)
	return seed, "", err
}

// hostProbeIdentityMount is a private directory laid out like the
// controller's repository volume whose seed is hostProbeIdentitySeed, for a
// host command's probes; cleanup removes it.
func hostProbeIdentityMount(ctx context.Context, client kubernetes.Interface, namespace, repo string) (string, func(), error) {
	seed, _, err := hostProbeIdentitySeed(ctx, client, namespace, checkoutProbeIdentitySeed(repo))
	if err != nil {
		return "", nil, err
	}
	return hostio.ScratchProbeIdentityMount(seed)
}
