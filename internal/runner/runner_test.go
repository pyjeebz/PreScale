package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/redact"
	"github.com/pyjeebz/prescale/internal/store"
	"github.com/pyjeebz/prescale/internal/testport"
)

// The test binary doubles as the app under test. testApp names its behaviour.
const testApp = "PRESCALE_TEST_APP"

func TestMain(m *testing.M) {
	if mode := os.Getenv(testApp); mode != "" {
		runTestApp(mode)
		return
	}
	tooLong = time.Hour // other tests are about other notes; see TestSaysWhenItCouldNotLook
	os.Exit(m.Run())
}

func runTestApp(mode string) {
	if mode == "starter" {
		server := exec.Command(os.Args[0])
		server.Env = append(os.Environ(), testApp+"="+cmp.Or(os.Getenv("STARTS"), "plain"))
		if os.Getenv("NEXT") == "leave" {
			fmt.Println(server.Start())
			os.Exit(1)
		}
		fmt.Println(server.Run())
		return
	}
	if mode == "late" {
		time.Sleep(400 * time.Millisecond)
	}
	// A transport made by hand ignores the proxy settings.
	past := &http.Client{Transport: &http.Transport{DisableKeepAlives: os.Getenv("NEXT") == "close"}}
	sneak := func() {
		if resp, err := past.Post("http://"+os.Getenv("SNEAK_TO"), "", nil); err == nil {
			resp.Body.Close()
		}
	}
	if mode == "early" {
		_, _ = http.Post("http://api.localhost:"+os.Getenv("PAY_PORT")+"/v1/login", "", nil) // not past the proxy, so it is fine
		sneak()
		switch os.Getenv("NEXT") {
		case "exit":
			os.Exit(1)
		case "hang":
			time.Sleep(time.Hour)
		}
	}
	var received atomic.Int32
	http.HandleFunc("POST /buy", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		n := received.Add(1)
		again := mode == "fluke" && n == 3 && os.Remove(os.Getenv("FLUKE")) == nil // breaks once, and never again
		if again || mode == "fluke" && n == 6 && os.Getenv("ALWAYS_AT_6") != "" {
			_, _ = http.Post("http://api.localhost/v1/sales?key="+os.Getenv("SHOP_KEY"), "application/json", strings.NewReader(string(body)))
		}
		switch {
		case mode == "login" && r.Header.Get("Authorization") != "Bearer letmein":
			w.WriteHeader(http.StatusUnauthorized)
			return
		case mode == "lookup" && !strings.Contains(string(body), `"cart_1"`):
			w.WriteHeader(http.StatusNotFound)
			return
		case mode == "crash":
			// The secret has to go even if the start of its line is too far up to be shown.
			fmt.Printf("{ 'x-api-key': '%shunter2' }\npassword: hunter2\npanic: nil cart for token=hunter2\n", strings.Repeat("x", 3000))
			os.Exit(3)
		case mode == "sneaky" || mode == "early" && os.Getenv("NEXT") == "reuse":
			sneak()
		case mode == "polite": // it finishes its work before it stops
			signal.Ignore(syscall.SIGTERM)
			for range 3 {
				sneak()
			}
		}
		resp, err := http.Post("http://api.localhost/v1/sales?key="+os.Getenv("SHOP_KEY"), "application/json", strings.NewReader(string(body)))
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
	})
	if mode == "database" {
		if _, err := net.Dial("tcp", os.Getenv("SNEAK_TO")); err != nil {
			os.Exit(1)
		}
	}
	http.HandleFunc("POST /order", takeOrder(mode))
	http.HandleFunc("POST /hooks/{key}/pay", payWithSecrets)
	http.HandleFunc("POST /till", till(mode))
	http.HandleFunc("POST /stock", func(http.ResponseWriter, *http.Request) {
		if resp, err := http.Get("http://stock.localhost/v1/stock?sku=mug"); err == nil {
			resp.Body.Close()
		}
	})
	fmt.Fprintln(os.Stderr, http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), nil))
	os.Exit(1)
}

