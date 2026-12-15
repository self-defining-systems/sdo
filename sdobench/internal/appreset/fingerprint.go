package appreset

import (
	"bufio"
	"context"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Fingerprint is what a data store looks like, cheaply: its structure (schema, indexes, constraints, triggers,
// functions, roles and their settings, applied migrations), the content of the pack's checksum tables, and the
// row count of every table. Structure and checksums must be equal; a row count may grow (the app writes) but never
// shrink. Keys are "<store>/<section>" and "<store>:<table>".
//
// It exists because a golden copy is only as clean as the app it was taken from: a fault or an operator's repair
// that left the data different (a migration record gone, a role setting, a constraint) is otherwise copied into
// the golden copy and restored for every later claim.
type Fingerprint struct {
	Sections map[string]string `json:"sections"`
	Counts   map[string]int64  `json:"counts"`
	// Lists are sets the app only grows: the repositories of gitaly (path and root commit) and the objects of an
	// object store (path and size). Every entry of the reference must still be there.
	Lists map[string][]string `json:"lists,omitempty"`
	// Keys are the content hashes of the redis keys the pack lists in checksum_keys; a key must match when it exists
	// in both fingerprints.
	Keys map[string]string `json:"keys,omitempty"`
	// Sets are the members of the checksum keys that are redis sets (at most setMemberLimit each): a cache set the
	// app rewrites itself may gain members but must keep the reference's. A reference without members (recorded
	// before they were kept) compares the key's content hash instead.
	Sets map[string][]string `json:"sets,omitempty"`
	// Notes are numbers reported, never compared (the persistent redis keys the app creates and removes by itself).
	Notes map[string]int64 `json:"notes,omitempty"`
}

// setMemberLimit is how many members of a redis set the script lists (the redis script's `head -200`); a set with
// that many is cut off, so its members cannot be compared one by one.
const setMemberLimit = 200

const pgNot = `('pg_catalog','information_schema','pg_toast')`

// postgresFingerprint is run as `sh -c SCRIPT sh USER DATABASE "CHECKSUM TABLES"`. Output lines: `S name hash`,
// `C table|count`. Partition children are left out (a partition appears when the app creates it), and so is every
// relation of the pack's ignore_schemas (comma separated, $4): tables the app's own maintenance creates, detaches
// and drops by the calendar.
const postgresFingerprint = `u="$1"; d="$2"; sums="$3"; ign="$4"
pq() { psql -U "$u" -d "$d" -Atq -v ON_ERROR_STOP=1 -v "ign=$ign" "$@"; }
sec() { out=$(pq) || exit 1; printf 'S %s %s\n' "$1" "$(printf '%s' "$out" | sha256sum | cut -c1-16)"; }
sec columns <<'SQL'
SELECT c.relnamespace::regnamespace::text, c.relname, a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull,
  coalesce(pg_get_expr(d.adbin, d.adrelid), '')
FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE a.attnum > 0 AND NOT a.attisdropped AND c.relkind IN ('r','p','v','m') AND NOT c.relispartition
  AND c.relnamespace::regnamespace::text NOT IN ` + pgNot + `
  AND c.relnamespace::regnamespace::text <> ALL (string_to_array(:'ign', ','))
ORDER BY 1,2,3;
SQL
sec indexes <<'SQL'
SELECT t.relnamespace::regnamespace::text, t.relname, pg_get_indexdef(i.indexrelid)
FROM pg_index i JOIN pg_class t ON t.oid = i.indrelid
WHERE NOT t.relispartition AND t.relnamespace::regnamespace::text NOT IN ` + pgNot + `
  AND t.relnamespace::regnamespace::text <> ALL (string_to_array(:'ign', ','))
ORDER BY 1,2,3;
SQL
sec constraints <<'SQL'
SELECT conrelid::regclass::text, conname, pg_get_constraintdef(oid)
FROM pg_constraint
WHERE connamespace::regnamespace::text NOT IN ` + pgNot + ` AND NOT (conrelid <> 0 AND (SELECT relispartition FROM pg_class WHERE oid = conrelid))
  AND connamespace::regnamespace::text <> ALL (string_to_array(:'ign', ','))
ORDER BY 1,2,3;
SQL
sec triggers <<'SQL'
SELECT tgrelid::regclass::text, tgname, tgenabled FROM pg_trigger
WHERE NOT tgisinternal AND NOT (SELECT relispartition FROM pg_class WHERE oid = tgrelid)
  AND (SELECT relnamespace::regnamespace::text FROM pg_class WHERE oid = tgrelid) <> ALL (string_to_array(:'ign', ','))
ORDER BY 1,2,3;
SQL
sec functions <<'SQL'
SELECT n.nspname, p.proname, md5(p.prosrc) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE n.nspname NOT IN ` + pgNot + ` ORDER BY 1,2,3;
SQL
sec roles <<'SQL'
SELECT rolname, rolsuper, rolcreatedb, rolcreaterole, rolcanlogin, rolconnlimit, coalesce(rolvaliduntil::text, '') FROM pg_roles
WHERE rolname !~ '^pg_' ORDER BY 1;
SELECT r.rolname, m.rolname FROM pg_auth_members a JOIN pg_roles r ON r.oid = a.roleid JOIN pg_roles m ON m.oid = a.member ORDER BY 1,2;
SQL
sec rolesettings <<'SQL'
SELECT coalesce(d.datname, ''), coalesce(r.rolname, ''), s FROM pg_db_role_setting ds
  LEFT JOIN pg_database d ON d.oid = ds.setdatabase LEFT JOIN pg_roles r ON r.oid = ds.setrole, unnest(ds.setconfig) s ORDER BY 1,2,3;
SQL
sec grants <<'SQL'
SELECT c.relnamespace::regnamespace::text, c.relname, a.grantee::regrole::text, a.privilege_type
FROM pg_class c, aclexplode(c.relacl) a
WHERE c.relkind IN ('r','p','v','m') AND NOT c.relispartition AND c.relnamespace::regnamespace::text NOT IN ` + pgNot + `
  AND c.relnamespace::regnamespace::text <> ALL (string_to_array(:'ign', ','))
ORDER BY 1,2,3,4;
SQL
if [ "$(pq -c "SELECT to_regclass('public.schema_migrations') IS NOT NULL")" = t ]; then
sec migrations <<'SQL'
SELECT version FROM schema_migrations ORDER BY 1;
SQL
else echo "S migrations none"; fi
pq <<'SQL' | sed 's/^/C /'
SELECT n.nspname || '.' || c.relname,
  (xpath('/row/c/text()', query_to_xml(format('select count(*) as c from %I.%I', n.nspname, c.relname), false, true, '')))[1]::text
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r','p') AND NOT c.relispartition AND n.nspname NOT IN ` + pgNot + `
  AND n.nspname <> ALL (string_to_array(:'ign', ','))
ORDER BY 1;
SQL
for t in $sums; do
  h=$(pq -c "SELECT coalesce(md5(string_agg(x::text, ',' ORDER BY x::text)), '') FROM $t x") || exit 1
  printf 'S sum:%s %s\n' "$t" "$h"
done
`

const mysqlFingerprint = `u="$1"; d="$2"; pw="$(printenv "$3")"
my() { mysql -u"$u" -p"$pw" -N -B -e "$1" 2>/dev/null; }
for s in columns indexes; do
  case $s in
    columns) q="SELECT table_name, column_name, column_type, is_nullable, column_default FROM information_schema.columns WHERE table_schema = '$d' ORDER BY 1,2";;
    indexes) q="SELECT table_name, index_name, seq_in_index, column_name, non_unique FROM information_schema.statistics WHERE table_schema = '$d' ORDER BY 1,2,3";;
  esac
  out=$(my "$q") || exit 1
  printf 'S %s %s\n' "$s" "$(printf '%s' "$out" | sha256sum | cut -c1-16)"
done
`

// redisFingerprint: `sh -c redisCLI+SCRIPT sh "" PASSWORD_ENV "CHECKSUM_KEYS" "IGNORE_KEYS"`. The persistent keys (no
// expiry) are counted, not hashed: the app creates and removes them by itself. A key matching an ignore pattern (sh
// glob, as redis's) is left out before the listing is cut off at 200 keys.
const redisFingerprint = `set -f
ign=$4
ignored() { for g in $ign; do case $1 in $g) return 0;; esac; done; return 1; }
cfg=$( { rc CONFIG GET maxmemory-policy; rc CONFIG GET appendonly; rc CONFIG GET maxmemory; } )
[ -n "$cfg" ] || exit 1
printf 'S config %s\n' "$(printf '%s' "$cfg" | sha256sum | cut -c1-16)"
n=$(rc --scan | sed 's/^/TTL /' | rc | grep -c '^-1$')
printf 'N persistent_keys|%s\n' "$n"
for p in $3; do
  rc --scan --pattern "$p" | sort | while IFS= read -r k; do ignored "$k" || echo "$k"; done | head -200 | while IFS= read -r k; do
    case $(rc TYPE "$k") in
      string) v=$(rc GET "$k");;
      set) v=$(rc SMEMBERS "$k" | sort); rc SMEMBERS "$k" | sort | head -200 | while IFS= read -r m; do printf 'E\t%s\t%s\n' "$k" "$m"; done;;
      list) v=$(rc LRANGE "$k" 0 -1);;
      hash) v=$(rc HGETALL "$k" | sort);;
      zset) v=$(rc ZRANGE "$k" 0 -1 WITHSCORES);;
      *) v=;;
    esac
    printf 'K %s %s\n' "$k" "$(printf '%s' "$v" | sha256sum | cut -c1-16)"
  done
done
`

// gitalyFingerprint: `sh -c SCRIPT sh ROOT`. Per repository: its root commit (a restored or replaced repository has
// another) in the list `repos`, and its commit count (it may grow, a restore from an older backup makes it shrink).
const gitalyFingerprint = `root="${1:-/home/git/repositories}"
git=""
for g in "${GITALY_BIN_DIR:-/usr/local/bin}"/gitaly-git-*; do
  case $g in *http*|*remote*|*"*") continue;; esac
  git=$g; break
done
[ -n "$git" ] || { echo "no git binary" >&2; exit 1; }
find "$root" -type f -name HEAD -path '*.git/HEAD' | sort | while IFS= read -r h; do
  r=$(dirname "$h"); name=${r#"$root"/}
  case $name in *+gitaly*) continue;; esac
  n=$("$git" --git-dir="$r" rev-list --count HEAD 2>/dev/null) || n=0
  first=$("$git" --git-dir="$r" rev-list --max-parents=0 HEAD 2>/dev/null | sort | head -1)
  printf 'L repos %s %s\n' "$name" "${first:--}"
  printf 'C %s|%s\n' "$name" "$n"
done
printf 'S repos-listed ok\n'
`

// objectstoreFingerprint: `sh -c SCRIPT sh FILER_URL`. Lists every object of every bucket with its size through
// the SeaweedFS filer.
const objectstoreFingerprint = `f="${1:-http://localhost:8888}"
walk() {
  curl -sf -H 'Accept: application/json' "$f$1/?limit=100000" | sed 's/{"FullPath":/\n&/g' | grep '^{"FullPath"' | awk -v dir="$1" '{
    p=$0; sub(/^\{"FullPath":"/,"",p); sub(/".*/,"",p)
    m=0; if (match($0,/"Mode":[0-9]+/)) m=substr($0,RSTART+7,RLENGTH-7)+0
    s=0; if (match($0,/"FileSize":[0-9]+/)) s=substr($0,RSTART+11,RLENGTH-11)+0
    print (m>=2147483648 ? "D" : "F"), p, s }'
}
tree() {
  out=$(walk "$1") || return 1
  printf '%s\n' "$out" | while IFS=' ' read -r kind path size; do
    [ -n "$path" ] || continue
    if [ "$kind" = D ]; then tree "$path" || return 1; else printf 'L objects %s %s\n' "${path#/buckets/}" "$size"; fi
  done
}
top=$(walk /buckets) || { echo "filer not answering" >&2; exit 1; }
printf '%s\n' "$top" | while IFS=' ' read -r kind path size; do
  [ "$kind" = D ] || continue
  case $path in /buckets/.*) continue;; esac
  printf 'S bucket:%s present\n' "${path#/buckets/}"
  tree "$path" || exit 1
done
`

const redisCLIPrelude = `pwenv="$2"; rc() { if [ -n "$pwenv" ]; then REDISCLI_AUTH="$(printenv "$pwenv")" redis-cli "$@"; else redis-cli "$@"; fi; }; `

func fingerprintScript(st apppack.Store) (script string, args []string, err error) {
	switch st.Driver {
	case "postgres":
		user := st.User
		if user == "" {
			user = "postgres"
		}
		return postgresFingerprint, []string{user, st.Database, strings.Join(st.Checksum, " "), strings.Join(st.IgnoreSchemas, ",")}, nil
	case "mysql":
		user, pw := st.User, st.PasswordEnv
		if user == "" {
			user = "root"
		}
		if pw == "" {
			pw = "MYSQL_ROOT_PASSWORD"
		}
		return mysqlFingerprint, []string{user, st.Database, pw}, nil
	case "mongo":
		return `echo "S none -"`, nil, nil
	case "redis":
		return redisCLIPrelude + redisFingerprint, []string{"", st.PasswordEnv, strings.Join(st.ChecksumKeys, " "), strings.Join(st.IgnoreKeys, " ")}, nil
	case "gitaly":
		return gitalyFingerprint, []string{st.Root}, nil
	case "objectstore":
		return objectstoreFingerprint, []string{st.Root}, nil
	}
	return "", nil, fmt.Errorf("store %s: unknown driver %q", st.Name, st.Driver)
}

// ParseFingerprint reads a store's script output into f under the store's name.
func (f *Fingerprint) parse(store, out string) error {
	if f.Sections == nil {
		f.Sections = map[string]string{}
	}
	if f.Counts == nil {
		f.Counts = map[string]int64{}
	}
	if f.Lists == nil {
		f.Lists = map[string][]string{}
	}
	if f.Keys == nil {
		f.Keys = map[string]string{}
	}
	if f.Notes == nil {
		f.Notes = map[string]int64{}
	}
	if f.Sets == nil {
		f.Sets = map[string][]string{}
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "S "):
			name, hash, ok := strings.Cut(line[2:], " ")
			if !ok {
				return fmt.Errorf("fingerprint of %s: bad line %q", store, line)
			}
			f.Sections[store+"/"+name] = hash
		case strings.HasPrefix(line, "E\t"):
			key, member, ok := strings.Cut(line[2:], "\t")
			if !ok {
				return fmt.Errorf("fingerprint of %s: bad line %q", store, line)
			}
			f.Sets[store+"/"+key] = append(f.Sets[store+"/"+key], member)
		case strings.HasPrefix(line, "K "):
			i := strings.LastIndex(line, " ")
			if i < 2 {
				return fmt.Errorf("fingerprint of %s: bad line %q", store, line)
			}
			f.Keys[store+"/"+line[2:i]] = line[i+1:]
		case strings.HasPrefix(line, "N "):
			i := strings.LastIndex(line, "|")
			if i < 0 {
				return fmt.Errorf("fingerprint of %s: bad line %q", store, line)
			}
			n, err := strconv.ParseInt(strings.TrimSpace(line[i+1:]), 10, 64)
			if err != nil {
				return fmt.Errorf("fingerprint of %s: bad count in %q", store, line)
			}
			f.Notes[store+":"+line[2:i]] = n
		case strings.HasPrefix(line, "L "):
			list, entry, ok := strings.Cut(line[2:], " ")
			if !ok {
				return fmt.Errorf("fingerprint of %s: bad line %q", store, line)
			}
			f.Lists[store+"/"+list] = append(f.Lists[store+"/"+list], entry)
		case strings.HasPrefix(line, "C "):
			i := strings.LastIndex(line, "|")
			if i < 0 {
				return fmt.Errorf("fingerprint of %s: bad line %q", store, line)
			}
			n, err := strconv.ParseInt(strings.TrimSpace(line[i+1:]), 10, 64)
			if err != nil {
				return fmt.Errorf("fingerprint of %s: bad count in %q", store, line)
			}
			f.Counts[store+":"+line[2:i]] = n
		}
	}
	if len(f.Sections) == 0 && len(f.Counts) == 0 && len(f.Lists) == 0 {
		return fmt.Errorf("fingerprint of %s: no output", store)
	}
	return sc.Err()
}

