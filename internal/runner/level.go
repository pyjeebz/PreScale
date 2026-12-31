package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/detector"
	"github.com/pyjeebz/prescale/internal/redact"
	"github.com/pyjeebz/prescale/internal/scheduler"
	httpseam "github.com/pyjeebz/prescale/internal/seam/http"
	pgseam "github.com/pyjeebz/prescale/internal/seam/pg"
	"github.com/pyjeebz/prescale/internal/store"
)

// bench is what stays the same between levels: the recording, the proxy that plays it
// and the app's environment.
type bench struct {
	flow     store.Flow
	command  []string
	player   *httpseam.Player
	recorded []detector.Call
	copies   *httpseam.Copies
	headers  map[string]string
	proxy    *httpseam.Proxy
	env      []string
	tmp      string
	nearby   []string      // notes about calls that got past the proxy
	blind    time.Duration // the longest time that one could have gone unnoticed

	database *pgseam.Proxy // nil if the app has none
	shapes   func(shape string) (ms int64, times int)
	// deep is true if the recording has a call that matters; see matters.
	deep   bool
	goals  []goal         // the calls that every request has to make again
	usual  map[string]int // how often each recorded call was made, by route
	resets bool           // something makes the app forget its earlier runs
}

func (r *Runner) newBench(flow store.Flow) (b *bench, err error) {
	b = &bench{flow: flow, goals: goals(flow, r.Config.Invariants.IgnoreDuplicates), usual: map[string]int{}, resets: r.Config.Target.ResetCmd != ""}
	for _, c := range flow.Calls {
		_, route := routeOf(c)
		b.usual[route]++
	}
	defer func() {
		if err != nil {
			b.close()
		}
	}()
	if b.command, err = r.command(flow); err != nil {
		return b, err
	}
	if b.headers, err = r.replayHeaders(); err != nil {
		return b, err
	}
	if err = r.checkDatabases(); err != nil {
		return b, err
	}
	names := r.Config.Amplify.Vary
	if names == nil {
		names = httpseam.UsualNames
	}
	b.copies = httpseam.NewCopies(flow, names)
	if b.player, err = httpseam.NewPlayer(flow, r.Redactor, r.Config.Seams.LLMUpstreamMatch); err != nil {
		return b, err
	}
	calls, err := b.player.Recorded()
	if err != nil {
		return b, err
	}
	for i, c := range calls {
		e := store.Event{
			ID: fmt.Sprintf("rec_%03d", i+1), LogicalRequestID: "recorded",
			Seam: c.Seam, Operation: c.Operation, PayloadHash: c.Payload, Status: "ok",
		}
		b.recorded = append(b.recorded, observed(e, c.Detail))
	}
	b.recorded = append(b.recorded, recordedStatements(flow)...)
	b.deep = slices.ContainsFunc(b.recorded, func(c detector.Call) bool { return matters(c.Seam, c.Operation) })
	if b.proxy, b.env, b.tmp, err = r.openProxy("127.0.0.1:0", nil, b.player); err != nil {
		return b, err
	}
	if b.database, _, err = r.openDatabase(); err != nil {
		return b, envErr("", "can't open a port for the database: %v", err)
	}
	b.shapes = statementsByShape(flow)
	if b.database != nil {
		b.env = append(b.env, b.database.Env()...)
	}
	b.env = safeEnv(b.env)
	return b, nil
}

// recordedStatements describes the recorded database statements for the detectors.
func recordedStatements(flow store.Flow) []detector.Call {
	var out []detector.Call
	end := int64(0) // of the call before
	for i, c := range flow.Calls {
		if c.Statement != nil {
			out = append(out, detector.Call{
				Event: store.Event{ID: fmt.Sprintf("rec_pg_%03d", i+1), LogicalRequestID: "recorded", Seam: c.Seam, Operation: c.Statement.Operation, Status: "ok"},
				Shape: c.Statement.Shape, Conn: "recorded", PauseMS: max(0, c.OffsetMS-end),
			})
		}
		end = max(end, c.OffsetMS+c.DurationMS)
	}
	return out
}

