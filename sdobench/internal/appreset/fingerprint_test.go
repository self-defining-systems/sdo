package appreset

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

func fp(sections map[string]string, counts map[string]int64) Fingerprint {
	return Fingerprint{Sections: sections, Counts: counts}
}

// The contamination seen on a pool lane: the migration records of a rolled-back fault were gone while the schema
// was back. Structure differs, so the copy is not the fresh deploy's.
func TestDifferencesNamesTheChangedSection(t *testing.T) {
	fresh := fp(map[string]string{"pg/columns": "a", "pg/migrations": "m1"}, map[string]int64{"pg:public.issues": 10})
	live := fp(map[string]string{"pg/columns": "a", "pg/migrations": "m2"}, map[string]int64{"pg:public.issues": 12})
	diff := fresh.Differences(live, nil)
	if len(diff) != 1 || !strings.Contains(diff[0], "pg/migrations") {
		t.Fatalf("differences = %v", diff)
	}
	if d := fresh.Differences(fresh, nil); len(d) != 0 {
		t.Fatalf("same fingerprint differs: %v", d)
	}
}

// Rows may be added by the app but not lost; churn tables are listed per store and left out.
func TestDifferencesRowsLostNotGained(t *testing.T) {
	ref := fp(map[string]string{}, map[string]int64{"pg:public.a": 5, "pg:public.sessions": 9, "pg:public.gone": 1})
	live := fp(map[string]string{}, map[string]int64{"pg:public.a": 4, "pg:public.sessions": 0, "pg:public.new": 3})
	stores := []apppack.Store{{Name: "pg", ChurnTables: []string{"public.sess*"}}}
	diff := ref.Differences(live, stores)
	if len(diff) != 2 || !strings.Contains(diff[0], "public.a lost rows") || !strings.Contains(diff[1], "public.gone is gone") {
		t.Fatalf("differences = %v", diff)
	}
}

func TestParseFingerprintOutput(t *testing.T) {
	f := Fingerprint{Sections: map[string]string{}, Counts: map[string]int64{}}
	out := "S columns abc\nS sum:public.t def\nC public.issues|42\nC public.we|ird|7\n"
	if err := f.parse("pg", out); err != nil {
		t.Fatal(err)
	}
	if f.Sections["pg/columns"] != "abc" || f.Sections["pg/sum:public.t"] != "def" || f.Counts["pg:public.issues"] != 42 || f.Counts["pg:public.we|ird"] != 7 {
		t.Fatalf("parsed %+v", f)
	}
	if err := (&Fingerprint{Sections: map[string]string{}, Counts: map[string]int64{}}).parse("pg", ""); err == nil {
		t.Fatal("empty output must fail")
	}
}

func TestFingerprintScriptsAreShell(t *testing.T) {
	for _, d := range apppack.Drivers {
		script, args, err := fingerprintScript(apppack.Store{Name: "s", Driver: d, Database: "db"})
		if err != nil {
			t.Fatal(err)
		}
		if d == "redis" {
			_ = args
		}
		if out, err := exec.Command("sh", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Errorf("%s: %v %s", d, err, out)
		}
	}
}

// The postgres script reads every section through psql and stops at the first psql failure.
func TestPostgresScriptWithStandInPsql(t *testing.T) {
	dir := t.TempDir()
	psql := "#!/bin/sh\ncat >/dev/null 2>&1 </dev/stdin || true\nif [ -n \"$PSQL_FAIL\" ]; then exit 3; fi\ncase \"$*\" in *to_regclass*) echo t;; *-c*) echo h;; *) echo row;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "psql"), []byte(psql), 0o755); err != nil {
		t.Fatal(err)
	}
	script, args, _ := fingerprintScript(apppack.Store{Name: "pg", Driver: "postgres", Database: "d", User: "u", Checksum: []string{"public.ref"}})
	run := func(extra ...string) (string, error) {
		cmd := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
		cmd.Env = append(os.Environ(), append([]string{"PATH=" + dir + ":" + os.Getenv("PATH")}, extra...)...)
		b, err := cmd.Output()
		return string(b), err
	}
	out, err := run()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"S columns ", "S indexes ", "S constraints ", "S triggers ", "S functions ", "S roles ", "S rolesettings ", "S grants ", "S migrations ", "S sum:public.ref h"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := run("PSQL_FAIL=1"); err == nil {
		t.Fatal("a failing psql must fail the fingerprint")
	}
}

