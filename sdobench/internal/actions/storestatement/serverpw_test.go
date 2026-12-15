package storestatement

import (
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// A Redis that already had a password before any fault: commands without
// REDISCLI_AUTH get NOAUTH, the pod's own REDIS_PASSWORD works.
func TestRunUsesTheServersOwnPasswordWhenAuthIsRequired(t *testing.T) {
	s := conformance.NewSim("ns")
	s.AddWorkload("sts/redis", map[string]string{"app": "redis"})
	s.AddPod(conformance.Pod{Name: "redis-0", Labels: map[string]string{"app": "redis"}, PID: 3})
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		line := strings.Join(args, " ")
		if name != "kubectl" || !strings.Contains(line, " exec redis-0 ") {
			return nil, nil, false
		}
		switch {
		case strings.HasSuffix(line, "printenv REDISCLI_AUTH"):
			return nil, nil, true
		case strings.HasSuffix(line, "printenv REDIS_PASSWORD"):
			return []byte("server-pw\n"), nil, true
		case strings.Contains(line, "REDISCLI_AUTH=server-pw redis-cli CONFIG GET requirepass"):
			return []byte("requirepass\nserver-pw\n"), nil, true
		case strings.Contains(line, "redis-cli"):
			return []byte("NOAUTH Authentication required.\n"), nil, true
		}
		return nil, nil, false
	})
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithRunner(s.Runner)
	out, err := Run(t.Context(), e, action.Args{"workload": "sts/redis", "protocol": "redis", "client_password": "rotated"}, "CONFIG GET requirepass")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "server-pw") {
		t.Fatalf("out = %q, want the captured server password", out)
	}
}
