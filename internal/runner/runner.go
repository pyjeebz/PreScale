// Package runner does the work behind the record, amplify and replay commands: it
// runs the app, puts the seams around it, and judges what happened.
package runner

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/detector"
	"github.com/pyjeebz/prescale/internal/redact"
	"github.com/pyjeebz/prescale/internal/store"
)

// Runner runs flows in one project.
type Runner struct {
	Dir      string // the project's folder, where the app is started
	Version  string
	Config   config.Config
	Store    *store.Store
	Redactor *redact.Redactor
	// Progress is told what is happening, one line at a time. It may be nil.
	Progress func(format string, args ...any)
	// AppOutput gets what the app prints while recording. It may be nil.
	AppOutput io.Writer
}

func (r *Runner) say(format string, args ...any) {
	if r.Progress != nil {
		r.Progress(format, args...)
	}
}

// AmplifyOptions are the choices for Amplify. Zero values take the settings' defaults.
type AmplifyOptions struct {
	Flow   store.Flow
	Most   int    // the largest number of copies to try
	Faults string // a profile name
	Seed   *int64 // nil picks one
}

// Result is the outcome of Amplify or Replay.
type Result struct {
	Run store.Run
	// PassedUpTo is the largest number of copies that passed, or 0.
	PassedUpTo int
	// Path is where the run was saved. Empty when it wasn't.
	Path string
	// Notes are things worth knowing that don't change the result.
	Notes []string
}

func (r *Result) note(text string) {
	if text != "" && !slices.Contains(r.Notes, text) {
		r.Notes = append(r.Notes, text)
	}
}

// Amplify looks for the smallest number of simultaneous copies of a flow that breaks a
// rule, and saves the failure.
func (r *Runner) Amplify(ctx context.Context, o AmplifyOptions) (Result, error) {
	began := time.Now()
	if len(o.Flow.Calls) == 0 {
		// Don't start the app to find out: any call it makes now would be a real one.
		return Result{}, usageErr("prescale record again, once the app's calls go through PreScale", "the flow %s has no outside calls, so there is nothing to test", o.Flow.Name)
	}
	profile := o.Faults
	if profile == "" {
		profile = r.Config.Amplify.FaultProfile
	}
	trials, err := r.trials(profile, o.Flow)
	if err != nil {
		return Result{}, err
	}
	limits, most := r.Config.Limits, o.Most
	limits.DBPool = r.Config.Seams.Postgres.MaxPoolSize
	if profile != config.LoadThreshold {
		// Injected faults are judged by themselves, so that load can't be the cause.
		limits = config.Limits{RetryAfterMS: limits.RetryAfterMS, DBPool: limits.DBPool}
		if most == 0 {
			most = 1
		}
	}
	if most == 0 {
		most = r.Config.Amplify.DefaultMultiplier
	}

	res := Result{}
	b, err := r.newBench(o.Flow)
	if err != nil {
		return res, err
	}
	defer b.close()
	seed := r.pickSeed(o.Seed)
	identical, first, err := r.warmUp(ctx, b, seed, most, &res)
	if err != nil {
		return res, err
	}
	finish := func(l level, seed int64) (Result, error) {
		res.note(b.errorNote(l))
		for _, n := range append(b.nearby, blindNote(b.blind), r.resetNote(o.Flow)) {
			res.note(n)
		}
		res.Run = r.report(o.Flow, l, seed, most, profile, time.Since(began))
		if res.Run.Status != store.StatusFail {
			return res, nil
		}
		res.Path, err = r.Store.SaveRun(res.Run)
		return res, err
	}
	if first.status == store.StatusInconclusive {
		return finish(first, seed)
	}

	seeds := r.Config.Amplify.SeedBudget
	if o.Seed != nil {
		seeds = 1
	}
	var last level
	for range seeds {
		for _, faults := range trials {
			plan := plan{seed: seed, limits: limits, faults: faults, identical: identical}
			// After the first seed, only the largest size can say anything new.
			l, passed, err := r.sweep(ctx, b, plan, most, last.copies > 0)
			if err != nil {
				return res, err
			}
			res.PassedUpTo = passed
			for _, n := range r.trialNotes(l) {
				res.note(n)
			}
			if l.reason == store.ReasonMachineTooSlow && passed > 0 {
				l.detail = fmt.Sprintf("It was fine with up to %s, so try --at %dx.", copiesText(passed), passed)
			}
			if l.once {
				res.note(fmt.Sprintf("With %s it broke once, but not when that was run again. Something in the app varies from run to run, so a replay may pass by luck.", copiesText(l.copies)))
			}
			if l.status == store.StatusFail {
				return finish(l, seed)
			}
			// Report a trial that proved nothing over one that passed.
			if last.copies == 0 || last.status == store.StatusPass {
				last = l
			}
		}
		if last.status != store.StatusPass {
			break
		}
		if seeds > 1 {
			seed = (seed + 1) % store.MaxSeed
		}
	}
	return finish(last, last.plan.seed)
}