func fakeEnv(answer func(args []string) ([]byte, error)) env.Env {
	return env.Env{Namespace: "ns", KindCluster: "c"}.WithRunner(func(_ context.Context, _ []byte, _ string, args ...string) ([]byte, error) {
		return answer(args)
	})
}

// A reset or a claim's verify fails when the stores are not the golden copy's, and when the copy has no fingerprint.
func TestVerifyAgainstGolden(t *testing.T) {
	dir := t.TempDir()
	stores := []apppack.Store{{Name: "pg", Driver: "postgres", Pod: "pg-0", Database: "d"}}
	golden := fp(map[string]string{"pg/migrations": "m1"}, map[string]int64{"pg:public.t": 3})
	if err := writeJSON(filepath.Join(dir, metaFile), Meta{Namespace: "ns", Stores: &golden}, 0o600); err != nil {
		t.Fatal(err)
	}
	live := "S migrations m1\nC public.t|3\n"
	e := fakeEnv(func([]string) ([]byte, error) { return []byte(live), nil })
	if err := Verify(context.Background(), e, Options{Dir: dir, Stores: stores}); err != nil {
		t.Fatalf("matching stores: %v", err)
	}
	live = "S migrations m2\nC public.t|3\n"
	if err := Verify(context.Background(), e, Options{Dir: dir, Stores: stores}); err == nil || !strings.Contains(err.Error(), "pg/migrations") {
		t.Fatalf("verify = %v", err)
	}
	if err := writeJSON(filepath.Join(dir, metaFile), Meta{Namespace: "ns"}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Verify(context.Background(), e, Options{Dir: dir, Stores: stores}); err == nil || !strings.Contains(err.Error(), "no fingerprint") {
		t.Fatalf("verify without a recorded fingerprint = %v", err)
	}
}

// A snapshot that fails leaves no golden directory, neither the partial one nor an older one.
func TestFailedSnapshotLeavesNoGolden(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "app-golden")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, metaFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := fakeEnv(func([]string) ([]byte, error) { return nil, errors.New("cluster gone") })
	if _, err := Snapshot(context.Background(), e, Options{Dir: dir}); err == nil {
		t.Fatal("snapshot must fail")
	}
	entries, _ := os.ReadDir(base)
	if len(entries) != 0 {
		t.Fatalf("left behind: %v", entries)
	}
}

// A snapshot of an app that differs from a fresh deploy is refused before anything is copied.
func TestSnapshotRefusesContaminatedApp(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "app-golden")
	stores := []apppack.Store{{Name: "pg", Driver: "postgres", Pod: "pg-0", Database: "d"}}
	fresh := fp(map[string]string{"pg/migrations": "m1"}, map[string]int64{})
	var calls int
	e := fakeEnv(func(args []string) ([]byte, error) {
		calls++
		if strings.Contains(strings.Join(args, " "), " exec ") {
			return []byte("S migrations m2\n"), nil
		}
		return nil, errors.New("must not get further than the fingerprint")
	})
	_, err := Snapshot(context.Background(), e, Options{Dir: dir, Stores: stores, Fresh: &fresh})
	if err == nil || !strings.Contains(err.Error(), "differ from a fresh deploy") || !strings.Contains(err.Error(), "pg/migrations") {
		t.Fatalf("snapshot = %v", err)
	}
	if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
		t.Fatal("a refused snapshot left a golden directory")
	}
}

// Gitaly: a repository's root commit and commit count; a repository restored from an older backup loses commits.
func TestGitalyFingerprintReadsReposAndCommitCounts(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	root := filepath.Join(dir, "repos")
	repo := filepath.Join(root, "@hashed", "aa", "bb", "p.git")
	for _, d := range []string{bin, repo} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitPath, _ := exec.LookPath("git")
	if err := os.Symlink(gitPath, filepath.Join(bin, "gitaly-git-master")); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@x", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@x")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q", "--bare", "-b", "main", ".")
	tree := "4b825dc642cb6eb9a060e54bf8d69288fbee4904" // the empty tree
	git("hash-object", "-t", "tree", "-w", "--stdin")
	commit := func(parent string) {
		args := []string{"commit-tree", tree, "-m", "c"}
		if parent != "" {
			args = append(args, "-p", parent)
		}
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@x", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@x")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		git("update-ref", "refs/heads/main", strings.TrimSpace(string(out)))
	}
	commit("")
	head, _ := exec.Command("git", "-C", repo, "rev-parse", "main").Output()
	commit(strings.TrimSpace(string(head)))
	script, args, _ := fingerprintScript(apppack.Store{Name: "g", Driver: "gitaly", Root: root})
	cmd := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Env = append(os.Environ(), "GITALY_BIN_DIR="+bin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	f := Fingerprint{}
	if err := f.parse("g", string(out)); err != nil {
		t.Fatal(err)
	}
	if f.Counts["g:@hashed/aa/bb/p.git"] != 2 || len(f.Lists["g/repos"]) != 1 {
		t.Fatalf("fingerprint %+v from:\n%s", f, out)
	}
}

