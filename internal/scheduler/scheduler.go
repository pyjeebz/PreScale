// Package scheduler decides, repeatably, when each outside call an app makes is
// answered and what the answer is.
//
// The app is a real process, so its goroutines and sockets run in any order they
// like. The scheduler gets a repeatable order out of that with three ideas:
//
//   - One at a time. It gives the app one thing (a new request, or one answer) and
//     waits for the app to react before giving it the next. So it also knows which
//     request caused which call, without any change to the app.
//   - Virtual time. Events happen in (virtual time, fixed tie-break) order, whatever
//     order they physically arrived in. When every request is waiting on an ordinary
//     answer, the clock jumps ahead.
//   - Real time for the app's own timers. When the app may act by itself, because it
//     is sleeping before a retry or waiting on a slow answer it could give up on,
//     virtual time moves no faster than real time. Otherwise a 1 second sleep would
//     seem to take no time, or a timeout would never fire.
//
// It can't control time, threads or random numbers inside the app. An app that
// sleeps for a random time can still act in a different order.
package scheduler

import (
	"cmp"
	"container/heap"
	"context"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/store"
)

const (
	// Recorded times are kept within these bounds. A local stand-in answers in under
	// a millisecond, which would hide every overlap, and a 30 second model call would
	// make a replay slow without telling us more.
	minLatencyMS = 100
	minQueryMS   = 2 // the same for a database, which really is quick
	maxLatencyMS = 1000

	rejectMS      = 5      // a 429 or 500 comes back quickly
	latencyMS     = 1000   // extra time for a "latency" fault that doesn't say
	pauseMS       = 150    // the same for a "db_pause" fault
	duplicateMS   = 50     // a repeated delivery arrives this much later, unless the fault says when
	defaultHangMS = 10_000 // how long a "timeout" fault holds an answer back
	minuteMS      = 60_000

	// gridMS is the resolution for the app's own delays. Rounding down to it hides
	// the few milliseconds by which a sleep overruns.
	gridMS = 50

	// slowMS is how much extra time makes an answer slow enough to run in real time, so
	// that the app's own timeout can go off. Below it the difference means nothing,
	// because the ordinary time is partly our invention (see minLatencyMS).
	slowMS = 100
	// marginMS is how long word of the app's timeout may take to get here.
	marginMS = 10
	// behindMS is how long to wait for an app that replied, and carries on by itself with a call
	// that went wrong. Nothing says when it is done with that, and it may sleep before a retry.
	behindMS = 5000
	// togetherMS is how long the app has to be silent after it acted by itself. Requests that
	// give up at the same moment don't all say so at once, least of all on a busy machine.
	togetherMS = 5
)

// Options configures one run.
type Options struct {
	Seed   int64
	Limits config.Limits
	Faults []config.Fault

	// Parallel says the app was seen making a call while another was in progress.
	// Without it, a request with an open call can't be the one making a new call.
	Parallel bool
	// Quiet is how long to wait for more after a parallel call or a reply.
	Quiet time.Duration
	// Linger is how long to wait after the last reply for work that the app carries on with.
	Linger time.Duration
	// Most is how many calls one request may make. An app that tries again for ever would keep
	// a run going for ever. 0 means no limit.
	Most int
	// Same reports whether a call is one that a fault is for. By default, it is one whose
	// operation starts with the fault's Match.
	Same func(match, operation string) bool
	// Stall is how long the app may do nothing at all before the run fails.
	Stall time.Duration
}

// Action is what the seam should do with a call.
type Action int

// The possible actions.
const (
	Respond    Action = iota // send the recorded answer
	Reject429                // send "too many requests" with RetryAfterMS
	Fail500                  // send a server error
	Disconnect               // drop the connection
	Unmatched                // nothing was recorded for this call
	Closed                   // the run is over
	Early                    // no request was sent yet, so this is the app's start
)

// Answer tells the seam what to do with a call.
type Answer struct {
	Action       Action
	RetryAfterMS int64
}

// Call is one outside call, as a seam saw it.
type Call struct {
	Seam      string
	Host      string // limits apply per host
	Operation string // such as "POST /v1/orders"
	Payload   string // hash of the request; the same hash means the same call again
	// Shape is the same hash with IDs, dates and numbers blanked out. The time a call takes
	// is drawn from it, because an app may send a new timestamp or random ID on every run.
	Shape string

	// Request is the logical request that made the call, when the seam can tell from
	// the call itself. Zero lets the scheduler work it out.
	Request int

	// Usual is how often one request makes this call, going by the recording. Zero means
	// that isn't known.
	Usual int

	// Conn is the database connection a statement uses, and Holds says whether that
	// connection is still inside a transaction afterwards. Together they decide who has a
	// place in the pool. Conn is empty for calls that aren't to a database.
	Conn  string
	Holds bool

	// Key is the idempotency key sent with the call, if any.
	Key string
	// Detail is handed back in Report.Details, next to the call's event.
	Detail any

	// Resolve finds the recorded answer once the request is known, and returns how
	// long it originally took. It is called in event order, one call at a time.
	Resolve func(request int) (recordedMS int64, ok bool)
}

