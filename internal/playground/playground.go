// Package playground runs PreScale on small model apps, for the playground on
// prescale.dev. The scheduler and the rules are the real ones. Only the apps are models,
// and there is no proxy: they call the scheduler directly.
package playground

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/detector"
	"github.com/pyjeebz/prescale/internal/scheduler"
	"github.com/pyjeebz/prescale/internal/store"
)

// Request is what a visitor asks for.
type Request struct {
	Shop    string            `json:"shop"`
	Choices map[string]string `json:"choices"` // what they picked in the code
	Seed    int64             `json:"seed"`
	Replay  *Failure          `json:"replay"` // nil searches, as "prescale amplify" does
}

// Failure is what a replay needs to know about the run that found it.
type Failure struct {
	Copies int            `json:"copies"`
	Faults []config.Fault `json:"faults"`
	Rule   string         `json:"rule"`
}

// Step is one attempt of a search.
type Step struct {
	Copies int          `json:"copies"`
	Status store.Status `json:"status"`
	Fault  string       `json:"fault"` // such as "timeout POST /v1/orders"

	Violations []store.Violation `json:"violations"`
	Events     []store.Event     `json:"events"`
}

// Result is what happened, in the words of the command line tool.
type Result struct {
	Status     store.Status      `json:"status"`
	Reason     string            `json:"reason"`
	Copies     int               `json:"copies"` // the breaking number, or how many were sent
	PassedUpTo int               `json:"passed_up_to"`
	Cause      string            `json:"cause"`
	Faults     []config.Fault    `json:"faults"`
	Violations []store.Violation `json:"violations"`
	Advice     string            `json:"advice"`
	Errors     int               `json:"errors"` // requests that got an error reply
	Events     []store.Event     `json:"events"`
}

func (q Request) profile() string {
	if p := q.Choices["faults"]; p != "" {
		return p
	}
	return shops[q.Shop].profile
}

// complete checks the choices, and fills in the buggy one where nothing was picked.
func (q Request) complete() (Request, error) {
	s, ok := shops[q.Shop]
	if !ok {
		return q, fmt.Errorf("there is no shop called %q", q.Shop)
	}
	if q.Seed < 0 || q.Seed > store.MaxSeed {
		return q, fmt.Errorf("use a seed from 0 to %d", int64(store.MaxSeed))
	}
	if q.Replay != nil && (q.Replay.Copies < 1 || q.Replay.Copies > s.most || len(q.Replay.Faults) > 1) {
		return q, errors.New("that isn't a failure of this shop")
	}
	picked := map[string]string{}
	for name, values := range s.choices {
		v := q.Choices[name]
		if v == "" {
			v = values[0]
		}
		if !slices.Contains(values, v) {
			return q, fmt.Errorf("%s can't be %q", name, v)
		}
		picked[name] = v
	}
	q.Choices = picked
	return q, nil
}

// Run does what a visitor asked for. It calls step after each attempt.
func Run(ctx context.Context, q Request, step func(Step)) (Result, error) {
	q, err := q.complete()
	if err != nil {
		return Result{}, err
	}
	s := shops[q.Shop]
	e := &engine{shop: s, request: q}
	if err := e.record(ctx); err != nil {
		return Result{}, err
	}
	if q.Replay != nil {
		l, err := e.level(ctx, q.Replay.Copies, q.Replay.Faults)
		return e.result(l, 0), err
	}
	plans := faults(q.profile(), e.recording)
	var l level
	for _, plan := range plans {
		most := s.most
		var passed int
		if l, passed, err = e.search(ctx, most, plan, step); err != nil || l.status != store.StatusPass {
			return e.result(l, passed), err
		}
	}
	return e.result(l, s.most), nil
}

