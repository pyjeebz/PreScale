package runner

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/scheduler"
	"github.com/pyjeebz/prescale/internal/store"
)

// These do what many apps do.
func init() {
	// It never gives up.
	http.HandleFunc("POST /stubborn", func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		for !ask("POST", charges, string(body)) {
			continue
		}
	})
	// It looks for a job that is never done.
	http.HandleFunc("POST /poll", func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			ask("GET", "jobs.localhost/v1/jobs/7", "")
		}
	})
	// It replies first. The request has no ID that we know, and the second call only has the
	// one from the first answer.
	http.HandleFunc("POST /invoice", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		go func() {
			time.Sleep(15 * time.Millisecond) // by now, another request may have come in
			resp, err := http.Post("http://pdf.localhost/render", "application/json", strings.NewReader(`{"template":"invoice"}`))
			if err != nil {
				return
			}
			defer resp.Body.Close()
			var made struct{ ID string }
			if json.NewDecoder(resp.Body).Decode(&made) == nil && made.ID != "" {
				ask("POST", "mail.localhost/send", `{"attachment":"`+made.ID+`"}`)
			}
		}()
	})
}

func TestAppThatNeverStops(t *testing.T) {
	r, flow := setup(t, "plain", nil)
	res, err := r.Amplify(t.Context(), AmplifyOptions{Flow: strayFlow(flow, "/stubborn", charges+" "+order), Faults: "server-error"})
	if err != nil || res.Run.Status != store.StatusFail || res.Run.Violations[0].Type != "retry_amplification" {
		t.Errorf("trying again for ever: %s %+v, %v", res.Run.Status, res.Run.Outcome, err)
	}

	// No rule is about this one, but it is no pass either.
	flow = strayFlow(flow, "/poll", "jobs.localhost/v1/jobs/7 ")
	flow.Calls[0].Request.Method = "GET"
	res, err = amplify(t, r, flow, 2)
	if err != nil || res.Run.Status != store.StatusInconclusive || res.Run.Outcome.Reason != store.ReasonEndless || !strings.Contains(res.Run.Outcome.Detail, "went on making calls") {
		t.Errorf("polling for ever: %s %+v, %v", res.Run.Status, res.Run.Outcome, err)
	}
}

func TestIDFromAnAnswerThatWasAGuess(t *testing.T) {
	r, flow := setup(t, "plain", nil)
	flow = strayFlow(flow, "/invoice", `pdf.localhost/render {"template":"invoice"}`, `mail.localhost/send {"attachment":"doc_41"}`)
	flow.Trigger.Response.Status, flow.Trigger.DurationMS = http.StatusAccepted, 1
	flow.Calls[0].Response.Body = store.Body(`{"id":"doc_41"}`)
	for i := range flow.Calls {
		flow.Calls[i].OffsetMS = int64(2 + i)
	}
	for range 3 {
		if res, err := amplify(t, r, flow, 9); err != nil || res.Run.Status != store.StatusPass {
			t.Fatalf("%s %+v %+v, %v", res.Run.Status, res.Run.Outcome, res.Run.Violations, err)
		}
	}
	if res, err := r.Amplify(t.Context(), AmplifyOptions{Flow: flow, Faults: "webhook-dup"}); err != nil || res.Run.Status != store.StatusFail {
		t.Errorf("a real duplicate: %s %+v, %v", res.Run.Status, res.Run.Outcome, err)
	}
}

func TestModelNote(t *testing.T) {
	event := func(seam, op, status string) store.Event {
		return store.Event{LogicalRequestID: "req_1", Direction: "outbound", Seam: seam, Operation: op, Status: status}
	}
	ask, tool, broken := event("llm", "POST /v1/messages", "ok"), event("http", "GET /stock", "ok"), event("http", "GET /stock", "500")
	for _, tt := range []struct {
		name   string
		status store.Status
		events []store.Event
		want   bool
	}{
		{"a tool failed, and the model was asked again", store.StatusPass, []store.Event{ask, broken, ask}, true},
		{"it wasn't asked again", store.StatusPass, []store.Event{ask, broken}, false},
		{"nothing failed", store.StatusPass, []store.Event{ask, tool, ask}, false},
		{"a rule broke anyway", store.StatusFail, []store.Event{ask, broken, ask}, false},
	} {
		l := level{status: tt.status, report: scheduler.Report{Events: tt.events}}
		if got := modelNote(l); (got != "") != tt.want {
			t.Errorf("%s: %q", tt.name, got)
		}
	}
}
