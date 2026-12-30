package runner

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	pgseam "github.com/pyjeebz/prescale/internal/seam/pg"
	"github.com/pyjeebz/prescale/internal/seam/pg/pgtest"
	"github.com/pyjeebz/prescale/internal/store"
	"github.com/pyjeebz/prescale/internal/testport"
)

// takeOrder is a checkout that charges a card and adds a row. mode says how.
func takeOrder(mode string) http.HandlerFunc {
	// Most apps have a pool of connections. This one has room for 10.
	pool := make(chan *pgtest.Client, 10)
	for range 10 {
		pool <- nil
	}
	var seen sync.Map
	return func(w http.ResponseWriter, r *http.Request) {
		cart := r.URL.Query().Get("cart_id")
		c := <-pool
		defer func() { pool <- c }()
		open := func() (err error) {
			if c == nil {
				c, err = pgtest.Dial(os.Getenv("ORDERS_URL"))
			}
			return err
		}
		if err := open(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		charge := func() {
			req, _ := http.NewRequest(http.MethodPost, "http://pay.localhost:"+os.Getenv("PAY_PORT")+"/v1/charges", strings.NewReader(cart))
			req.Header.Set("Idempotency-Key", "charge-"+cart)
			if resp, err := http.DefaultClient.Do(req); err == nil {
				resp.Body.Close()
			}
		}
		var err error
		switch mode {
		case "twice":
			_, _ = c.Exec("SELECT 1 FROM orders")
			charge()
			_, err = c.Exec("INSERT INTO orders VALUES ($1)", cart)
		case "newids": // a row ID of its own each time, with letters only
			charge()
			_, err = c.Exec("INSERT INTO orders VALUES ($1)", letters())
		case "checks": // it only looks first, and notes it down when it is done
			_, _ = c.Exec("SELECT 1 FROM orders")
			if _, known := seen.Load(cart); !known {
				_, err = c.Exec("INSERT INTO orders VALUES ($1)", cart)
				seen.Store(cart, true)
			}
		case "logs": // two of its rows don't say whose they are
			for _, sql := range []string{"INSERT INTO orders VALUES ('" + cart + "')", "INSERT INTO items VALUES ('mug')", "INSERT INTO log VALUES ('created')"} {
				_, _ = c.Exec(sql)
				// Without a transaction, a pool lends the connection to whoever is next.
				pool <- c
				c = <-pool
				err = open()
			}
			charge()
		case "once":
			charge()
			_, err = c.Exec("INSERT INTO orders_once VALUES ($1) ON CONFLICT DO NOTHING", cart)
		case "held":
			_, _ = c.Exec("BEGIN")
			charge()
			_, _ = c.Exec("INSERT INTO orders VALUES ($1)", cart)
			_, err = c.Exec("COMMIT")
		case "row first":
			if _, err := c.Exec("INSERT INTO orders_once VALUES ($1)", cart); err != nil {
				return // it was dealt with already
			}
			charge()
		case "reads":
			_, err = c.Exec("SELECT 1 FROM orders")
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}

// recordOrder records one order, made by the app in the given mode.
func recordOrder(t *testing.T, mode string, db *pgtest.Server) (*Runner, store.Flow) {
	t.Helper()
	pay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"id":"ch_1"}`) }))
	t.Cleanup(pay.Close)
	_, port, _ := net.SplitHostPort(pay.Listener.Addr().String())
	t.Setenv("PAY_PORT", port)
	r, _ := setup(t, mode, func(c *config.Config) { c.Seams.Postgres.ListenPort = 1 }) // taken, or not allowed
	t.Setenv("ORDERS_URL", db.URL())
	appPort, err := strconv.Atoi(os.Getenv("PORT"))
	if err != nil {
		t.Fatal(err)
	}
	r.Config.Seams.HTTPProxyPort = testport.Pick(t)
	ready := make(chan bool, 1)
	r.Config.Target.ResetCmd = "echo x >> resets"
	r.Progress = func(format string, _ ...any) {
		if strings.HasPrefix(format, "now send") {
			ready <- true
		}
	}
	go func() {
		<-ready
		resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/order?cart_id=cart_1", r.Config.Seams.HTTPProxyPort), "", nil)
		if err == nil {
			resp.Body.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	got, err := r.Record(ctx, RecordOptions{Command: []string{os.Args[0]}, Port: appPort})
	if err != nil {
		t.Fatal(err)
	}
	r.Progress = nil
	if n := resets(t, r); n != 1 {
		t.Errorf("reset_cmd ran %d times before a recording, want once", n)
	}
	r.Config.Target.ResetCmd = ""
	return r, got.Flow
}

func names(flow store.Flow) string {
	var out []string
	for _, c := range flow.Calls {
		out = append(out, strings.Fields(c.Name())[0])
	}
	return strings.Join(out, " ")
}

func TestDatabaseApps(t *testing.T) {
	for _, tt := range []struct {
		mode, calls, faults string
		most                int
		status              store.Status
		violation, hint     string
	}{
		{"twice", "SELECT POST INSERT", "webhook-dup", 1, store.StatusFail, "duplicate_side_effect", "ON CONFLICT DO NOTHING"},
		{"newids", "POST INSERT", "webhook-dup", 1, store.StatusFail, "duplicate_side_effect", "ON CONFLICT DO NOTHING"},
		{"once", "POST INSERT", "webhook-dup", 1, store.StatusPass, "", ""},
		{"checks", "SELECT INSERT", "webhook-dup", 1, store.StatusFail, "duplicate_side_effect", "ON CONFLICT DO NOTHING"},
		{"logs", "INSERT INSERT INSERT POST", "", 30, store.StatusPass, "", ""},
		{"held", "BEGIN POST INSERT COMMIT", "", 70, store.StatusFail, "pool_starvation", "POST /v1/charges before the transaction"},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			db, err := pgtest.Start()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			r, flow := recordOrder(t, tt.mode, db)
			if got := names(flow); got != tt.calls || flow.Parallel {
				t.Fatalf("recorded %s, parallel %v", got, flow.Parallel)
			}
			res, err := r.Amplify(context.Background(), AmplifyOptions{Flow: flow, Most: tt.most, Faults: tt.faults})
			if err != nil {
				t.Fatal(err)
			}
			if res.Run.Status != tt.status {
				t.Fatalf("result %+v %+v", res.Run.Status, res.Run.Outcome)
			}
			if len(res.Notes) == 0 || !strings.Contains(strings.Join(res.Notes, " "), "target.reset_cmd") {
				t.Errorf("notes: %q", res.Notes)
			}
			if tt.status == store.StatusFail {
				v := res.Run.Violations[0]
				if v.Type != tt.violation || !strings.Contains(v.RecoveryHint, tt.hint) {
					t.Errorf("violation: %+v", v)
				}
				again, err := r.Replay(context.Background(), res.Run, flow)
				if err != nil || again.Run.Status != store.StatusFail {
					t.Errorf("replay: %+v, %v", again.Run.Outcome, err)
				}
			}
		})
	}
}

func TestReadingIsNotReaching(t *testing.T) {
	db, err := pgtest.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r, flow := recordOrder(t, "twice", db)
	t.Setenv(testApp, "reads") // a "fix" that returns before the charge and the insert
	res, err := r.Amplify(context.Background(), AmplifyOptions{Flow: flow, Most: 1, Faults: "webhook-dup"})
	if err != nil || res.Run.Status != store.StatusInconclusive || res.Run.Outcome.Reason != store.ReasonSeamUnmatched {
		t.Errorf("result %+v, %v", res.Run.Outcome, err)
	}
	// A profile that is only about services says so when there are none.
	flow.Calls = flow.Calls[2:]
	if _, err := r.Amplify(context.Background(), AmplifyOptions{Flow: flow, Faults: "timeout"}); err == nil || !strings.Contains(err.Error(), "only applies to calls to outside services") {
		t.Errorf("error = %v", err)
	}
}

func TestAddressFromTheAppsOwnFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("SET_ALREADY", "x")
	for _, a := range pgseam.Find(os.Environ()) { // whoever runs the tests may have one
		for _, name := range a.Names() {
			t.Setenv(name, "")
		}
	}
	write(".env", "# settings\nexport ORDERS_DB=\"postgres://a:p#1@localhost:5432/x\" # main\nPLAIN=one two # note\nSET_ALREADY=no\nWITH=${OTHER}/x\nnot a setting\n")
	write(".env.local", "PLAIN='first'\n")
	if got := strings.Join(dotenv(dir), "|"); got != "PLAIN=first|ORDERS_DB=postgres://a:p#1@localhost:5432/x" {
		t.Errorf("got %s", got)
	}
	r := &Runner{Dir: dir, Config: config.Default()}
	if err := r.checkDatabases(); err != nil {
		t.Errorf("a local database: %v", err)
	}
	write(".env.local", "ORDERS_DB=postgresql://u:secret@db.example.com/x\n")
	err := r.checkDatabases()
	if err == nil || !strings.Contains(err.Error(), "ORDERS_DB (in a .env file) points to db.example.com") || strings.Contains(err.Error(), "secret") {
		t.Errorf("a database far away: %v", err)
	}
	p, far, err := r.openDatabase()
	if p != nil || err != nil || len(far) != 1 {
		t.Errorf("it would be recorded: %v %v %v", p, far, err)
	}
}
