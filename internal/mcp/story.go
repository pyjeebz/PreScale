package mcp

import (
	"fmt"
	"slices"

	"github.com/pyjeebz/prescale/internal/report"
	"github.com/pyjeebz/prescale/internal/runner"
	"github.com/pyjeebz/prescale/internal/store"
)

type flowSummary struct {
	Name         string   `json:"name"`
	Request      string   `json:"request"`
	OutsideCalls []string `json:"outside_calls"`
}

type seedSummary struct {
	Seed                int64    `json:"seed"`
	FlowName            string   `json:"flow_name"`
	BreakingConcurrency int      `json:"breaking_concurrency"`
	Trigger             string   `json:"trigger"`
	Violations          []string `json:"violations"`
}

func listFlows(s *Server, c *call) map[string]any {
	if err := c.arguments(&struct{}{}); err != nil {
		return failed(err)
	}
	r, err := s.Open()
	if err != nil {
		return failed(err)
	}
	out := struct {
		Flows         []flowSummary `json:"flows"`
		Failures      []seedSummary `json:"saved_failures"`
		FaultProfiles []string      `json:"fault_profiles"`
		Problems      []string      `json:"problems,omitempty"`
		Next          string        `json:"next"`
	}{Flows: []flowSummary{}, Failures: []seedSummary{}, FaultProfiles: runner.Profiles(r.Config)}

	names, err := r.Store.Flows()
	if err != nil {
		return failed(err)
	}
	for _, name := range names {
		// One damaged file shouldn't hide the others.
		f, err := r.Store.LoadFlow(name)
		if err != nil {
			out.Problems = append(out.Problems, err.Error())
			continue
		}
		sum := flowSummary{Name: name, Request: f.Trigger.Request.Method + " " + f.Trigger.Request.URL, OutsideCalls: []string{}}
		for _, c := range f.Calls {
			sum.OutsideCalls = append(sum.OutsideCalls, c.Request.Method+" "+c.Request.URL)
		}
		out.Flows = append(out.Flows, sum)
	}
	seeds, err := r.Store.Seeds()
	if err != nil {
		return failed(err)
	}
	for _, seed := range seeds {
		run, err := r.Store.LoadRun(seed)
		if err != nil {
			out.Problems = append(out.Problems, err.Error())
			continue
		}
		sum := seedSummary{Seed: seed, FlowName: run.FlowName, BreakingConcurrency: run.Config.BreakingConcurrency, Trigger: run.Outcome.Trigger, Violations: []string{}}
		for _, v := range run.Violations {
			if !slices.Contains(sum.Violations, v.Type) {
				sum.Violations = append(sum.Violations, v.Type)
			}
		}
		out.Failures = append(out.Failures, sum)
	}
	switch {
	case len(out.Flows) == 0:
		out.Next = "Nothing is recorded yet. In a terminal, run: prescale record -- <command that starts the app>, then send the app one normal request through the address it prints."
	case len(out.Failures) == 0:
		out.Next = "Call prescale_amplify to look for a failure."
	default:
		out.Next = "Call prescale_replay to check a saved failure against the code as it is now, or prescale_amplify to look for another."
	}
	return success(out)
}

type story struct {
	Seed                int64           `json:"seed"`
	FlowName            string          `json:"flow_name"`
	Status              store.Status    `json:"status"`
	BreakingConcurrency int             `json:"breaking_concurrency"`
	Outcome             store.Outcome   `json:"outcome"`
	Violations          []brokenRule    `json:"violations"`
	Advice              string          `json:"advice,omitempty"`
	Events              []any           `json:"events"`
	EventsInRun         int             `json:"events_in_the_whole_run"`
	Config              store.RunConfig `json:"config"`
}

// brokenRule is a violation without its event IDs. There can be hundreds of those.
type brokenRule struct {
	Type      string `json:"type"`
	Request   string `json:"request"`
	Seam      string `json:"seam"`
	Operation string `json:"operation"`
	Message   string `json:"message"`
	Fix       string `json:"fix"`
}

