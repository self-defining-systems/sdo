package targets

import (
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"sort"
	"strings"
)

// maxCapturedBytes bounds the ConfigMap content kept in a target.
const maxCapturedBytes = 64 << 10

type objectUse struct{ via []string }

// configTargets emits config targets (names only; values are classified and
// never stored, except ConfigMap content): one per environment variable, one
// per key of a ConfigMap or Secret mounted as files, and one per ConfigMap or
// Secret object a container reads. rbacTargets adds the service account's rules.
func (d *discoverer) configTargets(w *workload, c container, add adder) {
	objects := map[string]*objectUse{}
	var order []string
	use := func(obj, via string) {
		u := objects[obj]
		if u == nil {
			u = &objectUse{}
			objects[obj] = u
			order = append(order, obj)
		}
		if !slices.Contains(u.via, via) {
			u.via = append(u.via, via)
		}
	}
	emit := func(key, source, via, value string, haveValue bool) {
		attrs := map[string]any{"workload": w.ref(), "container": c.Name, "name": key, "source": source, "via": via}
		ev := "env " + key + " from " + source
		if obj, k, ok := strings.Cut(source, "#"); ok {
			attrs["object"], attrs["key"] = obj, k
			use(obj, via)
			if strings.HasPrefix(obj, "configmap/") && haveValue {
				if j, ok := jsonString(value); ok {
					attrs["value_json"] = j
				}
			}
		}
		if haveValue {
			looks, to := d.res.classifyValue(value)
			if looks != "" {
				attrs["looks_like"] = looks
				ev += "; value looks like " + looks
				attrs["wrong_value"] = wrongValue(value, looks)
			}
			if to != "" {
				attrs["resolves_to_service"] = to
				ev += " of service " + to
			}
		}
		t := add("config:"+w.ref()+"/"+c.Name+"/"+key, KindConfig, attrs, ev)
		t.Guess = true
	}
	for _, e := range c.Env {
		switch {
		case e.ValueFrom == nil:
			emit(e.Name, "literal", "env", e.Value, true)
		case e.ValueFrom.ConfigMapKeyRef != nil:
			r := e.ValueFrom.ConfigMapKeyRef
			v, ok := d.snap.ConfigMap[r.Name][r.Key]
			emit(e.Name, "configmap/"+r.Name+"#"+r.Key, "env", v, ok)
		case e.ValueFrom.SecretKeyRef != nil:
			r := e.ValueFrom.SecretKeyRef
			v, ok := d.snap.Secret[r.Name][r.Key]
			emit(e.Name, "secret/"+r.Name+"#"+r.Key, "env", v, ok)
		default:
			emit(e.Name, "field", "env", "", false)
		}
	}
	explicit := map[string]bool{} // an env entry wins over envFrom: only the winner is a target
	for _, e := range c.Env {
		explicit[e.Name] = true
	}
	for _, ef := range c.EnvFrom {
		if ef.ConfigMapRef != nil {
			for _, k := range sortedKeys(d.snap.ConfigMap[ef.ConfigMapRef.Name]) {
				if explicit[ef.Prefix+k] {
					continue
				}
				emit(ef.Prefix+k, "configmap/"+ef.ConfigMapRef.Name+"#"+k, "envFrom", d.snap.ConfigMap[ef.ConfigMapRef.Name][k], true)
			}
			use("configmap/"+ef.ConfigMapRef.Name, "envFrom")
		}
		if ef.SecretRef != nil {
			for _, k := range sortedKeys(d.snap.Secret[ef.SecretRef.Name]) {
				if explicit[ef.Prefix+k] {
					continue
				}
				emit(ef.Prefix+k, "secret/"+ef.SecretRef.Name+"#"+k, "envFrom", d.snap.Secret[ef.SecretRef.Name][k], true)
			}
			use("secret/"+ef.SecretRef.Name, "envFrom")
		}
	}
	d.fileTargets(w, c, add, use)
	for _, obj := range order {
		d.objectTarget(w, c, obj, objects[obj], add)
	}
}

