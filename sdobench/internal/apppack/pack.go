// Package apppack loads an app pack (see docs/app-packs.md): how to deploy one
// app into a namespace and where its users enter. It runs the pack's up and
// down scripts and finds the base URL of its entry Service.
package apppack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/churn"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
)

var nameRE = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)

// ScriptTimeout bounds one up or down script.
var ScriptTimeout = 15 * time.Minute

// Entry is the Service users reach.
type Entry struct {
	Service string `json:"service"`
	Port    int    `json:"port"`
}

type manifest struct {
	Name     string         `json:"name"`
	Up       string         `json:"up"`
	Down     string         `json:"down"`
	Images   string         `json:"images"`
	Seed     string         `json:"seed"`
	Entry    Entry          `json:"entry"`
	Journeys string         `json:"journeys"`
	Defaults map[string]any `json:"defaults"`
	Volatile []string       `json:"volatile"`
	Stores   []Store        `json:"stores"`
	Churn    churn.Policy   `json:"churn"`
}

// Store is a data store of the app that sdobench can snapshot once (the golden
// copy, taken on a fresh, warmed-up deploy) and restore in place instead of
// redeploying the app (docs/app-packs.md, "Stores"). Driver says how.
type Store struct {
	Name      string `json:"name"`      // a label (default the pod)
	Driver    string `json:"driver"`    // postgres, mysql, mongo, redis
	Pod       string `json:"pod"`       // the pod that runs it: a name (a StatefulSet's pod) or "deploy/x"
	Container string `json:"container"` // default: the pod's first container
	Database  string `json:"database"`  // postgres, mysql: the database to restore; mongo: one database (default all)
	User      string `json:"user"`      // postgres, mysql: the user to dump and restore as
	// PasswordEnv names an environment variable of the container that holds
	// the password (mysql, redis); the value never leaves the pod.
	PasswordEnv string `json:"password_env"`
	// Dir is where the golden copy is kept inside the container (default
	// /tmp; put it on the store's volume to survive a pod restart).
	Dir string `json:"dir"`
	// Restart lists workloads ("deploy/x") to restart after a restore, for
	// clients that cache what they read from the store.
	Restart []string `json:"restart"`
	// Checksum lists tables (postgres) whose full content is part of the
	// store's fingerprint: seeded reference data that nothing writes while the
	// app is healthy.
	Checksum []string `json:"checksum"`
	// ChurnTables lists tables (shell-style patterns, "schema.table") whose row
	// count the app changes by itself, left out of the fingerprint's row-count
	// check, which fails when a table has fewer rows than the reference.
	ChurnTables []string `json:"churn_tables"`
	// GateTables lists the tables (postgres, "schema.table" patterns) whose row count must not shrink below the
	// reference. Every other table's count is a note: the running app deletes rows by itself (sessions, logs, job
	// state), so a raw count cannot gate. List tables of seeded data nothing deletes.
	GateTables []string `json:"gate_tables"`
	// IgnoreSchemas lists postgres schemas whose relations are left out of the fingerprint's columns, indexes,
	// constraints, triggers, grants and row counts: schemas an app's own maintenance fills and empties on a schedule
	// (GitLab's partition manager creates and detaches date-suffixed tables in gitlab_partitions_dynamic), so a lane
	// fingerprinted before a day boundary would differ from itself after it.
	IgnoreSchemas []string `json:"ignore_schemas"`
	// ChecksumKeys lists key patterns (redis) whose content is compared: a key present in both the reference and
	// the live store must have the same content. A key that is gone (expired) is not a difference.
	ChecksumKeys []string `json:"checksum_keys"`
	// IgnoreKeys lists key patterns (redis) that are never fingerprinted, whatever a checksum_keys pattern matches:
	// keys the app's caches keep for traffic that is not the app's data, such as the projects an operator's write
	// probe creates, reads and deletes branches in. A fault leaves its mark in the seeded data, not in a probe's
	// scratch, and such a key has no stable reference (the probe's branch exists at one snapshot and not the next).
	IgnoreKeys []string `json:"ignore_keys"`
	// ChurnPaths lists repositories (gitaly) and objects (objectstore) the app removes or rewrites by itself, as
	// path prefixes ending in "*" or exact paths, left out of the fingerprint's lists.
	ChurnPaths []string `json:"churn_paths"`
	// Root is where gitaly keeps its repositories (default /home/git/repositories) and the filer URL of an
	// objectstore (default http://localhost:8888).
	Root string `json:"root"`
}