// Take computes the fingerprint of the pack's stores (kubectl exec in each store's pod).
func Take(ctx context.Context, e env.Env, stores []apppack.Store) (Fingerprint, error) {
	f := Fingerprint{Sections: map[string]string{}, Counts: map[string]int64{}, Lists: map[string][]string{}, Keys: map[string]string{}, Notes: map[string]int64{}, Sets: map[string][]string{}}
	for _, st := range stores {
		script, args, err := fingerprintScript(st)
		if err != nil {
			return f, err
		}
		cmd := []string{"exec", st.Pod}
		if st.Container != "" {
			cmd = append(cmd, "-c", st.Container)
		}
		cmd = append(append(cmd, "--", "sh", "-c", script, "sh"), args...)
		out, err := e.Kubectl(ctx, cmd...)
		if err != nil {
			return f, fmt.Errorf("fingerprint of store %s: %w: %s", st.Name, err, tail(string(out)))
		}
		if err := f.parse(st.Name, string(out)); err != nil {
			return f, err
		}
	}
	return f, nil
}

// Differences lists how live differs from the reference: sections that are not equal, tables that lost rows or
// are gone. Counts of churn tables ("store:schema.table" matched by the stores' ChurnTables patterns) are skipped.
func (ref Fingerprint) Differences(live Fingerprint, stores []apppack.Store) []string {
	var out []string
	for _, k := range fpKeys(ref.Sections) {
		if live.Sections[k] != ref.Sections[k] {
			got := live.Sections[k]
			if got == "" {
				got = "missing"
			}
			out = append(out, fmt.Sprintf("%s differs (reference %s, now %s)", k, ref.Sections[k], got))
		}
	}
	for _, k := range fpKeys(live.Sections) {
		if _, ok := ref.Sections[k]; !ok && !strings.Contains(k, "/bucket:") {
			out = append(out, fmt.Sprintf("%s is not in the reference", k))
		}
	}
	for _, k := range fpKeys(ref.Keys) {
		got, ok := live.Keys[k]
		if !ok || got == ref.Keys[k] {
			continue
		}
		if want, have := ref.Sets[k], live.Sets[k]; len(want) > 0 && len(want) < setMemberLimit && len(have) > 0 {
			// a set the app rewrites itself: its own additions are not a difference, a member that is gone is
			if lost := missingMembers(want, have); len(lost) > 0 {
				out = append(out, fmt.Sprintf("%s lost members %s (reference %d members, now %d)", k, strings.Join(lost, ", "), len(want), len(have)))
			}
			continue
		}
		out = append(out, fmt.Sprintf("%s has other content (reference %s, now %s)", k, ref.Keys[k], got))
	}
	for _, name := range listNames(ref.Lists) {
		have := map[string]bool{}
		for _, e := range live.Lists[name] {
			have[e] = true
		}
		var lost []string
		for _, e := range ref.Lists[name] {
			if !have[e] && !churnsPath(name, e, stores) {
				lost = append(lost, e)
			}
		}
		if len(lost) > 0 {
			shown := lost
			if len(shown) > 3 {
				shown = append(append([]string(nil), lost[:3]...), fmt.Sprintf("... %d more", len(lost)-3))
			}
			out = append(out, fmt.Sprintf("%s lost %d of %d entries: %s", name, len(lost), len(ref.Lists[name]), strings.Join(shown, "; ")))
		}
	}
	for _, k := range fpCounts(ref.Counts) {
		if !gated(k, stores) || churns(k, stores) {
			continue
		}
		n, ok := live.Counts[k]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s is gone (reference %d rows)", k, ref.Counts[k]))
		case n < ref.Counts[k]:
			out = append(out, fmt.Sprintf("%s lost rows (reference %d, now %d)", k, ref.Counts[k], n))
		}
	}
	return out
}

