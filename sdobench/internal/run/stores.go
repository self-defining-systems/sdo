package run

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Golden copies of an app's data stores (app.yaml `stores`): taken once on a
// fresh, warmed-up deploy, next to the reuse baseline, and restored in place
// when a run may have changed the app's data (lost or wrong writes, a
// restarted data pod), instead of redeploying the whole app. Each driver is
// a pair of shell commands run with kubectl exec in the store's own
// container, with the tools its image ships (pg_dump, mysqldump, mongodump,
// redis-cli); the copy stays inside the container (Store.Dir).

// storeScript is what a driver runs: a shell script and its positional
// arguments ($1..). Arguments keep names and paths out of the script text.
type storeScript struct {
	script string
	args   []string
}

func goldenPath(st apppack.Store) string {
	return strings.TrimRight(st.Dir, "/") + "/sdobench-golden-" + safeName(st.Name)
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, s)
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// snapshotScript returns the command that writes the golden copy.
func snapshotScript(st apppack.Store) (storeScript, error) {
	file := goldenPath(st)
	switch st.Driver {
	case "postgres":
		return storeScript{`pg_dump -U "$1" -Fc -f "$2.tmp" "$3" && mv "$2.tmp" "$2"`,
			[]string{orDefault(st.User, "postgres"), file, st.Database}}, nil
	case "mysql":
		return storeScript{`mysqldump -u"$1" -p"$(printenv "$4")" --single-transaction --add-drop-database --databases "$3" > "$2.tmp" && mv "$2.tmp" "$2"`,
			[]string{orDefault(st.User, "root"), file, st.Database, orDefault(st.PasswordEnv, "MYSQL_ROOT_PASSWORD")}}, nil
	case "mongo":
		return storeScript{`mongodump --quiet --archive="$1.tmp" ${2:+--db="$2"} && mv "$1.tmp" "$1"`,
			[]string{file, st.Database}}, nil
	case "redis":
		// SAVE writes the dataset to the RDB file; the copy is that file.
		return storeScript{`rc SAVE >/dev/null && d=$(rc CONFIG GET dir | tail -n 1) && f=$(rc CONFIG GET dbfilename | tail -n 1) && cp "$d/$f" "$1.tmp" && mv "$1.tmp" "$1"`,
			[]string{file, st.PasswordEnv}}, nil
	}
	return storeScript{}, fmt.Errorf("store %s: unknown driver %q", st.Name, st.Driver)
}

// redisCLI defines rc: redis-cli with the password from the container's
// environment variable named in $2, if any (the value stays in the pod).
const redisCLI = `pwenv="$2"; rc() { if [ -n "$pwenv" ]; then REDISCLI_AUTH="$(printenv "$pwenv")" redis-cli "$@"; else redis-cli "$@"; fi; }; `

// restoreScript returns the command that puts the golden copy back. The
// store keeps running except for redis, whose server is stopped without
// saving so that it starts from the golden RDB file (see restoreStore).
func restoreScript(st apppack.Store) (storeScript, error) {
	file := goldenPath(st)
	switch st.Driver {
	case "postgres":
		// Restore into a new database and swap names: clients see the old
		// data or the golden data, never a half-restored database.
		return storeScript{`set -e; t="$3_sdobench_restore"
psql -q -v ON_ERROR_STOP=1 -U "$1" -d postgres -c "DROP DATABASE IF EXISTS \"$t\"" -c "CREATE DATABASE \"$t\" OWNER \"$1\""
pg_restore -U "$1" -d "$t" --no-owner -j 4 "$2"
psql -q -v ON_ERROR_STOP=1 -U "$1" -d postgres -c "DROP DATABASE \"$3\" WITH (FORCE)" -c "ALTER DATABASE \"$t\" RENAME TO \"$3\""`,
			[]string{orDefault(st.User, "postgres"), file, st.Database}}, nil
	case "mysql":
		return storeScript{`mysql -u"$1" -p"$(printenv "$3")" < "$2"`,
			[]string{orDefault(st.User, "root"), file, orDefault(st.PasswordEnv, "MYSQL_ROOT_PASSWORD")}}, nil
	case "mongo":
		return storeScript{`mongorestore --quiet --drop --archive="$1"`, []string{file}}, nil
	case "redis":
		// The golden RDB becomes the dump file and the append-only log goes
		// (it would be loaded instead of the RDB); a server stopped without
		// saving then starts from the golden data and rewrites its log.
		return storeScript{`d=$(rc CONFIG GET dir | tail -n 1) && f=$(rc CONFIG GET dbfilename | tail -n 1) && a=$(rc CONFIG GET appenddirname | tail -n 1) &&
rc CONFIG SET appendonly no >/dev/null && cp "$1" "$d/$f" && rm -rf "$d/${a:-appendonlydir}" "$d/appendonly.aof" && { (sleep 1; rc SHUTDOWN NOSAVE) >/dev/null 2>&1 & }`,
			[]string{file, st.PasswordEnv}}, nil
	}
	return storeScript{}, fmt.Errorf("store %s: unknown driver %q", st.Name, st.Driver)
}

