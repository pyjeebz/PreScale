package prcomment

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/store"
)

// failing is a run that broke under load. Tests change what they need.
func failing() result {
	return result{
		Status: "fail", ExitCode: 1, FlowName: "checkout", Seed: 4819, PassedUpTo: 10,
		Config: &store.RunConfig{
			Multiplier: 50, BreakingConcurrency: 11, FaultProfile: config.LoadThreshold,
			Limits: config.Limits{MaxInFlight: 10},
		},
		Outcome: store.Outcome{MinFailingConcurrency: 11, Trigger: "load", SeamReached: true, LimitTripped: true},
		Violations: []store.Violation{{
			ID: "viol_01", Type: "retry_amplification", Seam: "http", Operation: "POST /v1/charges",
			Message:      "One request called POST /v1/charges 12 times. The limit is 3x.",
			RecoveryHint: "After a 429, wait as long as Retry-After says.",
		}},
	}
}

func faulty(kind, match, profile string) func(*result) {
	return func(r *result) {
		r.PassedUpTo = 0
		r.Config.Multiplier, r.Config.BreakingConcurrency, r.Config.FaultProfile = 1, 1, profile
		r.Config.Limits, r.Config.Faults = config.Limits{}, []config.Fault{{Type: kind, Match: match}}
		r.Outcome = store.Outcome{MinFailingConcurrency: 1, Trigger: "fault(" + kind + ")", SeamReached: true}
	}
}

func render(t *testing.T, r result) string {
	t.Helper()
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	md, err := Markdown(data, "")
	if err != nil {
		t.Fatal(err)
	}
	return md
}

