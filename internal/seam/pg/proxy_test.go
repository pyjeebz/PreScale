package pgseam

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/scheduler"
	"github.com/pyjeebz/prescale/internal/seam/pg/pgtest"
)

// gate lets a test decide about each statement.
type gate struct {
	decide func(ctx context.Context, c scheduler.Call) scheduler.Action

	mu       sync.Mutex
	seen     []*Statement
	released int
	opening  int
}

func (g *gate) Do(ctx context.Context, c scheduler.Call) scheduler.Answer {
	c.Resolve(1)
	g.mu.Lock()
	g.seen = append(g.seen, c.Detail.(*Statement))
	g.mu.Unlock()
	if g.decide != nil {
		return scheduler.Answer{Action: g.decide(ctx, c)}
	}
	return scheduler.Answer{Action: scheduler.Respond}
}

func (g *gate) Release(string, string) { g.mu.Lock(); g.released++; g.mu.Unlock() }
func (g *gate) Opening(started bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.opening--; started {
		g.opening += 2
	}
}

// outcomes lists the inserts that got to the gate, with a minus for those without effect.
func (g *gate) outcomes() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, st := range g.seen {
		if strings.HasPrefix(st.Operation, "INSERT") {
			out = append(out, map[bool]string{true: "-", false: "+"}[st.NoEffect()])
		}
	}
	return strings.Join(out, "")
}

func fail(prefix string) func(context.Context, scheduler.Call) scheduler.Action {
	return func(_ context.Context, c scheduler.Call) scheduler.Action {
		if strings.HasPrefix(c.Operation, prefix) {
			return scheduler.Fail500
		}
		return scheduler.Respond
	}
}

// servers runs a test against the pretend server, and against a real one if
// PRESCALE_TEST_POSTGRES has the URL of one that asks for no password.
func servers(t *testing.T, test func(t *testing.T, url string)) {
	t.Run("pretend", func(t *testing.T) {
		s, err := pgtest.Start()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		test(t, s.URL())
	})
	if url := os.Getenv("PRESCALE_TEST_POSTGRES"); url != "" {
		t.Run("real", func(t *testing.T) {
			c, err := pgtest.Dial(url)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if _, err := c.Query("DROP TABLE IF EXISTS a, b_once; CREATE TABLE a (v text); CREATE TABLE b_once (v text UNIQUE)"); err != nil {
				t.Fatal(err)
			}
			test(t, url)
		})
	}
}

func start(t *testing.T, url string, g *gate) (p *Proxy, through string) {
	t.Helper()
	p, err := Listen(Find([]string{"U=" + url}), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	if g != nil {
		p.Use(&Run{Gate: g})
	}
	return p, strings.TrimPrefix(p.Env()[0], "U=")
}

func dial(t *testing.T, url string) *pgtest.Client {
	t.Helper()
	c, err := pgtest.Dial(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Drop)
	return c
}

// want runs statements and compares what comes back: a tag, or an error's code.
func want(t *testing.T, c *pgtest.Client, extended bool, pairs ...string) {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		run := c.Query
		if extended {
			run = func(sql string) (string, error) { return c.Exec(sql) }
		}
		got, err := run(pairs[i])
		if err != nil {
			got = strings.TrimPrefix(got+","+strings.Fields(err.Error())[0], ",")
		}
		if got != pairs[i+1] {
			t.Errorf("%s\n got %s, want %s", pairs[i], got, pairs[i+1])
		}
	}
}

