package storestatement

import (
	"fmt"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
)

// mongoWorld has a fake mongo with one value "rooms" behind the mongo shell.
func mongoWorld() *conformance.Sim {
	s := conformance.NewSim("ns")
	s.AddWorkload("deploy/db", map[string]string{"app": "db"})
	s.AddPod(conformance.Pod{Name: "db-0", Labels: map[string]string{"app": "db"}, PID: 3})
	s.Extra["rooms"] = "200"
	s.Handlers = append(s.Handlers, func(s *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
		line := strings.Join(args, " ")
		if name != "kubectl" || !strings.Contains(line, " exec db-0 -- sh -c "+mongoShell+" mongo --quiet --eval ") {
			return nil, nil, false
		}
		if !strings.HasSuffix(line, " hotels") {
			return nil, fmt.Errorf("database not passed: %s", line), true
		}
		switch {
		case strings.Contains(line, "--eval db.number.updateOne({hotelId: '1'}, {$set: {numberOfRoom: 9999}})"):
			s.Extra["rooms"] = "9999"
		case strings.Contains(line, "--eval db.number.updateOne({hotelId: '1'}, {$set: {numberOfRoom: 200}})"):
			s.Extra["rooms"] = "200"
		case strings.Contains(line, "--eval print(db.number.findOne({hotelId: '1'}).numberOfRoom)"):
			return []byte(s.Extra["rooms"] + "\n"), nil, true
		case strings.Contains(line, "--eval print(db.number.countDocuments({numberOfRoom: 9999}))"):
			n := 0
			if s.Extra["rooms"] == "9999" {
				n = 1
			}
			return []byte(fmt.Sprintf("%d\n", n)), nil, true
		default:
			return nil, fmt.Errorf("unknown statement %s", line), true
		}
		return []byte("{ \"acknowledged\" : true }\n"), nil, true
	})
	return s
}

func TestConformanceMongo(t *testing.T) {
	conformance.Run(t, conformance.Case{Action: storeStatement{}, World: mongoWorld, Args: action.Args{"workload": "deploy/db", "protocol": "mongo",
		"database":  "hotels",
		"statement": "db.number.updateOne({hotelId: '1'}, {$set: {numberOfRoom: 9999}})",
		"undo":      "db.number.updateOne({hotelId: '1'}, {$set: {numberOfRoom: {{captured}}}})",
		"capture":   "print(db.number.findOne({hotelId: '1'}).numberOfRoom)",
		"check":     "print(db.number.countDocuments({numberOfRoom: 9999}))"}})
}
