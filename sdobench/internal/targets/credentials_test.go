package targets

import "testing"

func TestClientCredentials(t *testing.T) {
	svcs := []service{{Metadata: meta{Name: "db"}}, {Metadata: meta{Name: "mysql"}}}
	r := newResolver("ns", svcs, nil)

	cr, ok := r.dsnCredentials(envVar{Name: "URL", Value: "postgres://shop:pw@db:5432/shopdb?sslmode=disable", Secret: "s#URL"}, "db")
	if !ok || cr.User != "shop" || cr.Database != "shopdb" || cr.PasswordSecret != "s#URL" || cr.PasswordIn != "url" {
		t.Errorf("url dsn: %+v %v", cr, ok)
	}
	cr, ok = r.dsnCredentials(envVar{Name: "DSN", Value: "app:pw@tcp(mysql:3306)/orders?x=y"}, "mysql")
	if !ok || cr.User != "app" || cr.Database != "orders" || cr.PasswordSecret != "" {
		t.Errorf("sql dsn: %+v %v", cr, ok)
	}
	if _, ok := r.dsnCredentials(envVar{Name: "URL", Value: "postgres://u:p@elsewhere:5432/x"}, "db"); ok {
		t.Error("dsn to another host must not match")
	}

	groups := r.groupCredentials([]envVar{
		{Name: "ORDER_MYSQL_HOST", Value: "mysql"}, {Name: "ORDER_MYSQL_USER", Value: "ts"},
		{Name: "ORDER_MYSQL_DATABASE", Value: "ts"}, {Name: "ORDER_MYSQL_PASSWORD", Value: "x", Secret: "o#ORDER_MYSQL_PASSWORD"},
		{Name: "OTHER_HOST", Value: "else"}, {Name: "OTHER_USER", Value: "no"},
	}, "mysql")
	if len(groups) != 1 || groups[0].User != "ts" || groups[0].Database != "ts" || groups[0].PasswordSecret != "o#ORDER_MYSQL_PASSWORD" || groups[0].PasswordIn != "value" {
		t.Errorf("groups: %+v", groups)
	}
}
