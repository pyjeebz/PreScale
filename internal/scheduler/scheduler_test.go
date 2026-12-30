package scheduler

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/store"
)

// shop is a pretend app. Like a real one, it only knows about its own request.
type shop struct {
	s *Scheduler
	// retries is how many times to ask again after a 429, and wait how long to sleep
	// first. The buggy version doesn't sleep.
	retries int
	wait    bool
	// orderTimeout is when to give up on an order and send it again.
	orderTimeout time.Duration
	// free skips the payment, so that all orders are made at once.
	free bool
	// late requests give up 11 to 14 ms after orderTimeout, as on a machine that stalls. That
	// is more than marginMS.
	late bool
	// heldUp is a request that hears of its timeouts 20 ms late, as when the machine stops one
	// thread for a moment and not the others.
	heldUp int
}

func (a shop) call(ctx context.Context, op string) Answer {
	return a.s.Do(ctx, Call{
		Seam: "http", Host: op, Operation: op, Payload: op, // each service has its own host
		Resolve: func(int) (int64, bool) { return 0, !strings.Contains(op, "unknown") },
	})
}

func (a shop) checkout(ctx context.Context, request int) string {
	ans := Answer{}
	if !a.free {
		ans = a.call(ctx, "POST /charges")
	}
	for range a.retries {
		if ans.Action != Reject429 {
			break
		}
		if a.wait {
			time.Sleep(time.Duration(ans.RetryAfterMS) * time.Millisecond)
		}
		ans = a.call(ctx, "POST /charges")
	}
	if ans.Action != Respond {
		return "503"
	}
	for range 2 {
		attempt, cancel := context.WithCancel(ctx)
		if a.orderTimeout > 0 {
			timeout := a.orderTimeout
			if a.late {
				timeout += 11*time.Millisecond + rand.N(3*time.Millisecond)
			}
			if request == a.heldUp {
				timeout += 20 * time.Millisecond
			}
			attempt, cancel = context.WithTimeout(ctx, timeout)
		}
		ans = a.call(attempt, "POST /orders")
		err := attempt.Err()
		cancel()
		if err == nil {
			break
		}
	}
	if ans.Action != Respond {
		return "502"
	}
	return "200"
}

func limits() config.Limits { return config.Limits{MaxInFlight: 10, RetryAfterMS: 200} }

// fair repeats a run while the machine is too busy for it, as the runner does. If that doesn't
// help, the report still says so.
func fair(t *testing.T, once func() Report) (rep Report) {
	const tries = 6
	for range tries {
		if rep = once(); rep.Disturbed == 0 && !rep.Starved {
			return rep
		}
	}
	t.Logf("the machine was too busy %d times in a row (starved %v, disturbed %d)", tries, rep.Starved, rep.Disturbed)
	return rep
}

// equal compares two runs of one seed. Runs on a machine that was too busy all the time prove
// nothing.
func equal(a, b Report) bool {
	busy := func(r Report) bool { return r.Starved || r.Disturbed > 0 }
	return busy(a) || busy(b) || reflect.DeepEqual(a, b)
}

func run(t *testing.T, opts Options, a shop, n int) Report {
	t.Helper()
	return fair(t, func() Report { return runOnce(t, opts, a, n) })
}

