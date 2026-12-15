package storestatement

import (
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// mongoShell runs JavaScript with the shell the mongo image ships: mongosh in
// current images, the legacy mongo shell in older ones (4.x).
const mongoShell = `if command -v mongosh >/dev/null 2>&1; then exec mongosh "$@"; else exec mongo "$@"; fi`

// mongo runs the statement as JavaScript (--eval) against database (the
// shell's default "test" when empty), e.g. `db.number.updateMany(...)`; a check
// prints one integer: `print(db.number.countDocuments({...}))`. A capture
// prints the prior state (`print(db.number.findOne({hotelId:'1'}).numberOfRoom)`)
// and {{captured}} carries it into undo. A statement given as a list is its
// tokens joined with a space (the shell takes one script, not an argv).
type mongo struct{ base }

func init() { RegisterDriver(mongo{}) }

func (mongo) Protocol() string { return targets.ProtoMongo }

func (mongo) Command(a action.Args, statement, _ string) []string {
	args := []string{"sh", "-c", mongoShell, "mongo", "--quiet"}
	if u := a.Str("user"); u != "" {
		args = append(args, "--username", u)
	}
	args = append(args, "--eval", statement)
	if d := a.Str("database"); d != "" {
		args = append(args, d)
	}
	return args
}

func (m mongo) CommandArgv(a action.Args, argv []string, password string) []string {
	return m.Command(a, strings.Join(argv, " "), password)
}