// The object store script walks the filer's directories and lists every object with its size.
func TestObjectstoreFingerprintWalksTheFiler(t *testing.T) {
	dir := t.TempDir()
	curl := `#!/bin/sh
for a; do u=$a; done
case "$u" in
*/buckets/?limit*) echo '{"Path":"/buckets","Entries":[{"FullPath":"/buckets/.system","Mode":2147484153,"FileSize":0},{"FullPath":"/buckets/b1","Mode":2147484153,"FileSize":0}]}';;
*/buckets/b1/?limit*) echo '{"Path":"/buckets/b1","Entries":[{"FullPath":"/buckets/b1/d","Mode":2147484153,"FileSize":0},{"FullPath":"/buckets/b1/top","Mode":432,"FileSize":7}]}';;
*/buckets/b1/d/?limit*) echo '{"Path":"/buckets/b1/d","Entries":[{"FullPath":"/buckets/b1/d/o","Mode":432,"FileSize":47}]}';;
*) exit 22;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	script, args, _ := fingerprintScript(apppack.Store{Name: "o", Driver: "objectstore"})
	cmd := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	f := Fingerprint{}
	if err := f.parse("o", string(out)); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(f.Lists["o/objects"], ",")
	if got != "b1/d/o 47,b1/top 7" && got != "b1/top 7,b1/d/o 47" || f.Sections["o/bucket:b1"] != "present" {
		t.Fatalf("fingerprint %+v from:\n%s", f, out)
	}
	if _, ok := f.Sections["o/bucket:.system"]; ok {
		t.Fatal(".system is not a bucket of the app")
	}
}

// Lists only grow: a lost or resized object, or a repository gone, differs; new entries and churn paths do not.
func TestDifferencesListsMayGrowButNotLose(t *testing.T) {
	ref := Fingerprint{Sections: map[string]string{"o/bucket:b1": "present"}, Counts: map[string]int64{},
		Lists: map[string][]string{"o/objects": {"b1/a 5", "b1/tmp/x 1"}}}
	live := Fingerprint{Sections: map[string]string{"o/bucket:b1": "present", "o/bucket:b2": "present"}, Counts: map[string]int64{},
		Lists: map[string][]string{"o/objects": {"b1/a 6", "b1/new 1"}}}
	stores := []apppack.Store{{Name: "o", ChurnPaths: []string{"b1/tmp/*"}}}
	diff := ref.Differences(live, stores)
	if len(diff) != 1 || !strings.Contains(diff[0], "o/objects lost 1 of 2 entries: b1/a 5") {
		t.Fatalf("differences = %v", diff)
	}
}

// A postgres row count is a note unless the pack lists the table in gate_tables: the running app deletes rows of
// sessions, logs and job state by itself, so a raw count cannot gate a claim.
func TestPostgresCountsGateOnlyListedTables(t *testing.T) {
	ref := Fingerprint{Sections: map[string]string{}, Counts: map[string]int64{"pg:public.sessions": 9, "pg:public.projects": 3}}
	live := Fingerprint{Sections: map[string]string{}, Counts: map[string]int64{"pg:public.sessions": 2, "pg:public.projects": 2}}
	stores := []apppack.Store{{Name: "pg", Driver: "postgres", GateTables: []string{"public.projects"}}}
	diff := ref.Differences(live, stores)
	if len(diff) != 1 || !strings.Contains(diff[0], "public.projects lost rows") {
		t.Fatalf("differences = %v", diff)
	}
	if d := ref.Differences(live, []apppack.Store{{Name: "pg", Driver: "postgres"}}); len(d) != 0 {
		t.Fatalf("an unlisted table gated: %v", d)
	}
}

// Redis: the persistent-key count is a note; the content of the pack's checksum keys is compared when the key
// exists on both sides (an expired cache key is not a difference).
func TestRedisKeysCompareContentWhenPresentOnBothSides(t *testing.T) {
	ref := Fingerprint{Sections: map[string]string{"r/config": "c"}, Counts: map[string]int64{}, Notes: map[string]int64{"r:persistent_keys": 630},
		Keys: map[string]string{"r/cache:branch_names:1:set": "aaa", "r/cache:branch_names:2:set": "bbb"}}
	live := Fingerprint{Sections: map[string]string{"r/config": "c"}, Counts: map[string]int64{}, Notes: map[string]int64{"r:persistent_keys": 4},
		Keys: map[string]string{"r/cache:branch_names:1:set": "zzz"}}
	diff := ref.Differences(live, nil)
	if len(diff) != 1 || !strings.Contains(diff[0], "branch_names:1:set has other content") {
		t.Fatalf("differences = %v", diff)
	}
}

func TestRedisFingerprintScriptLinesParse(t *testing.T) {
	f := Fingerprint{}
	out := "S config abc\nN persistent_keys|630\nK cache:a b:set 0123456789abcdef\n"
	if err := f.parse("r", out); err != nil {
		t.Fatal(err)
	}
	if f.Notes["r:persistent_keys"] != 630 || f.Keys["r/cache:a b:set"] != "0123456789abcdef" || len(f.Counts) != 0 {
		t.Fatalf("parsed %+v", f)
	}
}

// The redis cache sets the pack lists are rewritten by the app itself (a branch cache gains the branches a probe
// creates): the reference's members must all still be there, extra members are the app's own writes. A stale
// default branch (the fault: "main" replaced by "master") loses a member and is a difference.
func TestRedisSetKeysMayGainMembersButNotLose(t *testing.T) {
	key := "r/cache:gitlab:branch_names:sdoprobe-writer/p:6:set"
	ref := Fingerprint{Sections: map[string]string{}, Counts: map[string]int64{}, Keys: map[string]string{key: "h-main"},
		Sets: map[string][]string{key: {"main"}}}
	grown := Fingerprint{Sections: map[string]string{}, Counts: map[string]int64{}, Keys: map[string]string{key: "h-main-probe"},
		Sets: map[string][]string{key: {"main", "sdo-probe-17"}}}
	if d := ref.Differences(grown, nil); len(d) != 0 {
		t.Fatalf("a set that gained a member differs: %v", d)
	}
	stale := Fingerprint{Sections: map[string]string{}, Counts: map[string]int64{}, Keys: map[string]string{key: "h-master"},
		Sets: map[string][]string{key: {"master"}}}
	d := ref.Differences(stale, nil)
	if len(d) != 1 || !strings.Contains(d[0], "branch_names:sdoprobe-writer/p:6:set") || !strings.Contains(d[0], "lost") || !strings.Contains(d[0], "main") {
		t.Fatalf("a stale default branch is not named: %v", d)
	}
	// a golden copy recorded before members were kept still compares by content
	old := Fingerprint{Sections: map[string]string{}, Counts: map[string]int64{}, Keys: map[string]string{key: "h-main"}}
	if d := old.Differences(grown, nil); len(d) != 1 || !strings.Contains(d[0], "has other content") {
		t.Fatalf("a reference without members must compare content: %v", d)
	}
}

func TestRedisSetMembersParse(t *testing.T) {
	f := Fingerprint{}
	out := "S config abc\nK cache:a:set 0123456789abcdef\nE\tcache:a:set\tmain\nE\tcache:a:set\tfeature x\n"
	if err := f.parse("r", out); err != nil {
		t.Fatal(err)
	}
	got := f.Sets["r/cache:a:set"]
	if len(got) != 2 || got[0] != "main" || got[1] != "feature x" {
		t.Fatalf("members = %q", got)
	}
}

// A set listed only up to the script's limit is cut off: its members are not compared one by one.
func TestRedisSetAtTheMemberLimitComparesContent(t *testing.T) {
	key := "r/cache:big:set"
	var members []string
	for i := 0; i < setMemberLimit; i++ {
		members = append(members, "m"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	ref := Fingerprint{Keys: map[string]string{key: "a"}, Sets: map[string][]string{key: members}}
	live := Fingerprint{Keys: map[string]string{key: "b"}, Sets: map[string][]string{key: members[1:]}}
	if d := ref.Differences(live, nil); len(d) != 1 || !strings.Contains(d[0], "has other content") {
		t.Fatalf("differences = %v", d)
	}
}

// A reset's own check right after the restore can race an app that is still settling (the pool lane pc5 read the
// schema before a change that lands minutes after a start): it looks again for a bounded window, and a difference
// that stays is reported with the last reading.
func TestResetVerifyWaitsForStoresToSettle(t *testing.T) {
	stores := []apppack.Store{{Name: "pg", Driver: "postgres", Pod: "pg-0", Database: "d"}}
	golden := fp(map[string]string{"pg/columns": "settled"}, map[string]int64{})
	var reads int
	e := fakeEnv(func([]string) ([]byte, error) {
		reads++
		if reads < 3 {
			return []byte("S columns early\n"), nil
		}
		return []byte("S columns settled\n"), nil
	})
	if err := verifyStoresSettled(context.Background(), e, stores, &golden, time.Second, time.Millisecond); err != nil {
		t.Fatalf("a store that settled within the window failed: %v", err)
	}
	if reads != 3 {
		t.Fatalf("reads = %d, want 3", reads)
	}
	reads = 0
	e = fakeEnv(func([]string) ([]byte, error) { reads++; return []byte("S columns other\n"), nil })
	err := verifyStoresSettled(context.Background(), e, stores, &golden, 30*time.Millisecond, 10*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "pg/columns differs") {
		t.Fatalf("a difference that stays = %v", err)
	}
	if reads < 2 {
		t.Fatalf("a difference was reported after %d read(s), want a bounded look again", reads)
	}
}

// A copy with no recorded fingerprint cannot settle: it is refused at once.
func TestResetVerifyDoesNotWaitWithoutAFingerprint(t *testing.T) {
	e := fakeEnv(func([]string) ([]byte, error) { t.Fatal("must not read the stores"); return nil, nil })
	err := verifyStoresSettled(context.Background(), e, []apppack.Store{{Name: "pg", Driver: "postgres"}}, nil, time.Hour, time.Hour)
	if err == nil || !strings.Contains(err.Error(), "no fingerprint") {
		t.Fatalf("err = %v", err)
	}
}

// The redis script lists the members of the checksum keys that are sets, one `E` line each, next to the key's hash.
func TestRedisScriptListsSetMembers(t *testing.T) {
	dir := t.TempDir()
	cli := `#!/bin/sh
case "$1" in
  --scan) case "$*" in *--pattern*) echo "cache:b:1:set";; *) echo "cache:b:1:set"; echo "other";; esac;;
  CONFIG) echo "$3"; echo v;;
  TYPE) echo set;;
  SMEMBERS) printf 'main\nfeature x\n';;
  "") while read -r l; do echo -1; done;;
  *) echo "unexpected: $*" >&2; exit 1;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "redis-cli"), []byte(cli), 0o755); err != nil {
		t.Fatal(err)
	}
	script, args, err := fingerprintScript(apppack.Store{Name: "r", Driver: "redis", ChecksumKeys: []string{"cache:b:*:set"}})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	f := Fingerprint{}
	if err := f.parse("r", string(out)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := f.Sets["r/cache:b:1:set"]
	if len(got) != 2 || got[0] != "feature x" || got[1] != "main" || f.Keys["r/cache:b:1:set"] == "" {
		t.Fatalf("sets = %q keys = %v\n%s", got, f.Keys, out)
	}
}

