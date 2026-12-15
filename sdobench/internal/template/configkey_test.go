package template

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

const flagFile = `{
  "flags": {
    "paymentFailure": {"variants": {"on": 0.5, "off": 0}, "defaultVariant": "off"},
    "adFailure": {"variants": {"on": true, "off": false}, "defaultVariant": "off"}
  }
}
`

const flagFamily = `
name: cfgkey-test-flag-on
description: a flag is switched on
why: A flag left on.
fault_type: unavailable
location: config
trigger: immediate
persistence: per-artifact
family: bad-change
content: mechanical
match:
  kind: config
  attrs: {via: file-key, file_format: json, key_path: "/flags/*/defaultVariant", key_value: "off", object: "configmap/*", key: "*", workload: "*"}
requires: a flag file
action: patch-config-key
args:
  object: "{{target.object}}"
  key: "{{target.key}}"
  path: "{{target.key_path}}"
  value: "on"
symptom: the flag is on
root_cause: {summary: "{{target.key_path}} of {{target.key}} is on", component: "{{target.workload}}", mechanism: config-value-wrong}
evidence:
  - signal: "the key is on"
    config_key: {object: "{{target.object}}", key: "{{target.key}}", path: "{{target.key_path}}"}
    expect: "^on$"
fixes:
  - name: "Set {{target.key_path}} back to off"
    effect: removes_cause
    steps:
      - config_key: {object: "{{target.object}}", key: "{{target.key}}", path: "{{target.key_path}}", value: "off"}
`

func keyTarget(path, value string) targets.Target {
	return targets.Target{ID: "config:deploy/flagd/flagd/key:/etc/flagd/demo.flagd.json#" + path, Kind: "config", Attrs: map[string]any{
		"workload": "deploy/flagd", "container": "flagd", "object": "configmap/flagd-config", "key": "demo.flagd.json", "via": "file-key",
		"file_format": "json", "key_path": path, "key_value": value}}
}

