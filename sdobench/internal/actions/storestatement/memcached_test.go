package storestatement

import (
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

// memcachedWorld has a fake memcached with one key "1_cap" behind bash and the mc prelude.
func memcachedWorld() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/cache", map[string]string{"app": "cache"})
	s.AddPod(conformance.Pod{Name: "cache-0", Labels: map[string]string{"app": "cache"}, PID: 4})
	s.Extra["1_cap"] = "200"
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		if name != "kubectl" || len(args) < 3 || !strings.Contains(strings.Join(args, " "), " exec cache-0 -- bash -c ") {
			return nil, nil, false
		}
		script := args[len(args)-1]
		if !strings.HasPrefix(script, memcachedPrelude) {
			return nil, nil, false
		}
		switch strings.TrimPrefix(script, memcachedPrelude) {
		case `mc "set 1_cap 0 0 4" 9999`:
			s.Extra["1_cap"] = "9999"
			return []byte("STORED\n"), nil, true
		case `mc "get 1_cap" | sed -n 2p`:
			return []byte(s.Extra["1_cap"] + "\n"), nil, true
		case `mc "set 1_cap 0 0 3" {{captured}}`, `mc "set 1_cap 0 0 3" 200`:
			s.Extra["1_cap"] = "200"
			return []byte("STORED\n"), nil, true
		case `mc "get 1_cap" | grep -cx 9999`:
			if s.Extra["1_cap"] == "9999" {
				return []byte("1\n"), nil, true
			}
			return []byte("0\n"), nil, true
		}
		return nil, nil, false
	})
	return s
}

func TestConformanceMemcached(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: storeStatement{}, World: memcachedWorld, Args: action.Args{"workload": "deploy/cache", "protocol": "memcached",
		"statement": `mc "set 1_cap 0 0 4" 9999`,
		"undo":      `mc "set 1_cap 0 0 3" {{captured}}`,
		"capture":   `mc "get 1_cap" | sed -n 2p`,
		"check":     `mc "get 1_cap" | grep -cx 9999`}})
}

func TestProtocolsListDrivers(t *testing.T) {
	if got := strings.Join(Protocols(), ","); got != "consul,memcached,mongo,mysql,postgres,redis,shell" {
		t.Fatalf("Protocols() = %s", got)
	}
}
