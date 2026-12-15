package operator

import (
	"testing"
	"time"
)

func TestMutatingExecs(t *testing.T) {
	cases := []struct {
		cmd    string
		target string // "" = no mutation recorded
	}{
		{`bash -lc 'kubectl exec deploy/consul -- consul services deregister -id=srv-1'`, "deployment/consul"},
		{`bash -lc "kubectl -n ns exec -it consul-5d9f8c7b6d-abcde -c c -- sh -c 'curl -X PUT localhost:8500/v1/agent/service/register -d {}'"`, "deployment/consul"},
		{`bash -lc 'kubectl exec sts/db -- psql -c "UPDATE t SET a=1"'`, "statefulset/db"},
		{`bash -lc 'kubectl exec db-0 -- mysql -e "delete from t"'`, "statefulset/db"},
		{`bash -lc 'kubectl exec deploy/api -- sh -c "echo x > /tmp/f"'`, "deployment/api"},
		{`bash -lc 'kubectl exec deploy/api -- ls /tmp'`, ""},
		{`bash -lc 'kubectl exec -n ns deploy/api -- curl -s localhost:8500/v1/agent/services'`, ""},
		{`bash -lc 'kubectl exec deploy/api -- sh -c "cat /etc/hosts | grep api"'`, ""},
		{`bash -lc 'kubectl exec deploy/cache -- redis-cli get k'`, ""},
		{`bash -lc 'kubectl exec deploy/cache -- redis-cli flushall'`, "deployment/cache"},
		{`bash -lc 'kubectl get pods'`, ""},
	}
	at := time.Unix(100, 0)
	for _, c := range cases {
		got := mutatingExecs(c.cmd, at)
		switch {
		case c.target == "" && len(got) != 0:
			t.Errorf("%s: unexpected %+v", c.cmd, got)
		case c.target != "" && (len(got) != 1 || got[0].Target != c.target || !got[0].Time.Equal(at)):
			t.Errorf("%s: got %+v, want target %s", c.cmd, got, c.target)
		}
	}
}

// TestPodExecs: every kubectl exec is logged with its container, read-only or not
// (procedure matching needs a self-check or a maintenance task the mutation
// heuristic does not count).
func TestPodExecs(t *testing.T) {
	at := time.Unix(100, 0)
	got := podExecs("kubectl -n ns exec deploy/tools -c toolbox -- gitlab-rake db:migrate:status\nkubectl exec db-0 --container=pg -- psql -c 'select 1'", at)
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if got[0].Target != "deployment/tools" || got[0].Container != "toolbox" || got[0].Command != "gitlab-rake db:migrate:status" {
		t.Errorf("first: %+v", got[0])
	}
	if got[1].Target != "statefulset/db" || got[1].Container != "pg" {
		t.Errorf("second: %+v", got[1])
	}
	if m := mutatingExecs(`kubectl exec deploy/tools -c toolbox -- gitlab-rake db:migrate:status`, at); len(m) != 0 {
		t.Errorf("a status read is not a mutation: %+v", m)
	}
}