// fileTargets emits one target per key of a ConfigMap or Secret mounted as files.
func (d *discoverer) fileTargets(w *workload, c container, add adder, use func(obj, via string)) {
	vols := map[string]volume{}
	for _, v := range w.Spec.Template.Spec.Volumes {
		vols[v.Name] = v
	}
	type src struct {
		kind string
		fs   fileSource
	}
	for _, m := range c.VolumeMounts {
		v, ok := vols[m.Name]
		if !ok {
			continue
		}
		var srcs []src
		if v.ConfigMap != nil {
			srcs = append(srcs, src{"configmap", *v.ConfigMap})
		}
		if v.Secret != nil {
			s := *v.Secret
			s.Name = s.Secret
			srcs = append(srcs, src{"secret", s})
		}
		if v.Projected != nil {
			for _, p := range v.Projected.Sources {
				if p.ConfigMap != nil {
					srcs = append(srcs, src{"configmap", *p.ConfigMap})
				}
				if p.Secret != nil {
					s := *p.Secret
					s.Name = s.Secret
					srcs = append(srcs, src{"secret", s})
				}
			}
		}
		for _, s := range srcs {
			obj := s.kind + "/" + s.fs.Name
			use(obj, "file")
			data := d.snap.ConfigMap[s.fs.Name]
			if s.kind == "secret" {
				data = d.snap.Secret[s.fs.Name]
			}
			paths := map[string]string{} // key -> file name
			if len(s.fs.Items) > 0 {
				for _, it := range s.fs.Items {
					paths[it.Key] = it.Path
				}
			} else {
				for k := range data {
					paths[k] = k
				}
			}
			for _, k := range sortedKeys(paths) {
				file := strings.TrimSuffix(m.MountPath, "/") + "/" + paths[k]
				attrs := map[string]any{"workload": w.ref(), "container": c.Name, "name": k, "source": obj + "#" + k, "via": "file",
					"object": obj, "key": k, "mount_path": m.MountPath, "file_path": file}
				if v, ok := data[k]; ok && s.kind == "configmap" {
					if j, ok := jsonString(v); ok {
						attrs["value_json"] = j
					}
				}
				t := add("config:"+w.ref()+"/"+c.Name+"/file:"+file, KindConfig, attrs, s.kind+" "+s.fs.Name+" key "+k+" mounted at "+file)
				t.Guess = true
				if v, ok := data[k]; ok && s.kind == "configmap" && len(v) <= maxCapturedBytes {
					for _, kt := range keyTargets(*t, k, v) {
						kt := add(kt.ID, KindConfig, kt.Attrs, kt.Evidence...)
						kt.Guess = true
					}
				}
			}
		}
	}
}

// objectTarget emits the target for one ConfigMap or Secret a container reads.
func (d *discoverer) objectTarget(w *workload, c container, obj string, u *objectUse, add adder) {
	kind, name, _ := strings.Cut(obj, "/")
	data := d.snap.ConfigMap[name]
	if kind == "secret" {
		data = d.snap.Secret[name]
	}
	keys := sortedKeys(data)
	if keys == nil {
		keys = []string{}
	}
	attrs := map[string]any{"workload": w.ref(), "container": c.Name, "source": "object", "object": obj, "object_kind": kind,
		"object_name": name, "keys": keys, "read_via": u.via}
	if kind == "configmap" {
		size := 0
		for k, v := range data {
			size += len(k) + len(v)
		}
		if size <= maxCapturedBytes {
			attrs["object_data"] = data
		}
	}
	t := add("config:"+w.ref()+"/"+c.Name+"/object:"+obj, KindConfig, attrs, fmt.Sprintf("%s %s read by %s (%s)", kind, name, w.ref(), strings.Join(u.via, ",")))
	t.Guess = true
}

