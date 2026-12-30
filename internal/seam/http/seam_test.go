package httpseam

import (
	"cmp"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/redact"
	"github.com/pyjeebz/prescale/internal/scheduler"
	"github.com/pyjeebz/prescale/internal/store"
)

func newCA(t *testing.T) *CA {
	t.Helper()
	ca, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func listen(t *testing.T, ca *CA, in, out http.Handler) *Proxy {
	t.Helper()
	p, err := Listen("127.0.0.1:0", ca, in, out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

// clientVia returns a client that behaves like an app started with Env.
func clientVia(t *testing.T, p *Proxy, ca *CA) *http.Client {
	t.Helper()
	proxyURL, err := url.Parse(p.URL())
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca.PEM()) {
		t.Fatal("the CA certificate can't be read back")
	}
	tr := &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{RootCAs: roots}}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func send(t *testing.T, c *http.Client, method, url, body string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

// service is a pretend outside API.
func service(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Service", "real")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		defer gz.Close()
		fmt.Fprintf(gz, `{"path":%q,"got":%q}`, r.URL.Path, body)
		return
	}
	fmt.Fprintf(w, `{"path":%q,"got":%q}`, r.URL.Path, body)
}

func TestRecordThenPlay(t *testing.T) {
	for _, secure := range []bool{false, true} {
		t.Run(fmt.Sprintf("https=%v", secure), func(t *testing.T) {
			api := httptest.NewUnstartedServer(http.HandlerFunc(service))
			if secure {
				api.StartTLS()
			} else {
				api.Start()
			}
			defer api.Close()

			// The app calls the API twice while handling /checkout, and once at startup.
			ca := newCA(t)
			var appClient *http.Client
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/healthz" {
					return
				}
				for _, path := range []string{"/v1/charges", "/v1/orders"} {
					resp, body := send(t, appClient, "POST", api.URL+path, `{"amount":1}`)
					fmt.Fprintln(w, resp.StatusCode, body)
				}
			}))
			defer app.Close()

			appURL, _ := url.Parse(app.URL)
			rec := NewRecorder(appURL, "/healthz", nil)
			rec.Ready()
			rec.transport.(*http.Transport).TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // the pretend API's own certificate
			p := listen(t, ca, rec.Inbound(), rec.Outbound())
			appClient = clientVia(t, p, ca)

			send(t, appClient, "GET", api.URL+"/config", "")
			send(t, http.DefaultClient, "GET", p.URL()+"/healthz", "")
			_, reply := send(t, http.DefaultClient, "POST", p.URL()+"/checkout", `{"cart":"c1"}`)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			got, err := rec.Wait(ctx)
			if err != nil {
				t.Fatal(err)
			}

			if len(got.Startup) != 1 || len(got.Calls) != 2 || got.Parallel {
				t.Fatalf("caught %d startup calls and %d calls, parallel=%v; want 1, 2 and false", len(got.Startup), len(got.Calls), got.Parallel)
			}
			if tr := got.Trigger; tr.Request.URL != app.URL+"/checkout" || string(tr.Request.Body) != `{"cart":"c1"}` || string(tr.Response.Body) != reply {
				t.Errorf("trigger = %+v", tr)
			}
			if c := got.Calls[1]; c.Seq != 2 || c.Request.URL != api.URL+"/v1/orders" || !strings.Contains(string(c.Response.Body), "/v1/orders") {
				t.Errorf("second call = %+v", c)
			}
			if enc := got.Calls[0].Response.Header.Get("Content-Encoding"); enc != "" {
				t.Errorf("saved a %s body", enc)
			}

			// Now the real API is gone, and the answers must be the same.
			api.Close()
			flow := store.Flow{Name: "checkout", Trigger: got.Trigger, Calls: got.Calls, Startup: got.Startup}
			_, flow, err = store.Open(t.TempDir(), nil).SaveFlow(flow)
			if err != nil {
				t.Fatal(err)
			}
			player, err := NewPlayer(flow, redact.New(), nil)
			if err != nil {
				t.Fatal(err)
			}
			appClient = clientVia(t, listen(t, ca, nil, player), ca)
			if resp, body := send(t, appClient, "GET", api.URL+"/config", ""); resp.Header.Get("X-Service") != "real" || !strings.Contains(body, "/config") {
				t.Errorf("startup call got %d %s", resp.StatusCode, body)
			}
			s := scheduler.New(scheduler.Options{})
			if err := player.Use(s, nil); err != nil {
				t.Fatal(err)
			}
			var replay string
			rep, err := s.Run(ctx, "POST /checkout", 1, func(context.Context, int) string {
				_, replay = send(t, http.DefaultClient, "POST", app.URL+"/checkout", `{"cart":"c1"}`)
				return "200"
			})
			if err != nil || replay != reply || rep.Unmatched != 0 {
				t.Errorf("replayed answer:\n%swant:\n%s(unmatched %d, %v)", replay, reply, rep.Unmatched, err)
			}
		})
	}
}

