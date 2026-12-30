package httpseam

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pyjeebz/prescale/internal/seam/llm"
	"github.com/pyjeebz/prescale/internal/store"
)

// Recorder passes traffic through and keeps one request to the app, with the calls
// the app makes because of it.
type Recorder struct {
	app         *url.URL
	healthcheck string
	llmHosts    []string
	linger      time.Duration
	// hold is the least time an outside call takes while recording. Without it, a quick
	// local service could answer the first of two parallel calls before the second one
	// arrives, and they would look like one after the other.
	hold      time.Duration
	transport http.RoundTripper

	up    chan struct{} // closed when the app takes requests; see Ready
	ready sync.Once

	mu      sync.Mutex
	began   time.Time // when the recorded request arrived
	ended   bool      // it has been answered
	open    int       // outside calls in progress
	last    time.Time // the last time anything happened
	err     error
	changed chan struct{}
	rec     Recording
}

// Recording is what a Recorder caught.
type Recording struct {
	Trigger store.Exchange
	Calls   []store.Call
	Startup []store.Call // calls made before the request arrived
	// Parallel is true when the app made a call while another was in progress.
	Parallel bool
}

// NewRecorder records traffic for the app at the given address. Requests to
// healthcheck are passed on but not recorded.
func NewRecorder(app *url.URL, healthcheck string, llmHosts []string) *Recorder {
	t := http.DefaultTransport.(*http.Transport).Clone()
	var d net.Dialer
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		// Names under .localhost always mean this machine, but not every DNS says so.
		if host, port, err := net.SplitHostPort(addr); err == nil && strings.HasSuffix(host, ".localhost") {
			addr = net.JoinHostPort("127.0.0.1", port)
		}
		return d.DialContext(ctx, network, addr)
	}
	return &Recorder{
		app: app, healthcheck: healthcheck, llmHosts: llmHosts,
		linger: 300 * time.Millisecond, hold: 50 * time.Millisecond, transport: t, up: make(chan struct{}), changed: make(chan struct{}, 1),
	}
}

// Wait returns the recording once the first request has been answered and the app has
// gone quiet.
func (r *Recorder) Wait(ctx context.Context) (Recording, error) {
	for {
		r.mu.Lock()
		rec, err := r.rec, r.err
		idle := r.ended && r.open == 0
		left := r.linger - time.Since(r.last)
		r.mu.Unlock()
		if err != nil {
			return rec, err
		}
		if idle && left <= 0 {
			return rec, nil
		}
		if !idle {
			left = time.Hour // changed will wake us
		}
		select {
		case <-ctx.Done():
			return rec, ctx.Err()
		case <-r.changed:
		case <-time.After(left):
		}
	}
}

// update changes the recorder's state and wakes Wait.
func (r *Recorder) update(f func()) {
	r.mu.Lock()
	f()
	r.last = time.Now()
	r.mu.Unlock()
	select {
	case r.changed <- struct{}{}:
	default:
	}
}

// Ready says that the app takes requests now.
func (r *Recorder) Ready() { r.ready.Do(func() { close(r.up) }) }

// Inbound handles requests meant for the app. It records the first one. Our port is open
// before the app's, so a request that comes too early is held until the app is ready.
func (r *Recorder) Inbound() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		select {
		case <-r.up:
		case <-req.Context().Done():
			return
		}
		record := false
		if r.healthcheck == "" || req.URL.Path != r.healthcheck {
			r.update(func() {
				if r.began.IsZero() {
					r.began, record = time.Now(), true
				}
			})
		}
		target := *req.URL
		target.Scheme, target.Host = r.app.Scheme, r.app.Host
		r.forward(w, req, &target, record, func(ex store.Exchange) {
			r.update(func() { r.rec.Trigger, r.ended = ex, true })
		})
	})
}

// Outbound handles calls the app makes.
func (r *Recorder) Outbound() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		call := store.Call{Seam: "http"}
		if _, ok := llm.Detect(req.URL.Host, req.URL.Path, r.llmHosts); ok {
			call.Seam = "llm"
		}
		done := r.note(call)
		began := time.Now()
		w = &heldWriter{ResponseWriter: w, until: began.Add(r.hold)}
		r.forward(w, req, req.URL, true, func(ex store.Exchange) {
			// Held or not, the call is only over for the app once it has its answer.
			time.Sleep(time.Until(began.Add(r.hold)))
			done(func(c *store.Call) { c.Exchange = ex })
		})
	})
}