func setup(t *testing.T, mode string, settings func(*config.Config)) (*Runner, store.Flow) {
	t.Helper()
	port := testport.Pick(t)
	t.Setenv(testApp, mode)
	t.Setenv("PORT", fmt.Sprint(port))
	t.Setenv("SHOP_KEY", "plain")

	cfg := config.Default()
	if settings != nil {
		settings(&cfg)
	}
	red := redact.New()
	flow := store.Flow{
		Name: "buy", Target: store.FlowTarget{Command: []string{os.Args[0]}, Port: port},
		Trigger: store.Exchange{
			Request:  store.Request{Method: "POST", URL: "http://127.0.0.1/buy", Header: http.Header{"Authorization": {redact.Mask}}, Body: store.Body(`{"cart_id":"cart_1"}`)},
			Response: store.Response{Status: 200},
		},
		Calls: []store.Call{{Seq: 1, Seam: "http", Exchange: store.Exchange{
			Request:  store.Request{Method: "POST", URL: "http://api.localhost/v1/sales?key=plain", Header: http.Header{"Content-Type": {"application/json"}}, Body: store.Body(`{"cart_id":"cart_1"}`)},
			Response: store.Response{Status: 200, Body: store.Body(`{"id":"sale_1"}`)},
		}}},
	}
	return &Runner{Dir: t.TempDir(), Config: cfg, Redactor: red, Store: store.Open(t.TempDir(), red)}, flow
}

func amplify(t *testing.T, r *Runner, flow store.Flow, most int) (Result, error) {
	t.Helper()
	return r.Amplify(context.Background(), AmplifyOptions{Flow: flow, Most: most})
}

func TestPassAndReset(t *testing.T) {
	r, flow := setup(t, "plain", func(c *config.Config) { c.Target.ResetCmd = "echo x >> resets" })
	res, err := amplify(t, r, flow, 3)
	if err != nil {
		t.Fatal(err)
	}
	if res.Run.Status != store.StatusPass || res.Run.Outcome.Reason != store.ReasonLimitNotReached || res.PassedUpTo != 3 || res.Run.Outcome.PeakInFlight != 3 || res.Path != "" {
		t.Errorf("result = %+v", res)
	}
	// 2 warm-up runs, then 1, 2 and 3 copies. A busy machine can need more.
	if n := resets(t, r); n < 5 {
		t.Errorf("reset ran %d times, want at least 5", n)
	}
}

// resets counts how often "echo x >> resets" ran.
func resets(t *testing.T, r *Runner) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.Dir, "resets"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "x")
}

// "npm run dev" starts the real server and waits for it. If that one stayed, it would
// keep the port, and the next attempt would test an old copy of the app.
func TestStopsWhatTheAppStarted(t *testing.T) {
	r, flow := setup(t, "starter", nil)
	if res, err := amplify(t, r, flow, 2); err != nil || res.Run.Status != store.StatusPass {
		t.Errorf("result = %+v, %v", res.Run.Status, err)
	}
	// It is given a moment to end, as before every new start.
	if err := waitFree(t.Context(), testport.Addr(flow.Target.Port)); err != nil {
		t.Error(err)
	}
}

// A start command that quits must not leave a server behind, or it would take the port.
func TestStopsWhatIsLeftBehind(t *testing.T) {
	r, flow := setup(t, "starter", nil)
	t.Setenv("STARTS", "late")
	t.Setenv("NEXT", "leave")
	if _, err := amplify(t, r, flow, 1); err == nil || !strings.Contains(err.Error(), "stopped before it was ready") {
		t.Fatalf("error = %v", err)
	}
	time.Sleep(800 * time.Millisecond)
	if conn, err := net.Dial("tcp", testport.Addr(flow.Target.Port)); err == nil {
		conn.Close()
		t.Error("what it started is still running")
	}
}

func TestSettingsCommandsKeepTheirQuotes(t *testing.T) {
	r, flow := setup(t, "plain", func(c *config.Config) { c.Target.ResetCmd = `echo x > "with a space"` })
	if _, err := amplify(t, r, flow, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "with a space")); err != nil {
		t.Error(err)
	}
	r.Config.Target.ResetCmd = "no-such-program"
	if _, err := amplify(t, r, flow, 1); err == nil || !strings.Contains(err.Error(), "reset_cmd failed") || !strings.Contains(err.Error(), "no-such-program") {
		t.Errorf("error = %v", err)
	}
}

