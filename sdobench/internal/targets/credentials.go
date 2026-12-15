package targets

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Credentials are the identity the clients of a dependency use, found
// mechanically in their environment. Passwords are never read into the target
// map: only the secret reference that holds one is recorded.
type Credentials struct {
	User, Database string
	// PasswordSecret is "secret#key" ("" when the password is a literal or absent).
	PasswordSecret string
	// PasswordIn is "value" (the key holds the password) or "url" (the key holds a DSN containing it).
	PasswordIn string
}

// envVar is one resolved environment variable of a container.
type envVar struct {
	Name, Value string
	Secret      string // "secret#key" when the value came from a Secret
}

var (
	// user[:password]@[tcp(]host[:port][)]/db, the go-sql-driver DSN shape.
	sqlDSNRe = regexp.MustCompile(`^([^:@/\s]+)(?::[^@]*)?@(?:tcp\()?([^/:)\s]+)[^/]*/([^?\s]*)`)

	userSuffixes = []string{"_USER", "_USERNAME"}
	passSuffixes = []string{"_PASSWORD", "_PASS", "_PWD"}
	dbSuffixes   = []string{"_DATABASE", "_DB", "_DBNAME", "_SCHEMA"}
	hostSuffixes = []string{"_HOST", "_HOSTNAME", "_ADDR", "_ADDRESS"}
)

// containerEnv resolves a container's environment (literals, config maps and
// secrets, including envFrom) with the Secret each value came from.
func (d *discoverer) containerEnv(c container) []envVar {
	var out []envVar
	for _, e := range c.Env {
		switch {
		case e.ValueFrom == nil:
			out = append(out, envVar{Name: e.Name, Value: e.Value})
		case e.ValueFrom.ConfigMapKeyRef != nil:
			r := e.ValueFrom.ConfigMapKeyRef
			out = append(out, envVar{Name: e.Name, Value: d.snap.ConfigMap[r.Name][r.Key]})
		case e.ValueFrom.SecretKeyRef != nil:
			r := e.ValueFrom.SecretKeyRef
			out = append(out, envVar{Name: e.Name, Value: d.snap.Secret[r.Name][r.Key], Secret: r.Name + "#" + r.Key})
		}
	}
	for _, ef := range c.EnvFrom {
		if ef.ConfigMapRef != nil {
			for k, v := range d.snap.ConfigMap[ef.ConfigMapRef.Name] {
				out = append(out, envVar{Name: ef.Prefix + k, Value: v})
			}
		}
		if ef.SecretRef != nil {
			for k, v := range d.snap.Secret[ef.SecretRef.Name] {
				out = append(out, envVar{Name: ef.Prefix + k, Value: v, Secret: ef.SecretRef.Name + "#" + k})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// dsnCredentials parses a connection string that points at the service.
func (r *resolver) dsnCredentials(v envVar, svc string) (Credentials, bool) {
	v.Value = strings.TrimSpace(v.Value)
	var c Credentials
	if schemeRe.MatchString(v.Value) {
		u, err := url.Parse(v.Value)
		if err != nil || u.User == nil || u.User.Username() == "" || r.host(u.Hostname()) != svc {
			return c, false
		}
		c.User, c.Database = u.User.Username(), strings.TrimPrefix(u.Path, "/")
		if _, ok := u.User.Password(); ok && v.Secret != "" {
			c.PasswordSecret, c.PasswordIn = v.Secret, "url"
		}
		return c, c.Database != ""
	}
	if m := sqlDSNRe.FindStringSubmatch(v.Value); m != nil && r.host(m[2]) == svc {
		c.User, c.Database = m[1], m[3]
		if strings.Contains(v.Value[:strings.IndexByte(v.Value, '@')], ":") && v.Secret != "" {
			c.PasswordSecret, c.PasswordIn = v.Secret, "url"
		}
		return c, c.Database != ""
	}
	return c, false
}

func trimSuffixAny(s string, suffixes []string) (string, bool) {
	u := strings.ToUpper(s)
	for _, x := range suffixes {
		if strings.HasSuffix(u, x) {
			return s[:len(s)-len(x)], true
		}
	}
	return s, false
}

// groupCredentials finds PREFIX_HOST/PREFIX_USER/PREFIX_PASSWORD/PREFIX_DATABASE
// variable groups whose host is the service.
func (r *resolver) groupCredentials(vars []envVar, svc string) []Credentials {
	kinds := []struct {
		kind     string
		suffixes []string
	}{{"host", hostSuffixes}, {"user", userSuffixes}, {"pass", passSuffixes}, {"db", dbSuffixes}}
	byPrefix := map[string]map[string]envVar{}
	for _, v := range vars {
		for _, k := range kinds {
			if p, ok := trimSuffixAny(v.Name, k.suffixes); ok {
				if byPrefix[p] == nil {
					byPrefix[p] = map[string]envVar{}
				}
				byPrefix[p][k.kind] = v
				break
			}
		}
	}
	var out []Credentials
	for _, g := range byPrefix {
		h, u := g["host"], g["user"]
		if h.Name == "" || u.Name == "" || u.Value == "" || r.host(hostOf(h.Value)) != svc {
			continue
		}
		c := Credentials{User: u.Value, Database: g["db"].Value}
		if p := g["pass"]; p.Secret != "" {
			c.PasswordSecret, c.PasswordIn = p.Secret, "value"
		}
		out = append(out, c)
	}
	return out
}

// clientCredentials returns the credentials every client workload of the
// service agrees on; ok is false when none is found or clients disagree.
func (d *discoverer) clientCredentials(svc string, clients []string) (Credentials, bool) {
	var found []Credentials
	want := map[string]bool{}
	for _, c := range clients {
		want[c] = true
	}
	for i := range d.snap.Workloads {
		w := &d.snap.Workloads[i]
		if !want[w.ref()] {
			continue
		}
		for _, c := range w.Spec.Template.Spec.Containers {
			vars := d.containerEnv(c)
			for _, v := range vars {
				if cr, ok := d.res.dsnCredentials(v, svc); ok {
					found = append(found, cr)
				}
			}
			found = append(found, d.res.groupCredentials(vars, svc)...)
		}
	}
	if len(found) == 0 {
		return Credentials{}, false
	}
	for _, f := range found[1:] {
		if f.User != found[0].User || (f.Database != "" && found[0].Database != "" && f.Database != found[0].Database) {
			return Credentials{}, false
		}
	}
	return found[0], true
}
