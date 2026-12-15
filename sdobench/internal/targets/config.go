package targets

import (
	"net"
	"regexp"
	"strconv"
	"strings"
)

var (
	durationRe = regexp.MustCompile(`^\d+(\.\d+)?(ns|us|µs|ms|s|m|h)(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))*$`)
	numberRe   = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
	hostPortRe = regexp.MustCompile(`^[A-Za-z0-9._-]+:\d+$`)
	schemeRe   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)
)

// resolver maps host strings to a Service of the namespace.
type resolver struct {
	ns    string
	names map[string]bool   // service names
	byIP  map[string]string // clusterIP or pod IP -> service name
}

func newResolver(ns string, svcs []service, pods []pod) *resolver {
	r := &resolver{ns: ns, names: map[string]bool{}, byIP: map[string]string{}}
	for _, s := range svcs {
		r.names[s.Metadata.Name] = true
		if ip := s.Spec.ClusterIP; ip != "" && ip != "None" {
			r.byIP[ip] = s.Metadata.Name
		}
		for _, p := range pods {
			if s.selects(p.Metadata.Labels) && p.Status.PodIP != "" {
				r.byIP[p.Status.PodIP] = s.Metadata.Name
			}
		}
	}
	return r
}

// host resolves a bare host to a service name ("" when unknown).
func (r *resolver) host(h string) string {
	if h == "" {
		return ""
	}
	if s, ok := r.byIP[h]; ok {
		return s
	}
	parts := strings.Split(h, ".")
	for i := 0; i <= 1 && i < len(parts); i++ {
		if !r.names[parts[i]] {
			continue
		}
		rest := parts[i+1:]
		if len(rest) == 0 || (rest[0] == r.ns && (len(rest) == 1 || (rest[1] == "svc" && (len(rest) == 2 || strings.Join(rest[2:], ".") == "cluster.local")))) {
			return parts[i]
		}
	}
	return ""
}

// classifyValue applies mechanical heuristics: "duration", "number",
// "address" (with the Service it resolves to, when known) or "".
func (r *resolver) classifyValue(v string) (looks, resolves string) {
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return "", ""
	case numberRe.MatchString(v):
		return "number", ""
	case durationRe.MatchString(v):
		return "duration", ""
	}
	if h := hostOf(v); h != "" {
		if s := r.host(h); s != "" {
			return "address", s
		}
		if schemeRe.MatchString(v) || hostPortRe.MatchString(v) {
			return "address", ""
		}
	}
	return "", ""
}

// hostOf extracts the host from "host", "host:port", "scheme://user:pw@host:port/path?q"
// or a key=value DSN containing host=...
func hostOf(v string) string {
	if strings.ContainsAny(v, " \t") {
		for _, f := range strings.Fields(v) {
			if strings.HasPrefix(f, "host=") {
				return strings.TrimPrefix(f, "host=")
			}
		}
		return ""
	}
	v = schemeRe.ReplaceAllString(v, "")
	if i := strings.IndexAny(v, "/?"); i >= 0 {
		v = v[:i]
	}
	if i := strings.LastIndexByte(v, '@'); i >= 0 {
		v = v[i+1:]
	}
	if h, p, err := net.SplitHostPort(v); err == nil {
		if _, err := strconv.Atoi(p); err == nil {
			return h
		}
	}
	if strings.ContainsAny(v, ",;=:") || v == "" {
		return ""
	}
	return v
}
