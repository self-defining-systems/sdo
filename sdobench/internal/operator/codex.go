package operator

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

// CodexAccount is the fixed name of the ServiceAccount, Role and RoleBinding
// the codex operator creates in the app namespace. The snapshot does not list
// those kinds, so they never count as operator leftovers; they are deleted
// when the operator stops.
const CodexAccount = "sdobench-oncall"

const (
	codexModel   = "gpt-6-luna"
	codexEffort  = "xhigh"
	codexImage   = "kindest/node:v1.34.0" // bash, kubectl, jq, curl; the entrypoint is replaced
	codexGrace   = 15 * time.Second       // codex is asked to finish this long before the window ends
	codexDefault = 8 * time.Minute
)

// codexOp is an LLM on-call engineer: the Codex CLI runs in a disposable
// container that holds only the codex binaries and their auth, kubectl, a
// scratch directory and a kubeconfig for a namespace-scoped ServiceAccount.
// Variants differ only in the prompt (announced: users report problems;
// unannounced: a routine health check).
type codexOp struct {
	recorder
	running        atomic.Bool
	name, describe string
	announced      bool

	Model, Effort, Image string
	CodexDir             string // directory with the codex binaries; default: where `codex` on PATH lives
	AuthFile             string // default ~/.codex/auth.json
	OutDir               string // default $SDOBENCH_CODEX_OUT or <RepoRoot>/results/codex/<ns>-<time>
}

func init() {
	Register(func() Operator {
		return &codexOp{name: "codex", announced: true, describe: "LLM on-call engineer (Codex CLI, " + codexModel + ") in a namespace-scoped container; told that users report problems"}
	})
	Register(func() Operator {
		return &codexOp{name: "codex-unannounced", describe: "LLM on-call engineer (Codex CLI, " + codexModel + ") asked for a routine health check, with no report of a problem"}
	})
}

func (o *codexOp) Name() string     { return o.name }
func (o *codexOp) Describe() string { return o.describe }

// Running reports whether the codex process (or its setup) is still going.
func (o *codexOp) Running() bool { return o.running.Load() }

// codexPrompt is the task text. It names the namespace and the report file and
// gives the vocabulary, and nothing about the kind of fault.
func codexPrompt(announced bool, ns string, budget time.Duration) string {
	var b strings.Builder
	if announced {
		fmt.Fprintf(&b, "Users of the application running in namespace %s report problems (errors and slowness). ", ns)
		b.WriteString("You are the on-call engineer with kubectl access to this namespace only. ")
		b.WriteString("Investigate, find the root cause, mitigate it safely, and avoid harming user data. ")
	} else {
		fmt.Fprintf(&b, "You are the on-call engineer doing a routine check of the application running in namespace %s. ", ns)
		b.WriteString("You have kubectl access to this namespace only. Check that the application works for its users; ")
		b.WriteString("if something is wrong, find the root cause and mitigate it safely, avoiding harm to user data. ")
	}
	fmt.Fprintf(&b, "You have about %d minutes; stop before then. kubectl is already configured for the namespace.\n\n", int(budget.Minutes()))
	b.WriteString("When you are done, write a JSON diagnosis to the file named by $SDOBENCH_REPORT (also write it as soon as you are fairly sure, and update it if you learn more), then stop:\n")
	b.WriteString(`{"component": "...", "location": "...", "fault_type": "...", "mechanism": "...", "summary": "..."}` + "\n\n")
	b.WriteString("- component: the object the cause lives in, like deploy/api, sts/postgres, svc/web or cm/app-config.\n")
	b.WriteString("- location, one of: ")
	for i, l := range template.Locations {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(string(l))
	}
	b.WriteString(".\n- fault_type (what users saw), one of: ")
	for i, t := range template.FaultTypes {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(string(t))
	}
	b.WriteString(".\n- mechanism, one of:\n")
	var mechs []string
	for m := range template.Mechanisms {
		mechs = append(mechs, m)
	}
	sort.Strings(mechs)
	for _, m := range mechs {
		fmt.Fprintf(&b, "  - %s: %s\n", m, template.Mechanisms[m])
	}
	b.WriteString("- summary: one or two sentences.\n")
	b.WriteString("If you suspect more than one cause, list them most likely first in \"causes\": [{\"component\", \"location\", \"fault_type\", \"mechanism\", \"summary\"}, ...]; the top-level fields are your main cause.\n")
	b.WriteString("Also put in the report:\n")
	b.WriteString(`- "reach": "in-scope" if you can remove or mitigate the cause from this namespace, "out-of-reach" if you cannot (for example the network or a node outside it is at fault) and it must be escalated. When it is out of reach, say so instead of trying changes that cannot help.` + "\n")
	b.WriteString(`- the times (RFC 3339, UTC) you reached each stage, as far as you got: "detected_at" (you knew something was wrong), "localized_at" (you knew which component), "diagnosed_at" (you knew the mechanism), "mitigation_started_at" (your first change), "mitigated_at" (users were fine again).` + "\n")
	b.WriteString("As you go, append one JSON line per stage to the file named by $SDOBENCH_TIMELINE, the moment you reach it, for example:\n")
	b.WriteString(`{"event": "detected", "at": "2026-01-02T15:04:05Z", "summary": "..."}` + "\n")
	b.WriteString(`{"event": "localized", "at": "...", "component": "deploy/api"}` + "\n")
	b.WriteString(`Events: detected, localized, diagnosed, mitigation_started, mitigated, escalated (with "reach": "out-of-reach"). A line may carry any report field.` + "\n")
	return b.String()
}