// Report is what happened in a run.
type Report struct {
	Events       []store.Event
	Details      []any // one for each event; nil for inbound ones
	PeakInFlight int   // most simultaneous calls to one host
	LimitTripped bool  // a ceiling was exceeded
	SeamReached  bool  // the app made at least one call that had a recording
	Unmatched    int   // calls with no recording
	FaultsFired  int
	// Disturbed counts answers the app gave up on because PreScale was late with them,
	// and not because of the schedule. A run where this happened can't be trusted.
	Disturbed int
	// Endless is true if the run was ended because of Options.Most.
	Endless bool
	// Behind lists the requests that had replied when one of their calls went wrong, and that
	// didn't try it again for as long as we waited.
	Behind []string
	// Starved says that the machine was too busy to be sure of the order. One pass isn't
	// enough then. See pulse and when.
	Starved bool
}

// Scheduler runs one schedule. Use a new one for each run.
type Scheduler struct {
	opts      Options
	in        chan message
	over      chan struct{}
	queue     eventQueue
	clock     int64
	answersMu sync.Mutex
	answers   []answer // see Answered

	began time.Time
	calls int // made so far, by all requests

	letIn   int64 // the virtual time of the last call that was let in
	wrong   bool  // something was heard of too late to be put in order; see when
	threads []*thread
	current *thread         // the thread that was last given something
	waiting bool            // settle is waiting for current to react
	reacted []time.Duration // how long the app took to react, the last few times
	opening int             // database connections being opened right now
	hasty   bool            // the app retries at once after a 429
	quiet   map[string]bool // situations in which the app went quiet
	live    int
	hosts   map[string]*host
	matched map[string]int // calls so far, by request and fault
	report  Report
}

// thread is one delivery of one request, from the app receiving it to its reply.
type thread struct {
	id      int
	request int
	rank    uint64  // seeded, so each seed breaks ties its own way
	taken   *thread // whose reply this delivery's reply is; see replied
	started bool
	acted   bool // has made a call or replied at least once
	done    bool
	open    int            // calls waiting for an answer
	sent    map[string]int // payloads sent so far
	calls   int            // the same, counting only those that are surely its own
	failed  string         // payload of its last call, if that didn't get an answer

	// While running, the app may act by itself. It has been free to since sinceV in
	// virtual time, which was sinceR in real time.
	running bool
	sinceV  int64
	sinceR  time.Time
	refused bool // was just told "too many requests"
	asking  any  // the statement that the database is working on, which can wait for a lock

	event int // index of its inbound event
}

type host struct {
	inFlight int
	admitted []int64 // when calls were let in, for the per-minute limit

	// For a database: the connections that have a place in the pool, and the statements
	// waiting for one, longest first.
	pool  map[string]bool
	queue []*call
}

type call struct {
	Call
	th       *thread
	arrived  time.Time
	reply    chan Answer
	answer   Answer
	status   string
	event    int
	counted  bool      // takes up room on the host
	slow     bool      // the app may give up before the answer comes
	due      time.Time // when a slow answer should arrive, in real time
	since    int64     // when the request was first ready to make the call
	overdue  bool      // the app gave up on an answer that should have been there
	admitted bool
	aborted  bool
	settled  bool
}

type message struct {
	call    *call
	aborted bool
	done    *thread
	status  string

	host, conn string // a connection that closed
	opening    int    // 1 when a connection starts to open, -1 when it has
	answered   bool   // there is something new in Scheduler.answers
}

type kind int

// At the same moment, finished calls free their room before new calls arrive.
const (
	kindFinish kind = iota
	kindStart
	kindArrive
)

type event struct {
	at   int64
	kind kind
	th   *thread
	call *call
}

// New returns a Scheduler for one run.
func New(opts Options) *Scheduler {
	if opts.Same == nil {
		opts.Same = func(match, operation string) bool { return strings.HasPrefix(operation, match) }
	}
	if opts.Linger == 0 {
		opts.Linger = gridMS * time.Millisecond
	}
	if opts.Quiet == 0 {
		opts.Quiet = time.Millisecond
	}
	if opts.Stall == 0 {
		opts.Stall = 30 * time.Second
	}
	return &Scheduler{
		opts: opts, in: make(chan message, 256), over: make(chan struct{}),
		hosts: map[string]*host{}, matched: map[string]int{}, quiet: map[string]bool{},
	}
}