// One tunnel has to carry many calls. Between two of them the server interrupts a read,
// which once closed the tunnel now and then.
func TestTunnelCarriesManyCalls(t *testing.T) {
	api := httptest.NewTLSServer(http.HandlerFunc(service))
	defer api.Close()
	dead, _ := url.Parse("http://127.0.0.1:1")
	rec := NewRecorder(dead, "", nil)
	rec.hold = 0
	rec.transport.(*http.Transport).TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	ca := newCA(t)
	p := listen(t, ca, nil, rec.Outbound())
	var wg sync.WaitGroup
	for range 8 {
		client := clientVia(t, p, ca)
		wg.Go(func() {
			for i := range 100 {
				resp, err := client.Post(api.URL+"/v1/x", "application/json", strings.NewReader("{}"))
				if err != nil {
					t.Errorf("call %d: %v", i+1, err)
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		})
	}
	wg.Wait()
}

func TestRecorderNoticesParallelCalls(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(service))
	defer api.Close()
	for _, parallel := range []bool{false, true} {
		ca := newCA(t)
		var client *http.Client
		app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			var wg sync.WaitGroup
			for range 2 {
				wg.Go(func() { send(t, client, "GET", api.URL+"/x", "") })
				if !parallel {
					wg.Wait()
				}
			}
			wg.Wait()
		}))
		defer app.Close()
		appURL, _ := url.Parse(app.URL)
		rec := NewRecorder(appURL, "", nil)
		rec.Ready()
		p := listen(t, ca, rec.Inbound(), rec.Outbound())
		client = clientVia(t, p, ca)
		send(t, http.DefaultClient, "GET", p.URL()+"/", "")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if got, err := rec.Wait(ctx); err != nil || len(got.Calls) != 2 || got.Parallel != parallel {
			t.Errorf("parallel=%v: caught %d calls, parallel=%v, %v", parallel, len(got.Calls), got.Parallel, err)
		}
	}
}

// An app can act as soon as it has the start of an answer, and before we see the end.
func TestCallIsOverBeforeItsAnswerIsPassedOn(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "5")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(120 * time.Millisecond) // longer than an answer is held
		_, _ = io.WriteString(w, "hello")
	}))
	defer api.Close()
	ca := newCA(t)
	var client *http.Client
	app := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		for range 2 {
			resp, err := client.Get(api.URL)
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close() // it doesn't care about the body
		}
	}))
	defer app.Close()
	appURL, _ := url.Parse(app.URL)
	rec := NewRecorder(appURL, "", nil)
	rec.Ready()
	p := listen(t, ca, rec.Inbound(), rec.Outbound())
	client = clientVia(t, p, ca)
	send(t, http.DefaultClient, "GET", p.URL()+"/", "")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := rec.Wait(ctx)
	if err != nil || len(got.Calls) != 2 || got.Parallel {
		t.Fatalf("caught %d calls, parallel=%v, %v", len(got.Calls), got.Parallel, err)
	}
	if body := string(got.Calls[0].Response.Body); body != "hello" {
		t.Errorf("recorded the answer %q", body)
	}
}

