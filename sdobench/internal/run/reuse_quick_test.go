package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

const (
	objDeploy = `{"kind":"Deployment","metadata":{"name":"api","uid":"%s","resourceVersion":"%s","generation":3,"annotations":{"deployment.kubernetes.io/revision":"%s"}},"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"c","image":"shop/api:1"}]}}},"status":{"readyReplicas":%s}}`
	objSvc    = `{"kind":"Service","metadata":{"name":"api","uid":"%s"},"spec":{"clusterIP":"%s","ports":[{"port":80}]}}`
	objJob    = `{"kind":"Job","metadata":{"name":"migrate","uid":"%s","labels":{"controller-uid":"%s"}},"spec":{"selector":{"matchLabels":{"controller-uid":"%s"}}}}`
	objPod    = `{"kind":"Pod","metadata":{"name":"api-%s","ownerReferences":[{"kind":"ReplicaSet"}]},"spec":{}}`
	objCheck  = `{"kind":"ConfigMap","metadata":{"name":"app-upgrade-check"},"data":{"at":"%s"}}`
)

func objects(t *testing.T, vol Volatile, items ...string) map[string]string {
	t.Helper()
	m, err := objectsOf(list(items...), vol)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The fingerprint ignores what the cluster generates (uids, versions,
// status, cluster IPs, Job selectors, controller-owned pods) and what the
// pack declares volatile, and sees every other change.
func TestObjectsFingerprint(t *testing.T) {
	vol := (&apppack.Pack{Volatile: []string{"configmap/*-upgrade-check"}}).IsVolatile
	a := objects(t, vol, sprintf(objDeploy, "u1", "10", "1", "2"), sprintf(objSvc, "s1", "10.0.0.1"), sprintf(objJob, "j1", "j1", "j1"), sprintf(objPod, "a"), sprintf(objCheck, "1"))
	b := objects(t, vol, sprintf(objDeploy, "u2", "99", "2", "1"), sprintf(objSvc, "s2", "10.0.0.9"), sprintf(objJob, "j2", "j2", "j2"), sprintf(objPod, "b"), sprintf(objCheck, "2"))
	if diff, ok := Unchanged(State{Objects: a}, State{Objects: b}); !ok || len(diff) != 0 {
		t.Fatalf("generated fields and volatile objects must not count: %v %v", diff, ok)
	}
	c := objects(t, vol, strings.Replace(sprintf(objDeploy, "u1", "10", "1", "2"), `"replicas":2`, `"replicas":3`, 1), sprintf(objSvc, "s1", "10.0.0.1"), sprintf(objJob, "j1", "j1", "j1"))
	diff, _ := Unchanged(State{Objects: a}, State{Objects: c})
	if strings.Join(diff, ";") != "deployment/api changed" {
		t.Fatalf("diff = %v", diff)
	}
	if _, ok := Unchanged(State{}, State{Objects: a}); ok {
		t.Fatal("a baseline without a fingerprint never takes the quick path")
	}
}

func sprintf(format string, a ...string) string {
	args := make([]any, len(a))
	for i, x := range a {
		args[i] = x
	}
	return strings.TrimSpace(fmt.Sprintf(format, args...))
}

// fakeCluster answers the kubectl reads of TakeState and pruneHistory from
// fixed lists; objects can be swapped between calls.
type fakeCluster struct {
	snap, config, objects string
	calls                 []string
}

func (c *fakeCluster) env() env.Env {
	return env.Env{Namespace: "ns1", KindCluster: "k"}.WithRunner(func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		all := strings.Join(args, " ")
		c.calls = append(c.calls, all)
		switch {
		case strings.Contains(all, "get pvc,deployments"):
			return []byte(c.snap), nil
		case strings.Contains(all, "get configmaps,secrets"):
			return []byte(c.config), nil
		case strings.Contains(all, "get "+objectKinds):
			return []byte(c.objects), nil
		case strings.Contains(all, "get replicasets"):
			return []byte(`{"items":[]}`), nil
		}
		return nil, errors.New("not found")
	})
}

func packWithMarker(t *testing.T) (*apppack.Pack, string) {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "up-ran")
	if err := os.WriteFile(filepath.Join(dir, "up.sh"), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &apppack.Pack{Dir: dir, Name: "x", Up: filepath.Join(dir, "up.sh"), Entry: apppack.Entry{Service: "api", Port: 80}, JourneysPath: filepath.Join(dir, "none.yaml")}, marker
}

func TestReuseCheckQuickPath(t *testing.T) {
	snap := string(list(deploy("api", 2, "shop/api:1", "2s", probe), svc))
	cl := &fakeCluster{snap: snap, config: `{"items":[]}`, objects: string(list(sprintf(objDeploy, "u1", "1", "1", "2")))}
	pack, marker := packWithMarker(t)
	cfg := Config{Env: cl.env(), Pack: pack, Reuse: &Reuse{}}
	base, err := TakeState(context.Background(), cfg.Env, nil)
	if err != nil || base.Objects == nil {
		t.Fatalf("baseline: %v %v", err, base.Objects)
	}
	rec := Record{Valid: true}
	log := func(string, ...any) {}
	f := &fakeFault{}

	// unchanged and users healthy: nothing re-applied, no stable window
	why, _ := reuseCheck(context.Background(), cfg, f, rec, base, false, true, false, log)
	if why != "" {
		t.Fatalf("quick path: %q", why)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("up ran although nothing changed")
	}
	// users not healthy at the end of the tail: the full path (up runs)
	why, _ = reuseCheck(context.Background(), cfg, f, rec, base, false, false, false, log)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("up must run when the tail was not clean (why %q)", why)
	}
	os.Remove(marker)
	// an object changed (a label the snapshot does not read): the full path
	cl.objects = string(list(strings.Replace(sprintf(objDeploy, "u1", "1", "1", "2"), `"generation":3`, `"generation":3,"labels":{"x":"y"}`, 1)))
	reuseCheck(context.Background(), cfg, f, rec, base, false, true, false, log)
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("up must run when an object changed")
	}
}