func TestOutcomes(t *testing.T) {
	servers(t, func(t *testing.T, url string) {
		for _, extended := range []bool{false, true} {
			g := &gate{}
			p, through := start(t, url, g)
			c := dial(t, through)
			v := fmt.Sprintf("x%v", extended)
			want(t, c, extended,
				"INSERT INTO b_once VALUES ('"+v+"')", "INSERT 0 1",
				"INSERT INTO b_once VALUES ('"+v+"') ON CONFLICT DO NOTHING", "INSERT 0 0",
				"INSERT INTO b_once VALUES ('"+v+"')", "23505",
				"BEGIN", "BEGIN", "INSERT INTO a VALUES ('1')", "INSERT 0 1", "COMMIT", "COMMIT",
				"BEGIN", "BEGIN", "INSERT INTO a VALUES ('2')", "INSERT 0 1", "ROLLBACK", "ROLLBACK",
				"BEGIN", "BEGIN", "INSERT INTO a VALUES ('3')", "INSERT 0 1", "INSERT INTO b_once VALUES ('"+v+"')", "23505", "INSERT INTO a VALUES ('4')", "25P02", "COMMIT", "ROLLBACK",
				"BEGIN", "BEGIN", "INSERT INTO a VALUES ('5')", "INSERT 0 1", "SAVEPOINT s", "SAVEPOINT", "INSERT INTO a VALUES ('6')", "INSERT 0 1",
				"ROLLBACK TO s", "ROLLBACK", "INSERT INTO a VALUES ('7')", "INSERT 0 1", "COMMIT", "COMMIT",
				"BEGIN", "BEGIN", "INSERT INTO a VALUES ('8')", "INSERT 0 1",
			)
			c.Drop() // so number 8 is never committed
			p.Close()
			if got := g.outcomes(); got != "+--"+"+"+"-"+"---"+"+-+"+"-" {
				t.Errorf("extended %v: %s", extended, got)
			}
			if g.released != 1 || g.opening != 0 {
				t.Errorf("released %d times, %d still opening", g.released, g.opening)
			}
		}
	})
}

func TestSeveralAtOnce(t *testing.T) {
	servers(t, func(t *testing.T, url string) {
		g := &gate{}
		p, through := start(t, url, g)
		c := dial(t, through)
		want(t, c, false,
			"BEGIN; INSERT INTO a VALUES ('1'); COMMIT", "BEGIN,INSERT 0 1,COMMIT",
			"INSERT INTO a VALUES ('2'); nonsense; INSERT INTO a VALUES ('3')", map[bool]string{true: "INSERT 0 1,42601", false: "42601"}[strings.Contains(t.Name(), "pretend")],
		)
		in := func(v string) pgtest.Statement {
			return pgtest.Statement{SQL: "INSERT INTO b_once VALUES ($1)", Params: []string{v}}
		}
		if tags, err := c.Batch(in("p"), in("q")); err != nil || tags != "INSERT 0 1,INSERT 0 1" {
			t.Errorf("batch: %s, %v", tags, err)
		}
		if tags, err := c.Batch(in("r"), in("p"), in("s")); err == nil || tags != "INSERT 0 1" {
			t.Errorf("batch with a mistake: %s, %v", tags, err)
		}
		if _, err := c.Query("SELECT 1"); err != nil {
			t.Error(err)
		}
		p.Close()
		if got := g.outcomes(); got != "+"+"--"+"++"+"---" {
			t.Errorf("outcomes %s", got)
		}
	})
}

func TestInjectedErrors(t *testing.T) {
	servers(t, func(t *testing.T, url string) {
		for _, extended := range []bool{false, true} {
			_, through := start(t, url, &gate{decide: fail("INSERT")})
			want(t, dial(t, through), extended,
				"INSERT INTO a VALUES ('no')", "40001", "SELECT 1 FROM a", "SELECT "+rows(t, url),
				"BEGIN", "BEGIN", "INSERT INTO a VALUES ('no')", "40001", "SELECT 1 FROM a", "25P02", "ROLLBACK", "ROLLBACK", "BEGIN", "BEGIN", "COMMIT", "COMMIT",
			)
			// A real failed COMMIT ends the transaction, so the next statement works.
			g := &gate{decide: fail("COMMIT")}
			p, through := start(t, url, g)
			want(t, dial(t, through), extended, "BEGIN", "BEGIN", "INSERT INTO a VALUES ('no')", "INSERT 0 1", "COMMIT", "40001", "INSERT INTO a VALUES ('yes')", "INSERT 0 1")
			p.Close()
			if got := g.outcomes(); got != "-+" {
				t.Errorf("extended %v: %s", extended, got)
			}
		}
	})
}