// Drivers are the store drivers sdobench knows. The first four have a golden copy that is taken and restored
// (run/stores.go); "gitaly" (git repositories) and "objectstore" (a SeaweedFS filer) are only fingerprinted: their
// data lives on volumes the app reset copies, and the fingerprint proves what it copied.
var Drivers = []string{"postgres", "mysql", "mongo", "redis", "gitaly", "objectstore"}

// Copyable reports whether the store has a golden copy taken and restored by its driver.
func (s Store) Copyable() bool { return s.Driver != "gitaly" && s.Driver != "objectstore" }

// CopyableStores are the stores with a golden copy.
func CopyableStores(stores []Store) []Store {
	var out []Store
	for _, st := range stores {
		if st.Copyable() {
			out = append(out, st)
		}
	}
	return out
}

// Pack is a loaded, validated app pack. Paths are absolute.
type Pack struct {
	Dir          string
	Name         string
	Up           string // script path
	Down         string // script path
	Images       string // optional script: build or pull the images and load them into the cluster
	Seed         string // optional script: re-establish the app's seeded data on a running copy (idempotent)
	Entry        Entry
	JourneysPath string
	// Defaults are flag defaults for this app ("min-window": "30s",
	// "lane-pods": 14): a flag given on the command line wins.
	Defaults map[string]string
	// Volatile lists objects ("kind/name", globs allowed: "job/*-migrations-*")
	// the app creates or changes by itself; reuse leaves them out when it
	// compares the namespace with its baseline.
	Volatile []string
	// Stores are the app's data stores sdobench may snapshot and restore.
	Stores []Store
	// Churn says which workloads background churn leaves out or may touch
	// although they hold data (app.yaml `churn: {exclude: [...], stateful: [...]}`).
	Churn churn.Policy
}