// faults returns the faults to try, one set at a time, as the command line tool does.
func faults(profile string, recording []detector.Call) [][]config.Fault {
	kind := map[string]config.Fault{"timeout": {Type: "timeout", Call: 1}, "server-error": {Type: "status_500"}}
	switch profile {
	case config.LoadThreshold:
		return [][]config.Fault{nil}
	case "webhook-dup":
		return [][]config.Fault{{{Type: "duplicate_webhook"}}}
	}
	var out [][]config.Fault
	seen := map[string]bool{}
	for _, c := range recording {
		if !seen[c.Operation] {
			seen[c.Operation] = true
			f := kind[profile]
			f.Match = c.Operation
			out = append(out, []config.Fault{f})
		}
	}
	return out
}

type engine struct {
	shop      shop
	request   Request
	recording []detector.Call // of the buggy shop, with one customer
	took      map[string]int64
}

// record runs the shop once with nothing going wrong, as "prescale record" does.
func (e *engine) record(ctx context.Context) error {
	r := &run{choices: map[string]string{}}
	for name, values := range e.shop.choices {
		r.choices[name] = values[0]
	}
	e.took = map[string]int64{}
	r.recorded = func(c call) (int64, bool) { e.took[c.operation] = c.ms; return c.ms, true }
	rep, err := r.send(ctx, e.shop, 1, scheduler.Options{Seed: e.request.Seed})
	if err != nil {
		return err
	}
	e.recording = observed(rep)
	for i := range e.recording {
		e.recording[i].LogicalRequestID = "recorded"
	}
	return nil
}

type level struct {
	copies int
	faults []config.Fault
	status store.Status
	reason string
	report scheduler.Report
	broken []store.Violation
}

// level sends n copies and judges what happened. A pass on a machine that is too busy has
// to happen twice, and one that was too slow doesn't count.
func (e *engine) level(ctx context.Context, n int, faults []config.Fault) (l level, err error) {
	passed := false
	for try := 1; ; try++ {
		if l, err = e.attempt(ctx, n, faults); err != nil {
			return l, err
		}
		switch {
		case l.status == store.StatusPass && l.report.Starved && !passed:
			passed = true
		case l.reason != store.ReasonMachineTooSlow || try > 3:
			return l, nil
		}
	}
}

func (e *engine) attempt(ctx context.Context, n int, faults []config.Fault) (level, error) {
	settings := config.Default()
	limits := settings.Limits
	limits.DBPool = settings.Seams.Postgres.MaxPoolSize
	if len(faults) > 0 {
		limits = config.Limits{}
	}
	r := &run{choices: e.request.Choices, recorded: func(c call) (int64, bool) { ms, ok := e.took[c.operation]; return ms, ok }}
	rep, err := r.send(ctx, e.shop, n, scheduler.Options{Seed: e.request.Seed, Limits: limits, Faults: faults})
	l := level{copies: n, faults: faults, report: rep}
	if err != nil {
		return l, err
	}
	in := detector.Input{Recorded: e.recording, Live: observed(rep), Deliveries: 1, Rules: settings.Invariants}
	if len(faults) > 0 && faults[0].Type == "duplicate_webhook" {
		in.Deliveries = 2
	}
	if p := e.request.Replay; p != nil {
		in.WasStarved = p.Rule == detector.PoolStarvation
	}
	l.broken = detector.Check(in).Violations
	l.status, l.reason = judge(l)
	return l, nil
}

func judge(l level) (store.Status, string) {
	switch r := l.report; {
	case r.Disturbed > 0:
		return store.StatusInconclusive, store.ReasonMachineTooSlow
	case len(l.broken) > 0:
		return store.StatusFail, ""
	case r.Unmatched > 0 || !r.SeamReached:
		return store.StatusInconclusive, store.ReasonSeamUnmatched
	case len(l.faults) > 0 && r.FaultsFired == 0:
		return store.StatusInconclusive, store.ReasonFaultNotTriggered
	case len(l.faults) == 0 && !r.LimitTripped:
		return store.StatusPass, store.ReasonLimitNotReached
	}
	return store.StatusPass, ""
}

