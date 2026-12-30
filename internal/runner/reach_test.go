package runner

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/scheduler"
	httpseam "github.com/pyjeebz/prescale/internal/seam/http"
	"github.com/pyjeebz/prescale/internal/seam/pg/pgtest"
	"github.com/pyjeebz/prescale/internal/store"
)

// till is a checkout that charges the card and makes the order. mode says what else it does,
// and how it was changed after the recording. "storm" is the bug: 12 tries on a 429.
func till(mode string) http.HandlerFunc {
	has := func(word string) bool { return slices.Contains(strings.Split(mode, ", "), word) }
	var client http.Client
	if has("hasty") {
		client.Timeout = 300 * time.Millisecond
	}
	var mu sync.Mutex
	inside, count, handled, login := 0, 0, map[string]bool{}, sync.Once{}
	// call returns the status of the last try, or 0 if there was no answer.
	call := func(tries int, method, url, body string) (status int) {
		for range tries {
			status = 0
			req, _ := http.NewRequest(method, "http://"+url, strings.NewReader(body))
			resp, err := client.Do(req)
			if err != nil {
				return 0
			}
			resp.Body.Close()
			if status = resp.StatusCode; status != http.StatusTooManyRequests {
				break
			}
		}
		return status
	}
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent := string(body)
		mu.Lock()
		inside, count = inside+1, count+1
		busy, first, again := inside > 5, count == 1, handled[sent]
		handled[sent] = true
		mu.Unlock()
		defer func() {
			mu.Lock()
			inside--
			mu.Unlock()
		}()
		paid, _ := os.ReadFile("paid")

		if has("limiter") && busy {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if has("token") {
			login.Do(func() { call(1, "POST", "api.localhost/oauth/token", "client=shop") })
		}
		if has("stock") {
			call(1, "GET", "stock.localhost/v1/stock?sku=mug", "")
		} else if has("stock storm") {
			call(12, "GET", "stock.localhost/v1/stock?sku=mug", "")
		}
		switch {
		case has("skip"), has("event") && again, has("first") && !first,
			has("only cart_1") && !strings.Contains(sent, `"cart_1"`),
			has("remember") && strings.Contains(string(paid), sent+"\n"):
			return
		case has("broken"):
			w.WriteHeader(http.StatusInternalServerError)
			return
		case has("unavailable"):
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		tries := 3
		if has("storm") {
			tries = 12
		}
		if status := call(tries, "POST", "api.localhost/v1/charges", sent); status != http.StatusOK {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if has("remember") {
			mu.Lock()
			f, _ := os.OpenFile("paid", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			_, _ = f.WriteString(sent + "\n")
			f.Close()
			mu.Unlock()
		}
		if has("no order") {
			return
		}
		if status := call(3, "POST", "orders.localhost/v1/orders", sent); status != http.StatusOK || has("sorry") {
			w.WriteHeader(http.StatusBadGateway)
		}
	}
}

// recorded returns a flow with one call for each "METHOD host/path body".
func recorded(flow store.Flow, path, body string, calls ...string) store.Flow {
	flow.Trigger.Request.URL, flow.Trigger.Request.Body = "http://127.0.0.1"+path, store.Body(body)
	flow.Calls = nil
	for i, c := range calls {
		part := append(strings.SplitN(c, " ", 3), "")
		flow.Calls = append(flow.Calls, store.Call{Seq: i + 1, Seam: "http", Exchange: store.Exchange{
			Request:  store.Request{Method: part[0], URL: "http://" + part[1], Body: store.Body(part[2])},
			Response: store.Response{Status: 200, Body: store.Body("{}")},
		}})
	}
	return flow
}

const cart = `{"cart_id":"cart_1"}`

// setupTill returns a recording of the till. first are calls it makes before the charge.
func setupTill(t *testing.T, mode string, first ...string) (*Runner, store.Flow) {
	t.Helper()
	r, flow := setup(t, mode, nil)
	return r, recorded(flow, "/till", cart, append(first, "POST api.localhost/v1/charges "+cart, "POST orders.localhost/v1/orders "+cart)...)
}

const stock = "GET stock.localhost/v1/stock?sku=mug"

// storm finds the bug of the till, and returns the failure as it is after saving it.
func storm(t *testing.T, r *Runner, flow store.Flow) store.Run {
	t.Helper()
	res, err := amplify(t, r, flow, 40)
	if err != nil || res.Run.Status != store.StatusFail || res.Run.Violations[0].Type != "retry_amplification" {
		t.Fatalf("result %+v %+v, %v", res.Run.Outcome, res.Run.Violations, err)
	}
	saved, err := r.Store.LoadRun(res.Run.Seed)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func check(t *testing.T, name string, res Result, err error, reason, detail string) {
	t.Helper()
	want := store.StatusInconclusive
	if reason == "" {
		want = store.StatusPass
	}
	got := res.Run.Outcome
	if err != nil || res.Run.Status != want || reason != "" && got.Reason != reason || !strings.Contains(got.Detail, detail) || got.SeamReached != (reason == "" || reason == store.ReasonReplyChanged) {
		t.Errorf("%s: %s %+v, %v", name, res.Run.Status, got, err)
	}
}

// Every one of these keeps the rules. Only some of them are a fix.
func TestPassMeansThatEveryRequestGotThere(t *testing.T) {
	for _, tt := range []struct {
		first []string // calls before the charge
		modes [][3]string
	}{
		{nil, [][3]string{
			{"3 tries", "", ""},
			{"limiter", "", ""}, // "too busy" is a fine answer
			{"skip", store.ReasonSeamUnmatched, "11 of 11 requests never made POST /v1/charges"},
			{"unavailable", store.ReasonSeamUnmatched, "11 of 11 requests never made POST /v1/charges, which is in the recording. The app sent the reply 503"},
			{"first", store.ReasonSeamUnmatched, "10 of 11 requests never made POST /v1/charges"},
			{"no order", store.ReasonSeamUnmatched, "11 of 11 requests never made POST /v1/orders"},
		}},
		{[]string{stock}, [][3]string{
			{"stock, 3 tries", "", ""},
			{"stock, skip", store.ReasonSeamUnmatched, " requests never made POST /v1/charges"},
			{"stock, broken", store.ReasonSeamUnmatched, "The app sent the reply 500, and the recording has 200."},
		}},
	} {
		mode := "storm"
		if len(tt.first) > 0 {
			mode = "stock, storm"
		}
		r, flow := setupTill(t, mode, tt.first...)
		saved := storm(t, r, flow)
		for _, m := range tt.modes {
			t.Setenv(testApp, m[0])
			res, err := r.Replay(context.Background(), saved, flow)
			check(t, m[0], res, err, m[1], m[2])
		}
	}
}

// A bad answer to one of its own calls is a good reason for a request to stop.
func TestStoppingAfterABadAnswer(t *testing.T) {
	r, flow := setupTill(t, "hasty, stock", stock)
	for _, faults := range []string{"timeout", "disconnect", "rate-limit", "server-error"} {
		res, err := r.Amplify(context.Background(), AmplifyOptions{Flow: flow, Faults: faults})
		check(t, faults, res, err, "", "")
	}
}

func TestSkippingARepeatedWebhook(t *testing.T) {
	r, flow := setupTill(t, "event")
	res, err := r.Amplify(context.Background(), AmplifyOptions{Flow: flow, Faults: "webhook-dup"})
	check(t, "one webhook, twice", res, err, "", "")

	// Copies with nothing to tell them apart are repeats as well. The only ID here is one that
	// the payment service made up.
	flow = recorded(flow, "/till", "{}", "POST api.localhost/v1/charges {}", "POST orders.localhost/v1/orders {}")
	flow.Calls[0].Response.Body = store.Body(`{"id":"ch_12"}`)
	res, err = amplify(t, r, flow, 8)
	check(t, "one webhook, 8 times", res, err, "", "")
}

func TestWarmUpNoticesAnotherReply(t *testing.T) {
	for mode, want := range map[string][2]string{
		"stock, broken": {store.ReasonSeamUnmatched, "The request never made POST /v1/charges, which is in the recording. The app sent the reply 500, and the recording has 200."},
		"stock, sorry":  {store.ReasonReplyChanged, "With one request and nothing going wrong, the app sent the reply 502, and the recording has 200."},
	} {
		r, flow := setupTill(t, mode, stock)
		res, err := amplify(t, r, flow, 20)
		check(t, mode, res, err, want[0], want[1])
	}
}

func TestCustomersFromAnEarlierRun(t *testing.T) {
	r, flow := setupTill(t, "storm")
	saved := storm(t, r, flow)
	t.Setenv(testApp, "remember")
	res, err := r.Replay(context.Background(), saved, flow)
	check(t, "first replay", res, err, "", "")
	res, err = r.Replay(context.Background(), saved, flow)
	check(t, "second replay", res, err, store.ReasonSeamUnmatched, "10 of 11 requests never made POST /v1/charges, which is in the recording. If the app remembers something from an earlier run, set target.reset_cmd")
	r.Config.Target.ResetCmd = "echo nobody> paid"
	res, err = r.Replay(context.Background(), saved, flow)
	check(t, "with reset_cmd", res, err, "", "")
}

func TestReplayOfAnotherRecording(t *testing.T) {
	r, flow := setupTill(t, "storm")
	flow.RecordedAt = time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	saved := storm(t, r, flow)
	if res, err := r.Replay(context.Background(), saved, flow); err != nil || res.Run.Status != store.StatusFail || len(res.Notes) != 0 {
		t.Errorf("the same recording: %s, notes %q, %v", res.Run.Status, res.Notes, err)
	}
	other := recorded(flow, "/stock", "", stock)
	other.RecordedAt = flow.RecordedAt.Add(time.Hour)
	res, err := r.Replay(context.Background(), saved, other)
	check(t, "another recording", res, err, store.ReasonSeamUnmatched, "No request made POST /v1/charges, and that is the call that broke.")
	if notes := strings.Join(res.Notes, " "); !strings.Contains(notes, "from the recording of 2026-12-01 09:30:00") || !strings.Contains(notes, "the one of 2026-12-01 10:30:00") {
		t.Errorf("notes %q", res.Notes)
	}
	saved.Config.FlowRecordedAt = time.Time{} // a file from an earlier version
	if res, _ = r.Replay(context.Background(), saved, other); len(res.Notes) != 0 {
		t.Errorf("an old file: notes %q", res.Notes)
	}
}

func TestReplayWithOtherRules(t *testing.T) {
	r, flow := setupTill(t, "storm")
	saved := storm(t, r, flow)
	r.Config.Invariants.MaxRetryAmplification = 50
	res, err := r.Replay(context.Background(), saved, flow)
	check(t, "a looser rule", res, err, "", "")
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "max_retry_amplification was 3 and is now 50.") {
		t.Errorf("notes %q", res.Notes)
	}
	saved.Config.Rules = config.Invariants{} // a file from an earlier version
	if res, err = r.Replay(context.Background(), saved, flow); err != nil || strings.Contains(strings.Join(res.Notes, " "), "rules") {
		t.Errorf("an old file: notes %q, %v", res.Notes, err)
	}
}

// The rule can be about a call that only reads.
func TestTheCallThatBrokeIsGone(t *testing.T) {
	r, flow := setupTill(t, "stock storm", stock)
	saved := storm(t, r, flow)
	t.Setenv(testApp, "3 tries")
	res, err := r.Replay(context.Background(), saved, flow)
	check(t, "no stock", res, err, store.ReasonSeamUnmatched, "No request made GET /v1/stock, and that is the call that broke.")
}

func TestCallsThatRequestsShare(t *testing.T) {
	r, flow := setupTill(t, "token", "POST api.localhost/oauth/token client=shop")
	res, err := amplify(t, r, flow, 8)
	check(t, "one login for all", res, err, "", "")

	// Work that is done once, whoever asks, isn't shared.
	r, flow = setupTill(t, "first")
	res, err = amplify(t, r, flow, 8)
	check(t, "only the first request", res, err, store.ReasonSeamUnmatched, "1 of 2 requests never made POST /v1/charges")
}

// Without an ID in a call, it can be put down to the wrong request. Only the sum is sure.
func TestWhoseCallItWasIsAGuess(t *testing.T) {
	_, flow := setupTill(t, "")
	b := &bench{flow: flow, goals: goals(flow, nil)[:1], copies: httpseam.NewCopies(flow, httpseam.UsualNames)}
	for name, tt := range map[string]struct {
		by   []string // the requests that the calls were put down to
		own  bool     // whether that is sure
		want string
	}{
		"one each":            {[]string{"req_1", "req_2"}, true, ""},
		"both from one":       {[]string{"req_1", "req_1"}, true, "1 of 2 requests never made"},
		"both seem to be one": {[]string{"req_1", "req_1"}, false, ""},
		"one is missing":      {[]string{"req_1"}, false, "1 of 2 requests never made"},
	} {
		var rep scheduler.Report
		add := func(e store.Event, detail any) {
			rep.Events, rep.Details = append(rep.Events, e), append(rep.Details, detail)
		}
		for _, id := range []string{"req_1", "req_2"} {
			add(store.Event{LogicalRequestID: id, Direction: "inbound", Status: "200"}, nil)
		}
		for _, id := range tt.by {
			add(store.Event{LogicalRequestID: id, Direction: "outbound", Seam: "http", Operation: "POST /v1/charges", Status: "ok"}, &httpseam.Detail{Route: b.goals[0].route, Own: tt.own})
		}
		if got := b.missed(plan{}, rep, b.visits(rep)); (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
	}
}

// Which call was refused to whom is a guess as well. There is room for 2 calls at once here, and
// the app asks two services at the same time, up to 3 times each.
func TestWhoWasRefusedIsAGuess(t *testing.T) {
	_, flow := setup(t, "plain", nil)
	flow = recorded(flow, "/quotes", cart, "POST air.localhost/quotes {}", "POST sea.localhost/quotes {}")
	b := &bench{flow: flow, goals: goals(flow, nil), copies: httpseam.NewCopies(flow, httpseam.UsualNames)}
	type calls struct {
		by, to string
		ok     bool
		times  int // one after another
	}
	// 2 and 4 were refused. The calls of 2 were put down to 4, and one of 3 to 2. That is what
	// happened in a run on a busy machine.
	wrong := []calls{
		{"1", "air", true, 1}, {"1", "sea", true, 1}, {"3", "air", true, 1}, {"2", "sea", true, 1},
		{"4", "air", false, 3}, {"4", "air", false, 3}, {"4", "sea", false, 3}, {"4", "sea", false, 3},
	}
	for name, tt := range map[string]struct {
		sent  int // how often each request was delivered
		calls []calls
		want  string
	}{
		"all of them asked": {1, wrong, ""},
		// Then 4 calls at once can be from only 2 requests.
		"each was delivered twice": {2, wrong, "1 of 4 requests never made POST /quotes"},
		"one never asked": {1, []calls{
			{"1", "air", true, 1}, {"1", "sea", true, 1}, {"3", "air", true, 1}, {"3", "sea", true, 1},
			{"4", "air", false, 3}, {"4", "sea", false, 3},
		}, "1 of 4 requests never made POST /quotes"},
		// As many calls were refused as in the first case.
		"one never asked, and one kept on asking": {1, []calls{
			{"1", "air", true, 1}, {"1", "sea", true, 1}, {"3", "air", true, 1}, {"3", "sea", true, 1},
			{"4", "air", false, 6}, {"4", "sea", false, 6},
		}, "1 of 4 requests never made POST /quotes"},
	} {
		var rep scheduler.Report
		add := func(e store.Event, detail any) {
			rep.Events, rep.Details = append(rep.Events, e), append(rep.Details, detail)
		}
		for i := range 4 * tt.sent {
			add(store.Event{LogicalRequestID: fmt.Sprint(i%4 + 1), Direction: "inbound", Status: "200"}, nil)
		}
		for try := range 6 {
			for _, c := range tt.calls {
				if try >= c.times {
					continue
				}
				e := store.Event{LogicalRequestID: c.by, Direction: "outbound", Seam: "http", Operation: "POST /quotes", VirtualTSMS: int64(5 * try), DurationMS: 5, Status: "429"}
				if c.ok {
					e.DurationMS, e.Status = 100, "ok"
				}
				add(e, &httpseam.Detail{Route: "POST " + c.to + ".localhost/quotes"})
			}
		}
		if got := b.missed(plan{}, rep, b.visits(rep)); (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
	}
}

func TestCallThatMayBeMissing(t *testing.T) {
	r, flow := setupTill(t, "3 tries", "POST logs.localhost/v1/logs")
	res, err := amplify(t, r, flow, 2)
	check(t, "no log", res, err, store.ReasonSeamUnmatched, "The request never made POST /v1/logs")
	r.Config.Invariants.IgnoreDuplicates = []string{"POST /v1/logs"}
	res, err = amplify(t, r, flow, 2)
	check(t, "no log, which is fine", res, err, "", "")
}

// Some apps say OK to an ID that they don't know, and do nothing.
func TestAppThatIgnoresUnknownIDs(t *testing.T) {
	r, flow := setupTill(t, "only cart_1")
	res, err := amplify(t, r, flow, 8)
	check(t, "identical copies", res, err, "", "")
	if !res.Run.Config.IdenticalCopies {
		t.Error("the copies weren't identical")
	}
}

func TestDatabaseThatRemembers(t *testing.T) {
	db, err := pgtest.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r, flow := recordOrder(t, "row first", db)
	res, err := r.Amplify(context.Background(), AmplifyOptions{Flow: flow, Most: 1})
	check(t, "the row from the recording", res, err, store.ReasonSeamUnmatched, "The request got no further than INSERT orders_once, which the database refused with the error 23505.")
}

func TestGoals(t *testing.T) {
	_, flow := setup(t, "plain", nil)
	sql := func(op string) store.Call { return store.Call{Seam: "pg", Statement: &store.Statement{Operation: op}} }
	names := func(all []goal) string {
		var out []string
		for _, g := range all {
			out = append(out, g.operation)
			if g.times > 1 {
				out = append(out, "again")
			}
		}
		return strings.Join(out, ", ")
	}
	flow = recorded(flow, "/", "", "GET a.localhost/v1/x", "PUT a.localhost/v1/files/a1", "PUT a.localhost/v1/files/b2", "POST b.localhost/v1/logs")
	flow.Calls = append(flow.Calls, sql("BEGIN"), sql("SELECT carts"), sql("INSERT orders"), sql("COMMIT"))
	if got := names(goals(flow, []string{"POST /v1/logs"})); got != "PUT /v1/files/a1, again, INSERT orders" {
		t.Errorf("goals: %s", got)
	}
	flow = recorded(flow, "/", "", "GET a.localhost/v1/x")
	flow.Calls = append(flow.Calls, sql("BEGIN"), sql("SELECT carts"), sql("COMMIT"))
	if got := names(goals(flow, nil)); got != "GET /v1/x, SELECT carts" {
		t.Errorf("goals of a request that only reads: %s", got)
	}
	if table("UPSERT orders") != table("INSERT orders") {
		t.Error("ON CONFLICT DO UPDATE makes an INSERT another call")
	}
}