// Our port is open before the app's. A script may not wait for the message that says so.
func TestEarlyRequestWaitsForTheApp(t *testing.T) {
	addr := freeAddr(t)
	rec := NewRecorder(&url.URL{Scheme: "http", Host: addr}, "", nil)
	p := listen(t, newCA(t), rec.Inbound(), rec.Outbound())
	status := make(chan int)
	go func() {
		resp, err := http.Get(p.URL() + "/early")
		if err != nil {
			status <- 0
			return
		}
		resp.Body.Close()
		status <- resp.StatusCode
	}()
	select {
	case got := <-status:
		t.Fatalf("it was answered with %d before the app was there", got)
	case <-time.After(50 * time.Millisecond):
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	app := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), ReadHeaderTimeout: time.Second}
	go func() { _ = app.Serve(l) }()
	defer app.Close()
	rec.Ready()
	if got := <-status; got != http.StatusOK {
		t.Errorf("the app's answer was %d", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if got, err := rec.Wait(ctx); err != nil || !strings.HasSuffix(got.Trigger.Request.URL, "/early") {
		t.Errorf("recorded %q, %v", got.Trigger.Request.URL, err)
	}
}

func TestPlayerNeverCallsOut(t *testing.T) {
	called := false
	api := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer api.Close()
	player, err := NewPlayer(store.Flow{}, redact.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ca := newCA(t)
	client := clientVia(t, listen(t, ca, nil, player), ca)
	resp, body := send(t, client, "POST", api.URL+"/v1/refunds", "{}")
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "no recording of POST") || called {
		t.Errorf("status %d, called = %v, body %s", resp.StatusCode, called, body)
	}
}

func TestRecorderReportsTrouble(t *testing.T) {
	dead, _ := url.Parse("http://127.0.0.1:1")
	rec := NewRecorder(dead, "", nil)
	rec.Ready()
	p := listen(t, newCA(t), rec.Inbound(), rec.Outbound())
	if resp, _ := send(t, http.DefaultClient, "GET", p.URL()+"/", ""); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status = %d", resp.StatusCode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := rec.Wait(ctx); err == nil || !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Errorf("error = %v, want it to name the address", err)
	}
}

func TestStreamedAnswersArriveAsTheyHappen(t *testing.T) {
	next := make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: 1\n\n")
		w.(http.Flusher).Flush()
		<-next // only continue once the first part got through
		fmt.Fprint(w, "data: 2\n\n")
	}))
	defer api.Close()
	ca := newCA(t)
	app, _ := url.Parse(api.URL)
	rec := NewRecorder(app, "", nil)
	resp, err := clientVia(t, listen(t, ca, rec.Inbound(), rec.Outbound()), ca).Get(api.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first := make([]byte, 9)
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatal(err)
	}
	close(next)
	rest, _ := io.ReadAll(resp.Body)
	if string(first)+string(rest) != "data: 1\n\ndata: 2\n\n" {
		t.Errorf("got %q then %q", first, rest)
	}
}

