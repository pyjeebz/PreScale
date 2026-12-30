// Package detector decides whether a run broke a rule.
package detector

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/seam/llm"
	"github.com/pyjeebz/prescale/internal/store"
)

// The violation types.
const (
	DuplicateSideEffect = "duplicate_side_effect"
	RetryAmplification  = "retry_amplification"
	AgentLoopRunaway    = "agent_loop_runaway"
	PoolStarvation      = "pool_starvation"
)

// Call is an outside call with what the detectors need to know about it.
type Call struct {
	store.Event
	// Shape is a hash of the request with its numbers and IDs blanked out, so that a
	// retry with a new timestamp still counts as the same call.
	Shape string
	// Tools are the tools a model asked for in its answer.
	Tools []llm.ToolCall

	// Conn is the database connection a statement used, and Holds says whether that
	// connection was still inside a transaction afterwards.
	Conn  string
	Holds bool
	// NoEffect is true for a statement that changed nothing in the end: it failed, matched
	// no rows, or was rolled back.
	NoEffect bool
	// PauseMS is how long the app took by itself before a recorded call. A wait of that
	// length in a run is normal.
	PauseMS int64
}

// Input is one run and the recording it came from.
type Input struct {
	Recorded   []Call // all from one request
	Live       []Call
	Deliveries int // how many times each request was sent; 2 for a repeated webhook
	Rules      config.Invariants
	// WasStarved says that this is a replay of a run with pool starvation. A search stops
	// as soon as a wait is over the limit, so the wait is only just over it, and it can be
	// a few milliseconds shorter in a replay. That must not look like a fix.
	WasStarved bool
}

// Result is what the detectors found.
type Result struct {
	Violations     []store.Violation
	Duplicates     int     // side effects that happened again
	MaxRetryFactor float64 // most tries for one recorded call
	Starved        int     // times a request waited too long for a database connection
}

// group is the calls one request made that amount to the same call.
type group struct {
	request, seam, operation string
	calls                    []Call
}

func route(c Call) string { return c.Seam + " " + c.Operation + " " + c.Shape }

// expected returns how often a request should make the calls of g: as often as in the
// recording. Calls with new content, such as an ID of their own, stand in for the recorded
// ones to the same place that this request didn't make.
func expected(g *group, groups []*group, recorded []Call) int {
	want, same := map[string]int{}, route(g.calls[0])
	for _, c := range recorded {
		if c.Seam == g.seam && c.Operation == g.operation {
			want[route(c)]++
		}
	}
	if n := want[same]; n > 0 {
		return n
	}
	for _, other := range groups {
		if r := route(other.calls[0]); other.request == g.request && want[r] > 0 {
			want[r] = max(0, want[r]-len(other.calls))
		}
	}
	missing := 0
	for _, n := range want {
		missing += n
	}
	return max(1, missing)
}

func isNew(g *group, recorded []Call) bool {
	same := route(g.calls[0])
	return len(recorded) > 0 && !slices.ContainsFunc(recorded, func(c Call) bool { return route(c) == same })
}

// Check runs every detector. Each broken rule is reported once for each operation,
// for the request that broke it worst.
func Check(in Input) Result {
	tools := map[llm.ToolCall]int{}
	for _, c := range in.Recorded {
		for _, t := range c.Tools {
			tools[t]++
		}
	}
	var groups []*group
	index := map[string]*group{}
	for _, c := range in.Live {
		key := c.LogicalRequestID + " " + route(c)
		g := index[key]
		if g == nil {
			g = &group{request: c.LogicalRequestID, seam: c.Seam, operation: c.Operation}
			index[key], groups = g, append(groups, g)
		}
		g.calls = append(g.calls, c)
	}

	var res Result
	loops, looping := agentLoops(in, tools)
	res.Violations = append(res.Violations, duplicates(in, groups, &res)...)
	res.Violations = append(res.Violations, retries(in, groups, looping, &res)...)
	res.Violations = append(res.Violations, loops...)
	res.Violations = append(res.Violations, starvation(in, &res)...)
	for i := range res.Violations {
		res.Violations[i].ID = fmt.Sprintf("viol_%02d", i+1)
		res.Violations[i].Severity = "error"
	}
	return res
}

// worst keeps the worst case of a rule for each operation, in the order first seen.
type worst struct {
	order []string
	score map[string]int
	count map[string]int
	best  map[string]store.Violation
}