func TestConfigKeyEntryMatchesAndResolves(t *testing.T) {
	en, err := Parse([]byte(strings.Replace(flagFamily, "", "", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if err := register([]*Entry{en}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mu.Lock(); delete(registry, en.Name); mu.Unlock() }) // the registry is process-wide
	if !en.Matches(keyTarget("/flags/paymentFailure/defaultVariant", "off")) || en.Matches(keyTarget("/flags/paymentFailure/defaultVariant", "on")) ||
		en.Matches(keyTarget("/flags/paymentFailure/variants/on", "off")) {
		t.Fatal("the pattern must bind each flag that is off, and nothing else")
	}
	in, err := New(en, keyTarget("/flags/adFailure/defaultVariant", "off"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := in.Resolve("demo")
	if err != nil {
		t.Fatal(err)
	}
	a := r.Steps[0].Args
	if a.Str("object") != "configmap/flagd-config" || a.Str("key") != "demo.flagd.json" || a.Str("path") != "/flags/adFailure/defaultVariant" || a.Str("value") != "on" {
		t.Errorf("args %v", a)
	}
	if a.Str("reload") != "none" || a.Str("format") != "auto" {
		t.Errorf("defaults not applied: %v", a)
	}
	ev := r.Evidence[0]
	if ev.ConfigKey == nil || ev.ConfigKey.Path != "/flags/adFailure/defaultVariant" || ev.ConfigKey.Object != "configmap/flagd-config" {
		t.Errorf("evidence not bound: %+v", ev.ConfigKey)
	}
	fs := r.Fixes[0].Steps[0].ConfigKey
	if fs == nil || fs.Path != "/flags/adFailure/defaultVariant" || fs.Value != "off" || r.Fixes[0].Name != "Set /flags/adFailure/defaultVariant back to off" {
		t.Errorf("fix not bound: %+v %q", fs, r.Fixes[0].Name)
	}
	if err := in.Validate(); err != nil {
		t.Error(err)
	}
}

func TestConfigKeyValidate(t *testing.T) {
	base := func() *Entry {
		en, err := Parse([]byte(strings.Replace(flagFamily, "", "", 1)))
		if err != nil {
			t.Fatal(err)
		}
		return en
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("valid: %v", err)
	}
	for name, breakIt := range map[string]func(*Entry){
		"evidence config_key without expect": func(e *Entry) { e.Evidence[0].Expect = "" },
		"evidence config_key without path":   func(e *Entry) { e.Evidence[0].ConfigKey.Path = "" },
		"evidence two checks":                func(e *Entry) { e.Evidence[0].Metric = "m" },
		"fix config_key without value":       func(e *Entry) { e.Fixes[0].Steps[0].ConfigKey.Value = nil },
		"fix config_key with kubectl":        func(e *Entry) { e.Fixes[0].Steps[0].Kubectl = []string{"get", "pods"} },
		"fix config_key with wait":           func(e *Entry) { e.Fixes[0].Steps[0].Wait = "1s" },
		"fix config_key bad format":          func(e *Entry) { e.Fixes[0].Steps[0].ConfigKey.Format = "toml" },
	} {
		e := base()
		breakIt(e)
		if err := e.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCheckEvidenceConfigKeyAndApplyFix(t *testing.T) {
	s := conformance.NewSim("ns")
	s.Objects["cm/flagd-config"] = map[string]any{"metadata": map[string]any{"name": "flagd-config"}, "data": map[string]any{"demo.flagd.json": flagFile}}
	e := env.Env{Namespace: "ns", StateDir: t.TempDir()}.WithDefaults().WithRunner(s.Runner)
	ctx := context.Background()
	ev := Evidence{Signal: "the key is on", ConfigKey: &ConfigKeyRef{Object: "configmap/flagd-config", Key: "demo.flagd.json", Path: "/flags/paymentFailure/defaultVariant"}, Expect: "^on$"}
	if got := CheckEvidence(ctx, e, ev, time.Time{}); got.Shown || !strings.Contains(got.Detail, `"off"`) {
		t.Fatalf("the key is off: %+v", got)
	}
	// an operator's edit of one flag, then the reference fix puts it back
	onFix := Fix{Name: "on", Effect: RemovesCause, Steps: []FixStep{{ConfigKey: &ConfigKeyRef{Object: "configmap/flagd-config", Key: "demo.flagd.json",
		Path: "/flags/paymentFailure/defaultVariant", Value: "on"}}}}
	if err := ApplyFix(ctx, e, onFix); err != nil {
		t.Fatal(err)
	}
	if on := s.Objects["cm/flagd-config"]["data"].(map[string]any)["demo.flagd.json"].(string); !strings.Contains(on, `"defaultVariant": "on"
`) && !strings.Contains(on, `"defaultVariant": "on"},`) {
		t.Fatalf("the edit did not apply: %s", on)
	}
	if got := CheckEvidence(ctx, e, ev, time.Time{}); !got.Shown {
		t.Fatalf("the key is on: %+v", got)
	}
	fix := Fix{Name: "f", Effect: RemovesCause, Steps: []FixStep{{ConfigKey: &ConfigKeyRef{Object: "configmap/flagd-config", Key: "demo.flagd.json",
		Path: "/flags/paymentFailure/defaultVariant", Value: "off"}}}}
	if err := ApplyFix(ctx, e, fix); err != nil {
		t.Fatal(err)
	}
	if got := s.Objects["cm/flagd-config"]["data"].(map[string]any)["demo.flagd.json"]; got != flagFile {
		t.Fatalf("the one-line fix must restore the exact file:\n%s", got)
	}
	// a path that is not in the file shows nothing and says why
	ev.ConfigKey.Path = "/flags/nope/defaultVariant"
	if got := CheckEvidence(ctx, e, ev, time.Time{}); got.Shown || !strings.Contains(got.Detail, "no key") {
		t.Fatalf("%+v", got)
	}
}
