package storestatement

import (
	"github.com/self-defining-systems/sdo/sdobench/internal/action"
)

// ProtoShell runs the statement as a POSIX shell script inside the pod: for a
// dependency or component whose own tools are command-line programs or files
// (a storage server's admin shell, a config file, a client bundled in the
// image) rather than one query client. Whatever the script prints is its
// output; a check prints one integer (or matches check_match). A statement
// given as a list is one shell-quoted command. database and user are not used.
// Target discovery never classifies a dependency as shell, so entries name it
// explicitly.
const ProtoShell = "shell"

type shell struct{ base }

func init() { RegisterDriver(shell{}) }

func (shell) Protocol() string { return ProtoShell }

func (shell) Command(_ action.Args, statement, _ string) []string {
	return []string{"sh", "-c", statement}
}

func (s shell) CommandArgv(a action.Args, argv []string, password string) []string {
	return s.Command(a, shellJoin(argv), password)
}