func (w *worst) add(key string, score int, v store.Violation) {
	if w.best == nil {
		w.score, w.count, w.best = map[string]int{}, map[string]int{}, map[string]store.Violation{}
	}
	if w.count[key]++; w.count[key] == 1 {
		w.order = append(w.order, key)
	}
	if score > w.score[key] {
		w.score[key], w.best[key] = score, v
	}
}

func (w *worst) list() []store.Violation {
	var out []store.Violation
	for _, key := range w.order {
		v := w.best[key]
		if more := w.count[key] - 1; more == 1 {
			v.Message += " 1 more request did too."
		} else if more > 1 {
			v.Message += fmt.Sprintf(" %d more requests did too.", more)
		}
		out = append(out, v)
	}
	return out
}

// changesThings reports whether repeating a call could do something twice. PUT and
// DELETE are meant to be safe to repeat, and a model call changes nothing. In a
// database only INSERT counts: most UPDATEs give the same result when repeated.
func changesThings(seam, operation string) bool {
	if seam == "pg" {
		return strings.HasPrefix(operation, "INSERT ")
	}
	return seam != "llm" && (strings.HasPrefix(operation, "POST ") || strings.HasPrefix(operation, "PATCH "))
}

func duplicates(in Input, groups []*group, res *Result) []store.Violation {
	var found worst
	if in.Rules.AllowDuplicateSideEffects {
		return nil
	}
	for _, g := range groups {
		ignored := slices.ContainsFunc(in.Rules.IgnoreDuplicates, func(p string) bool { return strings.HasPrefix(g.operation, p) })
		if ignored || !changesThings(g.seam, g.operation) {
			continue
		}
		// Count the times the work was done. A lost answer still means it was done, and
		// the service treats repeats with one idempotency key as a single call.
		var events []string
		keys, lost := map[string]bool{}, false
		for _, c := range g.calls {
			if c.NoEffect || c.Status != "ok" && c.Status != "timeout" || c.IdempotencyKey != "" && keys[c.IdempotencyKey] {
				continue
			}
			keys[c.IdempotencyKey] = true
			lost = lost || c.Status == "timeout"
			events = append(events, c.ID)
		}
		usual := expected(g, groups, in.Recorded)
		extra := len(events) - usual
		if extra <= 0 {
			continue
		}
		res.Duplicates += extra
		why := ""
		if lost {
			why = " The first answer came too late, so the app tried again."
		} else if in.Deliveries > 1 {
			why = " The same request was delivered twice."
		}
		hint := fmt.Sprintf("Send the same Idempotency-Key on every try of %s, made from something that identifies the order and not from the time or a random number.", g.operation)
		if g.seam == "pg" {
			table := strings.TrimPrefix(g.operation, "INSERT ")
			hint = fmt.Sprintf("Give %s a unique key made from something that identifies the request, such as the cart or event ID, and insert with ON CONFLICT DO NOTHING.", table)
		} else if in.Deliveries > 1 {
			hint += " Also remember which requests were already handled, and skip repeats."
		}
		if isNew(g, in.Recorded) {
			hint += " If the app is meant to do this now, record the flow again."
		}
		found.add(g.operation, extra, store.Violation{
			Type: DuplicateSideEffect, Seam: g.seam, Operation: g.operation, LogicalRequestID: g.request, EventIDs: events,
			Message:      fmt.Sprintf("One request made %s happen %s. It should happen %s.%s", g.operation, times(len(events)), times(usual), why),
			RecoveryHint: hint,
		})
	}
	return found.list()
}

func retries(in Input, groups []*group, looping map[string]bool, res *Result) []store.Violation {
	var found worst
	for _, g := range groups {
		var events []string
		failed := map[string]int{}
		for _, c := range g.calls {
			events = append(events, c.ID)
			if c.Status != "ok" {
				failed[c.Status]++
			}
		}
		if len(failed) == 0 {
			continue
		}
		factor := float64(len(events)) / float64(expected(g, groups, in.Recorded)*max(1, in.Deliveries))
		res.MaxRetryFactor = max(res.MaxRetryFactor, factor)
		// A runaway agent repeats its tools too. One report of that is enough.
		if factor <= float64(in.Rules.MaxRetryAmplification) || looping[g.request] {
			continue
		}
		hint := "Stop after 2 or 3 tries, and wait longer before each one, with some randomness."
		if failed["429"] > 0 {
			hint = "After a 429, wait as long as Retry-After says before trying again, and stop after 2 or 3 tries."
		}
		found.add(g.seam+g.operation, len(events), store.Violation{
			Type: RetryAmplification, Seam: g.seam, Operation: g.operation, LogicalRequestID: g.request, EventIDs: events,
			Message:      fmt.Sprintf("One request called %s %s. The limit is %dx.", g.operation, times(len(events)), in.Rules.MaxRetryAmplification),
			RecoveryHint: hint,
		})
	}
	return found.list()
}

