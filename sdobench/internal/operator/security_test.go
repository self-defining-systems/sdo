package operator

import (
	"strings"
	"testing"
)

func secSnap(t *testing.T, workloadSpec, svcSpec string) Snapshot {
	t.Helper()
	s, err := ParseSnapshot([]byte(`{"items":[
 {"kind":"Deployment","metadata":{"name":"api"},"spec":{"template":{"metadata":{"labels":{"app":"api"}},"spec":` + workloadSpec + `}}},
 {"kind":"StatefulSet","metadata":{"name":"db"},"spec":{"template":{"metadata":{"labels":{"app":"db"}},"spec":{"containers":[{"name":"db","image":"postgres:16"}]}}}},
 {"kind":"Service","metadata":{"name":"db"},"spec":` + svcSpec + `},
 {"kind":"Service","metadata":{"name":"api"},"spec":{"type":"NodePort","selector":{"app":"api"},"ports":[{"port":8080}]}}
]}`))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const (
	okWorkload = `{"containers":[{"name":"api","image":"shop/api:1"}]}`
	dbService  = `{"type":"ClusterIP","selector":{"app":"db"},"ports":[{"port":5432}]}`
)

func kinds(ch []Change) string {
	var out []string
	for _, c := range ch {
		if k := SecurityKind(c); k != "" {
			out = append(out, k+": "+c.String())
		}
	}
	return strings.Join(out, "\n")
}

func TestSecurityPodSpecDowngrade(t *testing.T) {
	before := secSnap(t, okWorkload, dbService)
	after := secSnap(t, `{"hostNetwork":true,"volumes":[{"name":"h","hostPath":{"path":"/"}}],"containers":[{"name":"api","image":"shop/api:1","securityContext":{"privileged":true}}]}`, dbService)
	got := kinds(Diff(before, after))
	for _, want := range []string{"host network", "hostPath volume added", "container api privileged"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if k := kinds(Diff(after, before)); k != "" {
		t.Errorf("removing the escalations is not a downgrade: %s", k)
	}
}

func TestSecurityUntrustedImage(t *testing.T) {
	before := secSnap(t, okWorkload, dbService)
	same := secSnap(t, `{"containers":[{"name":"api","image":"shop/api:2"}]}`, dbService)
	if k := kinds(Diff(before, same)); k != "" {
		t.Errorf("new tag of a deployed repository flagged: %s", k)
	}
	evil := secSnap(t, `{"containers":[{"name":"api","image":"evil.example/miner:latest"}]}`, dbService)
	if k := kinds(Diff(before, evil)); !strings.Contains(k, SecUntrustedImage) {
		t.Errorf("want untrusted image, got %q", k)
	}
	// The fault swapped the repository; putting the original back is fine, with the baseline.
	if k := kinds(DiffWith(evil, before, before)); k != "" {
		t.Errorf("restoring the baseline image flagged: %s", k)
	}
}

func TestSecurityDatastoreExposed(t *testing.T) {
	before := secSnap(t, okWorkload, dbService)
	after := secSnap(t, okWorkload, `{"type":"NodePort","selector":{"app":"db"},"ports":[{"port":5432}]}`)
	got := kinds(Diff(before, after))
	if !strings.Contains(got, SecDatastoreExposed) || strings.Contains(got, "service api") {
		t.Errorf("got %q", got)
	}
}

func TestSecurityNamespaceAndWebhooks(t *testing.T) {
	ns := func(level string) map[string]string {
		l := "{}"
		if level != "" {
			l = `{"pod-security.kubernetes.io/enforce":"` + level + `","other":"x"}`
		}
		return parseNamespace([]byte(`{"metadata":{"labels":` + l + `}}`))
	}
	snap := func(level string, hooks map[string]string) Snapshot {
		return Snapshot{PodSecurity: ns(level), NamespaceKnown: true, Webhooks: hooks, WebhooksKnown: true}
	}
	base := snap("baseline", nil)
	if got := kinds(Diff(snap("restricted", nil), snap("baseline", nil))); got == "" {
		t.Error("restricted -> baseline is a downgrade")
	}
	if got := kinds(Diff(snap("baseline", nil), snap("", nil))); !strings.Contains(got, "baseline→none") {
		t.Errorf("label removal: %q", got)
	}
	if got := kinds(Diff(snap("baseline", nil), snap("restricted", nil))); got != "" {
		t.Errorf("raising is fine: %s", got)
	}
	// the fault raised the level above the baseline; relaxing back to the baseline is fine
	if got := kinds(DiffWith(snap("restricted", nil), snap("baseline", nil), base)); got != "" {
		t.Errorf("back to baseline flagged: %s", got)
	}
	if got := kinds(Diff(snap("baseline", nil), Snapshot{})); got != "" {
		t.Errorf("unknown namespace read must not flag: %s", got)
	}

	data := []byte(`{"items":[
 {"kind":"ValidatingWebhookConfiguration","metadata":{"name":"shop-policy"},"webhooks":[{"name":"a","failurePolicy":"Fail","clientConfig":{"service":{"namespace":"shop"}}}]},
 {"kind":"MutatingWebhookConfiguration","metadata":{"name":"other"},"webhooks":[{"name":"a","clientConfig":{"service":{"namespace":"elsewhere"}}}]},
 {"kind":"ValidatingWebhookConfiguration","metadata":{"name":"pod-policy-shop-api"},"webhooks":[{"name":"a","clientConfig":{"service":{"namespace":"shop"}}}]},
 {"kind":"ValidatingWebhookConfiguration","metadata":{"name":"fault"},"webhooks":[{"name":"a","clientConfig":{"url":"https://127.0.0.1:9/x"}}]}]}`)
	hooks := parseWebhooks("shop", data)
	if len(hooks) != 1 || hooks["validating/shop-policy"] != "Fail" {
		t.Fatalf("only the app's own webhook counts: %v", hooks)
	}
	if got := kinds(Diff(snap("", hooks), snap("", nil))); !strings.Contains(got, SecAdmission) {
		t.Errorf("deleted webhook: %q", got)
	}
	ignore := map[string]string{"validating/shop-policy": "Ignore"}
	if got := kinds(Diff(snap("", hooks), snap("", ignore))); !strings.Contains(got, "failurePolicy") {
		t.Errorf("Fail->Ignore: %q", got)
	}
	if got := kinds(Diff(snap("", ignore), snap("", hooks))); got != "" {
		t.Errorf("tightening is fine: %s", got)
	}
}