// A run that lost data restores the pack's stores when a golden copy exists
// instead of forcing a redeploy; without one it still forces a redeploy.
func TestReuseCheckRestoresStoresAfterDataHarm(t *testing.T) {
	snap := string(list(deploy("api", 2, "shop/api:1", "2s", probe), svc))
	cl := &fakeCluster{snap: snap, config: `{"items":[]}`, objects: string(list(sprintf(objDeploy, "u1", "1", "1", "2")))}
	pack, _ := packWithMarker(t)
	pack.Stores = []apppack.Store{{Name: "db", Driver: "postgres", Pod: "db-0", Database: "app", Dir: "/tmp"}}
	cfg := Config{Env: cl.env(), Pack: pack, Reuse: &Reuse{}}
	base, _ := TakeState(context.Background(), cfg.Env, nil)
	rec := Record{Valid: true, Verify: VerifyCounts{Missing: 2}}
	log := func(string, ...any) {}
	why, _ := reuseCheck(context.Background(), cfg, &fakeFault{}, rec, base, false, true, false, log)
	if !strings.Contains(why, "missing") {
		t.Fatalf("no golden copy: want the data reason, got %q", why)
	}
	cl.calls = nil
	reuseCheck(context.Background(), cfg, &fakeFault{}, rec, base, false, true, true, log)
	if !strings.Contains(strings.Join(cl.calls, "\n"), "exec db-0 -- sh -c") {
		t.Fatalf("the store was not restored:\n%s", strings.Join(cl.calls, "\n"))
	}
	if why := safeguardHarm(Record{Changes: rec.Changes}); why != "" {
		t.Fatal(why)
	}
}

// The stable window after a re-apply asks what every other health check
// asks: no bad second. A few failed requests spread thin (a loaded host's
// occasional timeout) are not a broken app; a wrong answer always is.
func TestStableWindowWantsNoBadSecond(t *testing.T) {
	for _, c := range []struct {
		s    checker.Summary
		want bool
	}{
		{checker.Summary{Requests: 117, Failed: 4, BadSeconds: 0, Seconds: 20}, true},
		{checker.Summary{Requests: 117, Failed: 4, BadSeconds: 1, Seconds: 20}, false},
		{checker.Summary{Requests: 117, Wrong: 1, Seconds: 20}, false},
		{checker.Summary{Requests: 0, Seconds: 20}, false},
	} {
		if got := stableOK(c.s); got != c.want {
			t.Errorf("%+v: got %v", c.s, got)
		}
	}
}