// moment is one event, or several in a row that are the same.
type moment struct {
	AtMS      int64  `json:"at_ms"`
	Request   string `json:"request"`
	Direction string `json:"direction"`
	Seam      string `json:"seam"`
	Operation string `json:"operation"`
	Status    string `json:"status"`
	Fault     string `json:"injected_fault,omitempty"`
	Key       string `json:"idempotency_key,omitempty"`
	TookMS    int64  `json:"took_ms"`
	WaitedMS  int64  `json:"waited_for_its_turn_ms,omitempty"`
	Times     int    `json:"times,omitempty"`      // when more than once
	LastAtMS  int64  `json:"last_at_ms,omitempty"` // when more than once
}

type gap struct {
	LeftOut int `json:"events_left_out"`
}

func inspect(s *Server, c *call) map[string]any {
	var in struct {
		Seed         *int64 `json:"seed"`
		MaxEvents    *int64 `json:"max_events"`
		LatestReplay bool   `json:"latest_replay"`
	}
	if err := c.arguments(&in); err != nil {
		return failed(err)
	}
	seed, err := needSeed(in.Seed)
	if err != nil {
		return failed(err)
	}
	most, err := within("max_events", in.MaxEvents, defaultEvents, 1, maxEvents)
	if err != nil {
		return failed(err)
	}
	r, err := s.Open()
	if err != nil {
		return failed(err)
	}
	run, err := runner.PickSeed(r.Store, seed)
	if err != nil {
		return failed(err)
	}
	broke := run.Violations
	if in.LatestReplay {
		if run, err = r.Store.LoadReplay(seed); err != nil {
			return failure(fmt.Sprintf("there is no replay of seed %d to show: %v", seed, err), "prescale_replay first")
		}
		if len(run.Violations) > 0 {
			broke = run.Violations // otherwise follow the request that used to break
		}
	}
	return success(tell(run, broke, int(most), in.LatestReplay))
}

// tell keeps the events of the requests in broke, and the other events that broke names.
func tell(run store.Run, broke []store.Violation, most int, replayed bool) story {
	out := story{
		Seed: run.Seed, FlowName: run.FlowName, Status: run.Status, BreakingConcurrency: run.Config.BreakingConcurrency,
		Outcome: run.Outcome, Violations: []brokenRule{}, Advice: report.Advice(run, replayed), EventsInRun: len(run.Events), Config: run.Config,
	}
	for _, v := range run.Violations {
		out.Violations = append(out.Violations, brokenRule{v.Type, v.LogicalRequestID, v.Seam, v.Operation, v.Message, v.RecoveryHint})
	}
	wanted := map[string]bool{}
	for _, v := range broke {
		wanted[v.LogicalRequestID] = true
		for _, id := range v.EventIDs {
			wanted[id] = true
		}
	}
	var moments []moment
	for _, e := range run.Events {
		if !wanted[e.LogicalRequestID] && !wanted[e.ID] {
			continue
		}
		m := moment{
			AtMS: e.VirtualTSMS, Request: e.LogicalRequestID, Direction: e.Direction, Seam: e.Seam, Operation: e.Operation,
			Status: e.Status, Fault: e.InjectedFault, Key: e.IdempotencyKey, TookMS: e.DurationMS, WaitedMS: e.WaitedMS, Times: 1,
		}
		if n := len(moments); n > 0 && same(moments[n-1], m) {
			moments[n-1].Times++
			moments[n-1].LastAtMS = m.AtMS
			continue
		}
		moments = append(moments, m)
	}
	out.Events = shorten(moments, most)
	return out
}

func same(a, b moment) bool {
	return a.Request == b.Request && a.Direction == b.Direction && a.Seam == b.Seam && a.Operation == b.Operation &&
		a.Status == b.Status && a.Fault == b.Fault && a.Key == b.Key
}

// shorten keeps the start, which shows the cause, and the end, which shows the result.
func shorten(all []moment, most int) []any {
	out := []any{}
	head, tail := len(all), len(all)
	if len(all) > most {
		head = (most + 1) / 2
		tail = len(all) - most/2
	}
	add := func(part []moment) {
		for _, m := range part {
			if m.Times == 1 {
				m.Times = 0
			}
			out = append(out, m)
		}
	}
	add(all[:head])
	left := 0
	for _, m := range all[head:tail] {
		left += m.Times
	}
	if left > 0 {
		out = append(out, gap{left})
	}
	add(all[tail:])
	return out
}
