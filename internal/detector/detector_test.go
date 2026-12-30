package detector

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/seam/llm"
	"github.com/pyjeebz/prescale/internal/store"
)

var rules = config.Default().Invariants

// calls builds calls from lines such as "req_1 http POST /orders ok key=k1 shape=s".
func calls(lines ...string) []Call {
	var out []Call
	for i, line := range lines {
		f := strings.Fields(line)
		c := Call{Event: store.Event{ID: fmt.Sprintf("evt_%03d", i+1), LogicalRequestID: f[0], Seam: f[1], Operation: f[2] + " " + f[3], Status: f[4]}}
		for _, extra := range f[5:] {
			name, value, _ := strings.Cut(extra, "=")
			switch name {
			case "key":
				c.IdempotencyKey = value
			case "shape":
				c.Shape = value
			case "like":
				c.Like = value
			case "place":
				c.Place = value
			case "reads":
				c.Reads = true
			case "unsure":
				c.Unsure = true
			case "tool":
				c.Tools = append(c.Tools, llm.ToolCall{Name: value, Input: "{}"})
			}
		}
		out = append(out, c)
	}
	return out
}

func repeat(n int, line string) []string {
	var out []string
	for range n {
		out = append(out, line)
	}
	return out
}

func TestCheck(t *testing.T) {
	order := calls("req_1 http POST /orders ok")
	model := calls("req_1 llm POST /v1/messages ok shape=q tool=stock", "req_1 http GET /stock ok", "req_1 llm POST /v1/messages ok shape=a")
	for _, tt := range []struct {
		name string
		in   Input
		want string // violation types, comma separated
		dup  int
	}{
		{"happy path", Input{Recorded: order, Live: order}, "", 0},
		{"late answer, then a second order", Input{Recorded: order, Live: calls("req_1 http POST /orders timeout", "req_1 http POST /orders ok")}, DuplicateSideEffect, 1},
		{"the same key makes a retry safe", Input{Recorded: order, Live: calls("req_1 http POST /orders timeout key=a", "req_1 http POST /orders ok key=a")}, "", 0},
		{"a new key for each try doesn't", Input{Recorded: order, Live: calls("req_1 http POST /orders timeout key=a", "req_1 http POST /orders ok key=b")}, DuplicateSideEffect, 1},
		{"a refused try did nothing", Input{Recorded: order, Live: calls("req_1 http POST /orders 429", "req_1 http POST /orders ok")}, "", 0},
		{"two requests, one order each", Input{Recorded: order, Live: calls("req_1 http POST /orders ok", "req_2 http POST /orders ok")}, "", 0},
		{"two orders were recorded", Input{Recorded: calls("req_1 http POST /orders ok", "req_1 http POST /orders ok"), Live: calls("req_1 http POST /orders ok", "req_1 http POST /orders ok")}, "", 0},
		{"a new ID in every try", Input{Recorded: calls("req_1 http POST /orders ok shape=a"), Live: calls("req_1 http POST /orders timeout shape=new", "req_1 http POST /orders ok shape=new")}, DuplicateSideEffect, 1},
		{"a new ID in both of two recorded calls", Input{Recorded: calls("req_1 http POST /orders ok shape=a", "req_1 http POST /orders ok shape=b"), Live: calls("req_1 http POST /orders ok shape=new", "req_1 http POST /orders ok shape=new")}, "", 0},
		{"a new ID in one of two recorded calls", Input{Recorded: calls("req_1 http POST /orders ok shape=a", "req_1 http POST /orders ok shape=b"), Live: calls("req_1 http POST /orders ok shape=a", "req_1 http POST /orders ok shape=new", "req_1 http POST /orders ok shape=new")}, DuplicateSideEffect, 1},
		{"a new ID with letters only", Input{Recorded: calls("req_1 http POST /orders ok shape=a"), Live: calls("req_1 http POST /orders timeout shape=x like=a", "req_1 http POST /orders ok shape=x like=a")}, DuplicateSideEffect, 1},
		{"another word after the recorded one", Input{Recorded: calls("req_1 http POST /events ok shape=started"), Live: calls("req_1 http POST /events ok shape=started", "req_1 http POST /events ok shape=x like=started")}, "", 0},
		{"two payments, one of them twice", Input{Recorded: calls("req_1 http POST /pay ok shape=a", "req_1 http POST /pay ok shape=b"), Live: calls("req_1 http POST /pay timeout shape=x like=a", "req_1 http POST /pay ok shape=x like=a", "req_1 http POST /pay ok shape=y like=b")}, DuplicateSideEffect, 1},
		{"a new ID in the path", Input{Recorded: calls("req_1 http POST /pay/1 ok place=pay"), Live: calls("req_1 http POST /pay/7 timeout place=pay", "req_1 http POST /pay/8 ok place=pay")}, DuplicateSideEffect, 1},
		{"a POST that only reads", Input{Recorded: order, Live: calls("req_1 http POST /orders timeout reads", "req_1 http POST /orders ok reads")}, "", 0},
		{"whose calls they are is a guess", Input{Recorded: order, Requests: 2, Live: calls("req_1 http POST /orders ok unsure", "req_1 http POST /orders ok unsure")}, "", 0},
		{"a guess, but one too many", Input{Recorded: order, Requests: 2, Live: calls("req_1 http POST /orders timeout unsure", "req_1 http POST /orders ok unsure", "req_2 http POST /orders ok unsure")}, DuplicateSideEffect, 1},
		{"a guess, and a storm", Input{Recorded: order, Requests: 11, Live: calls(append(repeat(10, "req_1 http POST /orders ok unsure"), repeat(5, "req_2 http POST /orders 429 unsure")...)...)}, RetryAmplification, 0},
		{"a guess, and 3 tries each", Input{Recorded: order, Requests: 12, Live: calls(append(append(repeat(10, "req_1 http POST /orders ok unsure"), repeat(4, "req_2 http POST /orders 429 unsure")...), repeat(2, "req_2 http POST /orders ok unsure")...)...)}, "", 0},
		{"different content is a different call", Input{Recorded: order, Live: calls("req_1 http POST /orders ok shape=a", "req_1 http POST /orders ok shape=b")}, "", 0},
		{"reads, puts and model calls may repeat", Input{Live: calls("req_1 http GET /a ok", "req_1 http GET /a ok", "req_1 http PUT /b ok", "req_1 http PUT /b ok", "req_1 llm POST /m ok", "req_1 llm POST /m ok")}, "", 0},
		{"webhook delivered twice", Input{Recorded: order, Deliveries: 2, Live: calls("req_1 http POST /orders ok", "req_1 http POST /orders ok")}, DuplicateSideEffect, 1},
		{"3 tries are allowed", Input{Recorded: order, Live: calls(append(repeat(2, "req_1 http POST /orders 429"), "req_1 http POST /orders ok")...)}, "", 0},
		{"4 tries aren't", Input{Recorded: order, Live: calls(repeat(4, "req_1 http POST /orders 429")...)}, RetryAmplification, 0},
		{"polling isn't retrying", Input{Live: calls(repeat(9, "req_1 http GET /job ok")...)}, "", 0},
		{"healthy agent", Input{Recorded: model, Live: model}, "", 0},
		{"runaway agent, reported once", Input{Recorded: model, Live: calls(append(repeat(5, "req_1 llm POST /v1/messages ok shape=q tool=stock"), repeat(5, "req_1 http GET /stock 500")...)...)}, AgentLoopRunaway, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.in.Rules = rules
			res := Check(tt.in)
			var types []string
			for _, v := range res.Violations {
				types = append(types, v.Type)
				if v.ID == "" || v.Seam == "" || v.Operation == "" || v.LogicalRequestID == "" || len(v.EventIDs) == 0 || v.Message == "" || v.RecoveryHint == "" {
					t.Errorf("incomplete violation: %+v", v)
				}
			}
			if got := strings.Join(types, ","); got != tt.want || res.Duplicates != tt.dup {
				t.Errorf("found %q with %d duplicates, want %q with %d\n%+v", got, res.Duplicates, tt.want, tt.dup, res.Violations)
			}
		})
	}
}