func runOnce(t *testing.T, opts Options, a shop, n int) Report {
	t.Helper()
	s := New(opts)
	a.s = s
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rep, err := s.Run(ctx, "POST /checkout", n, a.checkout)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// count returns how many events match, for the request that has the most.
func most(rep Report, operation string, statuses ...string) int {
	counts, top := map[string]int{}, 0
	for _, e := range rep.Events {
		for _, st := range statuses {
			if e.Operation == operation && e.Status == st {
				counts[e.LogicalRequestID]++
				top = max(top, counts[e.LogicalRequestID])
			}
		}
	}
	return top
}

func inboundStatuses(rep Report) map[string]int {
	got := map[string]int{}
	for _, e := range rep.Events {
		if e.Direction == "inbound" {
			got[e.Status]++
		}
	}
	return got
}

func TestLimitBreaksAtExactlyOneOver(t *testing.T) {
	buggy := shop{retries: 11}
	for seed := range int64(5) {
		under := run(t, Options{Seed: seed, Limits: limits()}, buggy, 10)
		if under.LimitTripped || under.PeakInFlight != 10 || !reflect.DeepEqual(inboundStatuses(under), map[string]int{"200": 10}) {
			t.Fatalf("seed %d, 10 copies: tripped=%v peak=%d %v", seed, under.LimitTripped, under.PeakInFlight, inboundStatuses(under))
		}
		over := run(t, Options{Seed: seed, Limits: limits()}, buggy, 11)
		if !over.LimitTripped || most(over, "POST /charges", "429") != 12 || inboundStatuses(over)["503"] != 1 {
			t.Fatalf("seed %d, 11 copies: tripped=%v, most 429s for one request=%d, %v", seed, over.LimitTripped, most(over, "POST /charges", "429"), inboundStatuses(over))
		}
	}
}

func TestWaitingForRetryAfterFixesTheStorm(t *testing.T) {
	rep := run(t, Options{Seed: 1, Limits: limits()}, shop{retries: 2, wait: true}, 15)
	if !rep.LimitTripped || inboundStatuses(rep)["200"] != 15 {
		t.Fatalf("tripped=%v %v", rep.LimitTripped, inboundStatuses(rep))
	}
	if got := most(rep, "POST /charges", "429", "ok"); got != 2 {
		t.Errorf("one request made %d payment calls, want 2", got)
	}
	for _, e := range rep.Events {
		if e.Operation == "POST /charges" && e.Status == "ok" && e.VirtualTSMS != 0 && e.VirtualTSMS != 205 {
			t.Errorf("%s retried at %d ms, want 205: the 429 at 5 plus a 200 ms sleep", e.LogicalRequestID, e.VirtualTSMS)
		}
	}
}

func TestSameSeedSameEvents(t *testing.T) {
	timeout := []config.Fault{{Type: "timeout", Match: "POST /orders", Call: 1}}
	for _, tt := range []struct {
		name string
		opts Options
		app  shop
		n    int
		runs int
	}{
		{"retry storm", Options{Seed: 4819, Limits: limits()}, shop{retries: 11}, 12, 100},
		{"app sleeps before retrying", Options{Seed: 4819, Limits: limits()}, shop{retries: 2, wait: true}, 13, 10},
		{"app gives up and retries", Options{Seed: 4819, Limits: limits(), Faults: timeout}, shop{orderTimeout: 250 * time.Millisecond}, 4, 10},
		{"slow answers above capacity", Options{Seed: 4819, Limits: config.Limits{SlowAbove: 2, SlowStepMS: 60}}, shop{}, 5, 10},
		{"answers too slow for the app", Options{Seed: 4819, Limits: config.Limits{SlowAbove: 2, SlowStepMS: 100}}, shop{orderTimeout: 250 * time.Millisecond, free: true}, 6, 10},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			want := run(t, tt.opts, tt.app, tt.n)
			var wg sync.WaitGroup
			for w := range 4 {
				wg.Go(func() {
					for i := w + 1; i < tt.runs; i += 4 {
						if got := run(t, tt.opts, tt.app, tt.n); !equal(got, want) {
							t.Errorf("run %d differs:\n%s", i+1, diff(want.Events, got.Events))
							return
						}
					}
				})
			}
			wg.Wait()
		})
	}
}

// Several requests can give up at the same moment. When they say so is up to the machine,
// and must not change what happens next.
func TestGivingUpTogether(t *testing.T) {
	opts := Options{Seed: 4819, Limits: config.Limits{SlowAbove: 2, SlowStepMS: 100}}
	app := shop{orderTimeout: 250 * time.Millisecond, free: true, late: true}
	want := run(t, opts, app, 6)
	for i := range 12 {
		if got := run(t, opts, app, 6); !equal(got, want) {
			t.Errorf("run %d differs:\n%s", i+2, diff(want.Events, got.Events))
		}
	}
}

