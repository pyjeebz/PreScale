package main

import (
	"fmt"
	"strings"

	"github.com/pyjeebz/prescale/internal/report"
	"github.com/pyjeebz/prescale/internal/runner"
	"github.com/pyjeebz/prescale/internal/store"
)

// resultJSON is what amplify and replay print with --json.
type resultJSON = report.Result

func (a *app) showResult(res runner.Result, replay bool) {
	if a.json {
		a.printJSON(report.New(res, replay))
		return
	}

	run := res.Run
	advice := report.Advice(run, replay)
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
		fmt.Fprintf(w, "      saved  %s\n      after a fix, run:  %s\n", res.Path, report.ReplayCommand(run.Seed))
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

func (a *app) showRecording(got runner.Recorded) {
	f := got.Flow
	if a.json {
		calls := []map[string]any{}
		for _, c := range f.Calls {
			if c.Statement != nil {
				calls = append(calls, map[string]any{"seq": c.Seq, "seam": c.Seam, "operation": c.Statement.Operation, "sql": c.Statement.SQL})
				continue
			}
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
		fmt.Fprintf(w, "  %-4s  %s\n", c.Seam, c.Name())
	}
	fmt.Fprintf(w, "saved  %s  (%s masked)\n", got.Path, plural(f.Redactions, "secret", "secrets"))
	for _, n := range got.Notes {
		fmt.Fprintf(w, "note: %s\n", n)
	}
	fmt.Fprintln(w, "next:  prescale amplify --at 100x")
}