func TestMatching(t *testing.T) {
	call := func(method, url, body, answer string) store.Call {
		return store.Call{Exchange: store.Exchange{
			Request:  store.Request{Method: method, URL: url, Body: store.Body(body)},
			Response: store.Response{Status: 200, Body: store.Body(answer)},
		}}
	}
	red := redact.New()
	s, err := newStubs(red, []store.Call{
		call("POST", "http://llm/v1/messages", "turn 1", "use a tool"),
		call("POST", "http://llm/v1/messages", "turn 1, turn 2", "final"),
		call("GET", "http://jobs/v1/jobs/7", "", "pending"),
		call("GET", "http://jobs/v1/jobs/7", "", "done"),
		call("GET", "http://api/x?api_key=[REDACTED]", "", "masked"),
	})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(request, method, rawURL, body string) string {
		u, err := url.Parse(rawURL)
		if err != nil {
			t.Fatal(err)
		}
		l := describe(red, method, u, nil, []byte(body))
		c := s.match(request, l)
		if c == nil {
			return "none"
		}
		s.used(request, l)
		return string(c.Response.Body)
	}
	for _, tt := range []struct{ why, request, method, url, body, want string }{
		{"the same conversation", "1", "POST", "http://llm/v1/messages", "turn 1", "use a tool"},
		{"gets the same answer again", "1", "POST", "http://llm/v1/messages", "turn 1", "use a tool"},
		{"and the next one moves on", "1", "POST", "http://llm/v1/messages", "turn 1, turn 2", "final"},
		{"new content gets answers in order", "2", "POST", "http://llm/v1/messages", "9:01 turn 1", "use a tool"},
		{"a repeat of it stays put", "2", "POST", "http://llm/v1/messages", "9:01 turn 1", "use a tool"},
		{"second new content", "2", "POST", "http://llm/v1/messages", "9:02 turn 2", "final"},
		{"polling", "1", "GET", "http://jobs/v1/jobs/7", "", "pending"},
		{"polling again", "1", "GET", "http://jobs/v1/jobs/7", "", "done"},
		{"the last answer repeats", "1", "GET", "http://jobs/v1/jobs/7", "", "done"},
		{"another request starts over", "2", "GET", "http://jobs/v1/jobs/7", "", "pending"},
		{"another ID in the path", "3", "GET", "http://jobs/v1/jobs/812", "", "pending"},
		{"masked secrets still match", "1", "GET", "http://api/x?api_key=real", "", "masked"},
		{"another route", "1", "GET", "http://jobs/v1/users", "", "none"},
		{"another method", "1", "DELETE", "http://jobs/v1/jobs/7", "", "none"},
		{"another host", "1", "GET", "http://other/v1/jobs/7", "", "none"},
	} {
		if got := ask(tt.request, tt.method, tt.url, tt.body); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.why, got, tt.want)
		}
	}
}

// Every try of one call must come out the same, whatever its ID looks like.
func TestShapeOfNewIDs(t *testing.T) {
	red := redact.New()
	ids := []string{"k3j9x0a1bz", "a-b_c-d_e-f_g-h_i-j_k", "ABCDEFGH", "qwertyuiop", "q/8+Zk", "Zm9v/YmFy+g", "a1b2c3d4", "12345678", "0b8f7c52-91c4-4c0e-8f39-4a3b2c1d0e9f", "x"}
	for _, recorded := range []string{"V1StGXR8_Z5jdHi6B-myT", "9f3a1c2e", "lettersonly"} {
		s, at := stubsFor(t, red, `{"amount":1800,"reference":"`+recorded+`","to":"seller"}`, `{"amount":200,"reference":"`+recorded+`","to":"platform"}`)
		want := ""
		for _, id := range ids {
			shapeOf, like := s.settle(at(fmt.Sprintf(`{"amount":1800,"reference":%q,"to":"seller"}`, id)))
			if got := cmp.Or(like, shapeOf); got != s.all[0].shape {
				t.Errorf("%q for %q isn't seen as the recorded call", id, recorded)
			}
			if want = cmp.Or(want, shapeOf+like); shapeOf+like != want {
				t.Errorf("%q for %q has a shape of its own", id, recorded)
			}
		}
	}
	s, at := stubsFor(t, red, `{"amount":1800,"to":"seller","retry":false}`)
	if got, _ := s.settle(at(`{"amount":25,"to":"seller","retry":true}`)); got != s.all[0].shape {
		t.Error("only a number and a flag differ, but it isn't seen as the recorded call")
	}
	for _, other := range []string{`{"amount":1800}`, `{"amount":1800,"to":"seller","retry":false,"refund":true}`} {
		if got, like := s.settle(at(other)); got == s.all[0].shape || like != "" {
			t.Errorf("%s is seen as the recorded call", other)
		}
	}
}

