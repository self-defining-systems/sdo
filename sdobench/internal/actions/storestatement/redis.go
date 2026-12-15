package storestatement

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// redis runs redis-cli inside the pod. redis-cli exits 0 on error replies, so
// Failed reads them. A statement given as a list of tokens (an argv) is passed
// to redis-cli untouched, one OS argument each: the only way to run EVAL with
// a Lua script, or a value, that has embedded white space or quoting, since
// nothing re-parses it. A statement given as plain text is split on white
// space (quoted words kept whole) for backward compatibility with
// single-word-per-token commands; it cannot carry a value with an embedded
// space.
type redis struct{}

func init() { RegisterDriver(redis{}) }

func (redis) Protocol() string { return targets.ProtoRedis }

// redisPrefix is "env REDISCLI_AUTH=pw redis-cli [-n db]", the part before the
// command tokens (redis-cli's own raw/non-tty output, unchanged from before:
// existing entries rely on it).
func redisPrefix(a action.Args, password string) []string {
	var args []string
	if password != "" {
		args = append(args, "env", "REDISCLI_AUTH="+password)
	}
	args = append(args, "redis-cli")
	if d := a.Str("database"); d != "" {
		args = append(args, "-n", d)
	}
	return args
}

func (redis) Command(a action.Args, statement, password string) []string {
	return append(redisPrefix(a, password), splitArgs(statement)...)
}

func (redis) CommandArgv(a action.Args, argv []string, password string) []string {
	return append(redisPrefix(a, password), argv...)
}

var (
	redisError = regexp.MustCompile(`(?m)^(\(error\) )?(ERR|NOAUTH|WRONGPASS|NOPERM|READONLY|OOM|LOADING|EXECABORT|MISCONF|NOREPLICAS|WRONGTYPE)\b`)
	redisAuth  = regexp.MustCompile(`(?m)^(\(error\) )?(NOAUTH|WRONGPASS)\b`)
)

// PasswordEnv names where a password-protected Redis pod keeps its own password.
func (redis) PasswordEnv() []string { return []string{"REDISCLI_AUTH", "REDIS_PASSWORD"} }

func (redis) Failed(out string) bool       { return redisError.MatchString(out) }
func (redis) AuthRequired(out string) bool { return redisAuth.MatchString(out) }

// splitArgs splits a command line on white space, keeping "double" and 'single'
// quoted words whole (so "" is an empty argument). Kept only for a statement
// given as plain text; a statement given as a list (an argv) skips this
// entirely and is never re-parsed.
func splitArgs(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	have := false
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, have = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if have {
				out = append(out, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteRune(r)
			have = true
		}
	}
	if have {
		out = append(out, cur.String())
	}
	return out
}

// decodeReprString decodes redis-cli's human-readable (--no-raw) bulk-string
// representation ("\"...\"" with \n \r \t \a \b \\ \" and \xHH escapes) back
// into the exact raw bytes, so a captured DUMP payload round-trips byte for
// byte even when it holds arbitrary binary data.
func decodeReprString(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return nil, fmt.Errorf("redis: not a quoted bulk string: %q", s)
	}
	s = s[1 : len(s)-1]
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			out = append(out, c)
			continue
		}
		i++
		switch s[i] {
		case '\\':
			out = append(out, '\\')
		case '"':
			out = append(out, '"')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'a':
			out = append(out, 7)
		case 'b':
			out = append(out, 8)
		case 'x':
			if i+2 >= len(s) {
				return nil, fmt.Errorf("redis: truncated \\x escape in %q", s)
			}
			b, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
			if err != nil {
				return nil, fmt.Errorf("redis: bad \\x escape in %q: %w", s, err)
			}
			out = append(out, byte(b))
			i += 2
		default:
			out = append(out, s[i])
		}
	}
	return out, nil
}

// redisExecArgs is "exec POD [-c C] -- <prefix...>", the part common to every
// invocation inside the dependency's pod.
func redisExecArgs(a action.Args, pod string, prefix []string) []string {
	args := []string{"exec", pod}
	if c := a.Str("container"); c != "" {
		args = append(args, "-c", c)
	}
	return append(append(args, "--"), prefix...)
}

// redisQueryNoRaw runs one command with redis-cli's --no-raw formatting: every
// reply is quoted and escaped text-safely, which is what the capture of a
// key's value (possibly binary) needs to travel through a captured text state
// without corruption. Used only by the captures mechanism, independent of the
// statement/undo/check driver path (which keeps redis-cli's ordinary output
// unchanged for existing entries).
func redisQueryNoRaw(ctx context.Context, e env.Env, a action.Args, pod string, cmd ...string) (string, error) {
	args := redisExecArgs(a, pod, append(append(redisPrefix(a, a.Str("client_password")), "--no-raw"), cmd...))
	out, err := e.Kubectl(ctx, args...)
	return strings.TrimSpace(string(out)), err
}

// redisRestoreDump feeds raw (binary-safe) DUMP bytes to `redis-cli -x RESTORE
// key ttl` over stdin (-x: the last command-line argument comes from stdin),
// so a captured value restores exactly regardless of its content. The caller
// deletes the key first: RESTORE refuses to overwrite one that exists.
func redisRestoreDump(ctx context.Context, e env.Env, a action.Args, pod, key string, raw []byte, ttlMS int64) error {
	args := redisExecArgs(a, pod, redisPrefix(a, a.Str("client_password")))
	args = append(args, "-x", "RESTORE", key, strconv.FormatInt(ttlMS, 10))
	_, err := e.KubectlStdin(ctx, raw, args...)
	return err
}