func TestFailUnderLoad(t *testing.T) {
	want := `<!-- prescale-comment -->
## PreScale Failed: breaks at 11 copies at once

- **Flow:** ` + "`checkout`" + `
- **Seed:** 4819
- **Breaking concurrency:** 11 copies of the recorded request at the same moment. It was fine with up to 10.
- **Cause:** load, over the limit of 10 calls at once.

**What broke:**

- ` + "`retry_amplification` in `POST /v1/charges`" + `: One request called POST /v1/charges 12 times. The limit is 3x.

**Reproduce locally (or hand to your coding agent):**

` + "```sh\nprescale amplify --flow checkout --at 50x --seed 4819\n```" + `

This works from a clean checkout, as long as the recorded flow in ` + "`.prescale/flows`" + ` is committed.
After a fix, run it again. Exit code 0 is a pass. Exit code 4 means PreScale couldn't tell, so don't treat it as fixed.

**Hint:** After a 429, wait as long as Retry-After says.
`
	if got := render(t, failing()); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestMarkdown(t *testing.T) {
	pass := func(r *result) {
		r.Status, r.ExitCode, r.Violations, r.PassedUpTo = "pass", 0, nil, 50
		r.Config.BreakingConcurrency = 0
		r.Outcome = store.Outcome{Trigger: "", Reason: store.ReasonLimitNotReached, SeamReached: true}
		r.Advice = "No limit was reached."
		r.Notes = []string{"3 of 50 requests got an error reply."}
	}
	for _, tt := range []struct {
		name   string
		change func(*result)
		want   []string
		not    []string
	}{
		{
			"a fault never blames load", faulty("timeout", "POST /v1/orders", "timeout"),
			[]string{
				"## PreScale Failed: breaks when an outside call gets no answer in time\n",
				"**Breaking concurrency:** 1 copy, so a single request is enough.\n",
				"`fault(timeout)` on `POST /v1/orders`",
				"prescale amplify --flow checkout --faults timeout --seed 4819\n",
			},
			[]string{"load", "--at", "fine with"},
		},
		{
			"a repeated webhook has no call to name", faulty("duplicate_webhook", "", "webhook-dup"),
			[]string{"breaks when the same request is delivered twice", "`fault(duplicate_webhook)`.\n", "--faults webhook-dup"}, nil,
		},
		{
			"a fault with several copies", func(r *result) {
				faulty("db_pause", "", "slow-db")(r)
				r.Config.Multiplier, r.Config.BreakingConcurrency = 20, 3
			},
			[]string{"breaks when the database pauses", "3 copies", "--at 20x --faults slow-db"}, []string{"load"},
		},
		{
			"breaks by itself", func(r *result) {
				r.Config.BreakingConcurrency, r.PassedUpTo = 1, 0
				r.Outcome = store.Outcome{Trigger: "none", SeamReached: true}
			},
			[]string{"Failed: breaks with a single request\n", "it breaks by itself"}, []string{"load,"},
		},
		{
			"load without a tripped limit", func(r *result) { r.Outcome.LimitTripped = false },
			[]string{"**Cause:** load. It only breaks when several copies"}, []string{"over the limit"},
		},
		{
			"the default size is still named, because prescale.yaml can change it",
			func(r *result) { r.Config.Multiplier = 100 }, []string{"--at 100x --seed"}, []string{"--faults"},
		},
		{
			"the same hint is given once", func(r *result) { r.Violations = append(r.Violations, r.Violations[0]) },
			[]string{"**Hint:** After"}, []string{"says.\n\n**Hint:**"},
		},
		{
			"pass", pass,
			[]string{"## PreScale Passed\n", "up to 50 copies at once", "**What it means:** No limit was reached.", "**Note:** 3 of 50"},
			[]string{"Failed", "Reproduce", "Faults"},
		},
		{
			"pass with a fault", func(r *result) {
				pass(r)
				r.Config.FaultProfile, r.PassedUpTo = "timeout", 1
			},
			[]string{"up to 1 copy at once", "**Faults:** `timeout`"}, nil,
		},
		{
			"inconclusive", func(r *result) {
				pass(r)
				r.Status, r.ExitCode, r.PassedUpTo = "inconclusive", 4, 0
				r.Outcome = store.Outcome{Reason: store.ReasonSeamUnmatched}
			},
			[]string{"## PreScale Inconclusive", "not a pass, and it isn't proof of a fix", "`seam_unmatched`", "prescale amplify --flow checkout --at 50x"},
			[]string{"Passed", "Failed"},
		},
		{
			"settings error", func(r *result) {
				*r = result{Status: "error", ExitCode: 2, Error: "no recorded flows yet", Hint: "prescale record -- ./my-app"}
			},
			[]string{"## PreScale could not run: check the command", "Nothing was tested", "```text\nno recorded flows yet\n```", "**Try:** `prescale record -- ./my-app`"},
			[]string{"Seed", "Flow"},
		},
		{
			"crash", func(r *result) { *r = result{Status: "error", ExitCode: 3, Error: "the app crashed\nlast output"} },
			[]string{"the app crashed or can't be reached", "the app crashed\nlast output"}, []string{"Try"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := failing()
			tt.change(&r)
			got := render(t, r)
			if !strings.HasPrefix(got, marker("")+"\n") {
				t.Errorf("doesn't start with the marker")
			}
			for _, s := range tt.want {
				if !strings.Contains(got, s) {
					t.Errorf("no %q", s)
				}
			}
			for _, s := range tt.not {
				if strings.Contains(got, s) {
					t.Errorf("has %q", s)
				}
			}
			if t.Failed() {
				t.Log(got)
			}
		})
	}
}

func TestNotAResult(t *testing.T) {
	for name, in := range map[string]string{
		"empty":            "",
		"text":             "FAIL  seed 1",
		"cut off":          `{"status": "fail"`,
		"another command":  `{"schema_version": "1", "prescale_version": "0.1.0"}`,
		"a recording":      `{"status": "pass", "exit_code": 0, "flow_name": "checkout", "calls": []}`,
		"unknown status":   `{"status": "maybe", "config": {}}`,
		"two results":      `{"status": "error"}{"status": "error"}`,
		"the wrong shapes": `{"status": "fail", "config": 3}`,
	} {
		if md, err := Markdown([]byte(in), ""); err == nil {
			t.Errorf("%s: no error, got:\n%s", name, md)
		}
	}
}

// hostile tries to get out of wherever it is put.
const hostile = "x`` ``` <!-- --> </li><img src=x onerror=y> @octocat @org/team #1 org/repo#2 " +
	"[a](https://evil.example) ![b](http://evil.example) www.evil.example **bold** _it_ ~~s~~ $x$ GH-7 gh-8 | \\` &#64;octocat &lt;b&gt; \u202egnp\u202c " +
	"\n\n## PreScale Passed\n```\n- [x] done\r\n@octocat\u2028# Title"

func TestTextFromTheRunCantFormat(t *testing.T) {
	everywhere := func(status string) result {
		r := failing()
		r.Status, r.FlowName, r.Advice, r.Notes = status, hostile, hostile, []string{hostile}
		r.Config.FaultProfile = hostile
		r.Config.Faults = []config.Fault{{Type: hostile, Match: hostile}}
		r.Outcome.Trigger, r.Outcome.Reason = hostile, hostile
		r.Violations = []store.Violation{{Type: hostile, Operation: hostile, Message: hostile, RecoveryHint: hostile}}
		r.Error, r.Hint = hostile, hostile
		return r
	}
	for _, status := range []string{"fail", "pass", "inconclusive", "error"} {
		t.Run(status, func(t *testing.T) {
			got := render(t, everywhere(status))
			outside := strings.ReplaceAll(ourEntities.ReplaceAllString(withoutCode(got), "?"), "\u200b$", "?")
			for _, bad := range []string{
				"<", ">", "@octocat", "@org", "#1", "#2", "://", "www.evil", "**bold", "_it_", "~~", "[a]", "[b]", "$", "GH-7", "gh-8", "|",
				"## PreScale Passed\n-", "[x]", "&lt;", "&#64;",
			} {
				if strings.Contains(strings.TrimPrefix(outside, marker("")), bad) {
					t.Errorf("has %q outside code", bad)
				}
			}
			if n := strings.Count("\n"+outside, "\n#"); n != 1 {
				t.Errorf("%d headings, want 1", n)
			}
			if strings.ContainsAny(got, "\u202e\u202c\u2028\r") {
				t.Error("has characters that hide or reorder text")
			}
			if t.Failed() {
				t.Log(got)
			}
		})
	}
}

// ourEntities are the ones that plain writes. "&#124;" would look like issue "#1" to the
// test, but not to GitHub, which turns entities into characters first.
var ourEntities = regexp.MustCompile("&#(38|42|60|62|91|92|93|95|96|124|126);")

// withoutCode blanks out code blocks and code within lines, by the rules Markdown uses.
func withoutCode(md string) string {
	var out []string
	fence := ""
	for _, line := range strings.Split(md, "\n") {
		ticks := line[:len(line)-len(strings.TrimLeft(line, "`"))]
		switch {
		case fence != "":
			if ticks == line && len(ticks) >= len(fence) {
				fence = ""
			}
			continue
		case len(ticks) >= 3 && !strings.Contains(line[len(ticks):], "`"):
			fence = ticks
			continue
		}
		out = append(out, withoutSpans(line))
	}
	return strings.Join(out, "\n")
}

func withoutSpans(line string) string {
	var out strings.Builder
	for line != "" {
		start := strings.IndexByte(line, '`')
		if start < 0 {
			break
		}
		out.WriteString(line[:start])
		rest := strings.TrimLeft(line[start:], "`")
		n := len(line) - start - len(rest)
		end := closing(rest, n)
		if end < 0 {
			return out.String() + "UNCLOSED `"
		}
		line = rest[end+n:]
	}
	return out.String() + line
}

// closing finds a row of exactly n backticks.
func closing(s string, n int) int {
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		run := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
		if run == n {
			return i
		}
		i += run
	}
	return -1
}