func starvation(in Input, res *Result) []store.Violation {
	limit := int64(in.Rules.MaxPoolWaitMS)
	if limit == 0 {
		return nil
	}
	enough := limit // the longest wait that is fine
	if in.WasStarved {
		enough -= limit / 10
	}
	pause := map[string]int64{}
	for _, c := range in.Recorded {
		pause[route(c)] = max(pause[route(c)], c.PauseMS)
	}
	var starved Call
	longest := int64(0)          // without the app's own pauses
	holding := map[string]bool{} // requests inside a transaction
	during := map[string]int{}   // other calls made meanwhile
	var culprit Call
	for _, c := range in.Live {
		if c.Conn == "" {
			if holding[c.LogicalRequestID] {
				if during[c.Operation]++; during[c.Operation] > during[culprit.Operation] || culprit.Operation == "" {
					culprit = c
				}
			}
			continue
		}
		holding[c.LogicalRequestID] = c.Holds
		if waited := c.WaitedMS - pause[route(c)]; waited > enough {
			res.Starved++
			longest = max(longest, waited)
			if c.WaitedMS > starved.WaitedMS {
				starved = c
			}
		}
	}
	if res.Starved == 0 {
		return nil
	}
	v := store.Violation{
		Type: PoolStarvation, Seam: starved.Seam, Operation: starved.Operation, LogicalRequestID: starved.LogicalRequestID, EventIDs: []string{starved.ID},
		Message:      fmt.Sprintf("One request waited %d ms for a database connection. The limit is %d ms.", starved.WaitedMS, limit),
		RecoveryHint: "Keep transactions short, and make sure every connection goes back to the pool. If that isn't enough, make the pool larger.",
	}
	if longest <= limit {
		v.Message = fmt.Sprintf("One request still waited %d ms for a database connection. That is too close to the limit of %d ms to count as fixed.", longest, limit)
	}
	if culprit.Operation != "" {
		v.EventIDs = append(v.EventIDs, culprit.ID)
		v.Message += fmt.Sprintf(" Others were holding theirs during %s.", culprit.Operation)
		v.RecoveryHint = fmt.Sprintf("Make the call %s before the transaction starts or after it ends, so that no database connection is held while waiting for the answer.", culprit.Operation)
	}
	return []store.Violation{v}
}

func agentLoops(in Input, recorded map[llm.ToolCall]int) ([]store.Violation, map[string]bool) {
	type key struct {
		request string
		tool    llm.ToolCall
	}
	var order []key
	asked := map[key][]Call{}
	for _, c := range in.Live {
		if c.Status != "ok" {
			continue
		}
		for _, t := range c.Tools {
			k := key{c.LogicalRequestID, t}
			if asked[k] == nil {
				order = append(order, k)
			}
			asked[k] = append(asked[k], c)
		}
	}
	var found worst
	looping := map[string]bool{}
	for _, k := range order {
		calls := asked[k]
		if len(calls) <= max(in.Rules.MaxAgentRepeatedToolCalls, recorded[k.tool])*max(1, in.Deliveries) {
			continue
		}
		looping[k.request] = true
		var events []string
		for _, c := range calls {
			events = append(events, c.ID)
		}
		found.add(k.tool.Name, len(calls), store.Violation{
			Type: AgentLoopRunaway, Seam: "llm", Operation: calls[0].Operation, LogicalRequestID: k.request, EventIDs: events,
			Message:      fmt.Sprintf("One request had the model ask for the tool %s with the same input %s. The limit is %d.", k.tool.Name, times(len(calls)), in.Rules.MaxAgentRepeatedToolCalls),
			RecoveryHint: fmt.Sprintf("When %s fails, send the error back to the model as a tool result, and end the loop after 2 or 3 failures in a row.", k.tool.Name),
		})
	}
	return found.list(), looping
}

func times(n int) string {
	switch n {
	case 1:
		return "once"
	case 2:
		return "twice"
	}
	return fmt.Sprintf("%d times", n)
}