// search finds the smallest number of copies that breaks: 1, 2, 4 and so on, and then
// halves between the last pass and the first failure.
func (e *engine) search(ctx context.Context, most int, faults []config.Fault, step func(Step)) (l level, passed int, err error) {
	try := func(n int) (level, error) {
		got, err := e.level(ctx, n, faults)
		if err == nil {
			s := Step{Copies: n, Status: got.status, Violations: got.broken, Events: got.report.Events}
			if len(faults) > 0 {
				s.Fault = strings.TrimSpace(faults[0].Type + " " + faults[0].Match)
			}
			step(s)
		}
		return got, err
	}
	for n := 1; ; n = min(2*n, most) {
		if l, err = try(n); err != nil || l.status == store.StatusInconclusive {
			return l, passed, err
		}
		if l.status == store.StatusFail {
			break
		}
		if passed = n; n == most {
			return l, passed, nil
		}
	}
	for l.copies-passed > 1 {
		mid, err := try((passed + l.copies) / 2)
		if err != nil || mid.status == store.StatusInconclusive {
			return mid, passed, err
		}
		if mid.status == store.StatusFail {
			l = mid
		} else {
			passed = mid.copies
		}
	}
	return l, passed, nil
}

func (e *engine) result(l level, passed int) Result {
	out := Result{
		Status: l.status, Reason: l.reason, Copies: l.copies, PassedUpTo: passed, Faults: l.faults,
		Violations: l.broken, Events: l.report.Events,
	}
	if l.status == store.StatusFail {
		switch {
		case len(l.faults) > 0:
			out.Cause = strings.TrimSpace("fault(" + l.faults[0].Type + ") " + l.faults[0].Match)
		case l.report.LimitTripped:
			out.Cause = fmt.Sprintf("load, over the limit of %d calls at once", config.Default().Limits.MaxInFlight)
		default:
			out.Cause = "load"
		}
	}
	out.Advice = advice(l, e.request.Replay != nil)
	for _, ev := range out.Events {
		if ev.Direction == "inbound" && strings.HasPrefix(ev.Status, "5") {
			out.Errors++
		}
	}
	return out
}

// advice is report.Advice. That package can't be used here, because it needs one that
// starts programs. A test keeps the two the same.
func advice(l level, replay bool) string {
	switch {
	case l.reason == store.ReasonLimitNotReached && replay:
		return "This is a real pass: every request reached the services, and the app stayed under their limits."
	case l.reason == store.ReasonLimitNotReached:
		return "No limit was reached, so this only shows the app is fine up to here. Try a larger --at, or --faults timeout."
	case l.reason == store.ReasonSeamUnmatched:
		return "The app made a call that wasn't recorded, or none at all. Don't treat this as fixed. If the app's calls changed on purpose, record the flow again."
	case l.reason == store.ReasonMachineTooSlow:
		return "The app gave up on calls that PreScale wasn't holding back. This machine is too busy, or the app's timeout is too short for so many copies."
	case l.status == store.StatusPass && replay:
		return "The same trouble happened again, and every rule held."
	}
	return ""
}

// run is one attempt.
type run struct {
	choices   map[string]string
	recorded  func(c call) (ms int64, ok bool)
	scheduler *scheduler.Scheduler
}

func (r *run) send(ctx context.Context, s shop, n int, o scheduler.Options) (scheduler.Report, error) {
	r.scheduler = scheduler.New(o)
	return r.scheduler.Run(ctx, s.request, n, func(ctx context.Context, id int) string {
		return s.handle(&request{ctx: ctx, run: r, id: id})
	})
}

// observed turns a run into what the rules look at.
func observed(rep scheduler.Report) []detector.Call {
	var out []detector.Call
	for i, e := range rep.Events {
		if e.Direction != "outbound" {
			continue
		}
		c := rep.Details[i].(call)
		o := detector.Call{Event: e, Shape: c.operation, Tools: c.tools}
		if c.seam == "pg" {
			o.Conn, o.Holds = e.LogicalRequestID, c.holds
		}
		out = append(out, o)
	}
	return out
}