// draw returns a number fixed by the seed and the names given. Each decision has its
// own, so a fix that adds or removes one call doesn't change the others.
func (s *Scheduler) draw(names ...string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(strings.Join(names, "\x00")))
	return rand.NewPCG(uint64(s.opts.Seed), h.Sum64()).Uint64()
}

// Do hands a call to the scheduler and waits for the answer. Seams call it from as
// many goroutines as the app has calls. ctx ends when the app gives up on the call.
func (s *Scheduler) Do(ctx context.Context, c Call) Answer {
	c.Shape = cmp.Or(c.Shape, c.Payload)
	cl := &call{Call: c, arrived: time.Now(), reply: make(chan Answer, 1)}
	select {
	case s.in <- message{call: cl}:
	case <-s.over:
		return Answer{Action: Closed}
	}
	select {
	case a := <-cl.reply:
		return a
	case <-s.over:
	case <-ctx.Done():
		select {
		case s.in <- message{call: cl, aborted: true}:
		case <-s.over:
		}
	}
	return Answer{Action: Closed}
}

// Run sends n copies of a request at once and returns when all of them are answered.
// send delivers one copy to the app and returns its reply status. It is called once
// for each delivery, in its own goroutine.
func (s *Scheduler) Run(ctx context.Context, operation string, n int, send func(ctx context.Context, request int) string) (rep Report, err error) {
	defer close(s.over)
	s.began = time.Now()
	p := startPulse()
	defer func() { rep.Starved = p.end() || s.wrong }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	deliveries, apart := 1, int64(0)
	for _, f := range s.opts.Faults {
		if f.Type == "duplicate_webhook" {
			deliveries, apart = 2, int64(cmp.Or(f.DelayMS, duplicateMS))
		}
	}
	for d := range deliveries {
		for r := 1; r <= n; r++ {
			th := &thread{id: len(s.threads) + 1, request: r, sent: map[string]int{}}
			th.rank = s.draw("rank", strconv.Itoa(th.id))
			th.taken = th
			s.threads = append(s.threads, th)
			heap.Push(&s.queue, &event{at: int64(d) * apart, kind: kindStart, th: th})
			s.report.FaultsFired += d
		}
	}
	s.live = len(s.threads)

	for {
		if err := s.next(ctx); err != nil {
			return s.report, err
		}
		if s.tooMany() {
			s.report.Endless = true
			return s.report, nil
		}
		if s.queue.Len() == 0 {
			for _, th := range s.threads {
				if th.done && th.running && th.open == 0 {
					s.report.Behind = append(s.report.Behind, requestID(th.request))
				}
			}
			return s.report, nil
		}
		ev := heap.Pop(&s.queue).(*event)
		s.clock = max(s.clock, ev.at)
		gave := false // whether the app was given something to react to
		switch ev.kind {
		case kindStart:
			s.start(ctx, ev.th, operation, send)
			gave = true
		case kindArrive:
			s.letIn = s.clock
			s.admit(ev.call)
		case kindFinish:
			gave = s.finish(ev.call)
		}
		if gave {
			if err := s.settle(ctx); err != nil {
				return s.report, err
			}
		}
	}
}

// next waits until the first event in the queue may happen: until no running thread
// could still do something at an earlier virtual time. It returns with an empty
// queue when the run is over.
func (s *Scheduler) next(ctx context.Context) error {
	stalled := time.Now().Add(s.opts.Stall)
	linger := time.Now().Add(s.opts.Linger)
	var silent time.Time // when the app has been silent for long enough
	for {
		// Take in everything that has already arrived before judging what is first.
		for len(s.in) > 0 {
			s.handle(<-s.in)
			silent = time.Now().Add(togetherMS * time.Millisecond)
		}
		until := stalled
		if s.queue.Len() > 0 {
			until = s.readyAt(s.queue[0])
			if until.Before(silent) {
				until = silent
			}
			if !until.After(time.Now()) {
				return nil
			}
		} else if s.live == 0 {
			until = linger // the app may carry on working after its last reply
			for _, th := range s.threads {
				if t := th.sinceR.Add(behindMS * time.Millisecond); th.running && t.After(until) {
					until = t
				}
			}
		}
		got, err := s.receive(ctx, until)
		if err != nil {
			return err
		}
		if got {
			stalled = time.Now().Add(s.opts.Stall)
			silent = time.Now().Add(togetherMS * time.Millisecond)
		} else if s.queue.Len() == 0 {
			if s.live == 0 {
				return nil
			}
			return s.stallError()
		}
	}
}

