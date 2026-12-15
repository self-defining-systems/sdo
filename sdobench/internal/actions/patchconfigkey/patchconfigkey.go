// Package patchconfigkey is the patch-config-key action: it changes ONE key
// inside a structured config file held in a ConfigMap key (JSON, YAML, or
// key=value / INI text) and leaves the rest of the file, byte for byte, alone.
// A family can then be a pattern over every flag or setting of a file instead
// of a rewrite of the whole file for each fault and each fix.
//
// Inject reads the live text of the ConfigMap key and splices the new value
// into the value's own bytes (internal/configkey); the write is a JSON patch
// with a test on the text it read, so an edit that landed in between is read
// again, not lost. The key's prior literal goes to the state file first.
// Undo is key-level: while the key still holds what Inject wrote, the prior
// literal is spliced back into the live text (an operator's edits to other
// keys are kept; a key the operator changed is left alone). Active is "the key
// still holds the value Inject wrote", so two edits of one file are active
// together.
package patchconfigkey

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/configkey"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type patchConfigKey struct{}

func init() { action.Register(patchConfigKey{}) }

func (patchConfigKey) Spec() action.Spec {
	return action.Spec{
		Name:     "patch-config-key",
		Describe: "sets one key inside a JSON, YAML or key=value file held in a ConfigMap key, keeping the rest of the file's bytes; undo splices the key's original literal back into the live text while the key is as injected",
		Args: []action.Arg{
			{Name: "object", Type: action.String, Required: true, Help: "the ConfigMap, cm/name or configmap/name"},
			{Name: "key", Type: action.String, Required: true, Help: "the ConfigMap data key that holds the file (demo.flagd.json)"},
			{Name: "path", Type: action.String, Required: true, Help: "the key inside the file: a JSON pointer for JSON and YAML (/flags/paymentFailure/defaultVariant, /limits/0/value), section.key for INI text (server.read_timeout)"},
			{Name: "value", Type: action.Object, Required: true, Help: "the new scalar: a string, a number or a bool (a bound parameter keeps its type); a quoted YAML or INI value stays quoted"},
			{Name: "format", Type: action.String, Enum: []string{"auto", "json", "yaml", "ini"}, Default: "auto", Help: "the file's syntax; auto reads it from the data key's extension (.json, .yaml, .yml, .ini, .conf, .cfg, .properties, .env), else JSON content"},
			{Name: "reload", Type: action.String, Enum: []string{"none", "restart"}, Default: "none", Help: "none: the app watches the mounted file (the kubelet syncs it in about a minute) or a later step restarts it; restart: roll the workload out after the inject and again after an undo that restored the file, and wait for it"},
			{Name: "workload", Type: action.String, Help: "workload ref (deploy/x, sts/x, ds/x) to roll out when reload is restart"},
		},
		Targets:     []string{targets.KindConfig, targets.KindProcess, targets.KindDependency, targets.KindPlatform, targets.KindEntry, targets.KindDelivery},
		Requires:    "a ConfigMap key holding a JSON, YAML or key=value file the app reads",
		Blast:       action.BlastWorkload,
		Persistence: action.PerArtifact,
	}
}

func (patchConfigKey) CheckCall(a action.Args) error {
	if _, err := configMap(a.Str("object")); err != nil {
		return err
	}
	if a.Str("reload") == "restart" && a.Str("workload") == "" {
		return fmt.Errorf("reload restart needs a workload")
	}
	return nil
}

// configMap returns the kubectl object for "cm/x" or "configmap/x".
func configMap(ref string) (k8sfault.Object, error) {
	kind, name, ok := strings.Cut(ref, "/")
	if !ok || name == "" || (kind != "cm" && kind != "configmap") {
		return k8sfault.Object{}, fmt.Errorf("object %q: want a configmap (cm/name)", ref)
	}
	return k8sfault.Object{Kind: "cm", Name: name}, nil
}

