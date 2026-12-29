package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
)

// TestSameSeedSameAnswer is the gate for every release: a saved failure has to come
// back the same way 100 times out of 100, from the command line, against the real
// example app. Set PRESCALE_GATE_RUNS to try more or fewer.
func TestSameSeedSameAnswer(t *testing.T) {
	runs := 100
	if testing.Short() {
		runs = 10
	}
	if s := os.Getenv("PRESCALE_GATE_RUNS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			t.Fatalf("PRESCALE_GATE_RUNS=%q isn't a number of runs", s)
		}
		runs = n
	}
	const checkout = `{"cart_id":"cart_1","email":"ada@example.com","sku":"mug-blue","amount_cents":1800}`
	for _, tt := range []struct {
		name, path, body string
		amplify          []string
		want             answer
	}{
		{"retry storm under load", "/checkout", checkout, []string{"--at", "100x"}, answer{"fail", 11, "load", "retry_amplification"}},
		{"duplicate order from a repeated webhook", "/checkout", checkout, []string{"--faults", "webhook-dup"}, answer{"fail", 1, "fault(duplicate_webhook)", "duplicate_side_effect"}},
		{"runaway agent", "/agent", `{"question":"Is the blue mug in stock?"}`, []string{"--faults", "server-error"}, answer{"fail", 1, "fault(status_500)", "agent_loop_runaway"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Each worker has its own copy of the project, because runs share the app's port. The
			// three tests run side by side, so a small machine has no room for more than one each.
			workers := 1
			if runtime.GOMAXPROCS(0) >= 6 {
				workers = 2
			}
			var wg sync.WaitGroup
			var mu sync.Mutex
			got := map[answer]int{}
			for w := range workers {
				p := newProject(t)
				p.record(tt.path, tt.body)
				first := p.want(exitFail, append([]string{"amplify", "--seed", "4819"}, tt.amplify...)...)
				mu.Lock()
				got[answerOf(first)]++
				mu.Unlock()
				wg.Go(func() {
					for i := w; i < runs; i += workers {
						code, stdout, stderr := runIn(p.dir, "replay", "--seed", "4819", "--json")
						a := answer{status: fmt.Sprintf("exit %d: %s%s", code, stdout, stderr)}
						if code == exitFail {
							a = answerOf(parseResult(t, stdout))
						}
						mu.Lock()
						got[a]++
						mu.Unlock()
					}
				})
			}
			wg.Wait()
			if len(got) != 1 || got[tt.want] != runs+workers {
				t.Errorf("want %+v every time, got:", tt.want)
				for a, n := range got {
					t.Errorf("  %d times %+v", n, a)
				}
			}
		})
	}
}

// answer is what must not change between reruns.
type answer struct {
	status   string
	breaking int
	trigger  string
	types    string
}

func answerOf(r resultJSON) answer {
	return answer{string(r.Status), r.Config.BreakingConcurrency, r.Outcome.Trigger, types(r)}
}

// TestSeedWorksOnAnotherMachine checks what a pull request comment promises: with only
// the recorded flow, the same seed finds the same failure.
func TestSeedWorksOnAnotherMachine(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	p.record("/checkout", `{"cart_id":"cart_1","sku":"mug-blue","amount_cents":1800}`)
	here := answerOf(p.want(exitFail, "amplify", "--at", "50x", "--seed", "12"))
	if err := os.Remove(filepath.Join(p.dir, ".prescale", "12.json")); err != nil {
		t.Fatal(err)
	}
	if there := answerOf(p.want(exitFail, "amplify", "--at", "50x", "--seed", "12")); there != here {
		t.Errorf("first %+v, then %+v", here, there)
	}
}
