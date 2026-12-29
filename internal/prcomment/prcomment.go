// Package prcomment turns the JSON result of a run into a pull request comment.
package prcomment

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/store"
)

// marker is the first line of a comment. Readers don't see it. It lets a later run find
// the comment and update it, instead of adding another one. A pull request can have more
// than one check, so each has an id of its own. Otherwise the last one to finish would
// replace the others, and a pass could hide a failure.
func marker(id string) string {
	if id == "" {
		return "<!-- prescale-comment -->"
	}
	return "<!-- prescale-comment:" + id + " -->"
}

var simpleID = regexp.MustCompile(`^[A-Za-z0-9_-]*$`)

// result is what "amplify --json" and "replay --json" print. The error fields are only
// there when a command stopped before it had a result.
type result struct {
	Status     string            `json:"status"`
	ExitCode   int               `json:"exit_code"`
	FlowName   string            `json:"flow_name"`
	Seed       int64             `json:"seed"`
	Config     *store.RunConfig  `json:"config"`
	Outcome    store.Outcome     `json:"outcome"`
	PassedUpTo int               `json:"passed_up_to"`
	Violations []store.Violation `json:"violations"`
	Advice     string            `json:"advice"`
	Notes      []string          `json:"notes"`
	Error      string            `json:"error"`
	Hint       string            `json:"hint"`
}

// maxItems is how many violations, hints and notes are shown. The rest are counted.
const maxItems = 5

// Markdown returns a short comment for the JSON that "prescale amplify --json" or
// "prescale replay --json" printed, including the JSON for an error. The id tells apart
// the comments of different checks, and can be empty.
func Markdown(data []byte, id string) (string, error) {
	if !simpleID.MatchString(id) {
		return "", fmt.Errorf("the id %q can only have letters, digits, - and _", id)
	}
	var r result
	if err := json.Unmarshal(data, &r); err != nil {
		return "", fmt.Errorf("the result isn't JSON from prescale amplify or replay: %w", err)
	}
	w := &strings.Builder{}
	fmt.Fprintln(w, marker(id))
	if r.Status == "error" {
		r.failedToRun(w)
		return w.String(), nil
	}
	if r.Config == nil {
		return "", errors.New("the result isn't from prescale amplify or replay")
	}
	switch store.Status(r.Status) {
	case store.StatusFail:
		r.fail(w)
	case store.StatusPass:
		r.pass(w)
	case store.StatusInconclusive:
		r.inconclusive(w)
	default:
		return "", fmt.Errorf("the result has an unknown status, %q", r.Status)
	}
	return w.String(), nil
}

func (r *result) fail(w *strings.Builder) {
	reason, cause := r.why()
	fmt.Fprintf(w, "## PreScale Failed: %s\n\n", reason)
	r.flowAndSeed(w)
	fmt.Fprintf(w, "- **Breaking concurrency:** %s", plural(r.Config.BreakingConcurrency, "copy", "copies"))
	if r.Config.BreakingConcurrency == 1 {
		fmt.Fprint(w, ", so a single request is enough")
	} else {
		fmt.Fprint(w, " of the recorded request at the same moment")
	}
	if r.PassedUpTo > 0 {
		fmt.Fprintf(w, ". It was fine with up to %d", r.PassedUpTo)
	}
	fmt.Fprintf(w, ".\n- **Cause:** %s.\n\n**What broke:**\n\n", cause)

	var hints []string
	for i, v := range r.Violations {
		if i == maxItems {
			fmt.Fprintf(w, "- and %d more\n", len(r.Violations)-maxItems)
			break
		}
		fmt.Fprintf(w, "- %s in %s: %s\n", code(v.Type), code(v.Operation), plain(v.Message))
		if h := plain(v.RecoveryHint); h != "" && !slices.Contains(hints, h) {
			hints = append(hints, h)
		}
	}

	r.reproduce(w)
	fmt.Fprint(w, "After a fix, run it again. Exit code 0 is a pass. Exit code 4 means PreScale couldn't tell, so don't treat it as fixed.\n")
	for _, h := range hints {
		fmt.Fprintf(w, "\n**Hint:** %s\n", h)
	}
	r.notes(w)
}