// Replay runs a saved failure again, against the app as it is now.
func (r *Runner) Replay(ctx context.Context, saved store.Run, flow store.Flow) (Result, error) {
	began := time.Now()
	res := Result{}
	b, err := r.newBench(flow)
	if err != nil {
		return res, err
	}
	defer b.close()
	c := saved.Config
	for _, n := range r.changes(c, flow) {
		res.note(n)
	}
	p := plan{seed: saved.Seed, limits: c.Limits, faults: c.Faults, identical: c.IdenticalCopies, broke: saved.Violations}
	p.starved = slices.ContainsFunc(saved.Violations, func(v store.Violation) bool { return v.Type == detector.PoolStarvation })
	l, err := r.level(ctx, b, p, max(1, c.BreakingConcurrency))
	if err != nil {
		return res, err
	}
	if l.status == store.StatusPass {
		res.PassedUpTo = l.copies
	}
	res.note(b.errorNote(l))
	for _, n := range r.trialNotes(l) {
		res.note(n)
	}
	for _, n := range append(b.nearby, blindNote(b.blind), r.resetNote(flow)) {
		res.note(n)
	}
	res.Run = r.report(flow, l, saved.Seed, c.Multiplier, c.FaultProfile, time.Since(began))
	res.Path, err = r.Store.SaveReplay(res.Run)
	return res, err
}

// trialNotes says what one trial couldn't test. Every trial has its own.
func (r *Runner) trialNotes(l level) []string {
	return []string{patienceNote(l), behindNote(l), modelNote(l), r.strayNote(l)}
}

// changes says what isn't as it was when a failure was saved. A replay goes by the rules and
// the recording there are now, so either can be why it passes. Older files don't say.
func (r *Runner) changes(c store.RunConfig, flow store.Flow) []string {
	var out []string
	if was, is := c.FlowRecordedAt, flow.RecordedAt; !was.IsZero() && !is.IsZero() && !was.Equal(is) {
		out = append(out, fmt.Sprintf("The flow %s was recorded again after this seed was found. The seed is from the recording of %s UTC, and this replay used the one of %s UTC.",
			flow.Name, was.UTC().Format(time.DateTime), is.UTC().Format(time.DateTime)))
	}
	if c.Rules.MaxRetryAmplification > 0 {
		if diff := c.Rules.Changes(r.Config.Invariants); len(diff) > 0 {
			out = append(out, "The rules in prescale.yaml have changed since this seed was found, and this replay used the new ones: "+strings.Join(diff, ", ")+".")
		}
	}
	return out
}

// warmUp checks, with nothing going wrong, that the app still handles the request the
// way it was recorded, and that it accepts copies with IDs of their own. It returns an
// inconclusive level if there is no point in going on.
func (r *Runner) warmUp(ctx context.Context, b *bench, seed int64, most int, res *Result) (identical bool, l level, err error) {
	r.say("checking that the app still works the way it was recorded")
	l, err = r.level(ctx, b, plan{seed: seed}, 1)
	if err == nil && l.reason == store.ReasonReplyChanged {
		l.detail = "With one request and nothing going wrong, the app " + b.otherReply(l.report.Events[0].Status) + "."
	}
	if err != nil || l.status == store.StatusInconclusive || most == 1 || !b.copies.Any() {
		return false, l, err
	}
	two, err := r.level(ctx, b, plan{seed: seed}, 2)
	if err != nil || two.status != store.StatusInconclusive || two.reason == store.ReasonMixedUp || r.Config.Amplify.Vary != nil {
		return false, two, err
	}
	// The app may look the IDs up and not find the made-up ones. If it didn't say so with an
	// error, it could also be an app that does the work only once, whoever asks.
	same, err := r.level(ctx, b, plan{seed: seed, identical: true, each: two.reason != store.ReasonEarlyError}, 2)
	if err != nil || same.status == store.StatusInconclusive {
		return false, two, err
	}
	res.note("The app turned away copies with new IDs, so all copies are identical. Set amplify.vary to choose the fields that change.")
	return true, same, nil
}

