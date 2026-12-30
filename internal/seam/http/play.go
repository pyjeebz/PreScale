package httpseam

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
	copies  *Copies
	stubs   *stubs
	startup *stubs
}

// Detail is what the detectors need to know about a call. It ends up in
// scheduler.Report.Details.
type Detail struct {
	Shape, Like string // see settle
	Tools       []llm.ToolCall

	// Route is the Route of the recorded call that this one is. Empty if there is none.
	Route string
	// Own is true if one of the request's own IDs is in the call. Without one, every copy
	// makes the same call, and which copy made it is partly a guess.
	Own bool
	// Known is true if there is no doubt which copy made the call: it has an ID of that copy
	// in it, or the app passed our trace ID on.
	Known bool
	// Mixed is true if the IDs of several copies are in the call, and nothing says whose it is.
	Mixed bool
	// Reads is true for a POST that only asks for something, as in GraphQL.
	Reads bool
}

// Route says where a recorded call went. Calls that differ only in an ID have the same.
func Route(c store.Call) string {
	u, err := url.Parse(c.Request.URL)
	if err != nil {
		return c.Request.Method + " " + c.Request.URL
	}
	return c.Request.Method + " " + u.Host + shape(u.EscapedPath())
}

// Blank takes the IDs out of the path of an operation such as "PUT /v1/orders/123". An
// app may make up new ones on every run.
func Blank(operation string) string {
	method, path, _ := strings.Cut(operation, " ")
	return method + " " + shape(path)
}

// NewPlayer returns a Player for a recorded flow. red must be the one the flow was
// saved with.
func NewPlayer(flow store.Flow, red *redact.Redactor, llmHosts []string) (*Player, error) {
	p := &Player{red: red, llmHosts: llmHosts, flow: flow}
	var err error
	if p.startup, err = newStubs(red, flow.Startup); err != nil {
		return nil, err
	}
	return p, p.Use(nil, nil)
}

// Recorded describes the recorded calls the way live ones are described.
func (p *Player) Recorded() ([]scheduler.Call, error) {
	st, err := newStubs(p.red, p.flow.Calls)
	if err != nil {
		return nil, err
	}
	var out []scheduler.Call
	for _, s := range st.all {
		out = append(out, scheduler.Call{
			Seam: s.call.Seam, Host: s.host, Operation: s.method + " " + s.path, Payload: s.payload,
			Detail: &Detail{Shape: s.shape, Tools: p.tools(s.live, &s.call), Route: Route(s.call)},
		})
	}
	return out, nil
}

func (p *Player) tools(l live, call *store.Call) []llm.ToolCall {
	provider, ok := llm.Detect(l.host, l.path, p.llmHosts)
	if !ok {
		return nil
	}
	return llm.ToolCalls(provider, call.Response.Body)
}

// Use gives later calls to s and forgets what earlier runs asked. copies says how the
// copies of the request differ. With no scheduler, calls are answered at once, which
// is right while the app is starting.
func (p *Player) Use(s *scheduler.Scheduler, copies *Copies) error {
	st, err := newStubs(p.red, p.flow.Calls)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sched, p.stubs, p.copies = s, st, copies
	return nil
}