// gated reports whether the row count of a table must not shrink: gitaly's commit counts always, a postgres table
// only when the pack lists it in gate_tables (the running app deletes rows of the others by itself).
func gated(key string, stores []apppack.Store) bool {
	store, table, _ := strings.Cut(key, ":")
	for _, st := range stores {
		if st.Name != store {
			continue
		}
		if st.Driver != "postgres" {
			return true
		}
		for _, pat := range st.GateTables {
			if ok, _ := path.Match(pat, table); ok {
				return true
			}
		}
		return false
	}
	return true
}

func churns(key string, stores []apppack.Store) bool {
	store, table, _ := strings.Cut(key, ":")
	for _, st := range stores {
		if st.Name != store {
			continue
		}
		for _, pat := range st.ChurnTables {
			if ok, _ := path.Match(pat, table); ok {
				return true
			}
		}
	}
	return false
}

func missingMembers(want, have []string) []string {
	in := map[string]bool{}
	for _, m := range have {
		in[m] = true
	}
	var lost []string
	for _, m := range want {
		if !in[m] {
			lost = append(lost, m)
		}
	}
	return lost
}

func listNames(m map[string][]string) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// churnsPath: the entry's path (its first field) is listed in the store's ChurnPaths ("prefix*" or exact).
func churnsPath(list, entry string, stores []apppack.Store) bool {
	store, _, _ := strings.Cut(list, "/")
	p, _, _ := strings.Cut(entry, " ")
	for _, st := range stores {
		if st.Name != store {
			continue
		}
		for _, pat := range st.ChurnPaths {
			if pre, ok := strings.CutSuffix(pat, "*"); ok && strings.HasPrefix(p, pre) || pat == p {
				return true
			}
		}
	}
	return false
}

func fpKeys(m map[string]string) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func fpCounts(m map[string]int64) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