// tooMany reports whether a request made more calls than any app needs. An app that sleeps
// before each try gets there slowly, so after a minute fewer are enough.
func (s *Scheduler) tooMany() bool {
	most := s.opts.Most
	if most == 0 {
		return false
	}
	if time.Since(s.began) > time.Minute {
		most = most/2 + 1
	}
	return s.calls > most*len(s.threads) || slices.ContainsFunc(s.threads, func(th *thread) bool { return th.calls > most })
}

func (s *Scheduler) stallError() error {
	var waiting []string
	for _, th := range s.threads {
		if !th.done {
			waiting = append(waiting, requestID(th.request))
		}
	}
	return fmt.Errorf("the app did nothing for %v while handling %s", s.opts.Stall, strings.Join(waiting, ", "))
}

func (s *Scheduler) readyAt(ev *event) time.Time {
	var ready time.Time
	for _, th := range s.threads {
		// At the same moment only calls compete with each other, for room on a host.
		wait := ev.at - th.sinceV
		if !th.running || th.asking != nil || wait < 0 || wait == 0 && ev.kind != kindArrive {
			continue
		}
		// Something the app does during this grid step counts as happening at its
		// start, so let the whole step pass. Then wait half a step more: sleeps tend to
		// be round numbers, and two things at the same instant can't be told apart.
		ms := max((wait/gridMS+1)*gridMS, th.slack()) + gridMS/2
		if th.open > 0 {
			// It can only give up on its slow call. Holding everything back by more than
			// this would make other answers late, and set off timeouts that are our fault.
			ms = wait + marginMS
		}
		if ev.th == th && ev.kind == kindFinish {
			ms = wait // its own slow answer comes exactly on time
		}
		if th.done && th.open == 0 {
			ms = min(ms, behindMS)
		}
		if t := th.sinceR.Add(time.Duration(ms) * time.Millisecond); t.After(ready) {
			ready = t
		}
	}
	return ready
}

