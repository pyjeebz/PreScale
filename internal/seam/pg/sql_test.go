package pgseam

import (
	"strings"
	"testing"
)

func TestOperations(t *testing.T) {
	for sql, want := range map[string]string{
		`INSERT INTO orders (id) VALUES ($1)`:                                        "INSERT orders",
		`insert into public."Order" ("id") values ($1) returning "id"`:               "INSERT Order",
		`INSERT INTO shop.orders VALUES (1)`:                                         "INSERT shop.orders",
		"/* app:web */ -- note\n INSERT INTO orders DEFAULT VALUES":                  "INSERT orders",
		`INSERT INTO orders (id) VALUES ($1) ON CONFLICT DO NOTHING`:                 "INSERT orders",
		`INSERT INTO orders (id) VALUES ($1) ON CONFLICT (id) DO UPDATE SET n = 1`:   "UPSERT orders",
		`UPDATE ONLY carts SET paid = true WHERE id = 7`:                             "UPDATE carts",
		`DELETE FROM carts WHERE id IN (SELECT id FROM old)`:                         "DELETE carts",
		`SELECT * FROM products p JOIN stock s ON s.id = p.id`:                       "SELECT products",
		`SELECT (SELECT max(id) FROM a), b FROM c`:                                   "SELECT c",
		`SELECT * FROM (SELECT id FROM orders) x`:                                    "SELECT orders",
		`(SELECT id FROM a) UNION (SELECT id FROM b)`:                                "SELECT a",
		`SELECT place_order($1, $2)`:                                                 "SELECT place_order",
		`SELECT pg_advisory_xact_lock(5)`:                                            "SELECT pg_advisory_xact_lock",
		`WITH x AS (SELECT 1) INSERT INTO orders SELECT * FROM x`:                    "INSERT orders",
		`WITH new AS (INSERT INTO orders VALUES (1) RETURNING id) SELECT * FROM new`: "INSERT orders",
		`WITH new AS (INSERT INTO orders VALUES (1) ON CONFLICT DO NOTHING RETURNING id) SELECT id FROM new UNION ALL SELECT id FROM orders`: "UPSERT orders",
		`WITH x AS (SELECT 1) INSERT INTO orders SELECT * FROM x ON CONFLICT DO NOTHING`:                                                     "INSERT orders",
		`WITH x AS (SELECT id FROM y) SELECT * FROM x`:                                                                                       "SELECT x",
		`BEGIN ISOLATION LEVEL SERIALIZABLE`:                                                                                                 "BEGIN",
		`START TRANSACTION`:                                                                                                                  "BEGIN",
		`END`:                                                                                                                                "COMMIT",
		`ABORT`:                                                                                                                              "ROLLBACK",
		`ROLLBACK TO SAVEPOINT s1`:                                                                                                           "ROLLBACK TO",
		`COPY orders (id) FROM STDIN`:                                                                                                        "COPY orders",
		`CREATE TABLE x (id int)`:                                                                                                            "CREATE",
		`$1`:                                                                                                                                 "?",
	} {
		got := parseSQL(sql)
		if len(got) != 1 || got[0].operation != want {
			t.Errorf("%s\n got %+v, want %q", sql, got, want)
		}
	}
}

func TestSeveralStatements(t *testing.T) {
	got := parseSQL(`BEGIN; INSERT INTO a VALUES ('x;y'); ; UPDATE b SET c = $$ ; $$; COMMIT;`)
	var ops []string
	for _, p := range got {
		ops = append(ops, p.operation)
	}
	if s := strings.Join(ops, "|"); s != "BEGIN|INSERT a|UPDATE b|COMMIT" {
		t.Errorf("got %s", s)
	}
	if got := parseSQL(" ; -- nothing\n;"); got != nil {
		t.Errorf("empty query: %+v", got)
	}
}

