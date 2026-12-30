package runner

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/pyjeebz/prescale/internal/scheduler"
	httpseam "github.com/pyjeebz/prescale/internal/seam/http"
	pgseam "github.com/pyjeebz/prescale/internal/seam/pg"
	"github.com/pyjeebz/prescale/internal/store"
)

// An app that returns early, or that remembers its customers from an earlier run, breaks no
// rule. It must not look fixed. So every request has to make the calls that it made in the
// recording, unless there is a good reason why it didn't; see missed.

// goal is a recorded call that every request has to make again.
type goal struct {
	route     string // see routeOf
	operation string
	times     int
	reads     bool
}

// goals picks the recorded calls that change something. If there are none, the ones that
// only read have to do. A call that the settings let repeat isn't important enough.
func goals(flow store.Flow, ignore []string) []goal {
	var changing, reading []goal
	for _, c := range flow.Calls {
		op, route := routeOf(c)
		verb, _, _ := strings.Cut(op, " ")
		list := &changing
		switch {
		case slices.ContainsFunc(ignore, func(p string) bool { return strings.HasPrefix(op, p) }):
			continue
		case verb == "SELECT" || c.Statement == nil && slices.Contains([]string{"GET", "HEAD", "OPTIONS"}, verb):
			list = &reading
		case !matters(c.Seam, op):
			continue // the start or the end of a transaction
		}
		if i := slices.IndexFunc(*list, func(g goal) bool { return g.route == route }); i >= 0 {
			(*list)[i].times++
			continue
		}
		*list = append(*list, goal{route: route, operation: op, times: 1, reads: list == &reading})
	}
	if len(changing) > 0 {
		return changing
	}
	return reading
}

// routeOf returns what a recorded call is known by. The route is the same for calls that
// differ only in an ID.
func routeOf(c store.Call) (op, route string) {
	if c.Statement != nil {
		return c.Statement.Operation, table(c.Statement.Operation)
	}
	return operation(c.Request), httpseam.Route(c)
}

// table is the route of a statement. Adding ON CONFLICT DO UPDATE to an INSERT is a good
// fix, and doesn't make it another call.
func table(operation string) string {
	if name, ok := strings.CutPrefix(operation, "UPSERT "); ok {
		return "INSERT " + name
	}
	return operation
}

// visit is what one request did, over all its deliveries.
type visit struct {
	tried   map[string]int // calls, by route
	made    map[string]int // those that got a good answer
	replies []string
	called  bool // it made a call that matters

	// Why it may have gone no further.
	stopped bool   // one of its calls got a bad answer, and it never got over that
	refused string // the same, but the database itself said no to this statement
	code    string // and why
	busy    bool   // it said "too busy" before it did anything
}

// visits sorts what happened in a run by request.
func (b *bench) visits(rep scheduler.Report) []*visit {
	var out []*visit
	byID := map[string]*visit{}
	for i, e := range rep.Events {
		v := byID[e.LogicalRequestID]
		if v == nil {
			v = &visit{tried: map[string]int{}, made: map[string]int{}}
			byID[e.LogicalRequestID], out = v, append(out, v)
		}
		if e.Direction == "inbound" {
			v.replies = append(v.replies, e.Status)
			continue
		}
		v.called = v.called || !b.deep || matters(e.Seam, e.Operation)
		route := liveRoute(e, rep.Details[i])
		if v.tried[route]++; e.Status == "ok" {
			v.made[route]++
		}
	}
	for i, e := range rep.Events {
		v, route := byID[e.LogicalRequestID], liveRoute(e, rep.Details[i])
		if e.Direction == "inbound" || slices.Contains([]string{"ok", "unmatched", ""}, e.Status) || v.made[route] >= max(1, b.usual[route]) {
			continue
		}
		if st, ok := rep.Details[i].(*pgseam.Statement); !ok || e.Status != st.Code() {
			v.stopped = true
		} else if v.refused == "" {
			v.refused, v.code = e.Operation, e.Status
		}
	}
	for _, v := range out {
		v.busy = !slices.ContainsFunc(v.replies, func(s string) bool { return s != "429" && s != "503" }) &&
			!slices.ContainsFunc(b.goals, func(g goal) bool { return v.made[g.route] > 0 })
	}
	return out
}

func liveRoute(e store.Event, detail any) string {
	if d, ok := detail.(*httpseam.Detail); ok {
		return d.Route
	}
	return table(e.Operation)
}

// alike reports whether every copy of the request is the same.
func (b *bench) alike(p plan) bool {
	t := b.flow.Trigger.Request
	sent := []string{t.URL, string(t.Body)}
	for _, values := range t.Header {
		sent = append(sent, values...)
	}
	return p.identical || !slices.ContainsFunc(sent, func(s string) bool { return b.copies.Personalize(s, 2) != s })
}