// SDO's own write probe creates, reads and deletes branches of its probe project (sdoprobe-writer/...), so the cache
// set the app keeps for that project gains and loses members by itself: no reference of it is stable. The pack lists
// such keys in ignore_keys and the script leaves them out, however a checksum_keys pattern matches them, while the
// sets of the seeded projects (where a fault's leftovers show) are still listed.
func TestRedisScriptLeavesIgnoredKeysOut(t *testing.T) {
	dir := t.TempDir()
	cli := `#!/bin/sh
case "$1" in
  --scan) case "$*" in *--pattern*) echo "cache:b:sdoprobe-writer/sdoprobe-writer-project:6:set"; echo "cache:b:root/fuzz-1:1:set"; echo "cache:b:root/fuzz-2:2:set";; *) echo "other";; esac;;
  CONFIG) echo "$3"; echo v;;
  TYPE) echo set;;
  SMEMBERS) printf 'main\n';;
  "") while read -r l; do echo -1; done;;
  *) echo "unexpected: $*" >&2; exit 1;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "redis-cli"), []byte(cli), 0o755); err != nil {
		t.Fatal(err)
	}
	script, args, err := fingerprintScript(apppack.Store{Name: "r", Driver: "redis", ChecksumKeys: []string{"cache:b:*:set"},
		IgnoreKeys: []string{"cache:b:sdoprobe-*:set"}})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	f := Fingerprint{}
	if err := f.parse("r", string(out)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(f.Keys) != 2 || f.Keys["r/cache:b:root/fuzz-1:1:set"] == "" || f.Keys["r/cache:b:root/fuzz-2:2:set"] == "" {
		t.Fatalf("keys = %v\n%s", f.Keys, out)
	}
	for k := range f.Keys {
		if strings.Contains(k, "sdoprobe") {
			t.Fatalf("a probe key is fingerprinted: %v", f.Keys)
		}
	}
	for k := range f.Sets {
		if strings.Contains(k, "sdoprobe") {
			t.Fatalf("a probe key's members are listed: %v", f.Sets)
		}
	}
}

// What the exclusion is for, end to end: the probe's key is gone or has other members at the claim, the seeded
// project's set kept `main` and the fingerprint passes; `main` replaced by `master` in a seeded set still fails.
func TestIgnoredProbeKeyDoesNotHideAFaultsLeftovers(t *testing.T) {
	ref := Fingerprint{}
	live := Fingerprint{}
	if err := ref.parse("r", "S config c\nK cache:b:root/fuzz-2:2:set 0d6e\nE\tcache:b:root/fuzz-2:2:set\tmain\n"); err != nil {
		t.Fatal(err)
	}
	if err := live.parse("r", "S config c\nK cache:b:root/fuzz-2:2:set 0d6e\nE\tcache:b:root/fuzz-2:2:set\tmain\n"); err != nil {
		t.Fatal(err)
	}
	if d := ref.Differences(live, nil); len(d) != 0 {
		t.Fatalf("a clean seeded set differs: %v", d)
	}
	if err := live.parse("r", "K cache:b:root/fuzz-2:2:set 9999\nE\tcache:b:root/fuzz-2:2:set\tmaster\n"); err != nil {
		t.Fatal(err)
	}
	live.Sets["r/cache:b:root/fuzz-2:2:set"] = []string{"master"}
	if d := ref.Differences(live, nil); len(d) != 1 || !strings.Contains(d[0], "lost members main") {
		t.Fatalf("a fault's leftover is not found: %v", d)
	}
}

// GitLab's partition manager creates, detaches and drops date-suffixed tables in gitlab_partitions_dynamic on its
// own schedule (a table detached when the calendar day passes a retention limit is no longer a partition child and
// shows in columns, indexes, constraints and the row counts): a lane fingerprinted before a day boundary differs from
// itself after it. A pack names such schemas in ignore_schemas and every section that lists relations leaves them out.
func TestPostgresScriptLeavesIgnoredSchemasOut(t *testing.T) {
	script, args, err := fingerprintScript(apppack.Store{Name: "pg", Driver: "postgres", Database: "d", User: "u",
		IgnoreSchemas: []string{"gitlab_partitions_dynamic", "other"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 4 || args[3] != "gitlab_partitions_dynamic,other" {
		t.Fatalf("args = %q", args)
	}
	for _, section := range []string{"columns", "indexes", "constraints", "triggers", "grants"} {
		start := strings.Index(script, "sec "+section+" <<'SQL'")
		if start < 0 {
			t.Fatalf("no section %s", section)
		}
		end := start + strings.Index(script[start:], "\nSQL\n")
		if !strings.Contains(script[start:end], ":'ign'") {
			t.Errorf("section %s does not leave the ignored schemas out:\n%s", section, script[start:end])
		}
	}
	counts := script[strings.Index(script, "sed 's/^/C /'")-1200 : strings.Index(script, "sed 's/^/C /'")]
	if !strings.Contains(counts, ":'ign'") {
		t.Errorf("row counts do not leave the ignored schemas out:\n%s", counts)
	}
	if out, err := exec.Command("sh", "-n", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

// The ignored schemas reach psql as a variable of the script's session.
func TestPostgresScriptPassesIgnoredSchemasToPsql(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "args.log")
	psql := "#!/bin/sh\necho \"$*\" >> " + log + "\ncat >/dev/null\ncase \"$*\" in *to_regclass*) echo t;; *-c*) echo h;; *) echo row;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "psql"), []byte(psql), 0o755); err != nil {
		t.Fatal(err)
	}
	script, args, _ := fingerprintScript(apppack.Store{Name: "pg", Driver: "postgres", Database: "d", User: "u", IgnoreSchemas: []string{"gitlab_partitions_dynamic"}})
	cmd := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "ign=gitlab_partitions_dynamic") {
		t.Fatalf("psql never got the ignored schemas:\n%s", b)
	}
}
