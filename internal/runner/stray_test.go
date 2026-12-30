package runner

import (
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/store"
)

func ask(method, url, body string) (ok bool) {
	req, _ := http.NewRequest(method, "http://"+url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 400 * time.Millisecond}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode < 300
}

const (
	charges = "api.localhost/v1/charges"
	flags   = "flags.localhost/v1/flags"
	order   = `{"cart_id":"cart_1"}`
)

func init() {
	// It charges once. If that goes wrong, it does what FALLBACK says.
	http.HandleFunc("POST /careful", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if ask("POST", charges, string(body)) {
			return
		}
		if to := os.Getenv("FALLBACK"); to != "" {
			ask("POST", to, string(body))
		}
		w.WriteHeader(http.StatusBadGateway)
	})
	// It replies first, and tells an audit log after that. Nothing in there says for whom.
	http.HandleFunc("POST /audited", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ask("POST", charges, string(body))
		w.WriteHeader(http.StatusOK)
		go func() {
			ask("POST", "audit.localhost/events", `{"action":"pay"}`)
			if os.Getenv("TWICE") != "" {
				ask("POST", "audit.localhost/events", `{"action":"pay"}`)
			}
		}()
	})
	// It asks two services at the same time, up to TRIES times each.
	http.HandleFunc("POST /quotes", func(http.ResponseWriter, *http.Request) {
		var wg sync.WaitGroup
		for _, by := range []string{"air", "sea"} {
			wg.Go(func() {
				for range len(os.Getenv("TRIES")) {
					if ask("POST", by+".localhost/quotes", `{"kg":5}`) {
						return
					}
				}
			})
		}
		wg.Wait()
	})
	// It charges for the last customer as well, and then once more.
	var last atomic.Value
	http.HandleFunc("POST /mixer", func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		other := last.Swap(string(body))
		if other == nil || other == string(body) {
			ask("POST", charges, string(body))
			return
		}
		ask("POST", charges, string(body)+other.(string))
		ask("POST", charges, string(body)+other.(string))
	})
	if os.Getenv(testApp) != "" && os.Getenv("FLAGS") != "" {
		go func() { // from its start on, and again and again
			for {
				ask("GET", flags, "")
				time.Sleep(20 * time.Millisecond)
			}
		}()
	}
}

func strayFlow(flow store.Flow, path string, calls ...string) store.Flow {
	flow.Trigger.Request.URL = "http://127.0.0.1" + path
	flow.Calls = nil
	for i, c := range calls {
		url, body, _ := strings.Cut(c, " ")
		flow.Calls = append(flow.Calls, store.Call{Seq: i + 1, Seam: "http", Exchange: store.Exchange{
			Request:  store.Request{Method: "POST", URL: "http://" + url, Header: http.Header{"Content-Type": {"application/json"}}, Body: store.Body(body)},
			Response: store.Response{Status: 200, Body: store.Body(`{}`)},
		}})
	}
	return flow
}

func TestCallsAfterAFailure(t *testing.T) {
	for _, tt := range []struct {
		faults, fallback string
		ignore           []string
		want             store.Status
		says             string
	}{
		{"server-error", "sentry.localhost/envelope", nil, store.StatusPass, "After a call failed, the app made POST /envelope"},
		{"rate-limit", "api.localhost/v1/refunds", nil, store.StatusPass, "After a call failed, the app made POST /v1/refunds"},
		// The answer was lost, so the first charge may be done. This one could be a second.
		{"timeout", "other.localhost/v1/charges", nil, store.StatusInconclusive, "could do its work a second time"},
		{"timeout", "sentry.localhost/envelope", []string{"POST /envelope"}, store.StatusPass, "After a call failed, the app made POST /envelope"},
		{"timeout", "", nil, store.StatusPass, ""},
	} {
		t.Run(tt.faults+" "+tt.fallback+strings.Join(tt.ignore, ""), func(t *testing.T) {
			r, flow := setup(t, "plain", func(c *config.Config) { c.Invariants.IgnoreDuplicates = tt.ignore })
			t.Setenv("FALLBACK", tt.fallback)
			res, err := r.Amplify(t.Context(), AmplifyOptions{Flow: strayFlow(flow, "/careful", charges+" "+order), Faults: tt.faults})
			if err != nil || res.Run.Status != tt.want {
				t.Fatalf("%s %+v, %v", res.Run.Status, res.Run.Outcome, err)
			}
			if said := strings.Join(res.Notes, " ") + res.Run.Outcome.Detail; !strings.Contains(said, tt.says) || tt.says == "" && strings.Contains(said, "isn't in the recording") {
				t.Errorf("it says %q", said)
			}
		})
	}
}