func TestLogin(t *testing.T) {
	r, flow := setup(t, "login", nil)
	res, err := amplify(t, r, flow, 2)
	if err != nil || res.Run.Status != store.StatusInconclusive || res.Run.Outcome.Reason != store.ReasonEarlyError {
		t.Fatalf("without a login: %+v, %v", res.Run, err)
	}

	r.Config.Target.ReplayHeaders = map[string]string{"authorization": "Bearer ${TEST_LOGIN}"}
	if _, err = amplify(t, r, flow, 2); err == nil || !strings.Contains(err.Error(), "TEST_LOGIN") {
		t.Errorf("unset variable: %v", err)
	}
	t.Setenv("TEST_LOGIN", "letmein")
	if res, err = amplify(t, r, flow, 2); err != nil || res.Run.Status != store.StatusPass {
		t.Errorf("with a login: %+v, %v", res.Run, err)
	}
	r.Config.Target.ReplayHeaders = map[string]string{"authorization": "Bearer letmein"}
	if _, err = amplify(t, r, flow, 2); err == nil || !strings.Contains(err.Error(), "secret written in prescale.yaml") {
		t.Errorf("secret in the settings: %v", err)
	}
}

func TestAppThatLooksIDsUpGetsIdenticalCopies(t *testing.T) {
	r, flow := setup(t, "lookup", nil)
	res, err := amplify(t, r, flow, 4)
	if err != nil || res.Run.Status != store.StatusPass || !res.Run.Config.IdenticalCopies || len(res.Notes) != 1 {
		t.Errorf("result = %+v, %v", res, err)
	}
	r.Config.Amplify.Vary = []string{"cart_id"} // asked for, so don't quietly do otherwise
	if res, err = amplify(t, r, flow, 4); err != nil || res.Run.Outcome.Reason != store.ReasonEarlyError {
		t.Errorf("with vary set: %+v, %v", res.Run.Outcome, err)
	}
}

func TestCrashIsAnEnvironmentError(t *testing.T) {
	r, flow := setup(t, "crash", nil)
	_, err := amplify(t, r, flow, 1)
	var e *Error
	if !errors.As(err, &e) || e.Kind != Environment || !strings.Contains(e.Msg, "nil cart") {
		t.Fatalf("error = %v", err)
	}
	if !strings.Contains(e.Msg, "with 1 copy, seed ") {
		t.Errorf("the message doesn't say what set it off: %s", e.Msg)
	}
	if strings.Contains(e.Msg, "hunter2") {
		t.Errorf("the app's output wasn't masked: %s", e.Msg)
	}
}

func TestBreakingOnceIsNotEnough(t *testing.T) {
	r, flow := setup(t, "fluke", nil)
	file := filepath.Join(t.TempDir(), "fluke")
	t.Setenv("FLUKE", file)
	for always, want := range map[string]struct {
		copies int
		notes  string
	}{"": {4, "broke once"}, "yes": {6, ""}} {
		t.Setenv("ALWAYS_AT_6", always)
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// 1, 2 and then 4, where the third request sets off the fluke.
		res, err := amplify(t, r, flow, 9)
		if err != nil || res.Run.Status != store.StatusFail || res.Run.Config.BreakingConcurrency != want.copies {
			t.Errorf("always %q: %+v, %v", always, res.Run.Config, err)
		}
		if notes := strings.Join(res.Notes, " "); (want.notes == "") != (notes == "") || !strings.Contains(notes, want.notes) {
			t.Errorf("always %q: notes %q", always, res.Notes)
		}
	}
}

func TestNothingToTest(t *testing.T) {
	r, flow := setup(t, "plain", nil)
	flow.Calls = nil
	r.Config.Target.ResetCmd = "echo x > started"
	for _, faults := range []string{"", "timeout", "webhook-dup"} {
		_, err := r.Amplify(context.Background(), AmplifyOptions{Flow: flow, Most: 2, Faults: faults})
		var e *Error
		if !errors.As(err, &e) || e.Kind != Usage || !strings.Contains(e.Msg, "no outside calls") {
			t.Errorf("faults %q: %v", faults, err)
		}
	}
	if _, err := os.Stat(r.Dir + "/started"); err == nil {
		t.Error("it got as far as starting the app")
	}
}

func TestBusyPort(t *testing.T) {
	r, flow := setup(t, "plain", nil)
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", flow.Target.Port))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := amplify(t, r, flow, 1); err == nil || !strings.Contains(err.Error(), "already running on port") {
		t.Errorf("error = %v", err)
	}
}

func TestRecordedSecretInCommand(t *testing.T) {
	r, flow := setup(t, "plain", nil)
	flow.Target.Command = []string{"./app", "--api-key", redact.Mask}
	if _, err := amplify(t, r, flow, 1); err == nil || !strings.Contains(err.Error(), "had a secret in it") {
		t.Errorf("error = %v", err)
	}
	r.Config.Target.StartCmd = os.Args[0]
	if res, err := amplify(t, r, flow, 1); err != nil || res.Run.Status != store.StatusPass {
		t.Errorf("with start_cmd: %+v, %v", res.Run, err)
	}
}