// why returns a few words for the heading and a fuller cause.
func (r *result) why() (reason, cause string) {
	c := r.Config
	reason = "breaks at " + plural(c.BreakingConcurrency, "copy", "copies") + " at once"
	if c.BreakingConcurrency == 1 {
		reason = "breaks with a single request"
	}
	switch {
	case len(c.Faults) > 0:
		// Never blame the number of copies when a fault was injected.
		f := c.Faults[0]
		reason = "breaks when a planned fault happens"
		if s, ok := faults[f.Type]; ok {
			reason = "breaks when " + s
		}
		cause = "a fault that PreScale caused on purpose, " + code(r.Outcome.Trigger)
		if f.Match != "" {
			cause += " on " + code(f.Match)
		}
	case r.Outcome.Trigger == "none":
		cause = "nothing from outside. No fault was caused and no limit was reached, so it breaks by itself"
	case r.Outcome.LimitTripped && c.Limits.MaxInFlight > 0 && c.Limits.RPM == 0:
		cause = fmt.Sprintf("load, over the limit of %s at once", plural(c.Limits.MaxInFlight, "call", "calls"))
	case r.Outcome.LimitTripped:
		cause = "load, over a limit in the settings"
	default:
		cause = "load. It only breaks when several copies run at the same moment"
	}
	return reason, cause
}

// faults says in plain words what each fault type does.
var faults = map[string]string{
	"timeout":           "an outside call gets no answer in time",
	"status_429":        "an outside service says there are too many requests",
	"status_500":        "an outside service returns an error",
	"latency":           "an outside call is slow",
	"disconnect":        "the connection to an outside service drops",
	"duplicate_webhook": "the same request is delivered twice",
	"db_pause":          "the database pauses",
}

func (r *result) pass(w *strings.Builder) {
	fmt.Fprint(w, "## PreScale Passed\n\n")
	r.flowAndSeed(w)
	if r.PassedUpTo > 0 {
		fmt.Fprintf(w, "- **Tried:** up to %s at once\n", plural(r.PassedUpTo, "copy", "copies"))
	}
	if r.Config.FaultProfile != config.LoadThreshold {
		fmt.Fprintf(w, "- **Faults:** %s\n", code(r.Config.FaultProfile))
	}
	r.advice(w)
	r.notes(w)
}

func (r *result) inconclusive(w *strings.Builder) {
	fmt.Fprint(w, "## PreScale Inconclusive: nothing was proved\n\n")
	fmt.Fprint(w, "This is not a pass, and it isn't proof of a fix. PreScale never got to test the part that could break.\n\n")
	r.flowAndSeed(w)
	fmt.Fprintf(w, "- **Reason:** %s\n", code(r.Outcome.Reason))
	r.advice(w)
	r.reproduce(w)
	r.notes(w)
}

func (r *result) failedToRun(w *strings.Builder) {
	reason := ""
	switch r.ExitCode {
	case 2:
		reason = ": check the command or the settings"
	case 3:
		reason = ": the app crashed or can't be reached"
	}
	fmt.Fprintf(w, "## PreScale could not run%s\n\n", reason)
	fmt.Fprintf(w, "Nothing was tested, so this is not a pass and not a failure of a rule.\n\n%s", block("text", r.Error))
	if r.Hint != "" {
		fmt.Fprintf(w, "\n**Try:** %s\n", code(r.Hint))
	}
}

func (r *result) flowAndSeed(w *strings.Builder) {
	fmt.Fprintf(w, "- **Flow:** %s\n- **Seed:** %d\n", code(r.FlowName), r.Seed)
}

func (r *result) advice(w *strings.Builder) {
	if r.Advice != "" {
		fmt.Fprintf(w, "\n**What it means:** %s\n", plain(r.Advice))
	}
}

func (r *result) notes(w *strings.Builder) {
	for i, n := range r.Notes {
		if i == maxItems {
			break
		}
		fmt.Fprintf(w, "\n**Note:** %s\n", plain(n))
	}
}

// reproduce gives the full amplify command. "prescale replay --seed N" is shorter, but
// it needs .prescale/N.json, which is only on the machine that found the failure.
func (r *result) reproduce(w *strings.Builder) {
	c := r.Config
	args := []string{"prescale", "amplify", "--flow", shellWord(r.FlowName)}
	// With a fault, one copy is the default. Without one, prescale.yaml can change the
	// default, so always say the number.
	injected := c.FaultProfile != config.LoadThreshold
	if !injected || c.Multiplier != 1 {
		args = append(args, "--at", fmt.Sprintf("%dx", c.Multiplier))
	}
	if injected {
		args = append(args, "--faults", shellWord(c.FaultProfile))
	}
	args = append(args, "--seed", fmt.Sprint(r.Seed))
	fmt.Fprintf(w, "\n**Reproduce locally (or hand to your coding agent):**\n\n%s\n", block("sh", strings.Join(args, " ")))
	fmt.Fprint(w, "This works from a clean checkout, as long as the recorded flow in `.prescale/flows` is committed.\n")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
