// Package httpcall is the http-call action: it calls an endpoint of the app or
// of a dependency (an admin API, a feature switch, a cache flush) from a kind
// node, through the Service's cluster IP. The undo call is content too; it may
// use {{captured}}, the body that capture_path returned before the change, to
// put back exactly what was there. Active is a GET whose body contains a marker.
package httpcall

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type httpCall struct{}

func init() { action.Register(httpCall{}) }

func (httpCall) Spec() action.Spec {
	pmin, pmax := action.Range(1, 65535)
	methods := []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
	return action.Spec{
		Name: "http-call",
		// Active GETs check_path from the app.
		ActiveReadsApp: true,
		Describe:       "calls an HTTP endpoint of the app or a dependency (from a node, through the Service), with an undo call",
		Args: []action.Arg{
			{Name: "service", Type: action.String, Required: true, Help: "Service name"},
			{Name: "port", Type: action.Number, Min: pmin, Max: pmax, Integer: true, Required: true, Help: "Service port"},
			{Name: "method", Type: action.String, Enum: methods, Default: "POST", Help: "method of the call"},
			{Name: "path", Type: action.String, Required: true, Help: "path of the call, starting with /"},
			{Name: "body", Type: action.String, Help: "body of the call (sent as JSON)"},
			{Name: "undo_method", Type: action.String, Enum: methods, Default: "POST", Help: "method of the undo call"},
			{Name: "undo_path", Type: action.String, Required: true, Help: "path of the undo call"},
			{Name: "undo_body", Type: action.String, Help: "body of the undo call; {{captured}} is replaced by what capture_path returned"},
			{Name: "capture_path", Type: action.String, Help: "GET this before the call and keep the body for the undo"},
			{Name: "check_path", Type: action.String, Required: true, Help: "GET this to see whether the change is in place"},
			{Name: "check_contains", Type: action.String, Required: true, Help: "the change is in place when the check body contains this"},
		},
		Targets:     []string{targets.KindEntry, targets.KindDependency},
		Requires:    "an HTTP endpoint that makes the change and one that reverts it",
		Blast:       action.BlastNamespace,
		Persistence: action.PerArtifact,
		NodeLevel:   true,
	}
}

type state struct {
	Captured string `json:"captured"`
}

// Call sends one request from the first node and returns the body. A status of 400 or more is an error.
func Call(ctx context.Context, e env.Env, a action.Args, method, path, body string) (string, error) {
	e = e.WithDefaults()
	nodes, err := e.Exec(ctx, "kubectl", "--context", e.KubeContext, "get", "nodes", "-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(nodes))
	if len(f) == 0 {
		return "", fmt.Errorf("no nodes")
	}
	ip, err := e.Kubectl(ctx, "get", "svc", a.Str("service"), "-o", "jsonpath={.spec.clusterIP}")
	if err != nil {
		return "", err
	}
	url := "http://" + strings.TrimSpace(string(ip)) + ":" + strconv.Itoa(a.Int("port")) + path
	args := []string{"curl", "-sS", "-f", "-m", "10", "-X", method}
	if body != "" {
		args = append(args, "-H", "Content-Type: application/json", "--data-binary", body)
	}
	out, err := e.NodeExec(ctx, f[0], append(args, url)...)
	return string(out), err
}

func (h httpCall) Inject(ctx context.Context, e env.Env, c action.Call) error {
	if on, err := h.Active(ctx, e, c); err != nil || on {
		return err
	}
	if !k8sfault.HasState(c.State) {
		var st state
		if p := c.Args.Str("capture_path"); p != "" {
			out, err := Call(ctx, e, c.Args, "GET", p, "")
			if err != nil {
				return err
			}
			st.Captured = out
		}
		if err := k8sfault.WriteState(c.State, st); err != nil {
			return err
		}
	}
	_, err := Call(ctx, e, c.Args, c.Args.Str("method"), c.Args.Str("path"), c.Args.Str("body"))
	return err
}

func (httpCall) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	out, err := Call(ctx, e, c.Args, "GET", c.Args.Str("check_path"), "")
	if err != nil {
		return false, err
	}
	return strings.Contains(out, c.Args.Str("check_contains")), nil
}

// Undo makes the undo call when this instance made a change and it is still in place.
func (h httpCall) Undo(ctx context.Context, e env.Env, c action.Call) error {
	var st state
	ok, err := k8sfault.LoadState(c.State, &st)
	if err != nil || !ok {
		return err
	}
	on, err := h.Active(ctx, e, c)
	if err != nil {
		return err
	}
	if on {
		body := strings.ReplaceAll(c.Args.Str("undo_body"), "{{captured}}", st.Captured)
		if _, err := Call(ctx, e, c.Args, c.Args.Str("undo_method"), c.Args.Str("undo_path"), body); err != nil {
			return err
		}
	}
	return k8sfault.DropState(c.State)
}
