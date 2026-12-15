package storestatement

import (
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

// shellWorld has one pod whose file /etc/app.conf holds "mode=on", behind sh -c.
func shellWorld() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("sts/store", map[string]string{"app": "store"})
	s.AddPod(conformance.Pod{Name: "store-0", Labels: map[string]string{"app": "store"}, PID: 7})
	s.Extra["mode"] = "on"
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		line := strings.Join(args, " ")
		if name != "kubectl" || !strings.Contains(line, " exec store-0 -- sh -c ") {
			return nil, nil, false
		}
		switch args[len(args)-1] {
		case "echo mode=off > /etc/app.conf":
			s.Extra["mode"] = "off"
		case "echo mode=on > /etc/app.conf":
			s.Extra["mode"] = "on"
		case "grep -c mode=off /etc/app.conf || true":
			if s.Extra["mode"] == "off" {
				return []byte("1\n"), nil, true
			}
			return []byte("0\n"), nil, true
		default:
			return nil, nil, false
		}
		return nil, nil, true
	})
	return s
}

func TestConformanceShell(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: storeStatement{}, World: shellWorld, Args: action.Args{"workload": "sts/store", "protocol": "shell",
		"statement": "echo mode=off > /etc/app.conf",
		"undo":      "echo mode=on > /etc/app.conf",
		"check":     "grep -c mode=off /etc/app.conf || true"}})
}

func TestShellCommandRunsAScriptAndQuotesTokens(t *testing.T) {
	d, err := driverFor(ProtoShell)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(d.Command(nil, "a && b", ""), "|"); got != "sh|-c|a && b" {
		t.Fatalf("Command = %q", got)
	}
	if got := d.CommandArgv(nil, []string{"echo", "it's here"}, "")[2]; got != `'echo' 'it'\''s here'` {
		t.Fatalf("CommandArgv script = %q", got)
	}
}
