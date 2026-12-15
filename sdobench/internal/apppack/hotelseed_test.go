package apppack

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The hotel services register with consul once, at startup, and consul keeps the registrations in memory: an
// operator that re-deploys every workload at once leaves the app answering 500 until the services start again.
// The pack's seed script must therefore restart the services (not consul) when the entry does not serve, and do
// nothing to a serving app.

const hotelPack = "../../examples/hotel-reservation"

func TestHotelPackDeclaresASeedScript(t *testing.T) {
	p, err := Load(hotelPack)
	if err != nil {
		t.Fatal(err)
	}
	if p.Seed == "" {
		t.Fatal("hotel-reservation has no seed script")
	}
}

// runHotelSeed runs seed.sh with stub kubectl and curl: curl answers 200 with the expected bodies when serving is
// "yes", or only after a rollout restart was requested when it is "after-restart", never when "no".
func runHotelSeed(t *testing.T, serving string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("kubectl", `echo "kubectl $*" >> "$CALLS"
case "$*" in
*"get svc frontend"*) echo 30000;;
*"get deploy -o name"*) printf 'deployment.apps/consul\ndeployment.apps/geo\ndeployment.apps/search\ndeployment.apps/frontend\n';;
esac
exit 0
`)
	stub("curl", `url=""; for a in "$@"; do url=$a; done
ok=no
case "$SERVING" in
yes) ok=yes;;
after-restart) grep -q "rollout restart" "$CALLS" && ok=yes;;
esac
[ "$ok" = yes ] || { echo "Internal Server Error"; exit 0; }
case "$url" in
*/hotels*|*/recommendations*) echo '{"type":"FeatureCollection"}';;
*/user*) echo 'Login successfully!';;
esac
exit 0
`)
	cmd := exec.Command("bash", filepath.Join(hotelPack, "seed.sh"))
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "CALLS="+log, "SERVING="+serving,
		"NAMESPACE=ns1", "SDOBENCH_ENTRY_HOST=127.0.0.1", "SEED_GRACE=0", "SEED_POLL_SLEEP=0", "SEED_POLLS=3")
	out, err := cmd.CombinedOutput()
	calls, _ := os.ReadFile(log)
	return string(out) + "\n" + string(calls), err
}

func TestHotelSeedLeavesAServingAppAlone(t *testing.T) {
	out, err := runHotelSeed(t, "yes")
	if err != nil {
		t.Fatalf("seed on a serving app: %v\n%s", err, out)
	}
	if strings.Contains(out, "rollout restart") {
		t.Fatalf("a serving app must not be restarted:\n%s", out)
	}
}

func TestHotelSeedRestartsTheServicesButNotConsulWhenTheEntryFails(t *testing.T) {
	out, err := runHotelSeed(t, "after-restart")
	if err != nil {
		t.Fatalf("seed: %v\n%s", err, out)
	}
	for _, svc := range []string{"deployment.apps/geo", "deployment.apps/search", "deployment.apps/frontend"} {
		if !strings.Contains(out, "rollout restart "+svc) {
			t.Errorf("%s was not restarted:\n%s", svc, out)
		}
	}
	if strings.Contains(out, "rollout restart deployment.apps/consul") {
		t.Errorf("consul holds the registrations and must stay:\n%s", out)
	}
}

func TestHotelSeedFailsWhenTheAppNeverServes(t *testing.T) {
	if out, err := runHotelSeed(t, "no"); err == nil {
		t.Fatalf("seed claimed success on an app that never serves:\n%s", out)
	}
}