// note takes a place in the list for a call that begins now, so calls are listed in the
// order they began. The returned function fills it in when the call is over.
func (r *Recorder) note(call store.Call) (done func(fill func(*store.Call))) {
	var list *[]store.Call
	var i int
	r.update(func() {
		list = &r.rec.Calls
		if r.began.IsZero() {
			list = &r.rec.Startup
		} else {
			call.OffsetMS = time.Since(r.began).Milliseconds()
			r.rec.Parallel = r.rec.Parallel || r.open > 0
		}
		i = len(*list)
		call.Seq = i + 1
		*list = append(*list, call)
		r.open++
	})
	return func(fill func(*store.Call)) {
		r.update(func() { fill(&(*list)[i]); r.open-- })
	}
}

// NoteStatement is note for a database statement. It returns nil while the app is
// starting: a replay uses the real database, so nothing needs to be kept from that.
func (r *Recorder) NoteStatement(seam string) (done func(fill func(*store.Call))) {
	r.mu.Lock()
	starting := r.began.IsZero()
	r.mu.Unlock()
	if starting {
		return nil
	}
	return r.note(store.Call{Seam: seam})
}

// forward sends req to target and streams the answer back. When record is true it
// calls done with a copy of both, once the answer is complete.
func (r *Recorder) forward(w http.ResponseWriter, req *http.Request, target *url.URL, record bool, done func(store.Exchange)) {
	began := time.Now()
	address := *target
	address.User = nil // a password with a mask in it makes an address that can't be read again
	ex := store.Exchange{Request: store.Request{
		Method: req.Method, URL: address.String(),
		Header: cleanHeader(req.Header, "Accept-Encoding", "Content-Length"),
	}}
	address.RawQuery = "" // errors don't need it, and it often has a key in it
	fail := func(err error) {
		if record {
			r.update(func() { r.err = errors.Join(r.err, fmt.Errorf("%s %s: %w", req.Method, &address, err)) })
		}
		http.Error(w, "prescale: "+err.Error(), http.StatusBadGateway)
	}
	body, err := readBody(req.Body)
	if err != nil {
		fail(err)
		return
	}
	var ok bool
	if ex.Request.Body, ok = unpacked(req.Header, body); ok {
		ex.Request.Header.Del("Content-Encoding")
	}
	finish := func(answer []byte) {
		ex.DurationMS = time.Since(began).Milliseconds()
		if ex.Response.Body, ok = unpacked(ex.Response.Header, answer); ok {
			ex.Response.Header.Del("Content-Encoding")
		}
		done(ex)
	}
	req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))

	(&httputil.ReverseProxy{
		Transport:     r.transport,
		FlushInterval: -1, // pass streamed answers on as they arrive
		ErrorLog:      quiet,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL = target
			p.Out.Host = target.Host
			// The transport then asks for gzip itself and unpacks it, so what is
			// recorded can be read and searched for secrets.
			p.Out.Header.Del("Accept-Encoding")
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode == http.StatusSwitchingProtocols {
				return errors.New("WebSockets aren't supported yet")
			}
			if !record {
				return nil
			}
			ex.Response = store.Response{Status: resp.StatusCode, Header: cleanHeader(resp.Header, "Content-Length")}
			// An app can act as soon as it has the start of an answer. That must not look like two
			// calls at the same time, so take all of it first, unless it is being streamed.
			if resp.ContentLength >= 0 {
				b, err := readBody(resp.Body)
				resp.Body.Close()
				if err != nil {
					return err
				}
				resp.Body = io.NopCloser(bytes.NewReader(b))
				finish(b)
				return nil
			}
			resp.Body = &tee{ReadCloser: resp.Body, done: func(b []byte, err error) {
				if err != nil {
					r.update(func() { r.err = errors.Join(r.err, fmt.Errorf("%s %s: %w", req.Method, &address, err)) })
				}
				finish(b)
			}}
			return nil
		},
		ErrorHandler: func(_ http.ResponseWriter, _ *http.Request, err error) { fail(err) },
	}).ServeHTTP(w, req)
}

// heldWriter doesn't start the answer before a given time.
type heldWriter struct {
	http.ResponseWriter
	until time.Time
}

func (h *heldWriter) WriteHeader(code int) {
	time.Sleep(time.Until(h.until))
	h.ResponseWriter.WriteHeader(code)
}

// Unwrap lets the server's Flush be found.
func (h *heldWriter) Unwrap() http.ResponseWriter { return h.ResponseWriter }

// tee keeps a copy of a body as it is read, and reports it once at the end.
type tee struct {
	io.ReadCloser
	copy []byte
	done func([]byte, error)
	once sync.Once
}

func (t *tee) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	if len(t.copy) <= maxBody {
		t.copy = append(t.copy, p[:n]...)
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			t.finish(nil)
		} else {
			t.finish(err)
		}
	}
	return n, err
}

func (t *tee) Close() error {
	t.finish(nil)
	return t.ReadCloser.Close()
}

func (t *tee) finish(err error) {
	t.once.Do(func() {
		if len(t.copy) > maxBody {
			t.copy, err = nil, errTooBig
		}
		t.done(slices.Clip(t.copy), err)
	})
}
