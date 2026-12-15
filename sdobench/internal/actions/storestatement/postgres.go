package storestatement

import (
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// postgres runs psql inside the pod. Without a user it logs in as the server's
// own superuser ($POSTGRES_USER, as the official image sets it) over the local
// socket, so roles the app uses can be altered freely. Every connection forces
// default_transaction_read_only off (PGOPTIONS, applied at session start,
// ahead of any per-database or per-role default): this is administrative
// access repairing or inspecting the server, including while a fault has made
// a database or role read-only by default, and must not be locked out by the
// very condition it is there to fix or check.
type postgres struct{ base }

func init() { RegisterDriver(postgres{}) }

func (postgres) Protocol() string { return targets.ProtoPostgres }

const pgReadWriteEnv = `PGOPTIONS=-c default_transaction_read_only=off`

func (postgres) Command(a action.Args, statement, _ string) []string {
	if u := a.Str("user"); u != "" {
		args := []string{"env", pgReadWriteEnv, "psql", "-v", "ON_ERROR_STOP=1", "-X", "-q", "-At", "-U", u}
		if d := a.Str("database"); d != "" {
			args = append(args, "-d", d)
		}
		return append(args, "-c", statement)
	}
	db := `"${POSTGRES_DB:-postgres}"`
	if d := a.Str("database"); d != "" {
		db = `"$2"`
	}
	key, val, _ := strings.Cut(pgReadWriteEnv, "=")
	script := `export ` + key + `="` + val + `"; exec psql -v ON_ERROR_STOP=1 -X -q -At -U "${POSTGRES_USER:-postgres}" -d ` + db + ` -c "$1"`
	args := []string{"sh", "-c", script, "sh", statement}
	if d := a.Str("database"); d != "" {
		args = append(args, d)
	}
	return args
}

// CommandArgv joins the tokens with a single space: psql takes one SQL string,
// not an argv, so a statement given as a list is only a way to build that
// string without worrying about embedded quoting.
func (p postgres) CommandArgv(a action.Args, argv []string, password string) []string {
	return p.Command(a, strings.Join(argv, " "), password)
}
