package storestatement

import (
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// mysql runs the mysql client inside the pod as root with the server's own
// $MYSQL_ROOT_PASSWORD (set by the official image). A statement that starts
// with "|" is a query whose result rows are themselves run as statements, with
// errors skipped: "|SELECT CONCAT('KILL ',id) FROM information_schema.processlist WHERE user='app'"
// ends a user's sessions.
type mysql struct{ base }

func init() { RegisterDriver(mysql{}) }

func (mysql) Protocol() string { return targets.ProtoMySQL }

const mysqlScript = `m() { MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -N -B "$@"; }
case "$1" in
  "|"*) q="${1#|}"; m -e "$q" | m -f ;;
  *) m ${2:+-D "$2"} -e "$1" ;;
esac`

func (mysql) Command(a action.Args, statement, _ string) []string {
	args := []string{"sh", "-c", mysqlScript, "sh", statement}
	if d := a.Str("database"); d != "" {
		args = append(args, d)
	}
	return args
}

// CommandArgv joins the tokens with a single space: the mysql client takes one
// SQL string, not an argv, so a statement given as a list is only a way to
// build that string without worrying about embedded quoting.
func (m mysql) CommandArgv(a action.Args, argv []string, password string) []string {
	return m.Command(a, strings.Join(argv, " "), password)
}
