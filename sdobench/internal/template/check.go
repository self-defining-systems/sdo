package template

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/actions/patchconfigkey"
	"github.com/self-defining-systems/sdo/sdobench/internal/actions/storestatement"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
)

// Seen is the result of checking one evidence signal.
type Seen struct {
	Signal string `json:"signal"`
	Shown  bool   `json:"shown"`
	Detail string `json:"detail,omitempty"`
}

// CheckEvidence looks for one signal the way an operator could (kubectl logs,
// get, exec, a store query). since bounds what counts: log lines and events
// older than it (the inject) are ignored.
func CheckEvidence(ctx context.Context, e env.Env, ev Evidence, since time.Time) Seen {
	s := Seen{Signal: ev.Signal}
	match := func(pattern, out string) {
		re, err := regexp.Compile(pattern)
		if err != nil {
			s.Detail = err.Error()
			return
		}
		if m := re.FindString(out); m != "" || (pattern != "" && re.MatchString(out)) {
			s.Shown, s.Detail = true, "matched "+quote(m)
		} else {
			s.Detail = "no match in " + quote(out)
		}
	}
	switch {
	case ev.Log != nil:
		sel, err := k8sfault.WorkloadSelector(ctx, e, ev.Log.Workload)
		if err != nil {
			s.Detail = err.Error()
			return s
		}
		out, err := e.Kubectl(ctx, "logs", "-l", sel, "--all-containers", "--prefix", "--tail=-1", "--max-log-requests=20",
			"--since-time="+since.UTC().Format(time.RFC3339))
		if err != nil {
			s.Detail = err.Error()
			return s
		}
		match(ev.Log.Pattern, string(out))
	case len(ev.Kubectl) > 0:
		args, events := withSince(ev.Kubectl, since), isEventQuery(ev.Kubectl)
		if events {
			args = eventArgs(ev.Kubectl)
		}
		out, err := e.Kubectl(ctx, args...)
		if events && err == nil {
			var text string
			if text, err = filterEvents(out, since); err == nil {
				out = []byte(text)
			}
		}
		if err != nil {
			// a command may say its answer by failing (`kubectl auth can-i` exits 1 for "no")
			if ev.Expect != "" && len(out) > 0 {
				match(ev.Expect, string(out))
			} else {
				s.Detail = err.Error()
			}
			return s
		}
		match(ev.Expect, string(out))
	case ev.ConfigKey != nil:
		en, err := patchconfigkey.Read(ctx, e, ev.ConfigKey.Object, ev.ConfigKey.Key, ev.ConfigKey.Path, ev.ConfigKey.Format)
		if err != nil {
			s.Detail = err.Error()
			return s
		}
		match(ev.Expect, en.Value)
	case ev.Store != nil:
		args := action.Args{"workload": ev.Store.Workload, "protocol": ev.Store.Protocol, "database": ev.Store.Database, "user": ev.Store.User}
		out, err := storestatement.Run(ctx, e, args, ev.Store.Query)
		if err != nil {
			s.Detail = err.Error()
			return s
		}
		match(ev.Expect, out)
	case ev.Exec != nil:
		pods, err := k8sfault.WorkloadPods(ctx, e, ev.Exec.Workload, ev.Exec.Container)
		if err != nil || len(pods) == 0 {
			s.Detail = fmt.Sprintf("no pod of %s: %v", ev.Exec.Workload, err)
			return s
		}
		args := []string{"exec", pods[0].Name}
		if ev.Exec.Container != "" {
			args = append(args, "-c", ev.Exec.Container)
		}
		start := time.Now()
		out, err := e.Kubectl(ctx, append(append(args, "--"), ev.Exec.Command...)...)
		took := time.Since(start)
		var limit float64
		if ev.Exec.SlowerThanMS != nil {
			fmt.Sscan(fmt.Sprint(ev.Exec.SlowerThanMS), &limit)
		}
		switch {
		case err != nil && ev.Exec.Fails:
			s.Shown, s.Detail = true, "failed: "+quote(err.Error())
		case limit > 0 && took >= time.Duration(limit*float64(time.Millisecond)):
			s.Shown, s.Detail = true, fmt.Sprintf("took %s (> %vms)", took.Round(time.Millisecond), limit)
		case ev.Expect != "":
			text := string(out)
			if err != nil {
				text += "\n" + err.Error()
			}
			match(ev.Expect, text)
		default:
			s.Detail = fmt.Sprintf("took %s; err=%v; out=%s", took.Round(time.Millisecond), err, quote(string(out)))
		}
	case ev.Metric != "":
		s.Detail = "metric, not checked automatically"
	}
	return s
}

func quote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 160 {
		s = s[:160] + "..."
	}
	return fmt.Sprintf("%q", s)
}

// ApplyFix performs a reference fix as an operator would.
func ApplyFix(ctx context.Context, e env.Env, f Fix) error {
	for _, st := range f.Steps {
		if st.Wait != "" {
			d, _ := time.ParseDuration(st.Wait)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
			}
			continue
		}
		var err error
		if ck := st.ConfigKey; ck != nil {
			if err = patchconfigkey.Write(ctx, e, ck.Object, ck.Key, ck.Path, ck.Format, ck.Value); err != nil {
				return fmt.Errorf("fix %q: %w", f.Name, err)
			}
			continue
		}
		if rp := st.Replace; rp != nil {
			kind, name, _ := strings.Cut(rp.Object, "/")
			if err = k8sfault.ReplaceText(ctx, e, k8sfault.Object{Kind: kind, Name: name}, rp.Path, rp.Find, rp.Value); err != nil {
				return fmt.Errorf("fix %q: %w", f.Name, err)
			}
			continue
		}
		if st.Stdin != nil {
			var b []byte
			if b, err = json.Marshal(st.Stdin); err == nil {
				_, err = e.KubectlStdin(ctx, b, st.Kubectl...)
			}
		} else {
			_, err = e.Kubectl(ctx, st.Kubectl...)
		}
		if err != nil {
			return fmt.Errorf("fix %q: %w", f.Name, err)
		}
	}
	return nil
}