// When one of them is heard of too late, the others have gone ahead. That can't be undone, but
// the run has to say so, or it would be taken for what the seed does.
func TestWrongOrderIsNoticed(t *testing.T) {
	timeout := []config.Fault{{Type: "timeout", Match: "POST /orders", Call: 1}}
	for _, tt := range []struct {
		name string
		opts Options
		app  shop
		n    int
		late []int // requests to hold up, one in each run
	}{
		{"all at the same moment", Options{Seed: 4819, Limits: config.Limits{SlowAbove: 2, SlowStepMS: 100}}, shop{free: true}, 6, []int{5, 2, 3}},
		{"a few ms apart", Options{Seed: 4819, Limits: limits(), Faults: timeout}, shop{}, 8, []int{2, 4, 6}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			once := func(heldUp int) (Report, bool) {
				a := tt.app
				a.orderTimeout, a.heldUp, a.s = 250*time.Millisecond, heldUp, New(tt.opts)
				rep, err := a.s.Run(t.Context(), "POST /checkout", tt.n, a.checkout)
				if err != nil {
					t.Fatal(err)
				}
				return rep, a.s.wrong
			}
			want, wrong := once(0)
			for range 5 {
				if !wrong && !want.Starved && want.Disturbed == 0 {
					break
				}
				want, wrong = once(0)
			}
			if wrong {
				t.Error("it says that the order is wrong when nothing was late")
			}
			changed := 0
			for _, r := range tt.late {
				got, _ := once(r)
				if reflect.DeepEqual(got.Events, want.Events) {
					continue
				}
				if changed++; !got.Starved && got.Disturbed == 0 {
					t.Errorf("req_%d gave up late and changed the order, and the run doesn't say so:\n%s", r, diff(want.Events, got.Events))
				}
			}
			if changed == 0 {
				t.Error("being late never changed the order, so this tested nothing")
			}
		})
	}
}

func diff(a, b []store.Event) string {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] && a[i].Direction == "outbound" { // inbound events only add these up
			return fmt.Sprintf("event %d\nfirst %+v\n  now %+v", i+1, a[i], b[i])
		}
	}
	return fmt.Sprintf("%d events, then %d", len(a), len(b))
}

func TestSeedsDiffer(t *testing.T) {
	a := run(t, Options{Seed: 1, Limits: limits()}, shop{retries: 11}, 11)
	b := run(t, Options{Seed: 2, Limits: limits()}, shop{retries: 11}, 11)
	if reflect.DeepEqual(a.Events, b.Events) {
		t.Error("two seeds gave the same schedule")
	}
}

func TestTimeoutFaultRepeatsTheWork(t *testing.T) {
	opts := Options{Seed: 3, Limits: limits(), Faults: []config.Fault{{Type: "timeout", Match: "POST /orders", Call: 1}}}
	rep := run(t, opts, shop{orderTimeout: 250 * time.Millisecond}, 1)
	if got := inboundStatuses(rep); got["200"] != 1 {
		t.Errorf("inbound = %v", got)
	}
	if lost, ok := most(rep, "POST /orders", "timeout"), most(rep, "POST /orders", "ok"); lost != 1 || ok != 1 {
		t.Errorf("orders done but unanswered = %d, answered = %d; want 1 and 1", lost, ok)
	}
	if rep.FaultsFired != 1 || rep.Disturbed != 0 {
		t.Errorf("faults fired = %d, disturbed = %d; want 1 and 0", rep.FaultsFired, rep.Disturbed)
	}
}