func rows(t *testing.T, url string) string {
	t.Helper()
	got, err := dial(t, url).Query("SELECT 1 FROM a")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(got, "SELECT ")
}

func TestStatementsRunInTheOrderOfTheGate(t *testing.T) {
	s, err := pgtest.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	arrived := make(chan string, 3)
	let := map[string]chan bool{"1": make(chan bool), "2": make(chan bool), "3": make(chan bool)}
	g := &gate{decide: func(_ context.Context, c scheduler.Call) scheduler.Action {
		arrived <- c.Operation
		<-let[strings.TrimPrefix(c.Operation, "INSERT t")]
		return scheduler.Respond
	}}
	_, through := start(t, s.URL(), g)
	done := make(chan error, 3)
	for i := 1; i <= 3; i++ {
		c := dial(t, through)
		go func() {
			_, err := c.Exec(fmt.Sprintf("INSERT INTO t%d VALUES ($1)", i), "x")
			done <- err
		}()
		<-arrived
	}
	for _, n := range []string{"2", "3", "1"} {
		let[n] <- true
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if got := strings.Join(s.Log(), "\n"); got != "INSERT INTO t2 VALUES ($1)\nINSERT INTO t3 VALUES ($1)\nINSERT INTO t1 VALUES ($1)" {
		t.Errorf("order:\n%s", got)
	}
}

func TestGivingUp(t *testing.T) {
	s, err := pgtest.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	waiting, ended := make(chan bool, 1), make(chan bool, 1)
	g := &gate{decide: func(ctx context.Context, c scheduler.Call) scheduler.Action {
		if !strings.HasPrefix(c.Operation, "INSERT") {
			return scheduler.Respond
		}
		waiting <- true
		<-ctx.Done()
		ended <- true
		return scheduler.Closed
	}}
	_, through := start(t, s.URL(), g)
	soon := func(what string, c <-chan bool) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(5 * time.Second):
			t.Fatal(what)
		}
	}

	// A cancel request reaches a statement at the gate, and the connection stays usable.
	c := dial(t, through)
	canceled := make(chan bool, 1)
	go func() {
		soon("never got to the gate", waiting)
		canceled <- c.Cancel() == nil
	}()
	want(t, c, true, "INSERT INTO a VALUES ('1')", "57014", "BEGIN", "BEGIN")
	soon("the cancel request never ended", canceled)
	soon("the gate never heard", ended)

	// A cancel request for a statement that is running goes to the database.
	sleeper := dial(t, through)
	go func() {
		for !strings.Contains(strings.Join(s.Log(), " "), "pg_sleep") {
			time.Sleep(time.Millisecond)
		}
		canceled <- sleeper.Cancel() == nil
	}()
	want(t, sleeper, false, "SELECT pg_sleep(9)", "57014")

	// The app goes away.
	gone := make(chan bool, 1)
	go func() { _, _ = c.Exec("INSERT INTO a VALUES ('2')"); gone <- true }()
	soon("never got to the gate", waiting)
	c.Drop()
	soon("the gate never heard", ended)
	soon("the client never ended", gone)
	if got := s.Rows("a"); len(got) != 0 {
		t.Errorf("a statement that was given up on ran: %v", got)
	}
}

func TestDisconnectAndNoDatabase(t *testing.T) {
	s, err := pgtest.Start()
	if err != nil {
		t.Fatal(err)
	}
	p, through := start(t, s.URL(), &gate{decide: func(context.Context, scheduler.Call) scheduler.Action { return scheduler.Disconnect }})
	c := dial(t, through)
	if _, err := c.Query("INSERT INTO a VALUES ('1')"); err == nil {
		t.Error("the connection survived")
	}
	if len(s.Log()) != 0 {
		t.Errorf("the statement ran: %v", s.Log())
	}
	p.Use(nil)
	want(t, dial(t, through), false, "INSERT INTO a VALUES ('1')", "INSERT 0 1") // no gate, no rules
	s.Close()
	if _, err := pgtest.Dial(through); err == nil || !strings.Contains(err.Error(), "prescale can't reach the database at") {
		t.Errorf("error = %v", err)
	}
}
