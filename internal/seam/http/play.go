package httpseam

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/pyjeebz/prescale/internal/redact"
	"github.com/pyjeebz/prescale/internal/scheduler"
	"github.com/pyjeebz/prescale/internal/seam/llm"
	"github.com/pyjeebz/prescale/internal/store"
)

// Player answers the app's calls from a recording. It never contacts the real
// service, even for a call it doesn't know.
type Player struct {
	red      *redact.Redactor
	llmHosts []string
	flow     store.Flow

	mu      sync.Mutex
	sched   *scheduler.Scheduler
	stubs   *stubs
	startup *stubs
}

// NewPlayer returns a Player for a recorded flow. red must be the one the flow was
// saved with.
func NewPlayer(flow store.Flow, red *redact.Redactor, llmHosts []string) (*Player, error) {
	p := &Player{red: red, llmHosts: llmHosts, flow: flow}
	var err error
	if p.startup, err = newStubs(red, flow.Startup); err != nil {
		return nil, err
	}
	return p, p.Use(nil)
}

// Use gives later calls to s and forgets what earlier runs asked. With no scheduler,
// calls are answered at once, which is right while the app is starting.
func (p *Player) Use(s *scheduler.Scheduler) error {
	st, err := newStubs(p.red, p.flow.Calls)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sched, p.stubs = s, st
	return nil
}

func (p *Player) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r.Body)
	if err != nil {
		http.Error(w, "prescale: "+err.Error(), http.StatusBadGateway)
		return
	}
	p.mu.Lock()
	sched, st := p.sched, p.stubs
	p.mu.Unlock()

	l := describe(p.red, r.Method, r.URL, r.Header, body)
	if sched == nil {
		if call := p.startup.match("", l); call != nil {
			p.startup.used("", l)
			respond(w, call)
			return
		}
		refuse(w, l)
		return
	}

	seam := "http"
	provider, isLLM := llm.Detect(l.host, l.path, p.llmHosts)
	if isLLM {
		seam = "llm"
	}
	var call *store.Call
	var request string
	answer := sched.Do(r.Context(), scheduler.Call{
		Seam: seam, Host: l.host, Operation: l.method + " " + l.path, Payload: l.payload,
		Request: requestFromTrace(r.Header),
		Resolve: func(req int) (int64, bool) {
			request = strconv.Itoa(req)
			if call = st.match(request, l); call == nil {
				return 0, false
			}
			return call.DurationMS, true
		},
	})
	switch answer.Action {
	case scheduler.Respond:
		st.used(request, l)
		respond(w, call)
	case scheduler.Reject429:
		seconds := (answer.RetryAfterMS + 999) / 1000 // the header takes whole seconds
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		fail(w, http.StatusTooManyRequests, "too many requests", provider, isLLM, llm.RateLimited)
	case scheduler.Fail500:
		fail(w, http.StatusInternalServerError, "server error", provider, isLLM, llm.ServerError)
	case scheduler.Disconnect:
		panic(http.ErrAbortHandler) // net/http's way to drop the connection
	case scheduler.Unmatched:
		refuse(w, l)
	case scheduler.Closed:
		http.Error(w, "prescale: the run is over", http.StatusServiceUnavailable)
	}
}

func respond(w http.ResponseWriter, call *store.Call) {
	for name, values := range call.Response.Header {
		for _, v := range values {
			if v != redact.Mask {
				w.Header().Add(name, v)
			}
		}
	}
	w.WriteHeader(call.Response.Status)
	_, _ = w.Write(call.Response.Body) // the app may have stopped listening
}

func fail(w http.ResponseWriter, code int, msg string, p llm.Provider, isLLM bool, body func(llm.Provider) []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if isLLM {
		_, _ = w.Write(body(p))
		return
	}
	writeError(w, msg)
}

// refuse answers a call that wasn't recorded. Passing it on could charge a real card.
func refuse(w http.ResponseWriter, l live) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadGateway)
	writeError(w, fmt.Sprintf("prescale has no recording of %s %s%s, and never calls the real service during a replay", l.method, l.host, l.path))
}

func writeError(w http.ResponseWriter, msg string) {
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// tracePrefix marks our trace IDs. It is "prescale" in hex.
const tracePrefix = "7072657363616c65"

// TraceParent returns a W3C trace header that carries a request's number. An app with
// tracing set up copies the trace ID onto its own calls, which says for certain which
// request made them.
func TraceParent(request int) string {
	return fmt.Sprintf("00-%s%016x-%016x-01", tracePrefix, request, request)
}

func requestFromTrace(h http.Header) int {
	parts := strings.Split(h.Get("Traceparent"), "-")
	if len(parts) != 4 || !strings.HasPrefix(parts[1], tracePrefix) {
		return 0
	}
	n, err := strconv.ParseUint(parts[1][len(tracePrefix):], 16, 31)
	if err != nil {
		return 0
	}
	return int(n)
}
