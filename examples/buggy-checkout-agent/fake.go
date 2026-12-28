package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
)

// Fake stands in for the payment, order, stock and AI services, so the example
// runs offline and never costs anything. It always behaves; PreScale supplies the
// trouble.
type Fake struct {
	mux *http.ServeMux

	mu      sync.Mutex
	charges map[string]string // idempotency key to charge ID
	stats   Stats
}

// Stats counts what the services were asked to do.
type Stats struct {
	ChargeCalls int `json:"charge_calls"`
	Charges     int `json:"charges"`
	Orders      int `json:"orders"`
	StockCalls  int `json:"stock_calls"`
	LLMCalls    int `json:"llm_calls"`
}

// NewFake returns a fresh set of pretend services.
func NewFake() *Fake {
	f := &Fake{mux: http.NewServeMux(), charges: map[string]string{}}
	f.mux.HandleFunc("POST /v1/charges", f.charge)
	f.mux.HandleFunc("POST /v1/orders", f.order)
	f.mux.HandleFunc("GET /v1/stock/{sku}", f.stock)
	f.mux.HandleFunc("POST /v1/messages", f.message)
	f.mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) { reply(w, http.StatusOK, f.Stats()) })
	return f
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) { f.mux.ServeHTTP(w, r) }

// Stats returns the counts so far.
func (f *Fake) Stats() Stats {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stats
}

func (f *Fake) charge(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats.ChargeCalls++
	key := r.Header.Get("Idempotency-Key")
	id := f.charges[key]
	if key == "" || id == "" {
		f.stats.Charges++
		id = fmt.Sprintf("ch_%d", f.stats.Charges)
		f.charges[key] = id
	}
	reply(w, http.StatusOK, map[string]string{"id": id, "status": "succeeded"})
}

func (f *Fake) order(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats.Orders++
	reply(w, http.StatusCreated, map[string]string{"id": fmt.Sprintf("ord_%d", f.stats.Orders)})
}

func (f *Fake) stock(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats.StockCalls++
	reply(w, http.StatusOK, map[string]any{"sku": r.PathValue("sku"), "available": 7})
}

// message plays the model. It asks for the stock tool until it sees a result, then
// answers. Like a real model, it gives the same reply to the same conversation.
func (f *Fake) message(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		replyError(w, http.StatusBadRequest, err)
		return
	}
	f.mu.Lock()
	f.stats.LLMCalls++
	f.mu.Unlock()

	stop, content := "tool_use", map[string]any{
		"type": "tool_use", "id": "toolu_1", "name": "check_stock", "input": map[string]string{"sku": "mug-blue"},
	}
	if len(in.Messages) > 1 {
		stop, content = "end_turn", map[string]any{"type": "text", "text": "Yes, the blue mug is in stock. There are 7 left."}
	}
	reply(w, http.StatusOK, map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": llmModel,
		"content": []any{content}, "stop_reason": stop,
		"usage": map[string]int{"input_tokens": 100, "output_tokens": 20},
	})
}