// missed describes the requests that stopped before a call that they should have made. It
// returns nothing if every request got as far as the recorded one, or had a good reason not
// to:
//
//   - One of its own calls got a bad answer, and it stopped because of that.
//   - It said "too busy", or the database refused its statement, or all copies are the same
//     and one is enough. None of these counts if no request made the call.
//   - The call has nothing of the request's own in it, and another request made it. Apps
//     share such calls, as with a login to a service. This one has to have gone on to a
//     later call, or it may just have returned early.
func (b *bench) missed(p plan, rep scheduler.Report, visits []*visit) string {
	same := !p.each && b.alike(p)
	made, shared, sent := map[string]int{}, map[string]bool{}, 0
	for i, e := range rep.Events {
		if e.Direction == "inbound" {
			sent++
		}
		if e.Direction != "outbound" || e.Status != "ok" {
			continue
		}
		route := liveRoute(e, rep.Details[i])
		made[route]++
		switch d := rep.Details[i].(type) {
		case *httpseam.Detail:
			shared[route] = shared[route] || !d.Own
		case *pgseam.Statement:
			shared[route] = shared[route] || !d.Own
		}
	}
	able := 0 // requests that nothing kept from making their calls
	for _, v := range visits {
		if !v.stopped && v.refused == "" && !v.busy {
			able++
		}
	}

	short := make([][]*visit, len(b.goals)) // the requests that stopped before each goal for no good reason
	for _, v := range visits {
		for i, g := range b.goals {
			if v.made[g.route] >= g.times {
				continue
			}
			if v.stopped || made[g.route] > 0 && (same || v.busy || v.refused != "") {
				break
			}
			if made[g.route] > 0 && shared[g.route] {
				later := slices.ContainsFunc(b.goals[i+1:], func(g goal) bool { return v.made[g.route] > 0 })
				// If enough of these calls were made, only our guess whose they were is wrong.
				// Who was refused is the same guess, so able can be too high. But if as many
				// were open at once as all requests together have to make, nobody left one out.
				if g.reads || later || made[g.route] >= able*g.times || atOnce(rep, g.route) >= sent*g.times {
					continue
				}
			}
			short[i] = append(short[i], v)
			break
		}
	}
	worst := 0
	for i := range short {
		if len(short[i]) > len(short[worst]) {
			worst = i
		}
	}
	if len(short) == 0 || len(short[worst]) == 0 {
		return ""
	}
	return b.shortText(b.goals[worst], short[worst], visits)
}

// atOnce returns the most calls to a route that were open at the same moment, whoever made them.
// A request waits for a bad answer before it tries again, so its tries don't add up here. That is
// why this counts for more than the number of refused calls: they can all be from one request that
// kept trying, while another never made the call. What it can't notice is a request that makes
// more of these calls at once than in the recording, and so stands in for another.
func atOnce(rep scheduler.Report, route string) int {
	most := 0
	var ends []int64 // of the calls that are open
	for i, e := range rep.Events {
		if e.Direction != "outbound" || liveRoute(e, rep.Details[i]) != route {
			continue
		}
		ends = slices.DeleteFunc(ends, func(end int64) bool { return end <= e.VirtualTSMS })
		ends = append(ends, e.VirtualTSMS+e.DurationMS)
		most = max(most, len(ends))
	}
	return most
}

// shortText says how many requests stopped before a goal, and what is known about why. short
// are those with no good reason. The others may not have got there either.
func (b *bench) shortText(g goal, short, visits []*visit) string {
	n, first := 0, short[0]
	for _, v := range visits {
		if v.tried[g.route] < g.times {
			n++
		}
	}
	n = max(n, len(short))
	text := fmt.Sprintf("%s never made %s, which is in the recording.", requestsText(n, len(visits)), g.operation)
	if g.times > 1 {
		text = fmt.Sprintf("%s made %s less than the %d times that are in the recording.", requestsText(n, len(visits)), g.operation, g.times)
	}
	if first.refused != "" {
		text = fmt.Sprintf("%s got no further than %s, which the database refused with the error %s.", requestsText(len(short), len(visits)), first.refused, first.code)
	}
	reply := first.replies[0]
	other := b.otherReply(reply)
	if other != "" {
		text += " The app " + other + "."
	}
	if !b.resets && (other == "" || reply[0] == '4') { // such as "already paid"
		text += " If the app remembers something from an earlier run, set target.reset_cmd to a command that makes it forget."
	}
	return text
}