// maxFlukes is how many times a search may be led astray by something that broke once.
const maxFlukes = 3

// sweep doubles the number of copies until something breaks, then narrows down to the
// smallest number that does. It returns that level, or the largest one that passed.
//
// The app isn't under our control, so a result close to a limit could be luck. Under load,
// the smallest number therefore has to break twice. If it doesn't, the search goes on
// above it. If nothing breaks twice, the first thing that broke is still reported.
func (r *Runner) sweep(ctx context.Context, b *bench, p plan, most int, topOnly bool) (l level, passed int, err error) {
	from := 1
	if topOnly {
		from = most
	}
	var fluke level
	flukePassed := 0
	for flukes := 0; ; {
		l, passed, err = r.climb(ctx, b, p, from, most, passed)
		if err != nil {
			return l, passed, err
		}
		if l.status != store.StatusFail {
			if flukes > 0 {
				return fluke, flukePassed, nil
			}
			return l, passed, nil
		}
		for broke := []level{l}; len(broke) > 0; broke = broke[:len(broke)-1] { // the smallest one last
			if l, passed, err = r.narrow(ctx, b, p, &broke, passed); err != nil || l.status != store.StatusFail {
				return l, passed, err
			}
			if len(p.faults) > 0 || l.copies == 1 {
				return l, passed, nil
			}
			again, err := r.level(ctx, b, p, l.copies)
			if err != nil || again.status != store.StatusPass {
				return l, passed, err
			}
			if flukes++; flukes == 1 {
				fluke, flukePassed = l, passed
				fluke.once = true
			}
			if flukes == maxFlukes || l.copies == most {
				return fluke, flukePassed, nil
			}
			r.say("  %d copies broke once but not twice, so looking further", l.copies)
			passed = l.copies
		}
		from = min(2*passed, most)
	}
}

// climb tries larger and larger numbers of copies until one doesn't pass.
func (r *Runner) climb(ctx context.Context, b *bench, p plan, from, most, passed int) (l level, best int, err error) {
	for n := from; ; n = min(2*n, most) {
		if l, err = r.level(ctx, b, p, n); err != nil {
			return l, passed, err
		}
		r.sayLevel(l)
		if l.status != store.StatusPass {
			return l, passed, nil
		}
		if passed = n; n == most {
			return l, passed, nil
		}
	}
}

// narrow looks for the smallest number that breaks, between passed and the last of broke.
func (r *Runner) narrow(ctx context.Context, b *bench, p plan, broke *[]level, passed int) (level, int, error) {
	l := (*broke)[len(*broke)-1]
	for l.copies-passed > 1 {
		mid, err := r.level(ctx, b, p, (passed+l.copies)/2)
		if err != nil {
			return l, passed, err
		}
		r.sayLevel(mid)
		switch mid.status {
		case store.StatusFail:
			l = mid
			*broke = append(*broke, mid)
		case store.StatusPass:
			passed = mid.copies
		default:
			return mid, passed, nil // can't tell, so don't claim a number
		}
	}
	return l, passed, nil
}

// builtIn are fault profiles that need no settings. Each one except webhook-dup is
// tried on every recorded call in turn.
var builtIn = map[string]config.Fault{
	"webhook-dup":  {Type: "duplicate_webhook"},
	"timeout":      {Type: "timeout", Call: 1},
	"disconnect":   {Type: "disconnect", Call: 1},
	"rate-limit":   {Type: "status_429"},
	"server-error": {Type: "status_500"},
}

