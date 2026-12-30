package runner

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/store"
)

func init() {
	// It replies, and does its work a moment later.
	http.HandleFunc("POST /later", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		time.AfterFunc(150*time.Millisecond, sell)
	})
	// It does its work, and then something else goes wrong.
	http.HandleFunc("POST /broken", func(w http.ResponseWriter, _ *http.Request) {
		sell()
		if os.Getenv("BROKEN") != "" {
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
}

func sell() {
	if resp, err := http.Post("http://api.localhost/v1/sales?key=plain", "application/json", strings.NewReader(`{"cart_id":"cart_1"}`)); err == nil {
		resp.Body.Close()
	}
}

func TestWorkALittleAfterTheReply(t *testing.T) {
	r, flow := setup(t, "plain", nil)
	flow.Trigger.Request.URL, flow.Trigger.Response.Status, flow.Trigger.DurationMS = "http://127.0.0.1/later", http.StatusAccepted, 1
	flow.Calls[0].OffsetMS = 151
	if res, err := amplify(t, r, flow, 1); err != nil || res.Run.Status != store.StatusPass {
		t.Errorf("result = %+v, %v", res.Run.Outcome, err)
	}
}

// The calls are all there, so only the replies show that the app is broken.
func TestReplayOfAnAppThatOnlySaysError(t *testing.T) {
	r, flow := setup(t, "plain", nil)
	flow.Trigger.Request.URL = "http://127.0.0.1/broken"
	saved := store.Run{Seed: 1, Config: store.RunConfig{BreakingConcurrency: 2, IdenticalCopies: true}}
	for broken, want := range map[string]store.Status{"": store.StatusPass, "yes": store.StatusInconclusive} {
		t.Setenv("BROKEN", broken)
		res, err := r.Replay(t.Context(), saved, flow)
		if err != nil || res.Run.Status != want {
			t.Errorf("broken %q: %s %+v, %v", broken, res.Run.Status, res.Run.Outcome, err)
		}
		if broken != "" && (res.Run.Outcome.Reason != store.ReasonReplyChanged || !strings.Contains(res.Run.Outcome.Detail, "500")) {
			t.Errorf("outcome = %+v", res.Run.Outcome)
		}
	}
}
