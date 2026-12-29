package pgseam

import (
	"strings"
	"testing"
)

func TestFindAndRewrite(t *testing.T) {
	for _, tt := range []struct{ in, addr, out string }{
		{"postgres://u:p@localhost:5432/shop", "localhost:5432", "postgres://u:p@127.0.0.1:9/shop"},
		{"postgresql://u:p@db/shop?sslmode=require&application_name=x", "db:5432", "postgresql://u:p@127.0.0.1:9/shop?sslmode=disable&application_name=x"},
		{"postgresql+asyncpg://u:p@127.0.0.1:54322/shop?ssl=true", "127.0.0.1:54322", "postgresql+asyncpg://u:p@127.0.0.1:9/shop"},
		{"jdbc:postgresql://localhost/shop?user=a&password=b", "localhost:5432", "jdbc:postgresql://127.0.0.1:9/shop?user=a&password=b"},
		{"postgres://u:p#a%40ss@localhost/shop", "localhost:5432", "postgres://u:p#a%40ss@127.0.0.1:9/shop"},
		{"postgres://u:a/b@localhost:5433/shop", "localhost:5433", "postgres://u:a/b@127.0.0.1:9/shop"},
		{"postgres:///shop?host=/var/run/postgresql", "/var/run/postgresql/.s.PGSQL.5432", "postgres://127.0.0.1:9/shop"},
		{"postgres://[::1]:5432/shop", "[::1]:5432", "postgres://127.0.0.1:9/shop"},
		{"host=localhost port=5433 dbname=shop user=u password='a b' sslmode=require", "localhost:5433", "host=127.0.0.1 port=9 sslmode=disable dbname=shop user=u password='a b'"},
	} {
		got := Find([]string{"A=b", "DATABASE_URL=" + tt.in})
		if len(got) != 1 || got[0].Addr != tt.addr {
			t.Errorf("%s: %+v, want %s", tt.in, got, tt.addr)
			continue
		}
		if env := got[0].Env(9); len(env) != 1 || env[0] != "DATABASE_URL="+tt.out {
			t.Errorf("%s\n got %s\nwant %s", tt.in, env, tt.out)
		}
		if tls := strings.Contains(tt.in, "require") || strings.Contains(tt.in, "ssl=true"); got[0].TLS != tls {
			t.Errorf("%s: TLS = %v", tt.in, got[0].TLS)
		}
	}
	for _, in := range []string{"mysql://u@localhost/x", "https://localhost:5432", "host=example.com", "", "postgres"} {
		if got := Find([]string{"X=" + in}); len(got) != 0 {
			t.Errorf("%q: %+v", in, got)
		}
	}
}

func TestFindSeveral(t *testing.T) {
	got := Find([]string{
		"DATABASE_URL=postgres://old@localhost:1/a", "PGPORT=6000", "PGHOST=localhost",
		"DIRECT_URL=postgres://u@localhost:5432/a", "TEST_URL=postgres://u@localhost:5433/a", "DATABASE_URL=postgres://u@localhost:5432/a",
	})
	var addrs []string
	for _, a := range got {
		addrs = append(addrs, a.Addr)
	}
	if s := strings.Join(addrs, " "); s != "localhost:5432 localhost:5433 localhost:6000" {
		t.Fatalf("got %s", s)
	}
	if env := strings.Join(got[0].Env(9), " "); env != "DATABASE_URL=postgres://u@127.0.0.1:9/a DIRECT_URL=postgres://u@127.0.0.1:9/a" {
		t.Errorf("first: %s", env)
	}
	if env := strings.Join(got[2].Env(9), " "); env != "PGHOST=127.0.0.1 PGPORT=9 PGSSLMODE=disable" {
		t.Errorf("PGHOST: %s", env)
	}
}