// The app gives up after 250 ms. Being a little over capacity must not set that off,
// and being far over must.
func TestLoadCausesTimeoutsOnlyWhenItShould(t *testing.T) {
	patient := shop{orderTimeout: 250 * time.Millisecond, free: true}
	busy := Options{Seed: 5, Limits: config.Limits{SlowAbove: 8, SlowStepMS: 20, MaxInFlight: 10, RetryAfterMS: 1000}}
	if rep := run(t, busy, patient, 10); most(rep, "POST /orders", "timeout") != 0 || rep.Disturbed != 0 {
		t.Errorf("10 copies: %d timeouts, disturbed %d; want none", most(rep, "POST /orders", "timeout"), rep.Disturbed)
	}
	swamped := Options{Seed: 5, Limits: config.Limits{SlowAbove: 8, SlowStepMS: 20}}
	if rep := run(t, swamped, patient, 30); most(rep, "POST /orders", "timeout") == 0 || rep.Disturbed != 0 {
		t.Errorf("30 copies: %d timeouts, disturbed %d; want some, and 0", most(rep, "POST /orders", "timeout"), rep.Disturbed)
	}
}

// db runs one transaction that holds its connection during a slow outside call, which is
// how pools run dry.
func db(ctx context.Context, s *Scheduler, conn string, patience time.Duration) string {
	statement := func(op string, holds bool) bool {
		ctx, cancel := context.WithTimeout(ctx, patience)
		defer cancel()
		ans := s.Do(ctx, Call{
			Seam: "pg", Host: "postgres", Operation: op, Payload: op + conn, Conn: conn, Holds: holds,
			Resolve: func(int) (int64, bool) { return 1, true },
		})
		return ans.Action == Respond && ctx.Err() == nil
	}
	if !statement("BEGIN", true) {
		return "503"
	}
	shop{s: s}.call(ctx, "GET /slow")
	statement("INSERT orders", true)
	statement("COMMIT", false)
	return "200"
}

func TestDatabasePool(t *testing.T) {
	waits := func(n int, patience time.Duration) (longest int64, rep Report) {
		rep = fair(t, func() Report {
			s := New(Options{Seed: 7, Limits: config.Limits{DBPool: 3}})
			var next atomic.Int64
			rep, err := s.Run(t.Context(), "POST /buy", n, func(ctx context.Context, _ int) string {
				return db(ctx, s, fmt.Sprint("conn", next.Add(1)), patience)
			})
			if err != nil {
				t.Fatal(err)
			}
			return rep
		})
		for _, e := range rep.Events {
			longest = max(longest, e.WaitedMS)
		}
		return longest, rep
	}
	if longest, rep := waits(3, time.Minute); longest != 0 || inboundStatuses(rep)["200"] != 3 {
		t.Errorf("3 requests for 3 places: longest wait %d ms, %v", longest, inboundStatuses(rep))
	}
	// Each one holds its place for a bit over 100 ms, so the 10th waits for three turns.
	longest, rep := waits(10, time.Minute)
	if longest < 300 || longest > 500 || inboundStatuses(rep)["200"] != 10 || rep.LimitTripped {
		t.Errorf("10 requests for 3 places: longest wait %d ms, %v", longest, inboundStatuses(rep))
	}
	for range 5 {
		if _, again := waits(10, time.Minute); !reflect.DeepEqual(again, rep) {
			t.Fatalf("the same seed gave different events:\n%s", diff(rep.Events, again.Events))
		}
	}
	// An app that only waits 250 ms for its turn turns people away, and that isn't our fault.
	_, rep = waits(10, 250*time.Millisecond)
	if got := inboundStatuses(rep); got["503"] == 0 || got["200"] < 6 || rep.Disturbed != 0 {
		t.Errorf("impatient app: %v, disturbed %d", got, rep.Disturbed)
	}
	for _, e := range rep.Events {
		if e.Status == "" {
			t.Errorf("event without a status: %+v", e)
		}
	}
}

func TestClosedConnectionGivesItsPlaceBack(t *testing.T) {
	s := New(Options{Limits: config.Limits{DBPool: 1}})
	_, err := s.Run(t.Context(), "POST /buy", 2, func(ctx context.Context, r int) string {
		conn := fmt.Sprint("conn", r)
		s.Do(ctx, Call{Seam: "pg", Host: "postgres", Operation: "BEGIN", Payload: conn, Conn: conn, Holds: true, Resolve: func(int) (int64, bool) { return 1, true }})
		s.Release("postgres", conn) // the app dropped it without a COMMIT
		return "200"
	})
	if err != nil {
		t.Errorf("the second request never got a place: %v", err)
	}
}

