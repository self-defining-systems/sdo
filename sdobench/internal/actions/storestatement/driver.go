package storestatement

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
)

// Driver is the client of one dependency protocol. A driver lives in its own
// file (postgres.go, redis.go, mysql.go, ...) and registers itself from init();
// nothing else in this package knows the protocols.
type Driver interface {
	// Protocol is the dependency kind it serves (the target's kind attribute).
	Protocol() string
	// Command returns the client invocation that runs one statement given as
	// text inside the dependency's pod (the part after "kubectl exec POD [-c C]
	// --"). The server's own credentials come from the pod's environment.
	// password is "" on the first try and the action's client_password on a
	// retry after the server demanded one.
	Command(a action.Args, statement, password string) []string
	// CommandArgv is like Command but the statement is given as already-split
	// tokens (an argv), passed through to the client without re-parsing or
	// re-quoting: the only way to run a statement with embedded white space,
	// quoting or binary bytes exactly (a Lua script for redis EVAL, a value
	// with spaces), and the one used for a statement declared as a list.
	CommandArgv(a action.Args, argv []string, password string) []string
	// Failed reports that the client's output is an error reply even though
	// the client exited successfully (redis-cli does).
	Failed(output string) bool
	// AuthRequired reports that output says the server wants a (different) password.
	AuthRequired(output string) bool
}

var (
	driversMu sync.Mutex
	drivers   = map[string]Driver{}
)

// RegisterDriver adds a protocol driver; it panics on a duplicate.
func RegisterDriver(d Driver) {
	driversMu.Lock()
	defer driversMu.Unlock()
	if _, ok := drivers[d.Protocol()]; ok {
		panic("storestatement: duplicate driver " + d.Protocol())
	}
	drivers[d.Protocol()] = d
}

// Protocols lists the registered drivers' protocols, sorted.
func Protocols() []string {
	driversMu.Lock()
	defer driversMu.Unlock()
	var out []string
	for p := range drivers {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func driverFor(protocol string) (Driver, error) {
	driversMu.Lock()
	d, ok := drivers[protocol]
	driversMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("store-statement: no driver for protocol %q (have %s)", protocol, strings.Join(Protocols(), ", "))
	}
	return d, nil
}

// base is the no-op behavior drivers embed.
type base struct{}

func (base) Failed(string) bool       { return false }
func (base) AuthRequired(string) bool { return false }

// shellJoin renders argv tokens as one POSIX shell command line, each token
// single-quoted, so a statement given as a list reaches a shell-script driver
// with its tokens intact.
func shellJoin(argv []string) string {
	q := make([]string, len(argv))
	for i, t := range argv {
		q[i] = "'" + strings.ReplaceAll(t, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}
