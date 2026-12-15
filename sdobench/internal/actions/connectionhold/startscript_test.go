package connectionhold

import (
	"os/exec"
	"strings"
	"testing"
)

// TestStartScriptForwardsEveryFlag locks in the shift arithmetic of
// startScript: $0 is the sh -c script's own name slot (shift never touches
// it), so after pf, pid and log are read from $1..$3, exactly 3 positional
// parameters must be shifted away to leave the flags intact as "$@". A wrong
// count here once ate the first flag's name while its value survived as a
// bare (non-flag) token, which a real flag parser then stops at silently —
// masked for years only because the dropped flag's default happened to equal
// the one app this ran against (see the comment on startScript).
//
// This runs the real startScript (its "nohup ... &" line replaced with a
// plain echo of "$@", since the real line execs nsenter and the compiled
// helper, neither available or needed here) to prove the shell arithmetic
// itself, independent of anything the helper binary does.
func TestStartScriptForwardsEveryFlag(t *testing.T) {
	echoLine := `echo FLAGS "$@"`
	script := strings.Replace(startScript, strings.Split(startScript, "\n")[1], echoLine, 1)

	args := []string{"sh", "-c", script,
		"secret-password", "/tmp/pf", "4242", "/tmp/log",
		"-protocol", "postgres", "-addr", "127.0.0.1:5432",
		"-user", "shop", "-db", "shop", "-max", "0", "-evict=true"}
	out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got := strings.TrimSpace(string(out))
	want := "FLAGS -protocol postgres -addr 127.0.0.1:5432 -user shop -db shop -max 0 -evict=true"
	if got != want {
		t.Errorf("flags reaching the helper = %q, want %q", got, want)
	}
}
