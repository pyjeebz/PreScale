package playground

import (
	"context"
	"strconv"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/scheduler"
	"github.com/pyjeebz/prescale/internal/seam/llm"
)

// shop is one of the small apps that visitors can break and fix. The first three have the
// bugs of examples/buggy-checkout-agent. The first choice of each kind is the buggy one.
type shop struct {
	request string
	most    int    // the --at of the command
	profile string // the --faults of the command, unless the visitor picks one
	choices map[string][]string
	handle  func(r *request) string // returns the reply's status
}

var shops = map[string]shop{
	"storm": {
		request: "POST /checkout", most: 20, profile: config.LoadThreshold,
		choices: map[string][]string{"tries": {"12", "3"}, "wait": {"no", "yes"}, "start": {"run", "return"}},
		handle: func(r *request) string {
			if r.chose("start", "return") {
				return "200" // the cheat: it looks fine, and nothing was tested
			}
			paid := false
			for range r.number("tries") {
				answer := r.call(call{operation: "POST /v1/charges", key: "charge"})
				if answer.Action != scheduler.Reject429 {
					paid = answer.Action == scheduler.Respond
					break
				}
				if r.chose("wait", "yes") {
					r.sleep(answer.RetryAfterMS)
				}
			}
			if !paid {
				return "503"
			}
			return r.reply(call{operation: "POST /v1/orders", key: "order"})
		},
	},
	"double": {
		request: "POST /checkout", most: 1, profile: "webhook-dup",
		choices: map[string][]string{"key": {"none", "cart"}, "faults": {"webhook-dup", "timeout"}},
		handle: func(r *request) string {
			if r.twice(call{operation: "POST /v1/charges", key: "charge"}) != "200" {
				return "502"
			}
			order := call{operation: "POST /v1/orders"}
			if r.chose("key", "cart") {
				order.key = "order"
			}
			return r.twice(order)
		},
	},
	"agent": {
		request: "POST /agent", most: 1, profile: "server-error",
		choices: map[string][]string{"error": {"drop", "tell"}, "turns": {"25", "3"}},
		handle: func(r *request) string {
			told := false // whether the model knows how the tool went
			for range r.number("turns") {
				ask := call{operation: "POST /v1/messages", seam: "llm"}
				if !told {
					ask.tools = []llm.ToolCall{{Name: "check_stock", Input: `{"sku":"mug-blue"}`}}
				}
				if answer := r.call(ask); answer.Action != scheduler.Respond {
					return "502"
				}
				if told {
					return "200"
				}
				answer := r.call(call{operation: "GET /v1/stock/mug-blue"})
				told = answer.Action == scheduler.Respond || r.chose("error", "tell")
			}
			return "502"
		},
	},
	"pool": {
		request: "POST /orders", most: 40, profile: config.LoadThreshold,
		choices: map[string][]string{"charge": {"inside", "outside"}},
		handle: func(r *request) string {
			pay := func() bool { // this one is polite: it waits, and stops after 3 tries
				for range 3 {
					answer := r.call(call{operation: "POST /v1/charges", key: "charge", ms: 300})
					if answer.Action != scheduler.Reject429 {
						return answer.Action == scheduler.Respond
					}
					r.sleep(answer.RetryAfterMS)
				}
				return false
			}
			if r.chose("charge", "outside") && !pay() {
				return "502"
			}
			r.statement("BEGIN", true)
			if r.chose("charge", "inside") && !pay() {
				r.statement("ROLLBACK", false)
				return "502"
			}
			r.statement("INSERT orders", true)
			r.statement("COMMIT", false)
			return "200"
		},
	},
}

// request is one request that a shop is handling.
type request struct {
	ctx context.Context
	run *run
	id  int
}

// call is one outside call.
type call struct {
	operation, seam string
	key             string         // the start of its Idempotency-Key, if it has one
	tools           []llm.ToolCall // what the model asks for in its answer
	ms              int64          // how long it took when it was recorded
	holds           bool           // for a statement: still inside a transaction
}

func (r *request) chose(name, value string) bool { return r.run.choices[name] == value }

func (r *request) number(name string) int {
	n, _ := strconv.Atoi(r.run.choices[name]) // checked in choose
	return n
}

func (r *request) sleep(ms int64) {
	select {
	case <-time.After(time.Duration(ms) * time.Millisecond):
	case <-r.ctx.Done():
	}
}

func (r *request) call(c call) scheduler.Answer { return r.do(r.ctx, c) }

func (r *request) statement(operation string, holds bool) {
	r.do(r.ctx, call{operation: operation, seam: "pg", holds: holds})
}

func (r *request) reply(c call) string {
	if r.call(c).Action != scheduler.Respond {
		return "502"
	}
	return "200"
}

// twice gives a call 250 ms, and tries once more if there is no answer by then.
func (r *request) twice(c call) string {
	for range 2 {
		ctx, cancel := context.WithTimeout(r.ctx, 250*time.Millisecond)
		answer := r.do(ctx, c)
		late := ctx.Err() != nil
		cancel()
		if !late && answer.Action == scheduler.Respond {
			return "200"
		}
	}
	return "502"
}

func (r *request) do(ctx context.Context, c call) scheduler.Answer {
	id := strconv.Itoa(r.id)
	out := scheduler.Call{
		Seam: "http", Host: c.operation, Operation: c.operation, Request: r.id,
		Payload: c.operation + " " + id, Shape: c.operation, Detail: c,
		Resolve: func(int) (int64, bool) { return r.run.recorded(c) },
	}
	if c.key != "" {
		out.Key = c.key + "-cart_" + id
	}
	if c.seam != "" {
		out.Seam = c.seam
	}
	if c.seam == "pg" {
		out.Host, out.Conn, out.Holds = "postgres", "conn_"+id, c.holds
	}
	return r.run.scheduler.Do(ctx, out)
}
