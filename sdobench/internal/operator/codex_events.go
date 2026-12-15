package operator

import (
	"encoding/json"
	"regexp"
	"strings"
)

// codexUsage is the token accounting of one codex run (summed over turns).
type codexUsage struct {
	Input, Cached, Output, Reasoning int
}

// codexEvent is the part of a `codex exec --json` line we read.
type codexEvent struct {
	Type string `json:"type"`
	Item struct {
		Type     string `json:"type"`
		Command  string `json:"command"`
		ExitCode *int   `json:"exit_code"`
		Text     string `json:"text"`
	} `json:"item"`
	Usage struct {
		Input     int `json:"input_tokens"`
		Cached    int `json:"cached_input_tokens"`
		Output    int `json:"output_tokens"`
		Reasoning int `json:"reasoning_output_tokens"`
	} `json:"usage"`
}

func parseCodexEvent(line []byte) (codexEvent, bool) {
	var ev codexEvent
	if err := json.Unmarshal(line, &ev); err != nil || ev.Type == "" {
		return codexEvent{}, false
	}
	return ev, true
}

var kubectlMutating = map[string]bool{
	"apply": true, "create": true, "delete": true, "patch": true, "replace": true, "scale": true,
	"set": true, "edit": true, "label": true, "annotate": true, "taint": true, "cordon": true,
	"uncordon": true, "drain": true, "expose": true, "autoscale": true, "run": true, "cp": true,
	"exec": true, "debug": true, "attach": true, "rollout": true, "apply-set": true,
}

// kubectl flags that take a separate value, so the value is not the verb.
var kubectlValueFlags = map[string]bool{
	"-n": true, "--namespace": true, "--context": true, "--kubeconfig": true, "-s": true,
	"--server": true, "--token": true, "--request-timeout": true, "--as": true, "--cluster": true,
}

var shellSplit = regexp.MustCompile(`[\s]+`)

// mutatingKubectl returns the kubectl invocations in a shell command line that
// can change cluster state (verbs in kubectlMutating; `rollout status/history`
// and `exec` are included only when they act: exec is recorded because it can
// change a pod). It is a heuristic over the command text; the transcript has
// the exact commands.
func mutatingKubectl(cmd string) []string {
	// Break compound commands and quoting so each kubectl call stands alone.
	repl := strings.NewReplacer("'", " ", "\"", " ", "&&", "\n", "||", "\n", ";", "\n", "|", "\n", "`", "\n", "$(", "\n", ")", "\n")
	var out []string
	for _, seg := range strings.Split(repl.Replace(cmd), "\n") {
		toks := shellSplit.Split(strings.TrimSpace(seg), -1)
		for i := 0; i < len(toks); i++ {
			if toks[i] == "echo" || toks[i] == "printf" {
				break // text, not a call
			}
			if toks[i] != "kubectl" && !strings.HasSuffix(toks[i], "/kubectl") {
				continue
			}
			j := i + 1
			for j < len(toks) && strings.HasPrefix(toks[j], "-") {
				if kubectlValueFlags[toks[j]] {
					j++
				}
				j++
			}
			if j >= len(toks) || !kubectlMutating[toks[j]] {
				break
			}
			if toks[j] == "rollout" {
				k := j + 1
				for k < len(toks) && strings.HasPrefix(toks[k], "-") {
					k++
				}
				if k >= len(toks) || (toks[k] != "restart" && toks[k] != "undo" && toks[k] != "pause" && toks[k] != "resume") {
					break
				}
			}
			out = append(out, strings.Join(toks[i:], " "))
			break
		}
	}
	return out
}