func (p *Player) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r.Body)
	if err != nil {
		http.Error(w, "prescale: "+err.Error(), http.StatusBadGateway)
		return
	}
	body, _ = unpacked(r.Header, body) // as it was recorded
	p.mu.Lock()
	sched, st, copies := p.sched, p.stubs, p.copies
	p.mu.Unlock()

	// A copy's own IDs say whose call this is. Change them back before looking for the
	// recorded answer.
	key := idempotencyKey(r.Header, body)
	owner := copies.Owner(r.URL.String(), string(body), key)
	original := *r.URL
	original.Path, original.RawPath = copies.Restore(r.URL.Path, owner), copies.Restore(r.URL.RawPath, owner)
	original.RawQuery = copies.Restore(r.URL.RawQuery, owner)
	l := describe(p.red, r.Method, &original, r.Header, []byte(copies.Restore(string(body), owner)))
	// What the app does by itself has nothing to do with a request. It can go on after the
	// start, as when it reads its settings again every few seconds.
	itself := func() bool {
		l := p.startup.recorded(l)
		call := p.startup.match("", l)
		if call == nil {
			return false
		}
		p.startup.used("", l)
		respond(w, call, nil, 0)
		return true
	}
	if sched == nil || !st.has(l) {
		if itself() {
			return
		}
	}
	if sched == nil {
		refuse(w, l)
		return
	}

	l = st.recorded(l)
	seam := "http"
	provider, isLLM := llm.Detect(l.host, l.path, p.llmHosts)
	if isLLM {
		seam = "llm"
	}
	detail := &Detail{Own: p.Sure(owner, r.URL.String(), string(body), key), Reads: onlyReads(l, body)}
	detail.Shape, detail.Like = st.settle(l)
	detail.Known = detail.Own
	if traced := requestFromTrace(r.Header); traced > 0 {
		owner, detail.Known = traced, true
	}
	if requestFromTrace(r.Header) == 0 && copies.Mixed(r.URL.String(), string(body)) {
		detail.Known, detail.Mixed = false, true
	}
	var call *store.Call
	var number int
	var request string
	answer := sched.Do(r.Context(), scheduler.Call{
		Seam: seam, Host: l.host, Operation: l.method + " " + l.path, Payload: l.payload, Shape: detail.Shape,
		Key: key, Request: owner, Detail: detail,
		Resolve: func(req int) (int64, bool) {
			number, request = req, strconv.Itoa(req)
			if call = st.match(request, l); call == nil {
				return 0, false
			}
			if !detail.Known {
				st.mu.Lock()
				st.guessed[req] = true
				st.mu.Unlock()
			}
			detail.Tools, detail.Route = p.tools(l, call), Route(*call)
			return call.DurationMS, true
		},
	})
	switch answer.Action {
	case scheduler.Respond:
		st.used(request, l)
		respond(w, call, copies, number)
	case scheduler.Reject429:
		seconds := (answer.RetryAfterMS + 999) / 1000 // the header takes whole seconds
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		fail(w, http.StatusTooManyRequests, "too many requests", provider, isLLM, llm.RateLimited)
	case scheduler.Fail500:
		fail(w, http.StatusInternalServerError, "server error", provider, isLLM, llm.ServerError)
	case scheduler.Disconnect:
		panic(http.ErrAbortHandler) // net/http's way to drop the connection
	case scheduler.Early:
		if !itself() {
			refuse(w, l)
		}
	case scheduler.Unmatched:
		refuse(w, l)
	case scheduler.Closed:
		http.Error(w, "prescale: the run is over", http.StatusServiceUnavailable)
	}
}

// Sure reports whether an ID in the texts proves that a call is by owner. One from the request
// does. One that came in an answer only does if that answer surely went to the right copy.
func (p *Player) Sure(owner int, texts ...string) bool {
	p.mu.Lock()
	st, copies := p.stubs, p.copies
	p.mu.Unlock()
	if owner == 0 || copies.sent().Owner(texts...) > 0 {
		return owner > 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return !st.guessed[owner]
}

// keyHeaders are the headers in which services take an idempotency key.
var keyHeaders = []string{"Idempotency-Key", "X-Idempotency-Key", "PayPal-Request-Id"}

// idempotencyKey returns the key that makes a repeat of a call safe. Some services, such as
// Square, take it in the body.
func idempotencyKey(h http.Header, body []byte) string {
	for _, name := range keyHeaders {
		if v := h.Get(name); v != "" {
			return v
		}
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil {
		return ""
	}
	for name, raw := range doc {
		var v string
		if plain(name) == "idempotencykey" && json.Unmarshal(raw, &v) == nil {
			return v
		}
	}
	return ""
}

// onlyReads spots a POST that changes nothing. Every GraphQL call is a POST to one address,
// and only a mutation changes something. And a second OAuth token does no harm.
func onlyReads(l live, body []byte) bool {
	var doc struct {
		Query     string
		GrantType string `json:"grant_type"`
	}
	_ = json.Unmarshal(body, &doc)
	if form, err := url.ParseQuery(string(body)); l.method == http.MethodPost && (doc.GrantType != "" || err == nil && form.Get("grant_type") != "") {
		return true
	}
	if l.method != http.MethodPost || !strings.Contains(l.path, "graphql") {
		return false
	}
	query := strings.TrimSpace(doc.Query)
	return strings.HasPrefix(query, "query") && !strings.Contains(query, "mutation") || strings.HasPrefix(query, "{")
}

func respond(w http.ResponseWriter, call *store.Call, copies *Copies, request int) {
	for name, values := range call.Response.Header {
		for _, v := range values {
			if v != redact.Mask {
				w.Header().Add(name, copies.Personalize(v, request))
			}
		}
	}
	w.WriteHeader(call.Response.Status)
	// An error here means the app stopped listening, which is its business.
	_, _ = io.WriteString(w, copies.Personalize(string(call.Response.Body), request))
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
