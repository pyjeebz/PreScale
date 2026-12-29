package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/report"
	"github.com/pyjeebz/prescale/internal/runner"
	"github.com/pyjeebz/prescale/internal/store"
)

// instructions tell a coding agent how the tools fit together.
const instructions = `PreScale finds what breaks when an app goes from one request to many. It replays copies of one recorded request against the app on this machine, with its outside calls answered from the recording.

The loop: prescale_list_flows, then prescale_amplify. On a fail, call prescale_inspect_seed, fix the app's code, rebuild it if it needs that, and call prescale_replay with the same seed. Only the status "pass" means fixed. "inconclusive" means nothing was proved, so never report it as fixed.

If there are no flows, record one in a terminal: prescale record -- <command that starts the app>, then send the app one normal request through the address it prints.`

// Limits on what a caller can ask for.
const (
	defaultSeconds = 120
	maxSeconds     = 3600
	defaultEvents  = 40
	maxEvents      = 500
)

// tool is one tool. The exported fields are what the client sees.
type tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`

	runs   bool // starts the app, so only one can go at a time
	answer func(*Server, *call) map[string]any
}

// The order is fixed, because clients cache the list.
var tools = []*tool{
	{
		Name:  "prescale_list_flows",
		Title: "List recorded flows and saved failures",
		Description: "Lists the recorded requests (flows) that can be tested, the saved failures (seeds) that can be replayed, " +
			"and the fault profiles that prescale_amplify accepts. Start here. It runs nothing.",
		InputSchema: schema(nil),
		Annotations: map[string]any{"readOnlyHint": true, "openWorldHint": false},
		answer:      listFlows,
	},
	{
		Name:  "prescale_amplify",
		Title: "Find what breaks under load or faults",
		Description: "Starts the app and replays copies of a recorded request at the same moment, to find the smallest number that breaks a rule: " +
			"a side effect that happens twice, a retry storm, a runaway agent or a starved database pool. " +
			"Use it to look for bugs, or to check a change to code that calls other services. " +
			"Status fail: a rule broke, and the seed is saved for prescale_replay. " +
			"Status pass: every rule held, up to the number of copies tried. " +
			"Status inconclusive: nothing was proved, so don't call it a pass. " +
			"With a fault profile, one copy is the default, because the fault is the cause and not the load. It can take a minute or more.",
		InputSchema: schema(map[string]any{
			"flow":        text("The recorded flow to run. Leave it out if there is only one."),
			"at":          number("Try up to this many copies at once. The default comes from prescale.yaml, usually 100.", 1, config.MaxMultiplier),
			"faults":      text("A fault profile from prescale_list_flows, such as timeout or webhook-dup. Leave it out to test load alone."),
			"seed":        number("Fixes the schedule, so that the same seed gives the same result. Leave it out for a new one.", 0, store.MaxSeed),
			"max_seconds": seconds,
		}),
		Annotations: runHints,
		runs:        true,
		answer:      amplify,
	},
	{
		Name:  "prescale_replay",
		Title: "Check a fix against a saved failure",
		Description: "Runs a saved failure again, with the same copies, faults and order, against the app's code as it is now. " +
			"Use it after every attempt at a fix; rebuild the app first if it is compiled. " +
			"Status pass: this failure is fixed. Status fail: it still breaks. " +
			"Status inconclusive: the run never got to the part that broke, so the bug may still be there. Don't treat that as fixed.",
		InputSchema: schema(map[string]any{
			"seed":        number("The seed of the saved failure.", 0, store.MaxSeed),
			"max_seconds": seconds,
		}, "seed"),
		Annotations: runHints,
		runs:        true,
		answer:      replay,
	},
	{
		Name:  "prescale_inspect_seed",
		Title: "See how a saved failure happened",
		Description: "Tells the story of a saved failure: the broken rules, how to fix them, and in order what the request that broke them did. " +
			"Use it after a fail and before changing code. It runs nothing. " +
			"at_ms is simulated time. A status of timeout means the app stopped waiting, though the service did the work.",
		InputSchema: schema(map[string]any{
			"seed":          number("The seed of the saved failure.", 0, store.MaxSeed),
			"max_events":    number(fmt.Sprintf("The most events to show. The default is %d. The middle is left out if there are more.", defaultEvents), 1, maxEvents),
			"latest_replay": map[string]any{"type": "boolean", "description": "Show the newest replay of this seed, not the original failure."},
		}, "seed"),
		Annotations: map[string]any{"readOnlyHint": true, "openWorldHint": false},
		answer:      inspect,
	},
}

// A run writes result files, runs target.reset_cmd, and lets the app write to its local
// database. It never reaches outside services.
var runHints = map[string]any{"readOnlyHint": false, "destructiveHint": true, "openWorldHint": false}

var seconds = number(fmt.Sprintf("Stop without a result after this long. The default is %d.", defaultSeconds), 1, maxSeconds)

func schema(properties map[string]any, required ...string) map[string]any {
	if properties == nil {
		properties = map[string]any{}
	}
	s := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func text(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func number(description string, least, most int64) map[string]any {
	return map[string]any{"type": "integer", "minimum": least, "maximum": most, "description": description}
}

func findTool(name string) *tool {
	for _, t := range tools {
		if t.Name == name {
			return t
		}
	}
	return nil
}

// success returns v both as data and as text, because some clients only read one of them.
func success(v any) map[string]any {
	data, err := marshal(v)
	if err != nil {
		return failure("can't write the result: "+err.Error(), "")
	}
	return map[string]any{"content": textContent(string(data)), "structuredContent": json.RawMessage(data), "isError": false}
}

// failure is for a call that has no result. A run that found a bug isn't one.
func failure(message, hint string) map[string]any {
	if hint != "" {
		message += "\ntry: " + hint
	}
	return map[string]any{"content": textContent(message), "isError": true}
}

func textContent(s string) []map[string]any {
	return []map[string]any{{"type": "text", "text": s}}
}

func failed(err error) map[string]any {
	if e := (*runner.Error)(nil); errors.As(err, &e) {
		return failure(e.Msg, e.Hint)
	}
	return failure(err.Error(), "")
}

// arguments reads a call's arguments into v and refuses names it doesn't know, so that a
// misspelled one isn't quietly ignored.
func (c *call) arguments(v any) error {
	data, err := json.Marshal(c.params.Arguments)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if e := (*json.UnmarshalTypeError)(nil); errors.As(err, &e) && e.Field != "" {
			return fmt.Errorf("%s can't be a %s; look at the tool's input schema", e.Field, e.Value)
		}
		return fmt.Errorf("bad arguments: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

// within checks an optional number and fills in its default.
func within(name string, got *int64, fallback, least, most int64) (int64, error) {
	if got == nil {
		return fallback, nil
	}
	if *got < least || *got > most {
		return 0, fmt.Errorf("%s is %d; it must be between %d and %d", name, *got, least, most)
	}
	return *got, nil
}

func needSeed(got *int64) (int64, error) {
	if got == nil {
		return 0, errors.New("seed is required; prescale_list_flows shows the saved ones")
	}
	return within("seed", got, 0, 0, store.MaxSeed)
}

// result is what "--json" prints, with a verdict on top that can't be misread.
type result struct {
	Verdict string `json:"verdict"`
	report.Result
}

func amplify(s *Server, c *call) map[string]any {
	var in struct {
		Flow       string `json:"flow"`
		At         *int64 `json:"at"`
		Faults     string `json:"faults"`
		Seed       *int64 `json:"seed"`
		MaxSeconds *int64 `json:"max_seconds"`
	}
	err := c.arguments(&in)
	at, atErr := within("at", in.At, 0, 1, config.MaxMultiplier)
	_, seedErr := within("seed", in.Seed, 0, 0, store.MaxSeed)
	if err := errors.Join(err, atErr, seedErr); err != nil {
		return failed(err)
	}
	return s.run(c, in.MaxSeconds, func(ctx context.Context, r *runner.Runner) (any, error) {
		f, err := runner.PickFlow(r.Store, in.Flow, r.Config.Flow)
		if err != nil {
			return nil, err
		}
		res, err := r.Amplify(ctx, runner.AmplifyOptions{Flow: f, Most: int(at), Faults: in.Faults, Seed: in.Seed})
		if err != nil {
			return nil, err
		}
		out := result{Result: report.New(res, false)}
		switch out.Status {
		case store.StatusFail:
			out.Verdict = fmt.Sprintf("FAIL: it breaks with %s. Call prescale_inspect_seed with seed %d, fix the code, then call prescale_replay with the same seed.",
				copies(out.Config.BreakingConcurrency), out.Seed)
		case store.StatusPass:
			out.Verdict = fmt.Sprintf("PASS: every rule held with up to %s.", copies(out.PassedUpTo))
		default:
			out.Verdict = notProved
		}
		return out, nil
	})
}

func replay(s *Server, c *call) map[string]any {
	var in struct {
		Seed       *int64 `json:"seed"`
		MaxSeconds *int64 `json:"max_seconds"`
	}
	if err := c.arguments(&in); err != nil {
		return failed(err)
	}
	seed, err := needSeed(in.Seed)
	if err != nil {
		return failed(err)
	}
	return s.run(c, in.MaxSeconds, func(ctx context.Context, r *runner.Runner) (any, error) {
		saved, err := runner.PickSeed(r.Store, seed)
		if err != nil {
			return nil, err
		}
		f, err := runner.PickFlow(r.Store, saved.FlowName, "")
		if err != nil {
			return nil, err
		}
		res, err := r.Replay(ctx, saved, f)
		if err != nil {
			return nil, err
		}
		out := result{Result: report.New(res, true)}
		switch out.Status {
		case store.StatusFail:
			out.Verdict = fmt.Sprintf("FAIL: it still breaks with %s. To see what happens now, call prescale_inspect_seed with seed %d and latest_replay true.",
				copies(out.Config.BreakingConcurrency), seed)
		case store.StatusPass:
			out.Verdict = fmt.Sprintf("PASS: seed %d no longer breaks. To look for the next problem, call prescale_amplify.", seed)
		default:
			out.Verdict = notProved
		}
		return out, nil
	})
}

const notProved = "INCONCLUSIVE: nothing was proved. This is not a pass, so don't treat it as fixed. The advice says what to check."

func copies(n int) string {
	if n == 1 {
		return "1 copy"
	}
	return fmt.Sprintf("%d copies at once", n)
}

// run gives work a fresh look at the project and a time limit. It returns nil when the
// client has gone or no longer wants an answer.
func (s *Server) run(c *call, most *int64, work func(context.Context, *runner.Runner) (any, error)) map[string]any {
	limit, err := within("max_seconds", most, defaultSeconds, 1, maxSeconds)
	if err != nil {
		return failed(err)
	}
	r, err := s.Open()
	if err != nil {
		return failed(err)
	}
	tell := r.Progress
	r.Progress = func(format string, args ...any) {
		if tell != nil {
			tell(format, args...)
		}
		s.progress(c, fmt.Sprintf(format, args...))
	}
	ctx, cancel := context.WithTimeout(c.ctx, time.Duration(limit)*time.Second)
	defer cancel()
	out, err := work(ctx, r)
	switch {
	case err == nil:
		return success(out)
	case c.ctx.Err() != nil:
		return nil
	case ctx.Err() != nil:
		return failure(fmt.Sprintf("there was no result after %d seconds, so nothing was proved; the app was stopped", limit), "a larger max_seconds, or a smaller at")
	}
	return failed(err)
}