func TestHousekeeping(t *testing.T) {
	for sql, want := range map[string]bool{
		"SELECT 1": true, "select version()": true, "SELECT pg_catalog.set_config('a', 'b', false)": true,
		"SHOW server_version": true, "SHOW TRANSACTION ISOLATION LEVEL": true, "PREPARE x AS SELECT 1": true, "SET search_path TO x": true, "SET TRANSACTION READ ONLY": true, "DEALLOCATE ALL": true, "DISCARD ALL": true,
		"SAVEPOINT a": true, "RELEASE SAVEPOINT a": true, "ROLLBACK TO a": true, "LISTEN jobs": true,
		"SELECT t.oid FROM pg_type t": true, "SELECT * FROM information_schema.tables": true, "SELECT 1 FROM pg_catalog.pg_class": true,
		"SELECT * FROM orders": false, "BEGIN": false, "COMMIT": false, "ROLLBACK": false, "SELECT pg_notify('a', 'b')": false,
		"SELECT nextval('orders_id_seq')": false, "PREPARE TRANSACTION 'x'": false, "NOTIFY jobs": false,
	} {
		if got := parseSQL(sql)[0].quiet; got != want {
			t.Errorf("%s: quiet = %v", sql, got)
		}
	}
}

func TestSafeTextHoldsNoValues(t *testing.T) {
	sql := "INSERT INTO users (email, pin, note, x) /* hunter2 */ VALUES ('hunter2', 1234, E'it\\'s hunter2', $a$hunter2$a$) -- hunter2"
	if got, want := parseSQL(sql)[0].safe, "INSERT INTO users (email, pin, note, x) VALUES (?, ?, ?, ?)"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	for _, sql := range []string{"SELECT 'open", `SELECT "open`, "SELECT /* open", "SELECT $x$open", "SELECT E'\\", "SELECT 1e", "$", "'"} {
		if got := parseSQL(sql); len(got) > 0 && strings.Contains(got[0].safe, "open") && !strings.Contains(sql, `"`) {
			t.Errorf("%s: %s", sql, got[0].safe)
		}
	}
}

func TestShape(t *testing.T) {
	shape := func(sql string, params ...string) string { return shapeOf(parseSQL(sql)[0], params) }
	const insert = "INSERT INTO orders (id, cart, at) VALUES ($1, $2, $3)"
	base := shape(insert, "V1StGXR8_Z5jdHi6B-myT", "mug-blue", "2026-12-28T10:00:00Z")
	for name, other := range map[string]string{
		"another row ID and time": shape(insert, "k7Qp2LmZx9_Rt4WbN-aaY", "mug-blue", "2027-01-02T03:04:05Z"),
		"a UUID":                  shape(insert, "3f8383d0-0000-4000-8000-1234567890ab", "mug-blue", "2027-01-02T03:04:05Z"),
	} {
		if other != base {
			t.Errorf("%s changes the shape", name)
		}
	}
	if shape(insert, "V1StGXR8_Z5jdHi6B-myT", "mug-red", "2026-12-28T10:00:00Z") == base {
		t.Error("another product has the same shape")
	}
	if shape("SELECT * FROM a WHERE id IN ($1, $2)", "1", "2") != shape("SELECT * FROM a WHERE id IN ($1,$2, $3)", "3", "4", "5") {
		t.Error("a longer list changes the shape")
	}
	if shape("SELECT * FROM a WHERE id = 5") != shape("SELECT * FROM a  WHERE id = 71 -- x") {
		t.Error("a number in the SQL changes the shape")
	}
}

func FuzzParse(f *testing.F) {
	f.Add("WITH a AS (INSERT INTO b VALUES ('x')) SELECT $1, $a$ $a$ -- c")
	f.Fuzz(func(t *testing.T, sql string) {
		for _, p := range parseSQL(sql) {
			shapeOf(p, nil)
		}
	})
}

// The app talks to us without TLS, so it can't log in this way.
func TestLoginOverTLSIsNotOffered(t *testing.T) {
	offer := message('R', []byte("\x00\x00\x00\x0aSCRAM-SHA-256-PLUS\x00SCRAM-SHA-256\x00\x00"))
	want := message('R', []byte("\x00\x00\x00\x0aSCRAM-SHA-256\x00\x00"))
	if got := (&conn{}).note(offer); string(got) != string(want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if ok := message('R', []byte{0, 0, 0, 0}); string((&conn{}).note(ok)) != string(ok) {
		t.Error("another login message was changed")
	}
}