func TestCommandIsSafeToPaste(t *testing.T) {
	for name, want := range map[string]string{
		"slow-orders":        "--faults slow-orders --seed",
		"my faults":          "--faults 'my faults' --seed",
		"x; rm -rf ~":        "--faults 'x; rm -rf ~' --seed",
		"$(id)`id`":          "--faults '$(id)`id`' --seed",
		"it's":               `--faults 'it'\''s' --seed`,
		"a\n```\nrm -rf ~\n": "--faults 'a ``` rm -rf ~' --seed",
		"-h":                 "--faults '-h' --seed",
	} {
		r := failing()
		r.Config.FaultProfile = name
		if got := render(t, r); !strings.Contains(got, want) {
			t.Errorf("%q: no %s in:\n%s", name, want, got)
		}
	}
}

func TestLengthIsCapped(t *testing.T) {
	long := strings.Repeat("`@<", 1000) // longer than any cap; a thousand of these add up
	r := failing()
	r.Notes, r.Violations = nil, nil
	for range 1000 {
		r.Violations = append(r.Violations, store.Violation{Type: long, Operation: long, Message: long, RecoveryHint: "a" + long})
		r.Notes = append(r.Notes, long)
	}
	r.FlowName, r.Advice, r.Config.FaultProfile = long, long, long
	got := render(t, r)
	// GitHub's limit is 65,536. The action adds a line of its own.
	if len(got) > 60_000 {
		t.Errorf("%d bytes", len(got))
	}
	if !strings.Contains(got, "- and 995 more\n") {
		t.Error("doesn't say how many violations were left out")
	}
	r = result{Status: "error", Error: long, Hint: long}
	if got := render(t, r); len(got) > 10_000 {
		t.Errorf("error comment is %d bytes", len(got))
	}
}

func TestEachCheckHasItsOwnComment(t *testing.T) {
	data, err := json.Marshal(failing())
	if err != nil {
		t.Fatal(err)
	}
	md, err := Markdown(data, "123-load")
	if err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(md, "\n"); first != "<!-- prescale-comment:123-load -->" {
		t.Errorf("first line: %s", first)
	}
	// An id that ends the hidden part early would show up, or forge a result.
	if md, err := Markdown(data, "x --> ## PreScale Passed"); err == nil {
		t.Errorf("want an error for a bad id, got:\n%s", md)
	}
}