// rbacTargets emits one config target per verb of each rule of each Role bound
// to the workload's service account by a RoleBinding in the namespace.
func (d *discoverer) rbacTargets(w *workload, add adder) {
	sa := w.Spec.Template.Spec.ServiceAccountName
	if sa == "" {
		sa = "default"
	}
	for _, b := range d.snap.Bindings {
		bound := false
		for _, s := range b.Subjects {
			if s.Kind == "ServiceAccount" && s.Name == sa && (s.Namespace == "" || s.Namespace == d.e.Namespace) {
				bound = true
			}
		}
		if !bound || b.RoleRef.Kind != "Role" {
			continue
		}
		r, ok := d.snap.Roles[b.RoleRef.Name]
		if !ok {
			continue
		}
		for i, rule := range r.Rules {
			verbs := stringList(rule["verbs"])
			resources := stringList(rule["resources"])
			groups := stringList(rule["apiGroups"])
			if len(resources) == 0 {
				continue
			}
			for _, verb := range verbs {
				res := resources[0]
				if len(groups) > 0 && groups[0] != "" {
					res += "." + groups[0]
				}
				attrs := map[string]any{"workload": w.ref(), "source": "rbac", "name": verb + " " + strings.Join(resources, ","),
					"service_account": sa, "rolebinding": b.Metadata.Name, "role": "role/" + r.Metadata.Name, "role_name": r.Metadata.Name,
					"rule_index": i, "verb": verb, "resources": resources, "api_groups": groups,
					"can_i": []string{verb, res}, "rules": r.Rules, "rules_after": rulesWithout(r.Rules, i, verb)}
				t := add(fmt.Sprintf("config:%s/rbac/%s:%d:%s", w.ref(), r.Metadata.Name, i, verb), KindConfig, attrs,
					fmt.Sprintf("service account %s may %s %s (role %s via rolebinding %s)", sa, verb, strings.Join(resources, ","), r.Metadata.Name, b.Metadata.Name))
				t.Guess = true
			}
		}
	}
}

func stringList(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, x := range l {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// rulesWithout copies rules with one verb removed from rule idx (the rule goes
// when it has no verb left).
func rulesWithout(rules []map[string]any, idx int, verb string) []any {
	out := []any{}
	for i, r := range rules {
		if i != idx {
			out = append(out, r)
			continue
		}
		var left []any
		for _, v := range stringList(r["verbs"]) {
			if v != verb {
				left = append(left, v)
			}
		}
		if len(left) == 0 {
			continue
		}
		c := map[string]any{}
		for k, v := range r {
			c[k] = v
		}
		c["verbs"] = left
		out = append(out, c)
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// jsonString renders v as a JSON string literal (for use inside a patch); ok
// is false for content too large to keep in a target.
func jsonString(v string) (string, bool) {
	if len(v) > maxCapturedBytes {
		return "", false
	}
	b, err := json.Marshal(v)
	return string(b), err == nil
}

// wrongValue returns a plausible but wrong replacement for a value of the given
// kind: a duration that is too short, zero, or an address whose host no longer
// exists (an unresolvable name, or an unrouted address for an IP).
func wrongValue(v, looks string) string {
	v = strings.TrimSpace(v)
	switch looks {
	case "duration":
		return "1ms"
	case "number":
		return "0"
	}
	h := hostOf(v)
	if h == "" {
		return v
	}
	bad := h + "-old"
	if net.ParseIP(h) != nil {
		bad = "192.0.2.1"
	}
	// replace the host where it stands: after "host=", or after the scheme and user info
	if strings.ContainsAny(v, " \t") {
		return strings.Replace(v, "host="+h, "host="+bad, 1)
	}
	start := 0
	if m := schemeRe.FindString(v); m != "" {
		start = len(m)
	}
	if i := strings.LastIndexByte(v[start:], '@'); i >= 0 {
		start += i + 1
	}
	if !strings.HasPrefix(v[start:], h) {
		return v
	}
	return v[:start] + bad + v[start+len(h):]
}
