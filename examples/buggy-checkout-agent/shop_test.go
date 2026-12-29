package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	checkoutBody = `{"cart_id":"cart_1","email":"ada@example.com","sku":"mug-blue","amount_cents":1800}`
	agentBody    = `{"question":"Is the blue mug in stock?"}`
)

// start runs the shop against fake services. trouble wraps the services, so a test
// can break one of them.
func start(t *testing.T, trouble func(http.Handler) http.Handler) (shopURL string, fake *Fake) {
	t.Helper()
	fake = NewFake()
	var h http.Handler = fake
	if trouble != nil {
		h = trouble(fake)
	}
	up := httptest.NewServer(h)
	t.Cleanup(up.Close)
	shop := httptest.NewServer(NewShop(Upstreams{up.URL, up.URL, up.URL, up.URL}))
	t.Cleanup(shop.Close)
	return shop.URL, fake
}

func post(t *testing.T, url, body string) int {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestHappyPath(t *testing.T) {
	url, fake := start(t, nil)
	if code := post(t, url+"/checkout", checkoutBody); code != 200 {
		t.Errorf("checkout returned %d", code)
	}
	if code := post(t, url+"/agent", agentBody); code != 200 {
		t.Errorf("agent returned %d", code)
	}
	want := Stats{ChargeCalls: 1, Charges: 1, Orders: 1, StockCalls: 1, LLMCalls: 2}
	if got := fake.Stats(); got != want {
		t.Errorf("at n = 1 got %+v, want %+v", got, want)
	}
}

func TestBadInput(t *testing.T) {
	url, fake := start(t, nil)
	for path, body := range map[string]string{"/checkout": `{"cart_id":"c"}`, "/agent": `{}`} {
		if code := post(t, url+path, body); code != 400 {
			t.Errorf("%s returned %d, want 400", path, code)
		}
	}
	if fake.Stats() != (Stats{}) {
		t.Errorf("bad input reached the services: %+v", fake.Stats())
	}
}

// The tests below prove the planted bugs are still there. If one fails, the example
// has been fixed and no longer has anything for PreScale to find.

func TestBug1DuplicateOrderAfterTimeout(t *testing.T) {
	var got Stats
	for range 5 { // on a very busy machine, the shop can give up before the order arrives
		url, fake := start(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(newLateWriter(w, r, "/v1/orders"), r)
			})
		})
		if code := post(t, url+"/checkout", checkoutBody); code != 502 {
			t.Errorf("checkout returned %d, want 502", code)
		}
		if got = fake.Stats(); got.Orders == 2 {
			break
		}
	}
	if got.Orders != 2 || got.Charges != 1 {
		t.Errorf("one checkout made %d orders and %d charges, want 2 and 1", got.Orders, got.Charges)
	}
}

// lateWriter does the work at once but holds back the reply until the caller has
// stopped waiting.
type lateWriter struct {
	http.ResponseWriter
	r *http.Request
}

func newLateWriter(w http.ResponseWriter, r *http.Request, path string) http.ResponseWriter {
	if r.URL.Path != path {
		return w
	}
	return &lateWriter{w, r}
}

func (w *lateWriter) WriteHeader(code int) {
	select {
	case <-w.r.Context().Done():
	case <-time.After(2 * orderTimeout):
	}
	w.ResponseWriter.WriteHeader(code)
}

func TestBug1DuplicateOrderAfterRepeatedDelivery(t *testing.T) {
	url, fake := start(t, nil)
	post(t, url+"/checkout", checkoutBody)
	post(t, url+"/checkout", checkoutBody)
	if got := fake.Stats(); got.Orders != 2 || got.Charges != 1 {
		t.Errorf("the same checkout sent twice made %d orders and %d charges, want 2 and 1", got.Orders, got.Charges)
	}
}

func TestBug2RetryStorm(t *testing.T) {
	calls := 0 // the shop retries one at a time, so no lock is needed
	url, fake := start(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/charges" {
				calls++
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	began := time.Now()
	if code := post(t, url+"/checkout", checkoutBody); code != 503 {
		t.Errorf("checkout returned %d, want 503", code)
	}
	if calls != chargeAttempts {
		t.Errorf("one checkout made %d payment calls, want %d", calls, chargeAttempts)
	}
	if waited := time.Since(began); waited > time.Second {
		t.Errorf("took %v; the bug is that it ignores Retry-After", waited)
	}
	if fake.Stats().Orders != 0 {
		t.Error("an order was created without a payment")
	}
}

func TestBug3RunawayAgentLoop(t *testing.T) {
	toolCalls := 0
	url, fake := start(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/v1/stock/") {
				toolCalls++
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	if code := post(t, url+"/agent", agentBody); code != 502 {
		t.Errorf("agent returned %d, want 502", code)
	}
	if got := fake.Stats().LLMCalls; got != maxTurns || toolCalls != maxTurns {
		t.Errorf("one question made %d model calls and %d tool calls, want %d of each", got, toolCalls, maxTurns)
	}
}