func dataPointer(key string) string {
	return "/data/" + strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

// format resolves the file's format from the format argument or the key's name.
func format(arg, key, text string) (configkey.Format, error) {
	switch arg {
	case "", "auto":
		return configkey.Detect(key, text)
	case "json", "yaml", "ini":
		return configkey.Format(arg), nil
	}
	return "", fmt.Errorf("format %q: want auto, json, yaml or ini", arg)
}

// text reads the live text of a ConfigMap key.
func text(ctx context.Context, e env.Env, obj k8sfault.Object, key string) (string, error) {
	v, ok, err := k8sfault.Lookup(ctx, e, obj, dataPointer(key))
	if err != nil {
		return "", err
	}
	s, isStr := v.(string)
	if !ok || !isStr {
		return "", fmt.Errorf("configmap %s has no data key %q", obj.Name, key)
	}
	return s, nil
}

// Read returns the live entry at path inside the file held in key of the
// ConfigMap (format "" or "auto" detects it): what an evidence check shows.
func Read(ctx context.Context, e env.Env, object, key, path, format_ string) (configkey.Entry, error) {
	obj, err := configMap(object)
	if err != nil {
		return configkey.Entry{}, err
	}
	s, err := text(ctx, e, obj, key)
	if err != nil {
		return configkey.Entry{}, err
	}
	f, err := format(format_, key, s)
	if err != nil {
		return configkey.Entry{}, err
	}
	en, ok, err := configkey.Lookup(f, s, path)
	if err != nil {
		return configkey.Entry{}, err
	}
	if !ok {
		return configkey.Entry{}, fmt.Errorf("no key %q in %s of configmap %s", path, key, obj.Name)
	}
	return en, nil
}

// edit reads the live text and computes the new text of the file with path
// set to value, and the key as the new text holds it (what Active compares).
func edit(ctx context.Context, e env.Env, obj k8sfault.Object, key, path, format_ string, value any) (string, *k8sfault.InnerKey, error) {
	s, err := text(ctx, e, obj, key)
	if err != nil {
		return "", nil, err
	}
	return compute(s, key, path, format_, value)
}

func compute(s, key, path, format_ string, value any) (string, *k8sfault.InnerKey, error) {
	f, err := format(format_, key, s)
	if err != nil {
		return "", nil, err
	}
	next, err := configkey.Set(f, s, path, value)
	if err != nil {
		return "", nil, err
	}
	en, _, err := configkey.Lookup(f, next, path)
	return next, &k8sfault.InnerKey{Format: string(f), Path: path, Literal: en.Literal}, err
}

// Write sets path inside the file once, with no captured state: a reference
// fix (an operator's own one-line edit). The rest of the file keeps its bytes;
// the patch tests the text the edit was computed from, so an edit that landed
// in between is not lost: the edit is computed again from the new text.
func Write(ctx context.Context, e env.Env, object, key, path, format_ string, value any) error {
	obj, err := configMap(object)
	if err != nil {
		return err
	}
	for attempt := 0; attempt < 3; attempt++ {
		old, terr := text(ctx, e, obj, key)
		if terr != nil {
			return terr
		}
		next, _, cerr := compute(old, key, path, format_, value)
		if cerr != nil {
			return cerr
		}
		b, jerr := jsonPatch(key, old, next)
		if jerr != nil {
			return jerr
		}
		if _, err = e.Kubectl(ctx, "patch", "cm", obj.Name, "--type=json", "-p", b); err == nil {
			return nil
		}
	}
	return err
}

func (patchConfigKey) Inject(ctx context.Context, e env.Env, c action.Call) error {
	e = e.WithDefaults()
	obj, err := configMap(c.Args.Str("object"))
	if err != nil {
		return err
	}
	var edits []k8sfault.Edit
	if !k8sfault.HasState(c.State) {
		_, inner, err := edit(ctx, e, obj, c.Args.Str("key"), c.Args.Str("path"), c.Args.Str("format"), c.Args["value"])
		if err != nil {
			return err
		}
		edits = []k8sfault.Edit{{Path: dataPointer(c.Args.Str("key")), Inner: inner}}
	}
	if err := k8sfault.PatchWithState(ctx, e, c.State, obj, edits); err != nil {
		return err
	}
	return reload(ctx, e, c)
}

func (patchConfigKey) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	return k8sfault.PatchActive(ctx, e.WithDefaults(), c.State)
}

func (patchConfigKey) Undo(ctx context.Context, e env.Env, c action.Call) error {
	res, err := k8sfault.PatchUndo(ctx, e.WithDefaults(), c.State)
	if err != nil || res.Outcome != k8sfault.Restored {
		return err
	}
	return reload(ctx, e.WithDefaults(), c)
}

// reload rolls the workload out when the call asks for it and waits for it.
func reload(ctx context.Context, e env.Env, c action.Call) error {
	if c.Args.Str("reload") != "restart" {
		return nil
	}
	wl := c.Args.Str("workload")
	if _, err := e.Kubectl(ctx, "rollout", "restart", wl); err != nil {
		return err
	}
	_, err := e.Kubectl(ctx, "rollout", "status", wl, e.RolloutTimeout(240*time.Second))
	return err
}

// PreFault reads whether the key already holds its prior literal
// (action.PreFaultReader).
func (patchConfigKey) PreFault(ctx context.Context, e env.Env, c action.Call) (action.PreFault, bool, error) {
	at, written, known, err := k8sfault.PatchPreFault(ctx, e.WithDefaults(), c.State)
	if err != nil || !known {
		return action.PreFault{}, false, err
	}
	return action.PreFault{At: at, Written: written, Target: c.Args.Str("object") + " " + c.Args.Str("key")}, true, nil
}
