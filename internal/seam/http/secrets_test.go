package httpseam

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/redact"
	"github.com/pyjeebz/prescale/internal/scheduler"
	"github.com/pyjeebz/prescale/internal/store"
)

// Put together at run time, so that secret scanners don't flag this file.
var liveKey = "sk" + "_live_" + strings.Repeat("a1B2", 6)

func TestMaskedCallsMatch(t *testing.T) {
	red := redact.New()
	var calls []store.Call
	for _, c := range [][3]string{
		{"http://api/v1/keys/[REDACTED]/charge", `{"n":1}`, "charge"},
		{"http://api/v1/keys/[REDACTED]/charge", `{"n":1,"pass":"[REDACTED]"}`, "charge with a password"},
		{"http://api/v1/keys/[REDACTED]/refund?sig=[REDACTED]", "", "refund"},
		// An older version left these readable.
		{"http://hooks/services/T00000000/B00000000/oldsecret", `{"text":"a"}`, "hook a"},
		{"http://hooks/services/T00000000/B00000000/oldsecret", `{"text":"b","tokens":["x"]}`, "hook b"},
		{"http://api/checkouts/c3f9a81be2d4/complete", "", "complete"},
		// It also kept nothing of an object under a secret name.
		{"http://dex/orders", `{"token":"[REDACTED]","units":1}`, "order 1"},
		{"http://dex/orders", `{"token":"[REDACTED]","units":2}`, "order 2"},
		{"http://dex/orders", `{"token":{"symbol":"[REDACTED]","decimals":6},"units":3}`, "order 3"},
	} {
		calls = append(calls, store.Call{Exchange: store.Exchange{
			Request:  store.Request{Method: "POST", URL: c[0], Body: store.Body(c[1])},
			Response: store.Response{Body: store.Body(c[2])},
		}})
	}
	s, err := newStubs(red, calls)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range [][3]string{
		{"http://api/v1/keys/" + liveKey + "/charge", `{"n":1,"pass":"p"}`, "charge with a password"},
		{"http://api/v1/keys/" + liveKey + "/charge", `{"n":1}`, "charge"},
		{"http://api/v1/keys/" + liveKey + "/refund?sig=x", "", "refund"},
		{"http://api/v1/keys/%5BREDACTED%5D/refund?sig=%5BREDACTED%5D", "", "refund"}, // the app got the key from a recorded answer
		{"http://hooks/services/T00000000/B00000000/newsecret", `{"text":"b","tokens":["y"]}`, "hook b"},
		{"http://hooks/services/T00000000/B00000000/newsecret", `{"text":"a"}`, "hook a"},
		{"http://api/checkouts/[REDACTED]/complete", "", "complete"},
		{"http://api/checkouts/%5BREDACTED%5D/complete", "", "complete"},
		{"http://api/checkouts/recent/complete", "", "none"}, // not an ID
		{"http://dex/orders", `{"token":{"symbol":"USDC","decimals":6},"units":3}`, "order 3"},
		{"http://dex/orders", `{"token":{"symbol":"USDC","decimals":6},"units":2}`, "order 2"},
		{"http://dex/orders", `{"token":{"symbol":"USDC","decimals":6},"units":1}`, "order 1"},
	} {
		u, err := url.Parse(tt[0])
		if err != nil {
			t.Fatal(err)
		}
		l := describe(red, "POST", u, nil, []byte(tt[1]))
		if strings.Contains(l.path, liveKey) {
			t.Errorf("the key is still in the path %s", l.path) // it would end up in reports
		}
		got := "none"
		if c := s.match("1", l); c != nil {
			got = string(c.Response.Body)
		}
		if got != tt[2] {
			t.Errorf("%s %s: got %q, want %q", tt[0], tt[1], got, tt[2])
		}
	}
}

