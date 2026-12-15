package main

import "testing"

func TestCheckoutRoot(t *testing.T) {
	for _, c := range []struct {
		path, prefix, want string
		ok                 bool
	}{
		{"/srv/sdobench", "", "/srv/sdobench", true},
		{"/srv/sdo/sdobench", "sdobench/", "/srv/sdo", true},
		{"/srv/sdo/sdobench/", "sdobench/", "/srv/sdo", true},
		{"/srv/mono/tools/sdobench", "tools/sdobench/", "/srv/mono", true},
		{"/srv/sdobench", "tools/sdobench/", "", false},
		{"/srv/other", "sdobench/", "", false},
		{"/sdobench", "sdobench/", "", false},
	} {
		got, err := checkoutRoot(c.path, c.prefix)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("checkoutRoot(%q, %q) = %q, %v; want %q, ok=%v", c.path, c.prefix, got, err, c.want, c.ok)
		}
	}
}
