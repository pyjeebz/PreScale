package playground

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/report"
	"github.com/pyjeebz/prescale/internal/store"
)

func play(t *testing.T, q Request) (Result, []Step) {
	t.Helper()
	var steps []Step
	r, err := Run(context.Background(), q, func(s Step) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}
	return r, steps
}

// These are the stories that the playground tells. Each bug is found, comes back with its
// seed, and is gone after the fix.
func TestStories(t *testing.T) {
	for _, tt := range []struct {
		shop   string
		buggy  map[string]string
		copies int
		rule   string
		cause  string
		fixed  map[string]string
	}{
		{"storm", nil, 11, "retry_amplification", "load, over the limit of 10 calls at once", map[string]string{"tries": "3"}},
		{"storm", nil, 11, "retry_amplification", "load, over the limit of 10 calls at once", map[string]string{"wait": "yes"}},
		{"double", nil, 1, "duplicate_side_effect", "fault(duplicate_webhook)", map[string]string{"key": "cart"}},
		{"double", map[string]string{"faults": "timeout"}, 1, "duplicate_side_effect", "fault(timeout) POST /v1/orders", map[string]string{"faults": "timeout", "key": "cart"}},
		{"agent", nil, 1, "agent_loop_runaway", "fault(status_500) GET /v1/stock/mug-blue", map[string]string{"error": "tell"}},
		{"agent", nil, 1, "agent_loop_runaway", "fault(status_500) GET /v1/stock/mug-blue", map[string]string{"turns": "3"}},
		{"pool", nil, 0, "pool_starvation", "load", map[string]string{"charge": "outside"}},
	} {
		t.Run(tt.shop+" "+strings.Join(values(tt.fixed), " "), func(t *testing.T) {
			t.Parallel() // most of the time goes into waiting
			q := Request{Shop: tt.shop, Choices: tt.buggy, Seed: 4819}
			got, steps := play(t, q)
			if got.Status != store.StatusFail || len(got.Violations) == 0 || got.Violations[0].Type != tt.rule || got.Cause != tt.cause || tt.copies > 0 && got.Copies != tt.copies {
				t.Fatalf("%s at %d copies, cause %q, broken %+v, after %+v", got.Status, got.Copies, got.Cause, got.Violations, steps)
			}
			if tt.shop == "pool" && (got.Copies < 11 || got.Copies > 40) {
				t.Errorf("breaks at %d copies", got.Copies)
			}
			if len(steps) == 0 || len(got.Events) == 0 {
				t.Error("there is nothing to show")
			}

			q.Replay = &Failure{Copies: got.Copies, Faults: got.Faults, Rule: got.Violations[0].Type}
			if again, _ := play(t, q); again.Status != store.StatusFail || again.Violations[0].Type != tt.rule {
				t.Errorf("replayed without a fix: %s %+v", again.Status, again.Violations)
			}
			q.Choices = tt.fixed
			after, _ := play(t, q)
			if after.Status != store.StatusPass || !strings.Contains(after.Advice, "every rule held") && !strings.Contains(after.Advice, "real pass") {
				t.Errorf("replayed with the fix: %s, %q, %+v", after.Status, after.Advice, after.Violations)
			}
			if tt.shop == "pool" && after.Errors > 0 {
				t.Errorf("%d customers got an error after the fix", after.Errors)
			}
		})
	}
}

func values(m map[string]string) (out []string) {
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

func TestCheatingIsNotAFix(t *testing.T) {
	q := Request{Shop: "storm", Seed: 4819, Choices: map[string]string{"start": "return"}, Replay: &Failure{Copies: 11}}
	if got, _ := play(t, q); got.Status != store.StatusInconclusive || !strings.Contains(got.Advice, "Don't treat this as fixed") {
		t.Errorf("%s, %q", got.Status, got.Advice)
	}
}

// A shared link has only the seed and the choices in it.
func TestSameLinkSameResult(t *testing.T) {
	for shop := range shops {
		t.Run(shop, func(t *testing.T) {
			t.Parallel()
			q := Request{Shop: shop, Seed: 7}
			first, _ := play(t, q)
			for range 2 {
				again, _ := play(t, q)
				if len(first.Violations) == 0 || len(again.Violations) == 0 || again.Copies != first.Copies || again.Violations[0].Type != first.Violations[0].Type {
					t.Errorf("at %d copies %+v, then at %d %+v", first.Copies, first.Violations, again.Copies, again.Violations)
				}
			}
		})
	}
}

// The page stops a run when the visitor changes something.
func TestStopping(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	began := time.Now()
	_, err := Run(ctx, Request{Shop: "pool", Seed: 4819}, func(Step) { cancel() })
	if err == nil || time.Since(began) > 2*time.Second {
		t.Errorf("it stopped after %s, error %v", time.Since(began), err)
	}
}

// Links can be edited by anybody.
func TestBadLinks(t *testing.T) {
	for name, q := range map[string]Request{
		"shop":    {Shop: "nope"},
		"choice":  {Shop: "storm", Choices: map[string]string{"tries": "1000000000"}},
		"seed":    {Shop: "storm", Seed: -1},
		"copies":  {Shop: "storm", Replay: &Failure{Copies: 1_000_000}},
		"nothing": {},
	} {
		if _, err := Run(context.Background(), q, func(Step) {}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestAdviceIsTheSameAsInTheTool(t *testing.T) {
	for _, status := range []store.Status{store.StatusPass, store.StatusFail, store.StatusInconclusive} {
		for _, reason := range []string{"", store.ReasonLimitNotReached, store.ReasonSeamUnmatched, store.ReasonMachineTooSlow} {
			for _, replay := range []bool{true, false} {
				want := report.Advice(store.Run{Status: status, Outcome: store.Outcome{Reason: reason}}, replay)
				if got := advice(level{status: status, reason: reason}, replay); got != want {
					t.Errorf("%s %s: %q, want %q", status, reason, got, want)
				}
			}
		}
	}
}