// openProxy starts a proxy and returns it with the environment that sends an app's
// calls to it.
func (r *Runner) openProxy(addr string, in, out http.Handler) (*httpseam.Proxy, []string, string, error) {
	ca, err := httpseam.NewCA()
	if err != nil {
		return nil, nil, "", err
	}
	tmp, err := os.MkdirTemp("", "prescale-")
	if err != nil {
		return nil, nil, "", err
	}
	p, err := httpseam.Listen(addr, ca, in, out)
	if err != nil {
		return nil, nil, tmp, envErr("set seams.http_proxy_port in prescale.yaml to a free port", "can't open PreScale's port: %v", err)
	}
	env, err := p.Env(tmp)
	if err != nil {
		return nil, nil, tmp, errors.Join(err, p.Close())
	}
	return p, append(os.Environ(), env...), tmp, nil
}

func (b *bench) close() {
	if b.proxy != nil {
		b.proxy.Close()
	}
	if b.database != nil {
		b.database.Close()
	}
	if b.tmp != "" {
		os.RemoveAll(b.tmp)
	}
}

func observed(e store.Event, detail any) detector.Call {
	c := detector.Call{Event: e}
	switch d := detail.(type) {
	case *httpseam.Detail:
		c.Shape, c.Like, c.Place, c.Tools, c.Reads = d.Shape, d.Like, d.Route, d.Tools, d.Reads
	case *pgseam.Statement:
		c.Shape, c.Conn, c.Holds, c.NoEffect = d.Shape, d.Conn, d.Holds, d.NoEffect()
	}
	return c
}

// plan is everything that decides a schedule, apart from the number of copies.
type plan struct {
	seed      int64
	limits    config.Limits
	faults    []config.Fault
	identical bool // send every copy with the recorded IDs
	each      bool // identical or not, every copy has to make its calls

	// For a replay: what broke when the seed was saved, and whether that was a starved pool.
	broke   []store.Violation
	starved bool
}

// with describes a run of the plan, such as "1 copy, timeout POST /v1/orders".
func (p plan) with(copies int) string {
	text := copiesText(copies)
	if len(p.faults) > 0 {
		text += strings.TrimRight(", "+p.faults[0].Type+" "+p.faults[0].Match, " ")
		if f := p.faults[0]; f.Type == "duplicate_webhook" && f.DelayMS == 1 {
			text += " at the same moment"
		}
	}
	return text
}

// level is the result of running a plan with some number of copies.
type level struct {
	plan   plan
	copies int
	status store.Status
	reason string
	detail string // what was missing in an inconclusive run
	report scheduler.Report
	found  detector.Result
	once   bool // it broke, but not a second time
}

// slowRetries is how often a level is tried again when the machine got in the way.
const slowRetries = 3

// level starts the app fresh, sends it n copies at once and judges the result.
func (r *Runner) level(ctx context.Context, b *bench, p plan, n int) (level, error) {
	return decide(func() (level, error) {
		rep, err := r.attempt(ctx, b, p, n)
		if err != nil {
			return level{}, err
		}
		return r.judge(b, p, n, rep), nil
	})
}

// decide runs a level until its result can be trusted. A pass on a machine that is too
// busy has to happen twice. A failure sits right at the smallest number that breaks, so a
// small change in the order could make it look fixed.
func decide(run func() (level, error)) (level, error) {
	passed := false
	for try := 1; ; try++ {
		l, err := run()
		switch {
		case err != nil:
			return level{}, err
		case l.status == store.StatusPass && l.report.Starved && !passed:
			passed = true
		case l.reason != store.ReasonMachineTooSlow || try > slowRetries:
			return l, nil
		}
	}
}