// Profiles lists the fault profiles that can be asked for by name.
func Profiles(c config.Config) []string {
	names := []string{config.LoadThreshold}
	for n := range builtIn {
		names = append(names, n)
	}
	for n := range c.Faults {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	slices.Sort(names[1:])
	return names
}

// trials turns a profile into the sets of faults to try, one after another.
func (r *Runner) trials(profile string, flow store.Flow) ([][]config.Fault, error) {
	if profile == config.LoadThreshold {
		return [][]config.Fault{nil}, nil
	}
	if own, ok := r.Config.Faults[profile]; ok {
		return [][]config.Fault{own}, nil
	}
	f, ok := builtIn[profile]
	if !ok {
		return nil, usageErr("one of: "+strings.Join(Profiles(r.Config), ", "), "there is no fault profile named %q", profile)
	}
	if f.Type == "duplicate_webhook" {
		// An app that first looks whether it knows the webhook is only wrong if the second one
		// comes before it has made a note of the first.
		together := f
		together.DelayMS = 1
		return [][]config.Fault{{f}, {together}}, nil
	}
	var out [][]config.Fault
	var seen []string
	for _, op := range operations(flow, profile) {
		if !slices.Contains(seen, op) {
			seen = append(seen, op)
			f.Match = op
			out = append(out, []config.Fault{f})
		}
	}
	if len(out) == 0 {
		return nil, usageErr("prescale amplify --faults server-error", "%s only applies to calls to outside services, and the flow only has database statements", profile)
	}
	return out, nil
}

func (r *Runner) pickSeed(asked *int64) int64 {
	if asked != nil {
		return *asked
	}
	used, _ := r.Store.Seeds() // on an error, a clash is only a nuisance
	for {
		if s := 1 + rand.Int64N(999_999); !slices.Contains(used, s) {
			return s
		}
	}
}

// command returns how to start the app: from the settings if they say, otherwise as it
// was recorded.
func (r *Runner) command(flow store.Flow) ([]string, error) {
	if c := r.Config.Target.StartCmd; c != "" {
		return Shell(c), nil
	}
	c := flow.Target.Command
	if len(c) == 0 {
		return nil, usageErr("set target.start_cmd in prescale.yaml", "the flow doesn't say how to start the app")
	}
	for _, arg := range c {
		if strings.Contains(arg, redact.Mask) {
			return nil, usageErr("set target.start_cmd in prescale.yaml, with the secret in an environment variable",
				"the recorded command had a secret in it, which wasn't saved")
		}
	}
	return c, nil
}

func (r *Runner) reset(ctx context.Context) error {
	if r.Config.Target.ResetCmd == "" {
		return nil
	}
	cmd := newCommand(ctx, Shell(r.Config.Target.ResetCmd))
	cmd.Dir = r.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		text, _ := r.Redactor.Output(strings.TrimSpace(string(out)))
		return envErr("", "target.reset_cmd failed: %v\n%s", err, text)
	}
	return nil
}

// replayHeaders fills in the settings' headers from the environment.
func (r *Runner) replayHeaders() (map[string]string, error) {
	out := map[string]string{}
	for name, value := range r.Config.Target.ReplayHeaders {
		if r.Redactor.Sensitive(name) && !strings.Contains(value, "$") {
			return nil, usageErr(`use an environment variable, such as "Bearer ${TEST_TOKEN}"`, "target.replay_headers.%s has a secret written in prescale.yaml", name)
		}
		var missing string
		out[name] = os.Expand(value, func(v string) string {
			got, ok := os.LookupEnv(v)
			if !ok || got == "" {
				missing = v
			}
			return got
		})
		if missing != "" {
			return nil, usageErr(setVariable(missing), "target.replay_headers.%s needs the environment variable %s", name, missing)
		}
	}
	return out, nil
}

func (r *Runner) sayLevel(l level) {
	word := string(l.status)
	if l.status == store.StatusInconclusive {
		word = "can't tell"
	}
	r.say("  %-11s%s", word, l.plan.with(l.copies))
}

func copiesText(n int) string {
	if n == 1 {
		return "1 copy"
	}
	return strconv.Itoa(n) + " copies"
}