// Load reads app.yaml (or app.json) from dir and checks that the files it names exist.
func Load(dir string) (*Pack, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	file := ""
	for _, n := range []string{"app.yaml", "app.yml", "app.json"} {
		if _, err := os.Stat(filepath.Join(abs, n)); err == nil {
			file = filepath.Join(abs, n)
			break
		}
	}
	if file == "" {
		return nil, fmt.Errorf("pack %s: no app.yaml or app.json", dir)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := Decode(data, &m); err != nil {
		return nil, fmt.Errorf("pack %s: %w", file, err)
	}
	bad := func(format string, args ...any) (*Pack, error) {
		return nil, fmt.Errorf("pack %s: %s", file, fmt.Sprintf(format, args...))
	}
	if !nameRE.MatchString(m.Name) {
		return bad("name %q must be lowercase letters, digits and '-' (at most 40): it prefixes namespace names", m.Name)
	}
	if m.Entry.Service == "" || m.Entry.Port <= 0 || m.Entry.Port > 65535 {
		return bad("entry.service and entry.port (1..65535) are required")
	}
	resolve := func(what, rel string, required bool) (string, error) {
		if rel == "" {
			if required {
				return "", fmt.Errorf("%s is required", what)
			}
			return "", nil
		}
		p := rel
		if !filepath.IsAbs(p) {
			p = filepath.Join(abs, rel)
		}
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			return "", fmt.Errorf("%s: %s is not a file", what, rel)
		}
		return p, nil
	}
	p := &Pack{Dir: abs, Name: m.Name, Entry: m.Entry, Volatile: m.Volatile, Stores: m.Stores, Churn: m.Churn, Defaults: map[string]string{}}
	if err := m.Churn.Validate(); err != nil {
		return bad("%v", err)
	}
	for k, v := range m.Defaults {
		switch x := v.(type) {
		case string:
			p.Defaults[k] = x
		case float64:
			p.Defaults[k] = strconv.FormatFloat(x, 'f', -1, 64)
		case bool:
			p.Defaults[k] = strconv.FormatBool(x)
		default:
			return bad("defaults.%s: want a string, number or boolean", k)
		}
	}
	for _, v := range p.Volatile {
		if _, err := path.Match(v, ""); err != nil || !strings.Contains(v, "/") {
			return bad("volatile %q: want kind/name (globs allowed)", v)
		}
	}
	for i := range p.Stores {
		st := &p.Stores[i]
		if !slices.Contains(Drivers, st.Driver) {
			return bad("stores[%d].driver %q: want one of %s", i, st.Driver, strings.Join(Drivers, ", "))
		}
		if st.Pod == "" {
			return bad("stores[%d].pod is required", i)
		}
		if (st.Driver == "postgres" || st.Driver == "mysql") && st.Database == "" {
			return bad("stores[%d].database is required for %s", i, st.Driver)
		}
		if len(st.IgnoreKeys) > 0 && (st.Driver != "redis" || len(st.ChecksumKeys) == 0) {
			return bad("stores[%d].ignore_keys needs a redis store with checksum_keys", i)
		}
		for _, k := range st.IgnoreKeys {
			if k == "" || strings.ContainsAny(k, " \t\n") {
				return bad("stores[%d].ignore_keys %q: want a key pattern without spaces", i, k)
			}
		}
		if st.Name == "" {
			st.Name = st.Pod
		}
		if st.Dir == "" {
			st.Dir = "/tmp"
		}
	}
	if p.Up, err = resolve("up", m.Up, true); err != nil {
		return bad("%v", err)
	}
	if p.Down, err = resolve("down", m.Down, true); err != nil {
		return bad("%v", err)
	}
	if p.Images, err = resolve("images", m.Images, false); err != nil {
		return bad("%v", err)
	}
	if p.Seed, err = resolve("seed", m.Seed, false); err != nil {
		return bad("%v", err)
	}
	for _, s := range []string{p.Up, p.Down, p.Images, p.Seed} {
		if s == "" {
			continue
		}
		if st, _ := os.Stat(s); st.Mode()&0o111 == 0 {
			return bad("%s is not executable", s)
		}
	}
	jr := m.Journeys
	if jr == "" {
		for _, n := range []string{"journeys.yaml", "journeys.yml", "journeys.json"} {
			if _, err := os.Stat(filepath.Join(abs, n)); err == nil {
				jr = n
				break
			}
		}
	}
	if p.JourneysPath, err = resolve("journeys", jr, true); err != nil {
		return bad("%v", err)
	}
	return p, nil
}

// Deploy runs the up script for e.Namespace and streams its output to out.
func (p *Pack) Deploy(ctx context.Context, e env.Env, out io.Writer) error {
	return p.script(ctx, e, p.Up, out)
}

// Remove runs the down script for e.Namespace.
func (p *Pack) Remove(ctx context.Context, e env.Env, out io.Writer) error {
	return p.script(ctx, e, p.Down, out)
}

// PrepareImages runs the optional images script (nothing when the pack has none).
func (p *Pack) PrepareImages(ctx context.Context, e env.Env, out io.Writer) error {
	if p.Images == "" {
		return nil
	}
	return p.script(ctx, e, p.Images, out)
}

// Reseed runs the optional seed script: it brings the seeded data of a running copy back (an operator that
// re-deploys the app restarts it, and stores that keep their data in memory come back empty). Nothing when
// the pack has none. The script is idempotent: it returns at once when the data is already there.
func (p *Pack) Reseed(ctx context.Context, e env.Env, out io.Writer) error {
	if p.Seed == "" {
		return nil
	}
	return p.script(ctx, e, p.Seed, out)
}

// script is the one place that runs a command outside Env: pack scripts need
// the pack directory, extra variables and streamed output.
var script = func(ctx context.Context, dir string, environ []string, path string, out io.Writer) error {
	cmd := exec.CommandContext(ctx, path)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), environ...)
	cmd.Stdout, cmd.Stderr = out, out
	env.KillGroup(cmd) // a timed-out script takes its kubectl and helm children with it
	return cmd.Run()
}