func TestWorstRequestIsReportedOnce(t *testing.T) {
	live := calls(append(append(repeat(4, "req_1 http POST /pay 429"), repeat(12, "req_2 http POST /pay 429")...), repeat(5, "req_3 http POST /pay 429")...)...)
	res := Check(Input{Live: live, Rules: rules})
	if len(res.Violations) != 1 {
		t.Fatalf("got %d violations, want 1: %+v", len(res.Violations), res.Violations)
	}
	v := res.Violations[0]
	if v.LogicalRequestID != "req_2" || len(v.EventIDs) != 12 || res.MaxRetryFactor != 12 {
		t.Errorf("reported %s with %d events, factor %v", v.LogicalRequestID, len(v.EventIDs), res.MaxRetryFactor)
	}
	if want := "One request called POST /pay 12 times. The limit is 3x. 2 more requests did too."; v.Message != want {
		t.Errorf("message = %q\nwant      %q", v.Message, want)
	}
}

func TestPoolStarvation(t *testing.T) {
	statement := func(request, op string, holds bool, waited int64) Call {
		return Call{Event: store.Event{ID: request + op, LogicalRequestID: request, Seam: "pg", Operation: op, Status: "ok", WaitedMS: waited}, Conn: request, Holds: holds}
	}
	pay := calls("req_1 http POST /pay ok")[0]
	pinned := []Call{statement("req_1", "BEGIN", true, 0), pay, statement("req_1", "COMMIT", false, 0), statement("req_2", "BEGIN", true, 640)}
	res := Check(Input{Live: pinned, Rules: rules})
	if len(res.Violations) != 1 || res.Violations[0].Type != PoolStarvation || res.Violations[0].LogicalRequestID != "req_2" || res.Starved != 1 {
		t.Fatalf("got %+v", res)
	}
	if v := res.Violations[0]; !strings.Contains(v.Message, "waited 640 ms") || !strings.Contains(v.RecoveryHint, "POST /pay before the transaction") {
		t.Errorf("message = %q, hint = %q", v.Message, v.RecoveryHint)
	}

	free := []Call{statement("req_1", "BEGIN", true, 0), statement("req_1", "COMMIT", false, 0), pay, statement("req_2", "BEGIN", true, 640)}
	if v := Check(Input{Live: free, Rules: rules}).Violations; len(v) != 1 || strings.Contains(v[0].Message, "/pay") {
		t.Errorf("a call made after COMMIT was blamed: %+v", v)
	}
	if v := Check(Input{Live: []Call{statement("req_1", "BEGIN", true, 500)}, Rules: rules}).Violations; len(v) != 0 {
		t.Errorf("a wait at the limit was reported: %+v", v)
	}
	// A replay of a wait of 505 ms can come to 495 by chance. A real fix is far below.
	for waited, want := range map[int64]string{510: "waited 510 ms", 495: "still waited 495 ms", 451: "too close to the limit of 500 ms", 450: "", 20: ""} {
		v := Check(Input{Live: []Call{statement("req_1", "BEGIN", true, waited)}, Rules: rules, WasStarved: true}).Violations
		if (len(v) == 1) != (want != "") || want != "" && !strings.Contains(v[0].Message, want) {
			t.Errorf("replay with a wait of %d ms: %+v, want %q", waited, v, want)
		}
	}
	slow := statement("req_1", "SELECT report", false, 900)
	usual := slow
	usual.PauseMS = 800 // the app always works for that long before this one
	if v := Check(Input{Recorded: []Call{usual}, Live: []Call{slow}, Rules: rules}).Violations; len(v) != 0 {
		t.Errorf("the app's own pause was reported as waiting: %+v", v)
	}
}

