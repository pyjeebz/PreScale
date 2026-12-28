package main

import (
	"fmt"
	"strings"

	"github.com/pyjeebz/prescale/internal/runner"
	"github.com/pyjeebz/prescale/internal/store"
)

// resultJSON is what amplify and replay print with --json. It leaves out the events,
// which can run to thousands of lines; minimal_trace_ref says where they are.
type resultJSON struct {
	SchemaVersion   string            `json:"schema_version"`
	PrescaleVersion string            `json:"prescale_version"`
	Status          store.Status      `json:"status"`
	ExitCode        int               `json:"exit_code"`
	FlowName        string            `json:"flow_name"`
	Seed            int64             `json:"seed"`
	Config          store.RunConfig   `json:"config"`
	Outcome         store.Outcome     `json:"outcome"`
	PassedUpTo      int               `json:"passed_up_to"`
	DurationMS      int64             `json:"duration_ms"`
	Summary         store.Summary     `json:"summary"`
	Violations      []store.Violation `json:"violations"`
	TraceRef        string            `json:"minimal_trace_ref"`
	ReplayCommand   string            `json:"replay_command"`
	Advice          string            `json:"advice"`
	Notes           []string          `json:"notes"`
}

func replayCommand(seed int64) string { return fmt.Sprintf("prescale replay --seed %d", seed) }

func (a *app) showResult(res runner.Result, replay bool) {
	run := res.Run
	advice := adviceFor(run, replay)
	if a.json {
		out := resultJSON{
			SchemaVersion: store.SchemaVersion, PrescaleVersion: run.PrescaleVersion,
			Status: run.Status, ExitCode: exits[run.Status], FlowName: run.FlowName, Seed: run.Seed,
			Config: run.Config, Outcome: run.Outcome, PassedUpTo: res.PassedUpTo, DurationMS: run.DurationMS,
			Summary: run.Summary, Violations: run.Violations, TraceRef: res.Path, Advice: advice, Notes: res.Notes,
		}
		if replay || run.Status == store.StatusFail {
			out.ReplayCommand = replayCommand(run.Seed)
		}
		if out.Violations == nil {
			out.Violations = []store.Violation{}
		}
		if out.Notes == nil {
			out.Notes = []string{}
		}
		a.printJSON(out)
		return
	}

	w := a.stdout
	seconds := float64(run.DurationMS) / 1000
	switch run.Status {
	case store.StatusPass:
		fmt.Fprintf(w, "PASS  seed %d  %s at once  (%.1fs)\n", run.Seed, plural(run.Summary.TotalLogicalRequests, "copy", "copies"), seconds)
		fmt.Fprintf(w, "      most calls at once to one service: %d\n", run.Outcome.PeakInFlight)
	case store.StatusFail:
		fmt.Fprintf(w, "FAIL  seed %d  breaks at %s  cause: %s  (%.1fs)\n", run.Seed, plural(run.Config.BreakingConcurrency, "copy", "copies"), cause(run), seconds)
		if res.PassedUpTo > 0 {
			fmt.Fprintf(w, "      fine with up to %d\n", res.PassedUpTo)
		}
		for _, v := range run.Violations {
			fmt.Fprintf(w, "\n      %s  (%s, %s)\n", v.Type, v.Seam, v.LogicalRequestID)
			fmt.Fprintf(w, "        %s\n        fix: %s\n", v.Message, v.RecoveryHint)
		}
		fmt.Fprintln(w)
	case store.StatusInconclusive:
		fmt.Fprintf(w, "INCONCLUSIVE  seed %d  %s  (%.1fs)\n", run.Seed, run.Outcome.Reason, seconds)
	}
	if advice != "" {
		fmt.Fprintf(w, "      %s\n", advice)
	}
	for _, n := range res.Notes {
		fmt.Fprintf(w, "      note: %s\n", n)
	}
	if run.Status == store.StatusFail && !replay {
		fmt.Fprintf(w, "      saved  %s\n      after a fix, run:  %s\n", res.Path, replayCommand(run.Seed))
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func cause(run store.Run) string {
	c := run.Config
	switch {
	case len(c.Faults) > 0:
		return strings.TrimSpace(run.Outcome.Trigger + " " + c.Faults[0].Match)
	case run.Outcome.Trigger == "none":
		return "nothing, it breaks by itself"
	case run.Outcome.LimitTripped && c.Limits.MaxInFlight > 0:
		return fmt.Sprintf("load, over the limit of %d calls at once", c.Limits.MaxInFlight)
	}
	return run.Outcome.Trigger
}

// adviceFor says in a sentence what the result means and what to do next.
func adviceFor(run store.Run, replay bool) string {
	switch run.Outcome.Reason {
	case store.ReasonLimitNotReached:
		if replay {
			return "This is a real pass: every request reached the services, and the app stayed under their limits."
		}
		return "No limit was reached, so this only shows the app is fine up to here. Try a larger --at, or --faults timeout."
	case store.ReasonSeamUnmatched:
		return "The app made a call that wasn't recorded, or none at all. Don't treat this as fixed. If the app's calls changed on purpose, record the flow again."
	case store.ReasonEarlyError:
		return "The app turned the request away before calling anything. Don't treat this as fixed. If the route needs a login, set target.replay_headers. If it checks IDs, set amplify.vary."
	case store.ReasonFaultNotTriggered:
		return "The call that should have failed was never made. Don't treat this as fixed. Check whether the route changed, or record the flow again."
	case store.ReasonMachineTooSlow:
		return "The app gave up on calls that weren't held back. This machine is too busy, or the app's timeout is under about 200 ms."
	}
	if run.Status == store.StatusPass && replay {
		return "The same trouble happened again, and every rule held."
	}
	return ""
}

func (a *app) showRecording(got runner.Recorded) {
	f := got.Flow
	if a.json {
		calls := []map[string]any{}
		for _, c := range f.Calls {
			calls = append(calls, map[string]any{"seq": c.Seq, "seam": c.Seam, "method": c.Request.Method, "url": c.Request.URL, "status": c.Response.Status})
		}
		notes := got.Notes
		if notes == nil {
			notes = []string{}
		}
		a.printJSON(map[string]any{
			"schema_version": store.SchemaVersion, "status": "pass", "exit_code": exitPass,
			"flow_name": f.Name, "path": got.Path, "calls": calls, "redactions": f.Redactions, "notes": notes,
		})
		return
	}
	w := a.stdout
	fmt.Fprintf(w, "recorded %q: %s %s, with %s\n", f.Name, f.Trigger.Request.Method, f.Trigger.Request.URL, plural(len(f.Calls), "outside call", "outside calls"))
	for _, c := range f.Calls {
		fmt.Fprintf(w, "  %-4s  %s %s\n", c.Seam, c.Request.Method, c.Request.URL)
	}
	fmt.Fprintf(w, "saved  %s  (%s masked)\n", got.Path, plural(f.Redactions, "secret", "secrets"))
	for _, n := range got.Notes {
		fmt.Fprintf(w, "note: %s\n", n)
	}
	fmt.Fprintln(w, "next:  prescale amplify --at 100x")
}