func execStore(ctx context.Context, e env.Env, st apppack.Store, s storeScript) error {
	args := []string{"exec", st.Pod}
	if st.Container != "" {
		args = append(args, "-c", st.Container)
	}
	script := s.script
	if st.Driver == "redis" {
		script = redisCLI + script
	}
	args = append(append(args, "--", "sh", "-c", script, "sh"), s.args...)
	out, err := e.Kubectl(ctx, args...)
	if err != nil {
		return fmt.Errorf("store %s (%s): %w: %s", st.Name, st.Driver, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// snapshotStores writes the golden copy of every store of the pack.
func snapshotStores(ctx context.Context, e env.Env, stores []apppack.Store) error {
	stores = apppack.CopyableStores(stores)
	for _, st := range stores {
		s, err := snapshotScript(st)
		if err == nil {
			err = execStore(ctx, e, st, s)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// RestoreStores puts every store back to its golden copy (see restoreStores).
func RestoreStores(ctx context.Context, e env.Env, stores []apppack.Store) error {
	if len(apppack.CopyableStores(stores)) == 0 {
		return errors.New("the pack declares no stores")
	}
	return restoreStores(ctx, e, stores)
}

// restoreStores puts every store back to its golden copy, restarts what the
// pack says caches the stores' data, and waits until the workloads are ready.
func restoreStores(ctx context.Context, e env.Env, stores []apppack.Store) error {
	stores = apppack.CopyableStores(stores)
	var restart []string
	for _, st := range stores {
		s, err := restoreScript(st)
		if err == nil {
			err = execStore(ctx, e, st, s)
		}
		if err != nil {
			return err
		}
		if st.Driver == "redis" {
			// The server was stopped: wait until it answers again, started
			// from the golden data (the container restarts in its pod).
			if err := waitStore(ctx, e, st); err != nil {
				return fmt.Errorf("store %s: %w", st.Name, err)
			}
		}
		restart = append(restart, st.Restart...)
	}
	for _, w := range restart {
		if _, err := e.Kubectl(ctx, "rollout", "restart", w); err != nil {
			return fmt.Errorf("restart %s after the restore: %w", w, err)
		}
	}
	for _, w := range restart {
		if _, err := e.Kubectl(ctx, "rollout", "status", w, "--timeout=5m"); err != nil {
			return fmt.Errorf("restart %s after the restore: %w", w, err)
		}
	}
	return nil
}

// waitStore waits for a redis store that is shutting down to go away (at
// most 15 s) and then up to 3 minutes for it to answer PING again, started
// from the golden data.
func waitStore(ctx context.Context, e env.Env, st apppack.Store) error {
	ping := storeScript{`rc PING | grep -q PONG`, []string{"", st.PasswordEnv}}
	for down := time.Now().Add(15 * time.Second); time.Now().Before(down); {
		if execStore(ctx, e, st, ping) != nil || !sleep(ctx, time.Second) {
			break
		}
	}
	deadline := time.Now().Add(3 * time.Minute)
	var last error
	for sleep(ctx, 2*time.Second) && time.Now().Before(deadline) {
		if last = execStore(ctx, e, st, ping); last == nil {
			return nil
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.Join(errors.New("not answering 3 minutes after the restore"), last)
}