// Apps send timestamps and random IDs. They differ on every run, and must not change the
// schedule.
func TestTimingIgnoresWhatChangesOnEveryRun(t *testing.T) {
	once := func(stamp int) []store.Event {
		rep := fair(t, func() Report {
			s := New(Options{Seed: 3, Limits: limits()})
			rep, err := s.Run(t.Context(), "POST /buy", 12, func(ctx context.Context, r int) string {
				for _, op := range []string{"POST /a", "POST /b"} {
					s.Do(ctx, Call{
						Seam: "http", Host: "api", Operation: op, Request: r, Shape: op, Payload: fmt.Sprint(op, r, stamp),
						Resolve: func(int) (int64, bool) { return 0, true },
					})
				}
				return "200"
			})
			if err != nil {
				t.Fatal(err)
			}
			return rep
		})
		for i := range rep.Events {
			rep.Events[i].PayloadHash = ""
		}
		return rep.Events
	}
	if a, b := once(1), once(2); !reflect.DeepEqual(a, b) {
		t.Errorf("the schedule changed:\n%s", diff(a, b))
	}
}

// An app with one connection hands it to the next request before it replies to the last
// one. Nothing in the statement says who sends it.
func TestConnectionHandedToTheNextRequest(t *testing.T) {
	rep := fair(t, func() Report {
		s := New(Options{Seed: 1, Limits: config.Limits{DBPool: 5}})
		pool := make(chan bool, 1)
		pool <- true
		rep, err := s.Run(t.Context(), "POST /buy", 8, func(ctx context.Context, r int) string {
			<-pool
			owner := 0
			for _, op := range []string{"BEGIN", "COMMIT"} {
				s.Do(ctx, Call{
					Seam: "pg", Host: "postgres", Operation: op, Payload: op, Conn: "c", Holds: op == "BEGIN", Usual: 1, Request: owner, Detail: r,
					Resolve: func(req int) (int64, bool) { owner = req; return 1, true },
				})
			}
			pool <- true
			time.Sleep(time.Millisecond)
			return "200"
		})
		if err != nil {
			t.Fatal(err)
		}
		return rep
	})
	for i, e := range rep.Events {
		if r, ok := rep.Details[i].(int); ok && e.LogicalRequestID != requestID(r) {
			t.Errorf("%s of req_%d was taken for one of %s", e.Operation, r, e.LogicalRequestID)
		}
	}
}

