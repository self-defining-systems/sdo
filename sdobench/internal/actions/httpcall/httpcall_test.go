package httpcall

import (
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

// world fakes a service with a settings document behind GET/PUT /settings.
func world() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.Objects["svc/admin"] = map[string]any{"metadata": map[string]any{"name": "admin"}, "spec": map[string]any{"clusterIP": "10.0.0.9"}}
	s.Extra["settings"] = `{"mode":"normal"}`
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		line := strings.Join(args, " ")
		switch {
		case name == "kubectl" && strings.Contains(line, "get nodes"):
			return []byte("node1"), nil, true
		case name == "docker" && strings.Contains(line, " curl "):
			url := args[len(args)-1]
			switch {
			case strings.Contains(line, "-X GET") && strings.HasSuffix(url, "/settings"):
				return []byte(s.Extra["settings"]), nil, true
			case strings.Contains(line, "-X PUT") && strings.HasSuffix(url, "/settings"):
				for i, a := range args {
					if a == "--data-binary" {
						s.Extra["settings"] = args[i+1]
					}
				}
				return nil, nil, true
			}
		}
		return nil, nil, false
	})
	return s
}

func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: httpCall{}, World: world, Args: action.Args{"service": "admin", "port": 8080.0,
		"method": "PUT", "path": "/settings", "body": `{"mode":"read-only"}`,
		"undo_method": "PUT", "undo_path": "/settings", "undo_body": "{{captured}}", "capture_path": "/settings",
		"check_path": "/settings", "check_contains": "read-only"}})
}
