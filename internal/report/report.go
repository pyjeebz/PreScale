// Package report turns a run into the result that scripts and coding agents read. The
// --json flag and the MCP server share it, so they can't drift apart.
package report

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/pyjeebz/prescale/internal/runner"
	"github.com/pyjeebz/prescale/internal/store"
)

// Result is what amplify and replay print with --json. It leaves out the events,
// which can run to thousands of lines; minimal_trace_ref says where they are.
type Result struct {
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

// New returns the result to show for a run. replay says whether it came from Replay.
func New(res runner.Result, replay bool) Result {
	run := res.Run
	out := Result{
		SchemaVersion: store.SchemaVersion, PrescaleVersion: run.PrescaleVersion,
		Status: run.Status, ExitCode: ExitCode(run.Status), FlowName: run.FlowName, Seed: run.Seed,
		Config: run.Config, Outcome: run.Outcome, PassedUpTo: res.PassedUpTo, DurationMS: run.DurationMS,
		Summary: run.Summary, Violations: run.Violations, TraceRef: res.Path, Advice: Advice(run, replay), Notes: res.Notes,
	}
	if replay || run.Status == store.StatusFail {
		out.ReplayCommand = ReplayCommand(run.Seed)
	}
	if out.Violations == nil {
		out.Violations = []store.Violation{}
	}
	if out.Notes == nil {
		out.Notes = []string{}
	}
	return out
}

// ExitCode maps a run's status to the exit code of the command.
func ExitCode(s store.Status) int {
	switch s {
	case store.StatusPass:
		return 0
	case store.StatusFail:
		return 1
	}
	return 4
}

// ReplayCommand is the command that runs a saved failure again.
func ReplayCommand(seed int64) string { return fmt.Sprintf("prescale replay --seed %d", seed) }

// Advice says in a sentence what the result means and what to do next.
func Advice(run store.Run, replay bool) string {
	detail := run.Outcome.Detail // empty in files from before there was one
	switch run.Outcome.Reason {
	case store.ReasonLimitNotReached:
		if replay {
			return "This is a real pass: every request reached the services, and the app stayed under their limits."
		}
		other := "timeout"
		if !slices.ContainsFunc(run.Events, func(e store.Event) bool { return e.Direction == "outbound" && e.Seam != "pg" }) && len(run.Events) > 0 {
			other = "webhook-dup" // the others are only for calls to services
		}
		return "No limit was reached, so this only shows the app is fine up to here. Try a larger --at, or --faults " + other + "."
	case store.ReasonSeamUnmatched:
		return cmp.Or(detail, "The app made a call that wasn't recorded, or none at all.") + " Don't treat this as fixed. If the app's calls changed on purpose, record the flow again."
	case store.ReasonEarlyError:
		return cmp.Or(detail, "The app turned the request away before calling anything.") + " Don't treat this as fixed. If the route needs a login, set target.replay_headers. If it checks IDs, set amplify.vary. If it remembers earlier runs, set target.reset_cmd."
	case store.ReasonEndless:
		return detail + " No rule was broken by then, but this isn't a pass. Give the app a limit for how often it tries."
	case store.ReasonMixedUp:
		return strings.TrimSpace(detail + " PreScale can't tell whose calls are whose, so this says nothing about the app. Pass the incoming traceparent header on to outside calls, as tracing libraries do.")
	case store.ReasonFaultNotTriggered:
		return strings.TrimSpace(detail + " The call that should have failed was never made. Don't treat this as fixed. Check whether the route changed, or record the flow again.")
	case store.ReasonReplyChanged:
		return strings.TrimSpace(detail + " Don't treat this as fixed. Check that the app works, and that it forgets earlier runs (target.reset_cmd). If the reply changed on purpose, record the flow again.")
	case store.ReasonMachineTooSlow:
		return "The app gave up on calls that PreScale wasn't holding back. This machine is too busy, or the app's timeout is too short for so many copies." + strings.TrimRight(" "+detail, " ")
	}
	if run.Status == store.StatusPass && replay {
		return "The same trouble happened again, and every rule held."
	}
	return ""
}
