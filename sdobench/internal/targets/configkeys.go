package targets

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/configkey"
)

// maxKeyTargets bounds the key targets of one file; a file with more leaves
// (a generated catalogue) keeps its whole-file target and its first keys.
const maxKeyTargets = 400

// ViaFileKey is the "via" of a key target: one scalar inside a structured file
// held in a ConfigMap key and mounted into the container.
const ViaFileKey = "file-key"

// keyTargets returns one config target per leaf scalar of the file whose text
// is given, addressed by the key path: file target base (a ConfigMap key
// mounted at attrs file_path) gives the workload, container, object, key and
// mount; the new target adds key_path, key_name, key_kind, file_format and
// key_value (the live value: Sanitize keeps it only when it is benign). The
// file's format comes from the data key's name; content that is not a
// structured file in a known format gives none.
func keyTargets(base Target, dataKey, text string) []Target {
	f, err := configkey.Detect(dataKey, text)
	if err != nil {
		return nil
	}
	es, err := configkey.Entries(f, text)
	if err != nil {
		return nil
	}
	var out []Target
	for _, e := range es {
		if strings.Contains(e.Path, "?") || strings.ContainsAny(e.Path, "\n\r") { // cannot be part of an instance ID
			continue
		}
		if dataPath(e.Path) { // the file's map keys are data: not an address to publish
			continue
		}
		if len(out) == maxKeyTargets {
			break
		}
		attrs := map[string]any{}
		for _, k := range []string{"workload", "container", "source", "object", "key", "mount_path", "file_path"} {
			if v, ok := base.Attrs[k]; ok { // not the file's whole text (value_json): a key target holds one key
				attrs[k] = v
			}
		}
		attrs["via"] = ViaFileKey
		attrs["name"] = e.Path
		attrs["key_path"], attrs["key_name"], attrs["key_kind"] = e.Path, e.Name, e.Kind
		attrs["file_format"], attrs["key_value"] = string(f), e.Value
		id := strings.Replace(base.ID, "/file:", "/key:", 1) + "#" + e.Path
		out = append(out, Target{ID: id, Kind: KindConfig, Attrs: attrs,
			Evidence: []string{"key " + e.Path + " of " + dataKey + " (" + string(f) + ") in " + asString(base.Attrs["object"])}})
	}
	return out
}

func asString(v any) string { s, _ := v.(string); return s }

