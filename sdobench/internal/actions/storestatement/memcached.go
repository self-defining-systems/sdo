package storestatement

import (
	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// memcachedPrelude defines mc, the memcached client: memcached images ship no
// client, so mc speaks the text protocol over bash's /dev/tcp. Each argument
// is one protocol line; mc prints the server's replies without CRs.
// MC_PORT (default 11211) picks the port.
const memcachedPrelude = `mc() {
  exec 3<>"/dev/tcp/127.0.0.1/${MC_PORT:-11211}" || return 1
  printf '%s\r\n' "$@" quit >&3
  timeout 10 cat <&3 | tr -d '\r'
  exec 3<&-
}
`

// memcached runs the statement as a bash script in the memcached pod with mc
// defined, e.g. `mc "set 1_cap 0 0 4" 9999`; a check prints one integer:
// `mc "get 1_cap" | grep -cx 9999`. A capture prints the prior value
// (`mc "get 1_cap" | sed -n 2p`) for {{captured}}. A statement given as a list
// is one command whose tokens are shell-quoted. database and user are not used.
type memcached struct{ base }

func init() { RegisterDriver(memcached{}) }

func (memcached) Protocol() string { return targets.ProtoMemcached }

func (memcached) Command(_ action.Args, statement, _ string) []string {
	return []string{"bash", "-c", memcachedPrelude + statement}
}

func (m memcached) CommandArgv(a action.Args, argv []string, password string) []string {
	return m.Command(a, shellJoin(argv), password)
}