// A call that comes without a failure is another matter.
func TestCallThatWasNeverRecorded(t *testing.T) {
	r, flow := setup(t, "plain", nil)
	flow = strayFlow(flow, "/audited", charges+" "+order)
	if res, err := amplify(t, r, flow, 1); err != nil || res.Run.Outcome.Reason != store.ReasonSeamUnmatched {
		t.Errorf("%s %+v, %v", res.Run.Status, res.Run.Outcome, err)
	}
}

func TestWhoseCallIsAGuess(t *testing.T) {
	for _, tt := range []struct {
		name, env, value string
		most             int
		want             store.Status
		rule             string
	}{
		{"audited", "TWICE", "", 4, store.StatusPass, ""},
		{"audited", "TWICE", "yes", 4, store.StatusFail, "duplicate_side_effect"},
		{"quotes", "TRIES", "xxx", 14, store.StatusPass, ""},
		{"quotes", "TRIES", "xxxxxxxxxxxx", 14, store.StatusFail, "retry_amplification"},
	} {
		t.Run(tt.name+" "+tt.value, func(t *testing.T) {
			r, flow := setup(t, "plain", func(c *config.Config) { c.Limits.RetryAfterMS = 0 })
			t.Setenv(tt.env, tt.value)
			if tt.name == "audited" {
				flow = strayFlow(flow, "/audited", charges+" "+order, `audit.localhost/events {"action":"pay"}`)
				flow.Trigger.DurationMS, flow.Calls[1].OffsetMS = 1, 2
			} else {
				flow = strayFlow(flow, "/quotes", `air.localhost/quotes {"kg":5}`, `sea.localhost/quotes {"kg":5}`)
				flow.Parallel = true
			}
			for range 2 {
				res, err := amplify(t, r, flow, tt.most)
				if err != nil || res.Run.Status != tt.want {
					t.Fatalf("%s %+v %+v, %v", res.Run.Status, res.Run.Outcome, res.Run.Violations, err)
				}
				if tt.rule != "" && res.Run.Violations[0].Type != tt.rule {
					t.Errorf("violations = %+v", res.Run.Violations)
				}
			}
		})
	}
}

// Many apps read their settings when they start, and again from time to time.
func TestCallsOfTheAppItself(t *testing.T) {
	r, flow := setup(t, "plain", nil)
	t.Setenv("FLAGS", "yes")
	flow = strayFlow(flow, "/careful", charges+" "+order)
	flow.Startup = []store.Call{{Seq: 1, Seam: "http", Exchange: store.Exchange{Request: store.Request{Method: "GET", URL: "http://" + flags}, Response: store.Response{Status: 200}}}}
	for range 5 {
		if res, err := amplify(t, r, flow, 3); err != nil || res.Run.Status != store.StatusPass {
			t.Fatalf("%s %+v, %v", res.Run.Status, res.Run.Outcome, err)
		}
	}
}

func TestSaysWhatComesTooLate(t *testing.T) {
	r, flow := setup(t, "plain", nil)
	flow = strayFlow(flow, "/audited", charges+" "+order, `audit.localhost/events {"action":"pay"}`)
	flow.Trigger.DurationMS, flow.Calls[1].OffsetMS = 1, 2
	res, err := r.Amplify(t.Context(), AmplifyOptions{Flow: flow, Faults: "server-error"})
	if err != nil || res.Run.Status != store.StatusPass || !strings.Contains(strings.Join(res.Notes, " "), "POST /events failed after the app had replied") {
		t.Errorf("%s %+v %q, %v", res.Run.Status, res.Run.Outcome, res.Notes, err)
	}
}

// When the answers have gone to the wrong copies, what the app does says nothing.
func TestMixedUpCopies(t *testing.T) {
	r, flow := setup(t, "plain", nil)
	res, err := amplify(t, r, strayFlow(flow, "/mixer", charges+" "+order), 4)
	if err != nil || res.Run.Status != store.StatusInconclusive || res.Run.Outcome.Reason != store.ReasonMixedUp {
		t.Errorf("%s %+v %+v, %v", res.Run.Status, res.Run.Outcome, res.Run.Violations, err)
	}
}