var (
	camelRE = regexp.MustCompile(`([a-z0-9])([A-Z])|([A-Z]+)([A-Z][a-z])`)
	// credentialParts match anywhere in the lower-cased, camelCase-split path
	credentialParts = []string{"pass", "pwd", "secret", "token", "cred", "private", "auth", "salt", "signature", "signing", "cert",
		"apikey", "api_key", "bearer", "session", "cookie", "hash", "card", "account", "license"}
	// credentialWords match only as a whole word (they are short enough to sit inside other words)
	credentialWords = setOf("pin", "otp", "dsn", "jwt", "ssn", "key")
	// tuningWords are the numeric knobs whose value a snapshot may keep
	tuningWords = setOf("timeout", "rate", "limit", "size", "count", "ttl", "interval", "threshold", "retries", "percent", "ratio",
		"weight", "port", "replicas", "max", "min", "delay", "backoff", "buffer", "pool", "workers", "concurrency")
	modeWords = setOf("on", "off", "true", "false", "yes", "no", "enabled", "disabled", "enable", "disable",
		"debug", "info", "warn", "warning", "error", "fatal", "trace", "none", "auto", "default", "always", "never")
	hexRE    = regexp.MustCompile(`^[0-9a-fA-F]{20,}$`)
	base64RE = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{20,}$`)
)

// words lower-cases s, splits it before capitals (camelCase) and on every
// character that is not a letter or a digit.
func words(s string) []string {
	s = camelRE.ReplaceAllString(s, "${1}${3}_${2}${4}")
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') })
}

// credentialPath: the path of a key looks like it names a credential.
func credentialPath(path string) bool {
	ws := words(path)
	joined := strings.Join(ws, "_")
	for _, p := range credentialParts {
		if strings.Contains(joined, p) {
			return true
		}
	}
	for _, w := range ws {
		if credentialWords[w] {
			return true
		}
	}
	return false
}

// dataPath: a segment of the path looks like data rather than a setting name
// (an email, a long hex string, a long token or id with digits): a file whose
// map keys are data would put that data in every leaf's address.
func dataPath(path string) bool {
	if strings.Contains(path, "@") {
		return true
	}
	for _, seg := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '.' }) {
		if hexRE.MatchString(seg) || (base64RE.MatchString(seg) && strings.ContainsAny(seg, "0123456789")) {
			return true
		}
	}
	return false
}

// keyValueKept returns the value a snapshot keeps for a key target: a bool, a
// duration or a mode word (on, off, enabled, info ...), or a number whose key
// name is a tuning knob (timeout, rate, limit, port ...), when the key's path
// does not look like a credential; ValueOmitted for anything else. The closed
// vocabularies are what make this safe: no free text, address, identifier or bare
// number is ever kept.
func keyValueKept(attrs map[string]any) any {
	v, _ := attrs["key_value"].(string)
	kind, _ := attrs["key_kind"].(string)
	path, _ := attrs["key_path"].(string)
	if credentialPath(path) {
		return ValueOmitted
	}
	switch kind {
	case configkey.KindBool, configkey.KindNull:
		if boolOrNull(v) {
			return v
		}
	case configkey.KindNumber:
		last := path[strings.LastIndexAny(path, "/.")+1:]
		for _, w := range words(last) {
			if tuningWords[w] && numberRe.MatchString(v) {
				return v
			}
		}
	case configkey.KindString:
		if durationRe.MatchString(v) || modeWords[strings.ToLower(v)] {
			return v
		}
	}
	return ValueOmitted
}

func boolOrNull(v string) bool {
	switch strings.ToLower(v) {
	case "true", "false", "null", "~":
		return true
	}
	return false
}

// ExpandKeys adds the key targets of every config file target of m that has no
// key target yet, from the file's text: the target's own value_json (a raw
// map from discovery), or texts[id] for a target the map has no value for (a
// saved snapshot plus the file from the pack's data). It returns how many it
// added and is idempotent. Only ConfigMap files are read; a Secret never is. A
// text whose format is not known is an error naming the target (a file the
// map itself holds is skipped quietly: most files are not structured).
func ExpandKeys(m *Map, texts map[string]string) (int, error) {
	byID := map[string]bool{}
	hasKeys := map[string]bool{}
	for _, t := range m.Targets {
		byID[t.ID] = true
		if t.Attrs["via"] == ViaFileKey {
			hasKeys[asString(t.Attrs["object"])+"#"+asString(t.Attrs["file_path"])+"#"+asString(t.Attrs["key"])] = true
		}
	}
	for id := range texts {
		if !byID[id] {
			return 0, fmt.Errorf("--config-file: no target %s in the map", id)
		}
	}
	var add []Target
	for _, t := range m.Targets {
		if t.Kind != KindConfig || t.Attrs["via"] != "file" || !strings.HasPrefix(asString(t.Attrs["object"]), "configmap/") {
			continue
		}
		id := asString(t.Attrs["object"]) + "#" + asString(t.Attrs["file_path"]) + "#" + asString(t.Attrs["key"])
		if hasKeys[id] {
			continue
		}
		text, given := texts[t.ID]
		if !given {
			j, _ := t.Attrs["value_json"].(string)
			if j == "" || j == ValueOmitted || json.Unmarshal([]byte(j), &text) != nil {
				continue
			}
		}
		kts := keyTargets(t, asString(t.Attrs["key"]), text)
		if len(kts) == 0 && given {
			if _, err := configkey.Detect(asString(t.Attrs["key"]), text); err != nil {
				return 0, fmt.Errorf("%s: %w", t.ID, err)
			}
		}
		for _, kt := range kts {
			kt.Guess = true
			add = append(add, kt)
		}
	}
	m.Targets = append(m.Targets, add...)
	return len(add), nil
}
