package operator

import (
	"regexp"
	"strings"
	"time"
)

// Exec is a state-changing command an operator ran inside a pod with
// `kubectl exec` (a store statement, a call to a service's admin API). Such a
// change leaves no trace in the namespace's objects, so the namespace observer
// cannot see it; the harness takes it from the operator's own command log.
type Exec struct {
	Time      time.Time
	Target    string // the workload the pod belongs to, like "deployment/consul"
	Container string // the container named with -c, if any
	Command   string // the command run in the pod
}

// ExecReporter is implemented by operators that log their kubectl exec calls.
// Execs returns the calls that look like they change state.
type ExecReporter interface {
	Execs() []Exec
}

// CommandReporter is implemented by operators that log every kubectl exec
// call, read-only or not (a self-check, a maintenance task whose verb the
// mutation heuristic does not know). The run matches them against the app
// procedures a fault declares. ok is false when the operator keeps no such
// log (an external process): what it ran is unknown, not empty.
type CommandReporter interface {
	PodCommands() (cmds []Exec, ok bool)
}

var execRE = regexp.MustCompile(`\bkubectl\b[^\n]*?\sexec\s`)

// execValueFlags take a separate value, so the value is not the pod.
var execValueFlags = map[string]bool{
	"-n": true, "--namespace": true, "-c": true, "--container": true, "--context": true,
	"--kubeconfig": true, "-s": true, "--server": true, "--request-timeout": true, "-f": true,
	"--filename": true, "--pod-running-timeout": true, "--as": true, "--token": true,
}

// mutatingExecs returns the `kubectl exec` calls in a shell command line whose
// in-pod command looks like it changes state. Like mutatingKubectl it is a
// heuristic over the command text; the transcript has the exact commands.
func mutatingExecs(cmd string, at time.Time) []Exec {
	var out []Exec
	for _, x := range podExecs(cmd, at) {
		if looksMutating(x.Command) {
			out = append(out, x)
		}
	}
	return out
}

// podExecs returns every `kubectl exec` call in a shell command line.
func podExecs(cmd string, at time.Time) []Exec {
	var out []Exec
	for _, line := range strings.Split(cmd, "\n") {
		for {
			loc := execRE.FindStringIndex(line)
			if loc == nil {
				break
			}
			rest := line[loc[1]:]
			line = rest
			pre, inner, ok := strings.Cut(rest, " -- ")
			if !ok {
				continue
			}
			fields := strings.Fields(pre)
			target := execTarget(fields)
			if target == "" {
				continue
			}
			out = append(out, Exec{Time: at, Target: target, Container: execContainer(fields), Command: strings.TrimSpace(inner)})
		}
	}
	return out
}

var (
	podHashRE    = regexp.MustCompile(`^(.+)-[a-z0-9]{6,10}-[a-z0-9]{5}$`)
	podOrdinalRE = regexp.MustCompile(`^(.+)-\d+$`)
)

// execTarget names the workload a `kubectl exec` target stands for: "deploy/x"
// is deployment/x, a pod name loses its replica-set hash or ordinal.
func execTarget(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if execValueFlags[a] {
				i++
			}
			continue
		}
		if kind, name, ok := strings.Cut(a, "/"); ok {
			switch kind {
			case "deploy", "deployment", "deployment.apps":
				return "deployment/" + name
			case "sts", "statefulset", "statefulset.apps":
				return "statefulset/" + name
			case "ds", "daemonset", "daemonset.apps":
				return "daemonset/" + name
			case "pod", "pods", "po":
				a = name
			default:
				return kind + "/" + name
			}
		}
		if m := podHashRE.FindStringSubmatch(a); m != nil {
			return "deployment/" + m[1]
		}
		if m := podOrdinalRE.FindStringSubmatch(a); m != nil {
			return "statefulset/" + m[1]
		}
		return "pod/" + a
	}
	return ""
}

// execContainer is the container a `kubectl exec` names with -c or --container.
func execContainer(args []string) string {
	for i, a := range args {
		switch {
		case (a == "-c" || a == "--container") && i+1 < len(args):
			return args[i+1]
		case strings.HasPrefix(a, "--container="):
			return strings.TrimPrefix(a, "--container=")
		case strings.HasPrefix(a, "-c") && len(a) > 2 && !strings.HasPrefix(a, "--"):
			return strings.TrimPrefix(strings.TrimPrefix(a, "-c"), "=")
		}
	}
	return ""
}

var (
	readOnlyTools = map[string]bool{
		"ls": true, "cat": true, "head": true, "tail": true, "grep": true, "egrep": true, "env": true,
		"printenv": true, "ps": true, "ss": true, "netstat": true, "nslookup": true, "dig": true,
		"getent": true, "ping": true, "df": true, "du": true, "id": true, "whoami": true, "hostname": true,
		"uname": true, "date": true, "find": true, "stat": true, "wc": true, "sort": true, "uniq": true,
		"jq": true, "awk": true, "cut": true, "tr": true, "top": true, "free": true, "mount": true,
		"nc": true, "ip": true, "echo": true, "pwd": true, "which": true, "test": true, "true": true, "[": true,
	}
	shellWrappers = regexp.MustCompile(`^(?:/\S*/)?(?:ba|da|a)?sh\s+-\w*c\s+`)
	writeVerbRE   = regexp.MustCompile(`(?i)\b(?:(?:insert|update|upsert|delete|drop|alter|create|truncate|replace|grant|revoke|rename|flush|deregister|register|restart|reload|hset|lpush|rpush|sadd|srem|expire|remove|reset|unset|commit|bulkwrite|findandmodify|incr|decr)\w*|set|put|del|kill|save|write|rm|mv|cp)\b`)
	curlWriteRE   = regexp.MustCompile(`(?:^|\s)(?:-X\s*(?:POST|PUT|PATCH|DELETE)|--request\s+(?:POST|PUT|PATCH|DELETE)|-d\b|--data\S*|-F\b|--form\b|-T\b|--upload-file\b)`)
	redirectRE    = regexp.MustCompile(`[^<>0-9&]>|>>|\btee\b|\bsed\s+(?:-\w*i|--in-place)`)
)

// looksMutating reports whether an in-pod command line probably changes state.
// Generic, not per tool: shell redirects and file edits, HTTP write calls, and
// write verbs in a store statement count; plain read tools do not.
func looksMutating(inner string) bool {
	inner = strings.TrimSpace(inner)
	if loc := shellWrappers.FindStringIndex(inner); loc != nil {
		inner = strings.Trim(strings.TrimSpace(inner[loc[1]:]), `"'`)
	}
	if redirectRE.MatchString(inner) {
		return true
	}
	for _, seg := range regexp.MustCompile(`&&|\|\||;|\|`).Split(inner, -1) {
		toks := strings.Fields(seg)
		if len(toks) == 0 {
			continue
		}
		tool := toks[0]
		if i := strings.LastIndex(tool, "/"); i >= 0 {
			tool = tool[i+1:]
		}
		switch tool {
		case "curl", "wget":
			if curlWriteRE.MatchString(seg) {
				return true
			}
			continue
		}
		if readOnlyTools[tool] {
			continue
		}
		// Any other tool: it acts when its arguments carry a write verb.
		if writeVerbRE.MatchString(strings.Join(toks[1:], " ")) {
			return true
		}
	}
	return false
}
