package httpseam

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/pyjeebz/prescale/internal/redact"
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