// turnedAway describes the requests that got an error before the app made any call that
// matters, such as a 401. Saying "too busy" is different: that can be the right thing to do.
func (b *bench) turnedAway(visits []*visit) string {
	normal := strconv.Itoa(b.flow.Trigger.Response.Status)
	n, status := 0, ""
	for _, v := range visits {
		i := slices.IndexFunc(v.replies, func(s string) bool { return s != normal && s != "429" && s != "503" })
		if i < 0 || v.called || v.stopped {
			continue
		}
		if n++; n == 1 {
			status = v.replies[i]
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%s got %s before the app called anything that matters.", requestsText(n, len(visits)), replyText(status))
}

// strays sorts out the calls that the app made and the recording doesn't have. trouble is
// about one that keeps the run from saying anything, and expected lists the others.
//
// An app may well do something else once a call has failed, such as report the error or give
// the money back. No recording of a request that worked has that call. But if the answer to
// a call was lost, its work may be done, and then another call can do it twice. Only the
// settings can say that such a call does no harm.
func (r *Runner) strays(rep scheduler.Report, visits []*visit) (trouble string, expected []string) {
	failed, lost := map[string]bool{}, map[string]bool{} // by request; "" is any of them
	op, after, by := "", false, map[string]bool{}
	for i, e := range rep.Events {
		if e.Direction != "outbound" {
			continue
		}
		who := e.LogicalRequestID
		if e.Status != "unmatched" {
			for _, w := range []string{who, ""} {
				failed[w] = failed[w] || e.Status != "ok"
				lost[w] = lost[w] || e.Status == "timeout"
			}
			continue
		}
		if d, ok := rep.Details[i].(*httpseam.Detail); ok && !d.Known {
			who = ""
		}
		verb, _, _ := strings.Cut(e.Operation, " ")
		reads := slices.Contains([]string{"GET", "HEAD", "OPTIONS"}, verb)
		harmless := slices.ContainsFunc(r.Config.Invariants.IgnoreDuplicates, func(p string) bool { return strings.HasPrefix(e.Operation, p) })
		if harmless || failed[who] && (reads || !lost[who]) {
			if !slices.Contains(expected, e.Operation) {
				expected = append(expected, e.Operation)
			}
			continue
		}
		if op == "" {
			op, after = e.Operation, lost[who]
		}
		if op == e.Operation {
			by[e.LogicalRequestID] = true
		}
	}
	if op == "" {
		return "", expected
	}
	trouble = fmt.Sprintf("%s made %s, which isn't in the recording.", requestsText(len(by), len(visits)), op)
	if after {
		trouble += " The answer to an earlier call was lost, so this one could do its work a second time. If it can't, as with an error report, add it to invariants.ignore_duplicates."
	}
	return trouble, expected
}

// strayNote names the calls that a run passed without being able to test.
func (r *Runner) strayNote(l level) string {
	if l.status != store.StatusPass || l.report.Unmatched == 0 {
		return ""
	}
	_, ops := r.strays(l.report, nil)
	return fmt.Sprintf("After a call failed, the app made %s, which isn't in the recording. PreScale answered with an error, and can't say whether that part works.", strings.Join(ops, " and "))
}

// notCalled names a call that broke a rule when the seed was saved, if no request makes it
// any more. The rule can't break then, whether or not the bug is still there.
func (r *Runner) notCalled(broke []store.Violation, rep scheduler.Report) string {
	name := func(seam, op string) string {
		if seam == pgseam.Seam {
			return table(op)
		}
		op, _ = r.Redactor.Text(op) // as it was when the violation was saved
		return httpseam.Blank(op)
	}
	for _, v := range broke {
		// A fix may well do without a transaction, or without reading a row.
		if v.Operation == "" || !matters(v.Seam, v.Operation) {
			continue
		}
		if !slices.ContainsFunc(rep.Events, func(e store.Event) bool {
			return e.Direction == "outbound" && e.Status != "unmatched" && name(e.Seam, e.Operation) == name(v.Seam, v.Operation)
		}) {
			return fmt.Sprintf("No request made %s, and that is the call that broke.", v.Operation)
		}
	}
	return ""
}

// otherReply says how a reply differs from the recorded one, if it is of another kind.
func (b *bench) otherReply(status string) string {
	recorded := strconv.Itoa(b.flow.Trigger.Response.Status)
	if status == "" || status[0] == recorded[0] {
		return ""
	}
	return fmt.Sprintf("sent %s, and the recording has %s", replyText(status), recorded)
}

// allReplied says how the app replied, if every request that nothing kept from its work got
// another kind of reply than the recorded one. The calls were made, but the app is broken.
func (b *bench) allReplied(visits []*visit) string {
	n, other := 0, ""
	for _, v := range visits {
		if v.stopped || v.refused != "" || v.busy {
			continue
		}
		for _, status := range v.replies {
			if other = b.otherReply(status); other == "" {
				return ""
			}
		}
		n++
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%s made the recorded calls, but the app %s.", requestsText(n, len(visits)), other)
}

func replyText(status string) string {
	if status == "error" {
		return "no reply"
	}
	return "the reply " + status
}

func requestsText(n, all int) string {
	if all == 1 {
		return "The request"
	}
	return fmt.Sprintf("%d of %d requests", n, all)
}
