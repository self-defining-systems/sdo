package storestatement

import (
	"github.com/self-defining-systems/sdo/sdobench/internal/action"
)

// ProtoConsul is consul's catalog and key/value store. Target discovery
// classifies consul as plain http, so entries name this protocol explicitly.
const ProtoConsul = "consul"

// consul runs the statement as a POSIX shell script in the consul pod, where
// the consul CLI and the agent's HTTP API (localhost:8500, with curl and jq in
// the official image) reach the local agent, e.g.
// `consul services deregister -id=X`; a check prints one integer. A capture
// prints what the statement will remove (a registration's JSON from
// `curl -s localhost:8500/v1/agent/service/X`), and undo re-registers it with
// {{captured}}. A statement given as a list is one shell-quoted command.
// database and user are not used.
type consul struct{ base }

func init() { RegisterDriver(consul{}) }

func (consul) Protocol() string { return ProtoConsul }

func (consul) Command(_ action.Args, statement, _ string) []string {
	return []string{"sh", "-c", statement}
}

func (c consul) CommandArgv(a action.Args, argv []string, password string) []string {
	return c.Command(a, shellJoin(argv), password)
}