func (r *Runner) attempt(ctx context.Context, b *bench, p plan, n int) (scheduler.Report, error) {
	copies := b.copies
	if p.identical {
		copies = nil
	}
	// The app starts from scratch each time, so that nothing it remembers from one level
	// changes the next, and a replay meets the same app.
	if err := b.player.Use(nil, nil); err != nil {
		return scheduler.Report{}, err
	}
	ours := b.proxy.Ports()
	if b.database != nil {
		b.database.Use(nil)
		ours = append(ours, b.database.Ports()...)
	}
	if err := r.reset(ctx); err != nil {
		return scheduler.Report{}, err
	}
	app, err := r.startApp(ctx, b.command, b.flow.Target.Port, b.env, ours, nil)
	if err != nil {
		return scheduler.Report{}, err
	}
	defer app.stop()

	opts := scheduler.Options{Seed: p.seed, Limits: p.limits, Faults: p.faults, Parallel: b.flow.Parallel, Same: sameCall, Most: 50 + 3*len(b.flow.Calls)}
	if b.goesOn() {
		opts.Linger = 400 * time.Millisecond // the recorder waited 300 ms for calls after the reply
	}
	s := scheduler.New(opts)
	if err := b.player.Use(s, copies); err != nil {
		return scheduler.Report{}, err
	}
	if b.database != nil {
		b.database.Use(&pgseam.Run{
			Gate: s, Owner: copies.Owner, Sure: b.player.Sure, Restore: copies.Restore, Recorded: b.shapes,
			Done: func(st *pgseam.Statement) { s.Answered(st) },
		})
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { // don't wait for replies from an app that has gone
		select {
		case <-app.exited:
			cancel()
		case <-ctx.Done():
		}
	}()
	// Asked to stop, an app may finish its requests first, with more such calls.
	out := watch(app, ours, app.group.kill)
	trigger := b.flow.Trigger.Request
	rep, err := s.Run(ctx, operation(trigger), n, func(ctx context.Context, request int) string {
		return b.send(ctx, copies, request)
	})
	notes, escaped := out.stop()
	b.blind = max(b.blind, app.blind, out.blind)
	if escaped != nil {
		return rep, escaped
	}
	b.nearby = append(b.nearby, notes...)
	for i, e := range rep.Events {
		// The schedule let these through, but the database said no.
		if st, ok := rep.Details[i].(*pgseam.Statement); ok && e.Status == "ok" && st.Code() != "" {
			rep.Events[i].Status = st.Code()
		}
	}
	if !app.running() {
		err := r.crashed(app, fmt.Sprintf("the app crashed with %s, seed %d", p.with(n), p.seed))
		if e := (*Error)(nil); errors.As(err, &e) && len(p.faults) > 0 {
			e.Hint = "handle a failure of " + cmp.Or(p.faults[0].Match, "that call") + " in the app, so that one bad answer can't take it down"
		}
		return rep, err
	}
	if err != nil && ctx.Err() == nil {
		return rep, envErr("", "%v%s", err, r.lastOutput(app))
	}
	return rep, err
}

// send delivers one copy of the recorded request and returns the reply's status.
func (b *bench) send(ctx context.Context, copies *httpseam.Copies, request int) string {
	t := b.flow.Trigger.Request
	target, err := url.Parse(copies.Personalize(t.URL, request))
	if err != nil {
		return "error"
	}
	target.Scheme, target.Host = "http", "127.0.0.1:"+strconv.Itoa(b.flow.Target.Port)
	req, err := http.NewRequestWithContext(ctx, t.Method, target.String(), strings.NewReader(copies.Personalize(string(t.Body), request)))
	if err != nil {
		return "error"
	}
	for name, values := range t.Header {
		for _, v := range values {
			if v != redact.Mask {
				req.Header.Add(name, copies.Personalize(v, request))
			}
		}
	}
	for name, v := range b.headers {
		req.Header.Set(name, v)
	}
	req.Header.Set("Traceparent", httpseam.TraceParent(request))
	resp, err := sender.Do(req)
	if err != nil {
		return "error"
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return "error"
	}
	return strconv.Itoa(resp.StatusCode)
}

// goesOn reports whether the app went on making calls after its reply to the recorded request.
func (b *bench) goesOn() bool {
	return slices.ContainsFunc(b.flow.Calls, func(c store.Call) bool { return c.OffsetMS > b.flow.Trigger.DurationMS })
}

// sameCall reports whether a fault is for a call. match is a setting, or a recorded call,
// and the app may put another ID in the path every time.
func sameCall(match, operation string) bool {
	return strings.HasPrefix(operation, match) ||
		strings.Contains(match, " /") && strings.HasPrefix(httpseam.Blank(operation), httpseam.Blank(match))
}

// unsure reports whether it is only a guess which copy made a call. The scheduler goes by
// what the app does right after it was given something. That fails if the app does several
// things at once, or if one request waits for something that another has, such as one of the
// app's database connections.
func unsure(n int, detail any) bool {
	if n < 2 {
		return false
	}
	switch d := detail.(type) {
	case *httpseam.Detail:
		return !d.Known
	case *pgseam.Statement:
		return !d.Own
	}
	return false
}

// isMixed reports whether a call had the IDs of two copies in it. Then an answer went to the
// wrong copy before that, and what the app did after it means nothing.
func isMixed(detail any) bool {
	d, ok := detail.(*httpseam.Detail)
	return ok && d.Mixed
}

// judge decides between pass, fail and inconclusive. A run only passes when it reached
// the code under test and nothing kept it from being a fair test.
func (r *Runner) judge(b *bench, p plan, n int, rep scheduler.Report) level {
	visits := b.visits(rep)
	missed := cmp.Or(b.missed(p, rep, visits), r.notCalled(p.broke, rep))
	rep.SeamReached = rep.SeamReached && missed == ""
	l := level{plan: p, copies: n, report: rep}
	deliveries := 1
	if slices.ContainsFunc(p.faults, func(f config.Fault) bool { return f.Type == "duplicate_webhook" }) {
		deliveries = 2
	}
	var live []detector.Call
	mixed := false
	for i, e := range rep.Events {
		if e.Direction == "outbound" {
			c := observed(e, rep.Details[i])
			c.Unsure = unsure(n, rep.Details[i])
			mixed = mixed || n > 1 && isMixed(rep.Details[i])
			live = append(live, c)
		}
	}
	l.found = detector.Check(detector.Input{Recorded: b.recorded, Live: live, Requests: n, Deliveries: deliveries, Rules: r.Config.Invariants, WasStarved: p.starved})

	inconclusive := func(reason, detail string) level {
		detail, _ = r.Redactor.Text(detail)
		l.status, l.reason, l.detail, l.found.Violations = store.StatusInconclusive, reason, detail, nil
		return l
	}
	away, stray := b.turnedAway(visits), ""
	if rep.Unmatched > 0 {
		stray, _ = r.strays(rep, visits)
	}
	switch {
	case rep.Disturbed > 0:
		return inconclusive(store.ReasonMachineTooSlow, "")
	case mixed && (len(l.found.Violations) > 0 || away != "" || stray != "" || missed != ""):
		return inconclusive(store.ReasonMixedUp, "The app did several things at once for each request, and some requests got the answers of others.")
	case len(l.found.Violations) > 0:
		l.status = store.StatusFail
		return l
	case rep.Endless:
		return inconclusive(store.ReasonEndless, fmt.Sprintf("The app went on making calls, and the run was ended after %d of them.", len(live)))
	case away != "":
		return inconclusive(store.ReasonEarlyError, away)
	case stray != "":
		return inconclusive(store.ReasonSeamUnmatched, stray)
	case len(p.faults) > 0 && rep.FaultsFired == 0:
		return inconclusive(store.ReasonFaultNotTriggered, missed)
	case !rep.SeamReached:
		return inconclusive(store.ReasonSeamUnmatched, missed)
	}
	if other := b.allReplied(visits); other != "" {
		return inconclusive(store.ReasonReplyChanged, other)
	}
	l.status = store.StatusPass
	if len(p.faults) == 0 && !rep.LimitTripped {
		l.reason = store.ReasonLimitNotReached
	}
	return l
}

// patienceNote points out a call the app never gave up on.
func patienceNote(l level) string {
	for _, e := range l.report.Events {
		if e.InjectedFault == "timeout" && e.Status == "ok" {
			return fmt.Sprintf("The app waited %d seconds for %s and never gave up. It may have no timeout.", e.DurationMS/1000, e.Operation)
		}
	}
	return ""
}

// behindNote says what PreScale can't know about work that the app does after its reply.
func behindNote(l level) string {
	if l.status != store.StatusPass || len(l.report.Behind) == 0 {
		return ""
	}
	op := ""
	for _, e := range l.report.Events {
		if e.Direction == "outbound" && e.Status != "ok" && slices.Contains(l.report.Behind, e.LogicalRequestID) {
			op = e.Operation
		}
	}
	return fmt.Sprintf("%s failed after the app had replied, and the app didn't try again within 5 seconds. If it does so later, as many job queues do, this run hasn't tested that.", op)
}

// modelNote says what PreScale can't know about an agent. The model gives its recorded answer
// whatever it is told, so it doesn't show whether it was told that a call failed.
func modelNote(l level) string {
	if l.status != store.StatusPass {
		return ""
	}
	failed := map[string]string{}
	for _, e := range l.report.Events {
		switch {
		case e.Direction != "outbound":
		case e.Seam != "llm" && e.Status != "ok" && e.Status != "unmatched":
			failed[e.LogicalRequestID] = e.Operation
		case e.Seam == "llm" && e.Status == "ok" && failed[e.LogicalRequestID] != "":
			return fmt.Sprintf("%s failed, and the app went on to ask the model. PreScale gives the recorded answer, so it can't tell whether the app told the model about the failure. Check that it does.", failed[e.LogicalRequestID])
		}
	}
	return ""
}

// errorNote counts the users who got an error in a run that broke no rule.
func (b *bench) errorNote(l level) string {
	if l.status != store.StatusPass || b.flow.Trigger.Response.Status >= 500 {
		return ""
	}
	failed, all := 0, 0
	for _, e := range l.report.Events {
		if e.Direction != "inbound" {
			continue
		}
		all++
		if e.Status == "error" || strings.HasPrefix(e.Status, "5") {
			failed++
		}
	}
	if failed == 0 {
		return ""
	}
	return fmt.Sprintf("%d of %d requests got an error reply. No rule covers that, but your users would see it.", failed, all)
}

func operation(req store.Request) string {
	path := req.URL
	if u, err := url.Parse(req.URL); err == nil {
		path = u.EscapedPath()
	}
	return req.Method + " " + path
}

// operations lists the recorded calls that a built-in fault profile is tried on.
func operations(flow store.Flow, profile string) []string {
	var out []string
	for _, c := range flow.Calls {
		switch {
		case c.Statement == nil:
			out = append(out, operation(c.Request))
		case profile == "disconnect" || profile == "server-error":
			// The others are about services. And a failed read has nothing to do twice.
			if op := c.Statement.Operation; op == "COMMIT" || matters(c.Seam, op) {
				out = append(out, op)
			}
		}
	}
	return out
}

// report turns a level into the run that is shown and saved.
func (r *Runner) report(flow store.Flow, l level, seed int64, most int, profile string, took time.Duration) store.Run {
	run := store.Run{
		PrescaleVersion: r.Version, FlowName: flow.Name, Seed: seed, Status: l.status,
		Config: store.RunConfig{
			Multiplier: most, FaultProfile: profile,
			Limits: l.plan.limits, Faults: l.plan.faults, IdenticalCopies: l.plan.identical,
			Rules: r.Config.Invariants, FlowRecordedAt: flow.RecordedAt,
		},
		Outcome: store.Outcome{
			Reason: l.reason, Detail: l.detail, SeamReached: l.report.SeamReached,
			LimitTripped: l.report.LimitTripped, PeakInFlight: l.report.PeakInFlight,
		},
		DurationMS: took.Milliseconds(),
		Summary: store.Summary{
			TotalLogicalRequests: l.copies, MaxRetryFactor: l.found.MaxRetryFactor, DuplicateSideEffects: l.found.Duplicates,
			PoolStarvationEvents: l.found.Starved,
		},
		Violations: l.found.Violations, Events: l.report.Events,
	}
	for _, e := range l.report.Events {
		if e.Direction == "outbound" {
			run.Summary.TotalSeamCalls++
		}
	}
	if l.status == store.StatusFail {
		run.Config.BreakingConcurrency, run.Outcome.MinFailingConcurrency = l.copies, l.copies
		switch {
		case len(l.plan.faults) > 0:
			run.Outcome.Trigger = "fault(" + l.plan.faults[0].Type + ")"
		case l.copies == 1 && !l.report.LimitTripped:
			run.Outcome.Trigger = "none" // it breaks with nothing going wrong
		default:
			run.Outcome.Trigger = "load"
		}
	}
	return run
}