// receive takes one message from the app's side, or returns false at the deadline.
func (s *Scheduler) receive(ctx context.Context, deadline time.Time) (bool, error) {
	select { // a message that is already here beats the deadline
	case m := <-s.in:
		s.handle(m)
		return true, nil
	default:
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case m := <-s.in:
		s.handle(m)
		return true, nil
	case <-timer.C:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// settle waits for the app to react to what it was just given: to make a call or to
// reply. If it does neither in good time, it is off doing something of its own and
// stays running.
func (s *Scheduler) settle(ctx context.Context) error {
	s.waiting = true
	defer func() { s.waiting = false }()
	th, began := s.current, time.Now()
	// Once the app has gone quiet in a situation, expect it to again and wait less: the
	// longer this takes, the likelier it is that another request wakes up meanwhile.
	patience := time.Duration(th.slack()) * time.Millisecond
	situation := s.situation(th)
	if s.quiet[situation] {
		least := 5 * time.Millisecond
		if !th.acted {
			least *= 2 // or a hiccup could make the app queue two requests the other way round
		}
		patience = min(patience, max(8*s.pace(), least))
	}
	if th.open > 0 {
		patience = 5 * s.opts.Quiet // probably just waiting for its other calls
	}
	deadline := began.Add(patience)
	reacted := false
	refused := th.refused
	for {
		open, done, opening := th.open, th.done, s.opening
		got, err := s.receive(ctx, deadline)
		if err != nil {
			return err
		}
		if s.opening > 0 && time.Since(th.sinceR) < s.opts.Stall {
			deadline = time.Now().Add(patience)
			continue
		}
		if opening > 0 {
			began = time.Now() // the login doesn't say how quick the app is
			deadline = began.Add(patience)
			if !got {
				continue
			}
		}
		if !got {
			if th.open > 0 {
				th.running = th.running && s.hasSlowCall(th)
			} else if !reacted {
				s.quiet[situation] = true
			}
			return nil
		}
		if th.open > open || th.done != done {
			now := time.Now()
			s.hasty = s.hasty || refused && th.open > open
			if !reacted {
				s.reacted = append(s.reacted[max(0, len(s.reacted)-31):], now.Sub(began))
			}
			reacted = true
			if !th.done && !s.opts.Parallel {
				return nil
			}
			deadline = now.Add(s.opts.Quiet)
		}
	}
}

// slack is how long, in real milliseconds, the app may take to react and still count
// as reacting at once. A starved machine makes a quick app slow. There is no extra
// room after a bad answer, when a short wait may be a deliberate pause, or while a
// call is open, when only the app's own timeout can make it act.
func (th *thread) slack() int64 {
	if th.failed != "" || th.open > 0 {
		return gridMS
	}
	return 2 * gridMS
}

// situation sorts what a thread was just given into kinds that apps react to alike.
func (s *Scheduler) situation(th *thread) string {
	switch {
	case !th.acted:
		return "new request" // a busy app may queue it
	case th.failed != "":
		return "bad answer" // it may sleep before a retry
	}
	return "good answer"
}

func (s *Scheduler) hasSlowCall(th *thread) bool {
	for _, h := range s.hosts {
		if slices.ContainsFunc(h.queue, func(c *call) bool { return c.th == th && !c.aborted }) {
			return true
		}
	}
	for _, ev := range s.queue {
		if ev.th == th && ev.call != nil && ev.call.slow && !ev.call.aborted {
			return true
		}
	}
	return false
}

func (s *Scheduler) start(ctx context.Context, th *thread, operation string, send func(context.Context, int) string) {
	th.started = true
	th.event = s.record(store.Event{
		LogicalRequestID: requestID(th.request), Seam: "http", Direction: "inbound", Operation: operation,
	})
	if th.id > th.request {
		s.report.Events[th.event].InjectedFault = "duplicate_webhook"
	}
	s.resume(th)
	go func() {
		status := send(ctx, th.request)
		select {
		case s.in <- message{done: th, status: status}:
		case <-s.over:
		}
	}()
}

func (s *Scheduler) resume(th *thread) {
	s.current = th
	th.running, th.sinceV, th.sinceR = !th.done, s.clock, time.Now()
}

// handle notes something the app did and queues it at the virtual time it happened.
func (s *Scheduler) handle(m message) {
	s.hearAnswers()
	switch {
	case m.answered: // done
	case m.opening != 0:
		s.opening += m.opening

	case m.conn != "":
		if h := s.hosts[m.host]; h != nil && h.pool[m.conn] {
			s.leave(h, m.conn)
		}

	case m.done != nil:
		th := s.replied(m.done)
		e := &s.report.Events[th.event]
		e.Status, e.DurationMS = m.status, s.when(th)-e.VirtualTSMS
		th.done, th.acted, th.running = true, true, false
		s.live--

	case m.aborted:
		c := m.call
		if c.settled || c.aborted {
			return
		}
		c.aborted = true
		c.th.open--
		c.th.failed = c.Payload
		at := s.when(c.th)
		if !c.th.running {
			c.th.running, c.th.sinceV, c.th.sinceR = true, at, time.Now()
		}
		if !c.admitted {
			return // admit will see that it was dropped
		}
		c.overdue = !c.slow || !c.due.IsZero() && time.Now().After(c.due)
		heap.Push(&s.queue, &event{at: at, kind: kindFinish, th: c.th, call: c})

	default:
		c := m.call
		th := s.owner(c)
		if th == nil {
			c.settled = true
			c.reply <- Answer{Action: Early}
			return
		}
		at := s.clock
		if h := s.hosts[c.Host]; s.heldUp(th) && (h == nil || !h.pool[c.Conn]) {
			c.since = th.sinceV
		} else {
			at = s.when(th)
			c.since = at
		}
		c.th = th
		th.acted, th.running = true, th.running && s.hasSlowCall(th)
		th.open++
		th.sent[c.Shape]++
		if s.calls++; c.Request > 0 || len(s.threads) == 1 {
			th.calls++
		}
		th.failed = ""
		heap.Push(&s.queue, &event{at: at, kind: kindArrive, th: th, call: c})
	}
}

// replied returns the thread that a delivery's reply belongs to. Copies can be
// identical, so two that woke up together may have been taken for each other. A reply
// says for certain which delivery it was. If that one still has a call open, the two
// were swapped, so swap their names for good. It makes no difference which is which.
func (s *Scheduler) replied(delivery *thread) *thread {
	th, cur := delivery.taken, s.current
	if s.opts.Parallel || th.open == 0 || !s.waiting || cur.open > 0 || cur.done {
		return th
	}
	for _, other := range s.threads {
		if other.taken == cur {
			other.taken, delivery.taken = th, cur
			break
		}
	}
	return cur
}

// heldUp reports whether th could only act now because another request was given
// something, as when that one put a connection back in the app's own pool. It isn't
// so after a bad answer, when th was more likely waiting to try again.
func (s *Scheduler) heldUp(th *thread) bool {
	if !th.running || th.failed != "" || th == s.current || s.current == nil {
		return false
	}
	if !th.acted {
		return true // see when
	}
	return time.Since(s.current.sinceR) < max(8*s.pace(), 5*time.Millisecond)
}

// when returns the virtual time of something th just did.
func (s *Scheduler) when(th *thread) int64 {
	at := s.clock
	// A thread that never acted was queued inside the app, not sleeping. It moves when
	// something else finishes, which is now.
	if th.running && th.acted {
		// The app's timer can start just before we look at the clock, so a 250 ms wait
		// can seem to take 249.
		if slept := time.Since(th.sinceR).Milliseconds() + marginMS; slept >= th.slack() {
			own := th.sinceV + slept/gridMS*gridMS
			// next waits only marginMS for a request to give up. One thread that is held up for
			// longer is enough to miss it, and pulse, on another thread, sees nothing. So check
			// whether something went ahead that should have come after this.
			s.wrong = s.wrong || own < s.clock || own == s.letIn
			at = max(at, own)
		}
	}
	return at
}

// owner works out which thread made a call.
func (s *Scheduler) owner(c *call) *thread {
	cur := s.current
	if c.Request > 0 {
		if cur != nil && cur.request == c.Request && !cur.done {
			return cur
		}
		var last *thread
		for _, th := range s.threads {
			if th.request == c.Request && th.started {
				if last = th; th.running {
					return th
				}
			}
		}
		if last != nil {
			return last
		}
	}
	// Something may have woken up by itself. A repeat of a call that just failed
	// belongs to a request it failed for. After that, sleepers wake in the order they
	// fell asleep.
	retries := func(th *thread) bool { return th.failed != "" && th.failed == c.Payload }
	var best *thread
	for _, th := range s.threads {
		if !th.running || th.asking != nil || th.done && th.failed == "" || th == cur || th.open > 0 && !s.opts.Parallel {
			continue
		}
		if best == nil || (retries(th) && !retries(best)) ||
			(retries(th) == retries(best) && th.sinceR.Before(best.sinceR)) {
			best = th
		}
	}
	if !s.waiting {
		if cur != nil && cur.running && (best == nil || (retries(cur) && !retries(best))) {
			return cur
		}
		return cmp.Or(best, cur) // cur: work the app carries on with after replying
	}
	// The app was just given something, so this is most likely its reaction.
	switch {
	case best == nil:
		return cur
	case cur.done, cur.open > 0 && !s.opts.Parallel:
		return best
	case c.Usual > 0 && cur.sent[c.Shape] >= c.Usual && cur.failed == "" && best.failed == "":
		// It has made this call as often as it should. When it hands its database connection
		// to a request that was waiting for one, that one's first statement can get here
		// before its own reply does.
		return best
	case !retries(best):
		return cur
	case retries(cur):
		// Both could be retrying. An app that sleeps after a 429 hasn't got to cur yet.
		if cur.running && !s.hasty {
			return best
		}
		return cur
	case !cur.acted:
		return cur // a new request, making its first call
	}
	return best
}

// admit decides what happens to a call that has reached the outside service.
func (s *Scheduler) admit(c *call) {
	c.admitted = true
	c.event = s.record(store.Event{
		LogicalRequestID: requestID(c.th.request), Seam: c.Seam, Direction: "outbound", Operation: c.Operation, PayloadHash: c.Payload,
		IdempotencyKey: c.Key,
	})
	s.report.Details[c.event] = c.Detail
	h := s.hosts[c.Host]
	if h == nil {
		h = &host{}
		s.hosts[c.Host] = h
	}

	if c.Conn != "" && !c.aborted && !h.enter(c, s.opts.Limits.DBPool) {
		// leave serves it when there is room. Until then the app may run out of patience,
		// so let real time pass.
		c.slow = true
		c.th.running, c.th.sinceV, c.th.sinceR = true, s.clock, c.arrived
		return
	}
	s.serve(c, h)
}

// enter gives a statement's connection a place in the pool, or puts it in the queue.
func (h *host) enter(c *call, size int) bool {
	if h.pool[c.Conn] {
		return true
	}
	if size > 0 && len(h.pool) >= size {
		h.queue = append(h.queue, c)
		return false
	}
	if h.pool == nil {
		h.pool = map[string]bool{}
	}
	h.pool[c.Conn] = true
	return true
}

// leave takes back a connection's place and serves whoever is next.
func (s *Scheduler) leave(h *host, conn string) {
	delete(h.pool, conn)
	for len(h.queue) > 0 {
		c := h.queue[0]
		if !c.aborted {
			if len(h.pool) >= s.opts.Limits.DBPool {
				return
			}
			h.pool[c.Conn] = true
			c.arrived = time.Now() // its answer is due counting from now
			s.serve(c, h)
		}
		h.queue = h.queue[1:]
	}
}

// Release takes back the place of a connection that closed in the middle of a
// transaction.
func (s *Scheduler) Release(hostName, conn string) {
	select {
	case s.in <- message{host: hostName, conn: conn}:
	case <-s.over:
	}
}

// Opening says that the app started to open a database connection, or is done with that.
// Logging in takes a while, and the app is busy with it, not waiting for something else.
func (s *Scheduler) Opening(started bool) {
	m := message{opening: -1}
	if started {
		m.opening = 1
	}
	select {
	case s.in <- m:
	case <-s.over:
	}
}

// answer is a statement that the database is done with.
type answer struct {
	statement any
	at        time.Time
}

// Answered says that the database is done with a statement. It has to be called before the
// app hears of it, and never waits, because the caller may hold a lock that Resolve needs.
func (s *Scheduler) Answered(statement any) {
	s.answersMu.Lock()
	s.answers = append(s.answers, answer{statement, time.Now()})
	s.answersMu.Unlock()
	select {
	case s.in <- message{answered: true}:
	default: // it is about to look anyway
	}
}

// hearAnswers lets the requests go on whose statements the database is done with. If one
// had to wait for a lock, that was the database's doing, and the app only starts now.
func (s *Scheduler) hearAnswers() {
	s.answersMu.Lock()
	defer s.answersMu.Unlock()
	for _, a := range s.answers {
		for _, th := range s.threads {
			if th.asking == a.statement {
				th.asking, th.sinceV, th.sinceR = nil, s.clock, a.at
			}
		}
	}
	s.answers = nil
}

// pace is the longest the app has taken to react lately. The first request to a cold app
// can be slow, and shouldn't count for the rest of the run.
func (s *Scheduler) pace() time.Duration {
	if len(s.reacted) == 0 {
		return 0
	}
	return slices.Max(s.reacted)
}

// serve works out the answer to a call that has got through to the service.
func (s *Scheduler) serve(c *call, h *host) {
	req := requestID(c.th.request)
	if waited := s.clock - c.since; waited > 0 {
		s.report.Events[c.event].WaitedMS = waited
	}
	recorded, ok := c.Resolve(c.th.request)
	if !ok {
		s.report.Unmatched++
		s.answer(c, Answer{Action: Unmatched}, "unmatched", rejectMS)
		return
	}
	s.report.SeamReached = true

	fault := s.fault(c)
	if fault != nil {
		s.report.FaultsFired++
		s.report.Events[c.event].InjectedFault = fault.Type
	}
	retryAfter := int64(s.opts.Limits.RetryAfterMS)
	if fault == nil && c.Conn == "" {
		if wait, full := s.full(h); full {
			s.report.LimitTripped = true
			s.report.PeakInFlight = max(s.report.PeakInFlight, h.inFlight+1)
			s.answer(c, Answer{Reject429, max(retryAfter, wait)}, "429", rejectMS)
			return
		}
	}

	h.inFlight++
	h.admitted = append(h.admitted, s.clock)
	c.counted = true
	s.report.PeakInFlight = max(s.report.PeakInFlight, h.inFlight)

	least := int64(minLatencyMS)
	if c.Conn != "" {
		least = minQueryMS
	}
	base := min(max(recorded, least), maxLatencyMS)
	base += int64(s.draw("latency", req, c.Operation, c.Shape, strconv.Itoa(c.th.sent[c.Shape])) % uint64(base/5+1))
	extra := int64(0)
	if l := s.opts.Limits; l.SlowAbove > 0 && h.inFlight > l.SlowAbove && c.Conn == "" {
		extra = int64(h.inFlight-l.SlowAbove) * int64(l.SlowStepMS)
	}

	answer, status := Answer{Action: Respond}, "ok"
	if fault != nil {
		switch fault.Type {
		case "status_429":
			answer, status, base, extra = Answer{Reject429, retryAfter}, "429", rejectMS, 0
		case "status_500":
			answer, status, base, extra = Answer{Action: Fail500}, "500", rejectMS, 0
		case "disconnect":
			answer, status, base, extra = Answer{Action: Disconnect}, "disconnect", rejectMS, 0
		case "latency":
			extra += int64(cmp.Or(fault.DelayMS, latencyMS))
		case "db_pause":
			extra += int64(cmp.Or(fault.DelayMS, pauseMS))
		case "timeout":
			extra += int64(cmp.Or(fault.DelayMS, defaultHangMS))
		}
	}
	if extra >= slowMS && !c.aborted {
		// The app may have a timeout, so let real time pass from when it made the call.
		c.slow = true
		// Timeouts are nearly always round numbers. Land halfway between two, so that it
		// is never a close call whether the answer or the timeout comes first.
		base, extra = (base+extra)/gridMS*gridMS+gridMS/2, 0
		c.th.running, c.th.sinceV, c.th.sinceR = true, s.clock, c.arrived
	}
	c.due = c.arrived.Add(time.Duration(base+extra) * time.Millisecond)
	s.answer(c, answer, status, base+extra)
}

// full reports whether a host is at a ceiling, and how long until the per-minute
// limit has room.
func (s *Scheduler) full(h *host) (waitMS int64, full bool) {
	l := s.opts.Limits
	if l.RPM > 0 {
		for len(h.admitted) > 0 && h.admitted[0] <= s.clock-minuteMS {
			h.admitted = h.admitted[1:]
		}
		if len(h.admitted) >= l.RPM {
			return h.admitted[0] + minuteMS - s.clock, true
		}
	}
	return 0, l.MaxInFlight > 0 && h.inFlight >= l.MaxInFlight
}

// fault returns the injected fault for this call, if there is one. Calls are counted
// for each request, so every copy meets the same trouble.
func (s *Scheduler) fault(c *call) *config.Fault {
	for i := range s.opts.Faults {
		f := &s.opts.Faults[i]
		if f.Type == "duplicate_webhook" || f.Type == "db_pause" && c.Conn == "" || !s.opts.Same(f.Match, c.Operation) {
			continue
		}
		key := strconv.Itoa(c.th.request) + "/" + strconv.Itoa(i)
		s.matched[key]++
		if f.Call == 0 || f.Call == s.matched[key] {
			return f
		}
	}
	return nil
}

func (s *Scheduler) answer(c *call, a Answer, status string, afterMS int64) {
	c.answer, c.status = a, status
	heap.Push(&s.queue, &event{at: s.clock + afterMS, kind: kindFinish, th: c.th, call: c})
}

// finish gives the app its answer, or notes that the app stopped waiting for it. It
// reports whether the app was given anything.
func (s *Scheduler) finish(c *call) bool {
	if c.settled {
		return false // the app gave up earlier
	}
	c.settled = true
	h := s.hosts[c.Host]
	if c.counted {
		h.inFlight--
	}
	if c.Conn != "" && (!c.Holds || c.answer.Action == Disconnect) {
		defer s.leave(h, c.Conn)
	}
	e := &s.report.Events[c.event]
	e.DurationMS, e.Status = s.clock-e.VirtualTSMS, c.status
	if c.aborted {
		if c.status == "" {
			e.Status = "canceled" // still waiting for a place; the database never saw it
		}
		if c.status == "ok" {
			// The service got the call and did the work. Only the answer was lost.
			e.Status = "timeout"
		}
		if !c.slow || c.overdue {
			s.report.Disturbed++
		}
		return false
	}
	c.th.open--
	s.resume(c.th)
	if c.answer.Action != Respond {
		c.th.failed = c.Payload
		c.th.running = true // also after its reply, because it may try again in the background
	}
	c.th.refused = c.answer.Action == Reject429
	if c.th.asking = nil; c.Conn != "" && c.answer.Action == Respond {
		c.th.asking = c.Detail
	}
	c.reply <- c.answer
	return true
}

func (s *Scheduler) record(e store.Event) int {
	i := len(s.report.Events)
	e.Seq, e.ID, e.VirtualTSMS = i+1, fmt.Sprintf("evt_%03d", i+1), s.clock
	s.report.Events = append(s.report.Events, e)
	s.report.Details = append(s.report.Details, nil)
	return i
}

func requestID(n int) string { return "req_" + strconv.Itoa(n) }

// eventQueue is a heap. Its order never depends on when things physically arrived.
type eventQueue []*event

func (q eventQueue) Len() int      { return len(q) }
func (q eventQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *eventQueue) Push(x any)   { *q = append(*q, x.(*event)) }
func (q *eventQueue) Pop() any {
	old := *q
	ev := old[len(old)-1]
	*q = old[:len(old)-1]
	return ev
}

func (q eventQueue) Less(i, j int) bool {
	a, b := q[i], q[j]
	switch {
	case a.at != b.at:
		return a.at < b.at
	case a.kind != b.kind:
		return a.kind < b.kind
	case a.th.rank != b.th.rank:
		return a.th.rank < b.th.rank
	case a.call != nil && b.call != nil && a.call.Operation != b.call.Operation:
		return a.call.Operation < b.call.Operation
	case a.call != nil && b.call != nil:
		return a.call.Payload < b.call.Payload
	}
	return false
}