func (p *Pack) script(ctx context.Context, e env.Env, path string, out io.Writer) error {
	e = e.WithDefaults()
	if out == nil {
		out = io.Discard
	}
	ctx, cancel := context.WithTimeout(ctx, ScriptTimeout)
	defer cancel()
	work := WorkDir(e)
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	vars := []string{"NAMESPACE=" + e.Namespace, "KUBE_CONTEXT=" + e.KubeContext, "KIND_CLUSTER=" + e.KindCluster,
		"WORK_DIR=" + work, fmt.Sprintf("SDOBENCH_TIME_SCALE=%g", max(e.TimeScale, 1))}
	if e.EntryHost != "" { // the lane's entry address and provider reach the pack's scripts (up.sh builds the entry URL)
		vars = append(vars, "SDOBENCH_ENTRY_HOST="+e.EntryHost)
	}
	if e.LaneProvider != "" {
		vars = append(vars, "SDOBENCH_LANE_PROVIDER="+e.LaneProvider)
	}
	err := script(ctx, p.Dir, vars, path, out)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%s (namespace %s): %w after %s", filepath.Base(path), e.Namespace, ctx.Err(), ScriptTimeout)
		}
		return fmt.Errorf("%s (namespace %s): %w", filepath.Base(path), e.Namespace, err)
	}
	return nil
}

// WorkDir is the lane's own scratch directory for pack scripts,
// <StateDir>/work/<context>_<namespace> (WORK_DIR): two copies of an app with
// the same namespace on two clusters never share a build directory.
func WorkDir(e env.Env) string {
	e = e.WithDefaults()
	return filepath.Join(e.StateDir, "work", k8sfault.Sanitize(e.KubeContext+"_"+e.Namespace))
}

// BaseURL returns http://<entry host>:<nodePort of the entry Service>.
func (p *Pack) BaseURL(ctx context.Context, e env.Env) (string, error) {
	e = e.WithDefaults()
	out, err := e.Kubectl(ctx, "get", "service", p.Entry.Service, "-o", "json")
	if err != nil {
		return "", err
	}
	var svc struct {
		Spec struct {
			Type  string `json:"type"`
			Ports []struct {
				Port     int `json:"port"`
				NodePort int `json:"nodePort"`
			} `json:"ports"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &svc); err != nil {
		return "", fmt.Errorf("service %s: %w", p.Entry.Service, err)
	}
	if svc.Spec.Type != "NodePort" && svc.Spec.Type != "LoadBalancer" {
		return "", fmt.Errorf("service %s in %s is type %q; up must make it NodePort", p.Entry.Service, e.Namespace, svc.Spec.Type)
	}
	port := 0
	for _, sp := range svc.Spec.Ports {
		if sp.Port == p.Entry.Port {
			port = sp.NodePort
		}
	}
	if port == 0 {
		return "", fmt.Errorf("service %s in %s has no nodePort for port %d", p.Entry.Service, e.Namespace, p.Entry.Port)
	}
	ip, err := NodeIP(ctx, e)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("http://%s:%d", ip, port), nil
}

// NodeIP returns the address the entry NodePort is reached on: the lane's entry host (SDOBENCH_ENTRY_HOST) when
// set, else the IPv4 address of the kind control-plane container.
func NodeIP(ctx context.Context, e env.Env) (string, error) {
	e = e.WithDefaults()
	if e.EntryHost != "" {
		return e.EntryHost, nil
	}
	node := e.KindCluster + "-control-plane"
	out, err := e.Exec(ctx, "docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}", node)
	if err != nil {
		return "", err
	}
	for _, f := range strings.Fields(string(out)) {
		if strings.Contains(f, ".") {
			return f, nil
		}
	}
	return "", fmt.Errorf("container %s has no IPv4 address", node)
}

// IsVolatile reports whether the object kind/name (kind in lower case, as
// "configmap") is one the pack declares volatile.
func (p *Pack) IsVolatile(kind, name string) bool {
	if p == nil {
		return false
	}
	obj := strings.ToLower(kind) + "/" + name
	for _, v := range p.Volatile {
		if ok, _ := path.Match(v, obj); ok {
			return true
		}
	}
	return false
}