func TestInsertsThatDidNothingDontCount(t *testing.T) {
	insert := calls("req_1 pg INSERT orders timeout", "req_1 pg INSERT orders ok")
	if v := Check(Input{Live: insert, Rules: rules}).Violations; len(v) != 1 || !strings.Contains(v[0].RecoveryHint, "ON CONFLICT") {
		t.Errorf("two rows: %+v", v)
	}
	insert[0].NoEffect = true // rolled back when the app gave up
	if v := Check(Input{Live: insert, Rules: rules}).Violations; len(v) != 0 {
		t.Errorf("one row: %+v", v)
	}
	if v := Check(Input{Live: calls("req_1 pg UPDATE carts ok", "req_1 pg UPDATE carts ok"), Rules: rules}).Violations; len(v) != 0 {
		t.Errorf("a repeated UPDATE: %+v", v)
	}
}

func TestRulesCanBeRelaxed(t *testing.T) {
	live := calls("req_1 http POST /logs ok", "req_1 http POST /logs ok")
	r := rules
	r.IgnoreDuplicates = []string{"POST /logs"}
	if res := Check(Input{Live: live, Rules: r}); len(res.Violations) != 0 {
		t.Errorf("ignored call was reported: %+v", res.Violations)
	}
	r = rules
	r.AllowDuplicateSideEffects = true
	if res := Check(Input{Live: live, Rules: r}); len(res.Violations) != 0 {
		t.Errorf("allowed duplicate was reported: %+v", res.Violations)
	}
}