func stubsFor(t *testing.T, red *redact.Redactor, bodies ...string) (*stubs, func(body string) live) {
	t.Helper()
	u, _ := url.Parse("http://bank/v1/charges")
	var calls []store.Call
	for _, b := range bodies {
		calls = append(calls, store.Call{Exchange: store.Exchange{Request: store.Request{Method: "POST", URL: u.String(), Body: store.Body(b)}}})
	}
	s, err := newStubs(red, calls)
	if err != nil {
		t.Fatal(err)
	}
	return s, func(body string) live { return describe(red, "POST", u, nil, []byte(body)) }
}

func TestSamePlace(t *testing.T) {
	for _, tt := range []struct {
		recorded, live string
		want           bool
	}{
		{"/v1/charges", "/v1/charges", true},
		{"/v1/charges/12", "/v1/charges/search", false},
		{"/bucket/9f3a.txt", "/bucket/b17c.txt", true},
		{"/v1/charges", "/v2/charges", false},
		{"/v1/charges/12", "/v1/charges/", false},
		{"/v1/charges/12", "/v1/charges/12/refund", false},
		{"/v1/users", "/v1/orders", false},
	} {
		if got := samePlace(tt.recorded, tt.live); got != tt.want {
			t.Errorf("%s for %s: %v, want %v", tt.live, tt.recorded, got, tt.want)
		}
	}
}

func TestIdempotencyKey(t *testing.T) {
	for _, tt := range []struct{ name, value, body, want string }{
		{"Idempotency-Key", "a", "", "a"},
		{"PayPal-Request-Id", "b", "", "b"},
		{"X-Other", "x", `{"idempotency_key":"c","amount":1}`, "c"},
		{"X-Other", "x", `{"idempotencyKey":"d"}`, "d"},
		{"X-Other", "x", `{"order":{"idempotency_key":"inside"}}`, ""},
		{"X-Other", "x", `[1]`, ""},
	} {
		if got := idempotencyKey(http.Header{http.CanonicalHeaderKey(tt.name): {tt.value}}, []byte(tt.body)); got != tt.want {
			t.Errorf("%s %s: %q, want %q", tt.name, tt.body, got, tt.want)
		}
	}
}

func TestOnlyReads(t *testing.T) {
	for body, want := range map[string]bool{
		`{"query":"query Stock($h: String!) { stock }"}`: true, `{"query":"{ stock }"}`: true,
		`{"query":"mutation Order { orderCreate }"}`: false, `{"query":"query A { a } mutation B { b }"}`: false, `{"id":"persisted"}`: false,
	} {
		if got := onlyReads(live{method: "POST", path: "/api/graphql"}, []byte(body)); got != want {
			t.Errorf("%s: %v, want %v", body, got, want)
		}
	}
	for _, body := range []string{"grant_type=client_credentials&client_id=a", `{"grant_type":"refresh_token"}`} {
		if !onlyReads(live{method: "POST", path: "/oauth/token"}, []byte(body)) {
			t.Errorf("%s asks for a token", body)
		}
	}
	if onlyReads(live{method: "POST", path: "/search"}, []byte(`{"query":"{ x }"}`)) {
		t.Error("not every query is GraphQL")
	}
}

func TestTraceCarriesTheRequest(t *testing.T) {
	h := http.Header{"Traceparent": {TraceParent(42)}}
	if got := requestFromTrace(h); got != 42 {
		t.Errorf("got request %d, want 42", got)
	}
	for _, other := range []string{"", "junk", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"} {
		if got := requestFromTrace(http.Header{"Traceparent": {other}}); got != 0 {
			t.Errorf("%q gave request %d, want 0", other, got)
		}
	}
}

func TestBundleKeepsSystemTrust(t *testing.T) {
	ca := newCA(t)
	path, err := ca.WriteBundle(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(data), string(ca.PEM())) {
		t.Fatalf("bundle doesn't start with our CA: %v", err)
	}
	if strings.Contains(string(data), "PRIVATE KEY") {
		t.Error("the private key was written to disk")
	}
}