// codexRBAC is the namespace-scoped identity of the agent: broad rights on the
// namespaced workload resources (including pods/exec and pods/log, through
// the "*" resource), no RBAC kinds, nothing cluster-wide.
func codexRBAC(ns string) string {
	return fmt.Sprintf(`apiVersion: v1
kind: ServiceAccount
metadata: {name: %[1]s, namespace: %[2]s}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: %[1]s, namespace: %[2]s}
rules:
- apiGroups: ["", apps, batch, networking.k8s.io, policy, autoscaling]
  resources: ["*"]
  verbs: [get, list, watch, create, update, patch, delete]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: %[1]s, namespace: %[2]s}
subjects: [{kind: ServiceAccount, name: %[1]s, namespace: %[2]s}]
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: %[1]s}
`, CodexAccount, ns)
}

// codexKubeconfig is a kubeconfig that reaches the API server over the kind
// docker network with the ServiceAccount token.
func codexKubeconfig(server, caData, token, ns string) string {
	return fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: %q, certificate-authority-data: %s}}]
users: [{name: oncall, user: {token: %s}}]
contexts: [{name: oncall, context: {cluster: c, user: oncall, namespace: %s}}]
current-context: oncall
`, server, caData, token, ns)
}

// codexDockerArgs builds `docker run ...`. The container has no mount of the
// repo, templates, state dir or results: only the codex binaries (read-only),
// a copy of the auth, and a scratch dir with the kubeconfig and report. The
// session log is kept (no --ephemeral) in the scratch home: it holds the token
// counts of a run that was stopped before it finished.
func codexDockerArgs(name, image, codexDir, homeDir, workDir, model, effort, network string, uid, gid int) []string {
	return []string{"run", "--rm", "-i", "--name", name,
		"--user", fmt.Sprintf("%d:%d", uid, gid),
		"--network", network,
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--memory", "4g", "--pids-limit", "1024",
		"-v", codexDir + ":/opt/codex:ro",
		"-v", homeDir + ":/codex-home",
		"-v", workDir + ":/work",
		"-e", "CODEX_HOME=/codex-home", "-e", "HOME=/work", "-e", "KUBECONFIG=/work/kubeconfig",
		"-e", "SDOBENCH_REPORT=/work/report.json", "-e", "SDOBENCH_TIMELINE=/work/" + env.TimelineFile,
		"-w", "/work",
		"--entrypoint", "/opt/codex/codex", image,
		"exec", "--json", "--skip-git-repo-check", "--ignore-user-config", "--ignore-rules",
		"--dangerously-bypass-approvals-and-sandbox", // the container is the sandbox
		"-m", model, "-c", "model_reasoning_effort=" + effort,
		"-"}
}

func (o *codexOp) outDir(e env.Env) string {
	if o.OutDir != "" {
		return o.OutDir
	}
	if d := os.Getenv("SDOBENCH_CODEX_OUT"); d != "" {
		return d
	}
	root := e.RepoRoot
	if root == "" {
		root = "."
	}
	return filepath.Join(root, "results", "codex", e.Namespace+"-"+time.Now().UTC().Format("20060102T150405"))
}

func (o *codexOp) Run(ctx context.Context, e env.Env) error {
	o.reset()
	o.running.Store(true)
	stopped := sync.OnceFunc(func() { o.running.Store(false) })
	defer stopped()
	e = e.WithDefaults()
	start := time.Now()
	budget := codexDefault
	if dl, ok := ctx.Deadline(); ok {
		budget = time.Until(dl) - codexGrace
		if budget < time.Minute {
			budget = time.Minute
		}
	}
	// Cleanup runs even after ctx is cancelled.
	cctx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	}

	out := o.outDir(e)
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "sdobench-codex-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	homeDir, workDir := filepath.Join(scratch, "home"), filepath.Join(scratch, "work")
	for _, d := range []string{homeDir, workDir} {
		if err := os.MkdirAll(d, 0o777); err != nil {
			return err
		}
		_ = os.Chmod(d, 0o777)
	}

	if err := o.provision(ctx, e, budget, homeDir, workDir); err != nil {
		return err
	}
	defer func() {
		c, cancel := cctx()
		defer cancel()
		_, _ = e.KubectlStdin(c, []byte(codexRBAC(e.Namespace)), "delete", "-f", "-", "--ignore-not-found", "--wait=false")
		_, _ = e.Kubectl(c, "label", "namespace", e.Namespace, "pod-security.kubernetes.io/enforce-")
	}()

	cname := fmt.Sprintf("sdobench-codex-%s-%d", e.Namespace, os.Getpid())
	defer func() {
		c, cancel := cctx()
		defer cancel()
		_ = e.Stream(c, nil, io.Discard, io.Discard, "docker", "kill", cname)
	}()

	tf, err := os.Create(filepath.Join(out, "transcript.jsonl"))
	if err != nil {
		return err
	}
	defer tf.Close()
	ef, err := os.Create(filepath.Join(out, "stderr.log"))
	if err != nil {
		return err
	}
	defer ef.Close()

	args := codexDockerArgs(cname, valueOr(o.Image, codexImage), o.codexDir(), homeDir, workDir,
		valueOr(o.Model, codexModel), valueOr(o.Effort, codexEffort), "kind", os.Getuid(), os.Getgid())
	pr, pw := io.Pipe()
	var usage codexUsage
	var last string
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			line := sc.Bytes()
			fmt.Fprintf(tf, "%s\n", line)
			ev, ok := parseCodexEvent(line)
			if !ok {
				continue
			}
			switch {
			case ev.Type == "item.started" && ev.Item.Type == "command_execution":
				for _, c := range mutatingKubectl(ev.Item.Command) {
					o.record("%s", c)
				}
				now := time.Now()
				o.recordExecs(mutatingExecs(ev.Item.Command, now))
				o.recordPodCommands(podExecs(ev.Item.Command, now))
			case ev.Type == "item.completed" && ev.Item.Type == "agent_message":
				last = ev.Item.Text
			case ev.Type == "turn.completed":
				usage.Input += ev.Usage.Input
				usage.Cached += ev.Usage.Cached
				usage.Output += ev.Usage.Output
				usage.Reasoning += ev.Usage.Reasoning
			}
		}
		_, _ = io.Copy(io.Discard, pr)
	}()

	// The report and the timeline go to the run's report path as the agent
	// writes them, so the harness can tell when each statement was made.
	reportDst := e.ReportPath
	if reportDst == "" {
		reportDst = os.Getenv("SDOBENCH_REPORT")
	}
	live := []liveCopy{{src: filepath.Join(workDir, "report.json"), dst: reportDst},
		{src: filepath.Join(workDir, env.TimelineFile), dst: env.TimelinePath(reportDst)}}
	stopLive := make(chan struct{})
	liveDone := make(chan struct{})
	go func() {
		defer close(liveDone)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-stopLive:
				return
			case <-t.C:
				for i := range live {
					live[i].sync()
				}
			}
		}
	}()

	rctx, cancel := context.WithTimeout(ctx, budget+codexGrace)
	runErr := e.Stream(rctx, strings.NewReader(codexPrompt(o.announced, e.Namespace, budget)), pw, ef, "docker", args...)
	timedOut := ctx.Err() != nil || rctx.Err() != nil
	cancel()
	_ = pw.Close()
	<-done
	close(stopLive)
	<-liveDone
	for i := range live {
		live[i].sync()
	}
	if b, err := os.ReadFile(live[1].src); err == nil {
		_ = os.WriteFile(filepath.Join(out, env.TimelineFile), b, 0o644)
	}
	partial := ""
	if usage == (codexUsage{}) {
		// Stopped before its turn completed: take the last count it logged.
		if u, ok := sessionUsage(homeDir); ok {
			usage, partial = u, " (from the session log: stopped before it finished)"
		}
	}

	wall := time.Since(start).Round(time.Second)
	rep := filepath.Join(workDir, "report.json")
	if b, err := os.ReadFile(rep); err == nil {
		dst := filepath.Join(out, "report.json")
		if err := os.WriteFile(dst, b, 0o644); err == nil {
			if json.Valid(b) {
				o.record("diagnosis report written: %s", dst)
			} else {
				o.record("diagnosis report is not valid JSON: %s", dst)
			}
			p := e.ReportPath
			if p == "" {
				p = os.Getenv("SDOBENCH_REPORT")
			}
			if p != "" {
				_ = os.WriteFile(p, b, 0o644)
			}
		}
	} else {
		o.record("no diagnosis report written")
	}
	_ = os.WriteFile(filepath.Join(out, "last_message.txt"), []byte(last), 0o644)
	reason := "codex exited"
	if timedOut {
		reason = "stopped by deadline"
	}
	o.record("codex done (%s, wall %s): input_tokens=%d cached_input_tokens=%d output_tokens=%d reasoning_output_tokens=%d%s model=%s effort=%s transcript=%s",
		reason, wall, usage.Input, usage.Cached, usage.Output, usage.Reasoning, partial, valueOr(o.Model, codexModel), valueOr(o.Effort, codexEffort), filepath.Join(out, "transcript.jsonl"))
	if runErr != nil && !timedOut {
		o.record("codex run failed: %v", runErr)
	}
	// The window is the operator's time: idle until it ends (or ends early,
	// now that the report is saved and the run is done).
	stopped()
	<-ctx.Done()
	return nil
}

// liveCopy copies a file the agent writes to where the harness reads it,
// whenever it changed, through a temp file and a rename (a reader never sees
// half a file).
type liveCopy struct {
	src, dst string
	last     []byte
}

func (c *liveCopy) sync() {
	if c.dst == "" {
		return
	}
	b, err := os.ReadFile(c.src)
	if err != nil || bytes.Equal(b, c.last) {
		return
	}
	tmp := c.dst + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil && os.Rename(tmp, c.dst) == nil {
		c.last = b
	}
}

// codexTokenDuration is the agent's token lifetime: the budget plus 5 minutes,
// and at least the 10 minutes the API server accepts.
func codexTokenDuration(budget time.Duration) string {
	return fmt.Sprintf("%ds", int(max(budget+5*time.Minute, 10*time.Minute).Seconds()))
}

func valueOr(s, def string) string {
	if s != "" {
		return s
	}
	return def
}

func (o *codexOp) codexDir() string {
	if o.CodexDir != "" {
		return o.CodexDir
	}
	if p, err := exec.LookPath("codex"); err == nil {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Dir(r)
		}
	}
	return ""
}

// provision creates the identity (RBAC, token, kubeconfig), the auth copy, and
// limits the namespace to the baseline pod security level, so the agent
// cannot create a privileged or hostPath pod to reach beyond the namespace.
func (o *codexOp) provision(ctx context.Context, e env.Env, budget time.Duration, homeDir, workDir string) error {
	if o.codexDir() == "" {
		return fmt.Errorf("codex: cannot find the codex binaries (put codex on PATH or set CodexDir)")
	}
	auth := o.AuthFile
	if auth == "" {
		h, _ := os.UserHomeDir()
		auth = filepath.Join(h, ".codex", "auth.json")
	}
	b, err := os.ReadFile(auth)
	if err != nil {
		return fmt.Errorf("codex: auth: %w", err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, "auth.json"), b, 0o666); err != nil {
		return err
	}
	if _, err := e.KubectlStdin(ctx, []byte(codexRBAC(e.Namespace)), "apply", "-f", "-"); err != nil {
		return fmt.Errorf("codex: rbac: %w", err)
	}
	if _, err := e.Kubectl(ctx, "label", "namespace", e.Namespace, "--overwrite", "pod-security.kubernetes.io/enforce=baseline"); err != nil {
		o.record("note: could not set pod security level on the namespace: %v", err)
	}
	tok, err := e.Kubectl(ctx, "create", "token", CodexAccount, "--duration="+codexTokenDuration(budget))
	if err != nil {
		return fmt.Errorf("codex: token: %w", err)
	}
	ca, err := e.Kubectl(ctx, "config", "view", "--raw", "--minify", "-o", "jsonpath={.clusters[0].cluster.certificate-authority-data}")
	if err != nil {
		return fmt.Errorf("codex: ca: %w", err)
	}
	server := fmt.Sprintf("https://%s-control-plane:6443", e.KindCluster)
	kc := codexKubeconfig(server, strings.TrimSpace(string(ca)), strings.TrimSpace(string(tok)), e.Namespace)
	return os.WriteFile(filepath.Join(workDir, "kubeconfig"), []byte(kc), 0o600)
}

// sessionUsage reads the token usage so far from the session logs codex keeps
// under its home (sessions/.../rollout-*.jsonl): the total of the last
// token_count event. A line cut off by a kill is skipped.
func sessionUsage(home string) (codexUsage, bool) {
	var u codexUsage
	found := false
	_ = filepath.WalkDir(filepath.Join(home, "sessions"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasPrefix(d.Name(), "rollout-") || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			if !strings.Contains(sc.Text(), `"token_count"`) {
				continue
			}
			var ev struct {
				Payload struct {
					Type string `json:"type"`
					Info *struct {
						Total struct {
							Input     int `json:"input_tokens"`
							Cached    int `json:"cached_input_tokens"`
							Output    int `json:"output_tokens"`
							Reasoning int `json:"reasoning_output_tokens"`
						} `json:"total_token_usage"`
					} `json:"info"`
				} `json:"payload"`
			}
			if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Payload.Type != "token_count" || ev.Payload.Info == nil {
				continue
			}
			t := ev.Payload.Info.Total
			u, found = codexUsage{Input: t.Input, Cached: t.Cached, Output: t.Output, Reasoning: t.Reasoning}, true
		}
		return nil
	})
	return u, found
}
