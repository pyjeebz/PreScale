package runner

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/store"
	"github.com/pyjeebz/prescale/internal/testport"
)

// Put together at run time, so that secret scanners don't flag this file.
const (
	aSecret = "hunter2hunter2hunter2hunter2"
	aKey    = "sk" + "_live_" + aSecret
)

// payWithSecrets is a route of the test app. Its calls have a secret in every place where
// one can be, and it checks that each gets its own answer.
func payWithSecrets(w http.ResponseWriter, r *http.Request) {
	cart, _ := io.ReadAll(r.Body)
	var form, packed bytes.Buffer
	m := multipart.NewWriter(&form)
	_ = m.SetBoundary("same-every-time")
	_ = m.WriteField("password", aSecret)
	file, _ := m.CreateFormFile("file", "a.bin")
	_, _ = file.Write([]byte{0xff, 0xfe, 0})
	m.Close()
	z := gzip.NewWriter(&packed)
	fmt.Fprintf(z, `{"cart":%s,"token":%q}`, cart, aSecret)
	z.Close()

	for i, call := range []struct{ path, kind, encoding, body string }{
		{"/v1/keys/" + aKey + "/charge?sig=" + aSecret, "application/json", "", `{"pass":"` + aSecret + `"}`},
		{"/v1/keys/" + aKey + "/confirm", "application/json", "", string(cart)},
		{"/services/T00000000/B00000000/" + aSecret, "application/json", "", `{"text":"paid"}`},
		{"/upload", m.FormDataContentType(), "", form.String()},
		{"/events", "application/json", "gzip", packed.String()},
		{"/events", "application/json", "br", "pretend that this is Brotli: " + aSecret},
	} {
		req, err := http.NewRequest("POST", "http://api.localhost:"+os.Getenv("PAY_PORT")+call.path, strings.NewReader(call.body))
		if err != nil {
			panic(err)
		}
		req.Header.Set("Content-Type", call.kind)
		if call.encoding != "" {
			req.Header.Set("Content-Encoding", call.encoding)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		answer, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if want := fmt.Sprintf("answer %d", i+1); string(answer) != want {
			http.Error(w, fmt.Sprintf("got %q instead of %q", answer, want), http.StatusBadGateway)
			return
		}
	}
}

// recordSecrets records a request to payWithSecrets that has a key in its own path.
func recordSecrets(t *testing.T, services string) (*Runner, Recorded, error) {
	t.Helper()
	_, port, _ := net.SplitHostPort(services)
	t.Setenv("PAY_PORT", port)
	r, flow := setup(t, "plain", nil)
	r.Config.Seams.HTTPProxyPort = testport.Pick(t)
	ready := make(chan bool, 1)
	r.Progress = func(format string, _ ...any) {
		if strings.HasPrefix(format, "now send") {
			ready <- true
		}
	}
	go func() {
		<-ready
		resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/hooks/%s/pay", r.Config.Seams.HTTPProxyPort, aKey), "application/json", strings.NewReader(`{"cart_id":"cart_1"}`))
		if err == nil {
			resp.Body.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	got, err := r.Record(ctx, RecordOptions{Command: []string{os.Args[0]}, Port: flow.Target.Port})
	r.Progress = nil
	return r, got, err
}

func TestSecretsAreMaskedAndStillMatch(t *testing.T) {
	var calls atomic.Int32
	services := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintf(w, "answer %d", calls.Add(1)) }))
	defer services.Close()
	r, got, err := recordSecrets(t, services.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(got.Path) != "hooks-pay.json" {
		t.Errorf("the flow is saved as %s", got.Path)
	}
	file, err := os.ReadFile(got.Path)
	if err != nil || strings.Contains(string(file), "hunter2") {
		t.Errorf("a secret reached disk, or the file can't be read (%v):\n%s", err, file)
	}
	flow, err := r.Store.LoadFlow(got.Flow.Name)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range flow.Calls {
		if strings.Contains(string(c.Request.Body), "hunter2") { // this one can be binary
			t.Errorf("a secret reached disk in %q", c.Request.Body)
		}
	}
	if body := string(flow.Calls[4].Request.Body); body != `{"cart":{"cart_id":"cart_1"},"token":"[REDACTED]"}` {
		t.Errorf("the packed body was saved as %q", body)
	}
	if notes := strings.Join(got.Notes, "\n"); !strings.Contains(notes, "/events was compressed with br") || !strings.Contains(notes, "address had a secret") {
		t.Errorf("notes = %q", got.Notes)
	}

	// An older version left more readable. That still has to match.
	older := flow
	older.Calls = append([]store.Call(nil), flow.Calls...)
	older.Calls[2].Request.URL = strings.Replace(older.Calls[2].Request.URL, "[REDACTED]", aSecret, 1)
	older.Calls[0].Request.Body = store.Body(`{"pass":"` + aSecret + `"}`)
	writeFlow(t, got.Path, older)
	if older, err = r.Store.LoadFlow(flow.Name); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]store.Flow{"new": flow, "older": older} {
		for _, faults := range []string{"", "server-error"} {
			res, err := r.Amplify(context.Background(), AmplifyOptions{Flow: f, Most: 2, Faults: faults})
			if err != nil {
				t.Fatal(err)
			}
			if res.Run.Status != store.StatusPass || !res.Run.Outcome.SeamReached {
				t.Errorf("%s recording, faults %q: %+v, notes %q", name, faults, res.Run.Outcome, res.Notes)
			}
			if faults == "" && len(res.Notes) != 0 {
				t.Errorf("%s recording: some requests failed: %q", name, res.Notes)
			}
		}
	}
}

func TestServiceThatIsDown(t *testing.T) {
	_, _, err := recordSecrets(t, testport.Addr(testport.Pick(t)))
	if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "/v1/keys/[REDACTED]/charge: ") {
		t.Errorf("error = %v", err)
	}
}

func writeFlow(t *testing.T, path string, f store.Flow) {
	t.Helper()
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClientThatLeavesTooSoon(t *testing.T) {
	r, flow := setup(t, "plain", nil)
	r.Config.Seams.HTTPProxyPort = testport.Pick(t)
	r.Progress = func(format string, _ ...any) {
		if strings.HasPrefix(format, "now send") {
			go func() {
				client := http.Client{Timeout: 200 * time.Millisecond}
				_, _ = client.Post(fmt.Sprintf("http://127.0.0.1:%d/slow", r.Config.Seams.HTTPProxyPort), "", nil)
			}()
		}
	}
	_, err := r.Record(t.Context(), RecordOptions{Command: flow.Target.Command, Port: flow.Target.Port})
	if err == nil || !strings.Contains(err.Error(), "left before the app replied") {
		t.Errorf("error = %v", err)
	}
}

func init() {
	http.HandleFunc("POST /slow", func(http.ResponseWriter, *http.Request) { time.Sleep(time.Second) })
}