func TestSafeEnv(t *testing.T) {
	live := "sk" + "_live_" + strings.Repeat("a1", 12)
	got := safeEnv([]string{"STRIPE_KEY=" + live, "JWT_SECRET=hunter2", "A=b=c", "EMPTY="})
	want := []string{"STRIPE_KEY=" + "sk" + "_live_" + strings.Repeat("0", 24), "JWT_SECRET=hunter2", "A=b=c", "EMPTY="}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestOnlyLocalDatabases(t *testing.T) {
	for _, tt := range []struct {
		value string
		ok    bool
	}{
		{"postgres://u:p@localhost:5432/db", true},
		{"postgres://u:p@127.0.0.1/db", true},
		{"postgresql://u:p@db:5432/app", true},
		{"redis://10.0.0.5:6379", true},
		{"postgres://u:p@db.example.com/app", false},
		{"mongodb+srv://u:p@cluster0.abc.mongodb.net/x", false},
		{"redis://8.8.8.8:6379", false},
		{"postgresql+asyncpg://u:p@db.example.com/app", false},
		{"jdbc:postgresql://db.example.com/app?user=u:p", false},
		{"postgres://u:p#1/x@db.example.com/app", false},
		{"https://api.example.com", true}, // goes through the proxy
		{"just text", true},
	} {
		err := checkDatabases([]string{"DATABASE_URL=" + tt.value}, "")
		if (err == nil) != tt.ok {
			t.Errorf("%s: error = %v, want ok = %v", tt.value, err, tt.ok)
		}
		if err != nil && strings.Contains(err.Error(), "u:p") {
			t.Errorf("the password is in the message: %v", err)
		}
	}
}

func TestNameFor(t *testing.T) {
	for url, want := range map[string]string{
		"http://x/checkout": "checkout", "http://x/api/v1/orders?id=1": "api-v1-orders", "http://x/": "root",
		"http://x/" + strings.Repeat("a", 80): strings.Repeat("a", 64),
	} {
		if got := nameFor(url); got != want || store.CheckName(got) != nil {
			t.Errorf("nameFor(%s) = %q, want %q", url, got, want)
		}
	}
}

func TestDecide(t *testing.T) {
	pass, fail := level{status: store.StatusPass}, level{status: store.StatusFail}
	slow := level{status: store.StatusInconclusive, reason: store.ReasonMachineTooSlow}
	other := level{status: store.StatusInconclusive, reason: store.ReasonSeamUnmatched}
	busy := func(l level) level { l.report.Starved = true; return l }
	for _, tt := range []struct {
		name    string
		results []level // of each run; there must be exactly as many
		want    store.Status
	}{
		{"pass", []level{pass}, store.StatusPass},
		{"fail", []level{fail}, store.StatusFail},
		{"a failure on a busy machine still happened", []level{busy(fail)}, store.StatusFail},
		{"a pass on a busy machine happens twice", []level{busy(pass), busy(pass)}, store.StatusPass},
		{"a pass that doesn't happen twice", []level{busy(pass), fail}, store.StatusFail},
		{"too slow once", []level{slow, pass}, store.StatusPass},
		{"too slow between two passes", []level{busy(pass), slow, busy(pass)}, store.StatusPass},
		{"always too slow", []level{slow, slow, slow, slow}, store.StatusInconclusive},
		{"inconclusive for another reason", []level{other}, store.StatusInconclusive},
	} {
		runs := 0
		got, err := decide(func() (level, error) {
			if runs++; runs > len(tt.results) {
				return level{}, errors.New("ran too often")
			}
			return tt.results[runs-1], nil
		})
		if err != nil || got.status != tt.want || runs != len(tt.results) {
			t.Errorf("%s: %q after %d runs, %v; want %q after %d", tt.name, got.status, runs, err, tt.want, len(tt.results))
		}
	}
}

// Windows refuses connections when an app's queue is full, and it is free again soon.
func TestRefusedForAMoment(t *testing.T) {
	addr := testport.Addr(testport.Pick(t))
	app := &http.Server{Addr: addr, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), ReadHeaderTimeout: time.Second}
	defer app.Close()
	time.AfterFunc(50*time.Millisecond, func() { _ = app.ListenAndServe() })
	resp, err := sender.Get("http://" + addr)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}