// Logging in to a database takes longer than an app is given to react.
func TestLoginIsNotWaiting(t *testing.T) {
	s := New(Options{Limits: config.Limits{DBPool: 5}})
	rep, err := s.Run(t.Context(), "POST /buy", 2, func(ctx context.Context, r int) string {
		s.Opening(true)
		time.Sleep(150 * time.Millisecond)
		s.Opening(false)
		s.Do(ctx, Call{Seam: "pg", Host: "postgres", Operation: "SELECT 1", Payload: "x", Conn: fmt.Sprint(r), Detail: r, Resolve: func(int) (int64, bool) { return 1, true }})
		return "200"
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range rep.Events {
		if r, ok := rep.Details[i].(int); ok && (e.VirtualTSMS != 0 || e.LogicalRequestID != requestID(r)) {
			t.Errorf("req_%d: %+v, want it at 0 ms", r, e)
		}
	}
}

func TestOtherFaults(t *testing.T) {
	for _, tt := range []struct {
		fault   config.Fault
		inbound string
		event   string
	}{
		{config.Fault{Type: "status_500", Match: "POST /orders"}, "502", "500"},
		{config.Fault{Type: "status_429", Match: "POST /charges"}, "503", "429"},
		{config.Fault{Type: "disconnect", Match: "POST /orders", Call: 1}, "502", "disconnect"},
		{config.Fault{Type: "latency", DelayMS: 60}, "200", "ok"},
		{config.Fault{Type: "status_500", Match: "POST /orders", Call: 2}, "200", "ok"}, // never gets there
	} {
		rep := run(t, Options{Faults: []config.Fault{tt.fault}}, shop{}, 2)
		if got := inboundStatuses(rep); got[tt.inbound] != 2 {
			t.Errorf("%+v: inbound = %v, want two %s", tt.fault, got, tt.inbound)
		}
		if most(rep, "POST /charges", tt.event)+most(rep, "POST /orders", tt.event) == 0 {
			t.Errorf("%+v: no event has status %q", tt.fault, tt.event)
		}
		if fired := rep.FaultsFired > 0; fired == (tt.fault.Call == 2) {
			t.Errorf("%+v: faults fired = %d", tt.fault, rep.FaultsFired)
		}
	}
}

func TestDuplicateWebhookIsOneLogicalRequest(t *testing.T) {
	rep := run(t, Options{Faults: []config.Fault{{Type: "duplicate_webhook"}}}, shop{}, 1)
	if got := most(rep, "POST /checkout", "200"); got != 2 {
		t.Errorf("req_1 was delivered %d times, want 2", got)
	}
	if got := most(rep, "POST /orders", "ok"); got != 2 {
		t.Errorf("req_1 made %d orders, want 2", got)
	}
}

func TestPerMinuteLimit(t *testing.T) {
	rep := run(t, Options{Limits: config.Limits{RPM: 3, RetryAfterMS: 1}}, shop{}, 4)
	var waits []int64
	s := New(Options{Limits: config.Limits{RPM: 1, RetryAfterMS: 1}})
	_, err := s.Run(context.Background(), "GET /", 1, func(ctx context.Context, _ int) string {
		for range 2 {
			waits = append(waits, shop{s: s}.call(ctx, "GET /x").RetryAfterMS)
		}
		return "200"
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := inboundStatuses(rep); got["503"] == 0 || !rep.LimitTripped {
		t.Errorf("the 4th call in a minute got through: %v", got)
	}
	if waits[0] != 0 || waits[1] < 59_000 || waits[1] > 60_000 {
		t.Errorf("Retry-After = %v, want about a minute for the second call", waits)
	}
}

func TestParallelCallsBelongToTheirRequest(t *testing.T) {
	rep := fair(t, func() Report {
		s := New(Options{Seed: 9, Parallel: true})
		rep, err := s.Run(context.Background(), "GET /page", 5, func(ctx context.Context, _ int) string {
			var wg sync.WaitGroup
			for _, op := range []string{"GET /a", "GET /b", "GET /c"} {
				wg.Go(func() { shop{s: s}.call(ctx, op) })
			}
			wg.Wait()
			return "200"
		})
		if err != nil {
			t.Fatal(err)
		}
		return rep
	})
	for _, op := range []string{"GET /a", "GET /b", "GET /c"} {
		if got := most(rep, op, "ok"); got != 1 {
			t.Errorf("one request was given %d of %s, want 1", got, op)
		}
	}
}

func TestWorkAfterTheReplyIsCaught(t *testing.T) {
	s := New(Options{})
	var wg sync.WaitGroup
	rep, err := s.Run(context.Background(), "POST /signup", 1, func(context.Context, int) string {
		wg.Go(func() {
			time.Sleep(10 * time.Millisecond)
			shop{s: s}.call(context.Background(), "POST /email")
		})
		return "200"
	})
	wg.Wait()
	if err != nil || most(rep, "POST /email", "ok") != 1 {
		t.Errorf("events = %+v, %v", rep.Events, err)
	}
}

// A webhook handler often replies first and does the work after that. What it does when a call
// fails counts as much as before the reply.
func TestRetriesAfterTheReplyAreCaught(t *testing.T) {
	broken := []config.Fault{{Type: "status_500", Match: "POST /email"}}
	for _, tt := range []struct {
		name   string
		opts   Options
		n      int
		wait   time.Duration
		status string
	}{
		{"a broken service", Options{Seed: 1, Faults: broken}, 1, 200 * time.Millisecond, "500"},
		{"a broken service, two at once", Options{Seed: 1, Faults: broken}, 2, 200 * time.Millisecond, "500"},
		{"too many at once", Options{Seed: 1, Limits: limits()}, 11, 5 * time.Millisecond, "429"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			for range 2 {
				rep := fair(t, func() Report {
					s := New(tt.opts)
					var wg sync.WaitGroup
					rep, err := s.Run(t.Context(), "POST /signup", tt.n, func(context.Context, int) string {
						wg.Go(func() {
							for range 12 {
								if (shop{s: s}).call(context.Background(), "POST /email").Action == Respond {
									return
								}
								time.Sleep(tt.wait)
							}
						})
						return "202"
					})
					if err != nil {
						t.Fatal(err)
					}
					wg.Wait()
					return rep
				})
				if got := most(rep, "POST /email", tt.status); got != 12 {
					t.Errorf("one request tried %d times, want 12", got)
				}
			}
		})
	}
}

func TestUnknownCallIsNotReachingTheSeam(t *testing.T) {
	s := New(Options{})
	var got Answer
	rep, err := s.Run(context.Background(), "GET /", 1, func(ctx context.Context, _ int) string {
		got = shop{s: s}.call(ctx, "GET /unknown")
		return "500"
	})
	if err != nil || got.Action != Unmatched || rep.Unmatched != 1 || rep.SeamReached {
		t.Errorf("answer = %+v, report = %+v, %v", got, rep, err)
	}
}

func TestStuckAppIsReported(t *testing.T) {
	s := New(Options{Stall: 100 * time.Millisecond})
	_, err := s.Run(context.Background(), "GET /", 2, func(ctx context.Context, r int) string {
		if r == 2 {
			<-ctx.Done()
		}
		return "200"
	})
	if err == nil || !strings.Contains(err.Error(), "req_2") || strings.Contains(err.Error(), "req_1") {
		t.Errorf("error = %v, want it to name req_2 only", err)
	}
}

func TestCancelAndLateCalls(t *testing.T) {
	s := New(Options{})
	ctx, cancel := context.WithCancel(context.Background())
	_, err := s.Run(ctx, "GET /", 1, func(ctx context.Context, _ int) string {
		cancel()
		<-ctx.Done()
		return ""
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v", err)
	}
	if got := (shop{s: s}).call(context.Background(), "GET /late"); got.Action != Closed {
		t.Errorf("a call after the run got %+v", got)
	}
}

// A statement can wait for a lock inside the database, for as long as the machine likes. That
// is no time in which the app did something.
func TestWaitingForALockTakesNoTime(t *testing.T) {
	for i := range 4 {
		rep := fair(t, func() Report {
			s := New(Options{Seed: 3, Limits: config.Limits{DBPool: 10}})
			rep, err := s.Run(t.Context(), "POST /order", 4, func(ctx context.Context, request int) string {
				conn := fmt.Sprint("conn_", request)
				for step, op := range []string{"BEGIN", "UPDATE stock", "COMMIT"} {
					detail := new(int)
					s.Do(ctx, Call{Seam: "pg", Host: "postgres", Operation: op, Payload: op, Request: request, Conn: conn, Holds: step < 2, Detail: detail,
						Resolve: func(int) (int64, bool) { return 1, true }})
					if step == 1 && request > 1 {
						time.Sleep(time.Duration(i*(40+30*request)) * time.Millisecond)
					}
					s.Answered(detail)
				}
				return "200"
			})
			if err != nil {
				t.Fatal(err)
			}
			return rep
		})
		if rep.Starved {
			continue
		}
		for _, e := range rep.Events {
			if e.VirtualTSMS+e.DurationMS > 60 || e.WaitedMS > 0 {
				t.Errorf("run %d: %+v took the time that the lock did", i+1, e)
			}
		}
	}
}
