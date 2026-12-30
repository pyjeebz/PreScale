package runner

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/store"
)

// This part of the test app pays up to 12 times and puts a new random reference in every
// try, with letters only, so that nothing about it looks like an ID.
func init() {
	http.HandleFunc("POST /pay", func(w http.ResponseWriter, r *http.Request) {
		for range 12 {
			ctx, cancel := context.WithTimeout(r.Context(), 250*time.Millisecond)
			body := fmt.Sprintf(`{"amount":1800,"reference":%q}`, letters())
			req, _ := http.NewRequestWithContext(ctx, "POST", "http://api.localhost/v1/charges", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				resp.Body.Close()
			}
			cancel()
			if err == nil && resp.StatusCode == http.StatusOK {
				return
			}
		}
		w.WriteHeader(http.StatusBadGateway)
	})
}

func letters() string {
	b := make([]byte, 10)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = 'a' + b[i]%26
	}
	return string(b)
}

func TestNewIDInEveryTry(t *testing.T) {
	for _, tt := range []struct {
		profile string
		most    int
		rule    string
	}{
		{"timeout", 1, "duplicate_side_effect"},
		{"rate-limit", 1, "retry_amplification"},
		{config.LoadThreshold, 12, "retry_amplification"},
	} {
		t.Run(tt.profile, func(t *testing.T) {
			r, flow := setup(t, "plain", nil)
			flow.Trigger.Request.URL = "http://127.0.0.1/pay"
			flow.Calls[0].Request = store.Request{Method: "POST", URL: "http://api.localhost/v1/charges", Header: http.Header{"Content-Type": {"application/json"}}, Body: store.Body(`{"amount":1800,"reference":"qwertyuiop"}`)}
			seed := int64(5)
			for range 2 { // the answer has to be the same
				res, err := r.Amplify(context.Background(), AmplifyOptions{Flow: flow, Most: tt.most, Faults: tt.profile, Seed: &seed})
				if err != nil {
					t.Fatal(err)
				}
				if res.Run.Status != store.StatusFail || res.Run.Violations[0].Type != tt.rule || tt.most > 1 && res.Run.Config.BreakingConcurrency != 11 {
					t.Errorf("%s at %d copies, %+v", res.Run.Status, res.Run.Config.BreakingConcurrency, res.Run.Violations)
				}
			}
		})
	}
}