// From a recording to a replay, with an app that puts a token from the request and one from
// an answer into the addresses of its calls.
func TestTokensInAddresses(t *testing.T) {
	const invite, checkout = "9f8e7d6c5b4a39281706aabb", "c3f9a81be2d4"
	polls := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/checkouts":
			fmt.Fprintf(w, `{"checkout_token":%q}`, checkout)
		case r.URL.Path == "/status":
			polls++
			fmt.Fprintf(w, `{"done":%v}`, polls == 3)
		case r.URL.Path != "/invites/"+invite && r.URL.Path != "/checkouts/"+checkout+"/complete":
			t.Errorf("the service got %s", r.URL)
		}
	}))
	defer api.Close()

	ca := newCA(t)
	var client *http.Client
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Token, Ref string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		call := func(method, path, body string) (answer struct {
			Token string `json:"checkout_token"`
			Done  bool
		}) {
			resp, text := send(t, client, method, api.URL+path, body)
			if resp.StatusCode != 200 {
				fmt.Fprintln(w, text)
			}
			_ = json.Unmarshal([]byte(text), &answer)
			return answer
		}
		call("GET", "/invites/"+in.Token, "")
		c := call("POST", "/checkouts", `{"ref":"`+in.Ref+`"}`)
		tries := 0
		for tries < 5 && !call("GET", "/status?of="+url.QueryEscape(c.Token), "").Done {
			tries++
		}
		call("PUT", "/checkouts/"+url.PathEscape(c.Token)+"/complete", `{"checkout":"`+c.Token+`"}`)
		fmt.Fprint(w, tries)
	}))
	defer app.Close()

	appURL, _ := url.Parse(app.URL)
	rec := NewRecorder(appURL, "", nil)
	rec.Ready()
	p := listen(t, ca, rec.Inbound(), rec.Outbound())
	client = clientVia(t, p, ca)
	send(t, http.DefaultClient, "POST", p.URL()+"/accept", `{"token":"`+invite+`","ref":"r"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	got, err := rec.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := store.Open(t.TempDir(), nil)
	path, _, err := s.SaveFlow(store.Flow{Name: "accept", Trigger: got.Trigger, Calls: got.Calls})
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(path); err != nil || strings.Contains(string(raw), invite) || strings.Contains(string(raw), checkout) {
		t.Errorf("a token reached disk (%v):\n%s", err, raw)
	}
	flow, err := s.LoadFlow("accept")
	if err != nil {
		t.Fatal(err)
	}
	older := flow // it had the tokens in the addresses
	older.Calls = slices.Clone(flow.Calls)
	for i, tokens := range map[int]string{0: invite, 5: checkout} {
		older.Calls[i].Request.URL = strings.Replace(older.Calls[i].Request.URL, redact.Mask, tokens, 1)
	}

	for name, flow := range map[string]store.Flow{"new": flow, "older": older} {
		player, err := NewPlayer(flow, redact.New(), nil)
		if err != nil {
			t.Fatal(err)
		}
		client = clientVia(t, listen(t, ca, nil, player), ca)
		sched := scheduler.New(scheduler.Options{})
		if err := player.Use(sched, nil); err != nil {
			t.Fatal(err)
		}
		reply := ""
		rep, err := sched.Run(ctx, "POST /accept", 1, func(context.Context, int) string {
			_, reply = send(t, http.DefaultClient, "POST", app.URL+"/accept", string(flow.Trigger.Request.Body))
			return "200"
		})
		if err != nil || reply != "2" || rep.Unmatched != 0 {
			t.Errorf("%s recording: the app replied %q, unmatched %d, %v; want 2 more polls", name, reply, rep.Unmatched, err)
		}
	}
}

// A key from the app's environment is masked in every recorded call. Here, a call that doesn't
// have it under a secret name still shows it.
func TestReadableValuesMatchMaskedOnes(t *testing.T) {
	red := redact.New()
	ask := func(recorded [][2]string, live ...string) (got []string) {
		var calls []store.Call
		for _, c := range recorded {
			calls = append(calls, store.Call{Exchange: store.Exchange{Request: store.Request{Method: "GET", URL: "http://api" + c[0]}, Response: store.Response{Body: store.Body(c[1])}}})
		}
		s, err := newStubs(red, calls)
		if err != nil {
			t.Fatal(err)
		}
		for _, address := range live {
			u, err := url.Parse("http://api" + address)
			if err != nil {
				t.Fatal(err)
			}
			l := s.recorded(describe(red, "GET", u, nil, nil))
			if c := s.match("1", l); c != nil {
				got = append(got, string(c.Response.Body))
				s.used("1", l)
			}
		}
		return got
	}
	const key, other = "made-up-0a1b2c", "made-up-3d4e5f"
	for _, tt := range []struct {
		why      string
		recorded [][2]string
		live     []string
		want     string
	}{
		{"polling", [][2]string{{"/jobs?of=[REDACTED]&n=1", "wait"}, {"/jobs?of=[REDACTED]&n=1", "done"}}, []string{"/jobs?of=" + key + "&n=1", "/jobs?of=" + key + "&n=1"}, "wait done"},
		{"polling, in an older recording", [][2]string{{"/jobs?of=" + key, "wait"}, {"/jobs?of=" + key, "done"}}, []string{"/jobs?of=[REDACTED]", "/jobs?of=[REDACTED]"}, "wait done"},
		{"polling, with the key in the path", [][2]string{{"/[REDACTED]/jobs/[REDACTED]", "wait"}, {"/[REDACTED]/jobs/[REDACTED]", "done"}}, []string{"/" + key + "/jobs/" + other, "/" + key + "/jobs/" + other}, "wait done"},
		{"a masked part of the path is an ID", [][2]string{{"/c/[REDACTED]?at=1", "a"}, {"/d/" + key + "?at=1", "b"}}, []string{"/c/" + key + "?at=2", "/d/[REDACTED]?at=2"}, "a b"},
		{"two keys", [][2]string{{"/jobs?of=[REDACTED]", "a"}, {"/jobs?of=[REDACTED]", "b"}}, []string{"/jobs?of=" + key, "/jobs?of=" + other}, "a b"},
		{"the rest differs", [][2]string{{"/jobs?of=[REDACTED]&n=1", "one"}, {"/jobs?of=[REDACTED]&n=2", "two"}, {"/jobs?of=[REDACTED]", "none"}}, []string{"/jobs?of=" + key + "&n=2", "/jobs?of=" + key, "/jobs?of=" + key + "&n=1"}, "two none one"},
	} {
		if got := strings.Join(ask(tt.recorded, tt.live...), " "); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.why, got, tt.want)
		}
	}
	u, _ := url.Parse("http://api/v1/" + key + "?k=" + key)
	if l := describe(red, "GET", u, http.Header{"Authorization": {"Bearer " + key}}, []byte(key)); strings.Contains(l.path+l.content, key) {
		t.Errorf("the call has the key in a header, but it is still readable in %+v", l) // and would be in reports
	}
	for _, tt := range []struct {
		masked, s string
		want      bool
	}{
		{"a", "a", true}, {"a", "ab", false}, {"a=[REDACTED]", "a=x", true}, {"a=[REDACTED]", "b=x", false}, {"a=[REDACTED]", "a=", false},
		{"[REDACTED],b=[REDACTED];", "x,b=y;", true}, {"[REDACTED],b=[REDACTED];", "x,c=y;", false}, {"[REDACTED],b=[REDACTED];", "x,b=y", false}, {"[REDACTED],b=[REDACTED];", "x,b=;", false},
	} {
		if got := fits(tt.masked, tt.s); got != tt.want {
			t.Errorf("fits(%q, %q) = %v", tt.masked, tt.s, got)
		}
	}
}

func TestPackedCallsMatch(t *testing.T) {
	var flow store.Flow
	for _, n := range []string{"1", "2"} {
		flow.Startup = append(flow.Startup, store.Call{Exchange: store.Exchange{
			Request:  store.Request{Method: "POST", URL: "http://api/events", Body: store.Body(`{"n":` + n + `,"token":"[REDACTED]"}`)},
			Response: store.Response{Status: 200, Body: store.Body("answer " + n)},
		}})
	}
	player, err := NewPlayer(flow, redact.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"2", "1"} {
		var packed bytes.Buffer
		z := gzip.NewWriter(&packed)
		_, _ = z.Write([]byte(`{"n":` + n + `,"token":"t"}`))
		z.Close()
		req := httptest.NewRequest("POST", "http://api/events", &packed)
		req.Header.Set("Content-Encoding", "gzip")
		w := httptest.NewRecorder()
		player.ServeHTTP(w, req)
		if got := w.Body.String(); got != "answer "+n {
			t.Errorf("call %s got %q", n, got)
		}
	}
}

func TestRecordedAddresses(t *testing.T) {
	app, _ := url.Parse("http://127.0.0.1:1")
	rec := NewRecorder(app, "", nil)
	rec.Outbound().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://user:hunter2@127.0.0.1:1/x?key=hunter2", nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := rec.Wait(ctx)
	if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "GET http://127.0.0.1:1/x: ") {
		t.Errorf("error = %v", err)
	}
	api := httptest.NewServer(http.HandlerFunc(service))
	defer api.Close()
	rec = NewRecorder(app, "", nil)
	rec.Outbound().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", strings.Replace(api.URL, "//", "//user:hunter2@", 1)+"/x?a=1", nil))
	if got, _ = rec.Wait(ctx); len(got.Startup) != 1 || got.Startup[0].Request.URL != api.URL+"/x?a=1" {
		t.Errorf("recorded %+v", got)
	}
}

func TestUnpacked(t *testing.T) {
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	_, _ = z.Write([]byte("hello"))
	z.Close()
	var bomb bytes.Buffer
	z = gzip.NewWriter(&bomb)
	_, _ = z.Write(make([]byte, maxBody+1))
	z.Close()
	for _, tt := range []struct {
		encoding, in, want string
		ok                 bool
	}{
		{"", "plain", "plain", true},
		{"identity", "plain", "plain", true},
		{"aws-chunked", "5;chunk-signature=x\r\nplain", "5;chunk-signature=x\r\nplain", true},
		{"gzip", packed.String(), "hello", true},
		{"GZIP", packed.String(), "hello", true},
		{"gzip", "", "", true},
		{"gzip", "not gzip", "", false},
		{"gzip", packed.String()[:20], "", false},
		{"gzip", bomb.String(), "", false},
		{"br", "anything", "", false},
	} {
		h := http.Header{}
		if tt.encoding != "" {
			h.Set("Content-Encoding", tt.encoding)
		}
		got, ok := unpacked(h, []byte(tt.in))
		if ok != tt.ok || ok && string(got) != tt.want || !ok && got != nil {
			t.Errorf("%s %.10q: got %.10q, %v", tt.encoding, tt.in, got, ok)
		}
	}
}
