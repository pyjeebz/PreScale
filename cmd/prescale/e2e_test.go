package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/testport"
)

// project is a folder with a private copy of the example shop, so a test can break and
// fix its code.
type project struct {
	t                       *testing.T
	dir                     string
	app, services, prescale string // addresses
	shop                    string // the command that starts it
	original                map[string]string
}

func newProject(t *testing.T) *project {
	t.Helper()
	p := &project{t: t, dir: t.TempDir(), shop: "./shop.exe", original: map[string]string{}}
	port := testport.Pick(t)
	p.app, p.services, p.prescale = testport.Addr(testport.Pick(t)), testport.Addr(testport.Pick(t)), testport.Addr(port)
	settings := fmt.Sprintf("schema_version: \"1\"\ntarget: { base_url: \"http://%s\", healthcheck: /healthz }\nseams: { http_proxy_port: %d }\n", p.app, port)
	p.write("prescale.yaml", settings)
	p.write("src/go.mod", "module shop\n\ngo 1.26\n")
	files, err := filepath.Glob("../../examples/buggy-checkout-agent/*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no example app: %v", err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		name := "src/" + filepath.Base(f)
		p.original[name] = string(data)
		p.write(name, string(data))
	}
	p.build()
	return p
}

func (p *project) write(name, content string) {
	p.t.Helper()
	path := filepath.Join(p.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *project) build() {
	p.t.Helper()
	cmd := exec.Command("go", "build", "-o", "../shop.exe", ".")
	cmd.Dir = filepath.Join(p.dir, "src")
	if out, err := cmd.CombinedOutput(); err != nil {
		p.t.Fatalf("build: %v\n%s", err, out)
	}
}

// edit changes the original source and rebuilds the app. Edits don't add up.
func (p *project) edit(file string, pairs ...string) {
	p.t.Helper()
	for name, src := range p.original {
		p.write(name, src)
	}
	src := p.original[file]
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(src, pairs[i]) {
			p.t.Fatalf("%s has no %q", file, pairs[i])
		}
		src = strings.Replace(src, pairs[i], pairs[i+1], 1)
	}
	p.write(file, src)
	p.build()
}

func (p *project) record(path, body string) {
	p.t.Helper()
	out, errOut := &lockedBuffer{}, &lockedBuffer{}
	a := &app{ctx: context.Background(), dir: p.dir, stdout: out, stderr: errOut}
	code := make(chan int, 1)
	go func() {
		code <- a.run([]string{"record", "--", p.shop, "-addr", p.app, "-fake-addr", p.services})
	}()
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(errOut.String(), "now send"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			p.t.Fatalf("record never got ready:\n%s", errOut)
		}
	}
	resp, err := http.Post("http://"+p.prescale+path, "application/json", strings.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}
	reply, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if c := <-code; c != exitPass || resp.StatusCode != 200 {
		p.t.Fatalf("record exited %d, the app replied %d %s\n%s%s", c, resp.StatusCode, reply, out, errOut)
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// want runs a command with --json and checks the outcome.
func (p *project) want(code int, args ...string) resultJSON {
	p.t.Helper()
	got, stdout, stderr := runIn(p.dir, append(args, "--json")...)
	res := parseResult(p.t, stdout)
	if got != code || res.ExitCode != code {
		p.t.Fatalf("%v: exit %d (JSON says %d), want %d\n%s\n%s", args, got, res.ExitCode, code, stdout, stderr)
	}
	return res
}

func parseResult(t *testing.T, stdout string) resultJSON {
	t.Helper()
	var res resultJSON
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Errorf("stdout isn't JSON: %v\n%s", err, stdout)
	}
	return res
}

func types(r resultJSON) string {
	var out []string
	for _, v := range r.Violations {
		out = append(out, v.Type)
	}
	return strings.Join(out, ",")
}

func TestCheckoutFromRecordingToFix(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	p.record("/checkout", `{"cart_id":"cart_1","email":"ada@example.com","sku":"mug-blue","amount_cents":1800}`)

	// Load: the service allows 10 calls at once, so 11 copies are the first to fail.
	res := p.want(exitFail, "amplify", "--at", "100x", "--seed", "4819")
	if res.Config.BreakingConcurrency != 11 || res.Outcome.MinFailingConcurrency != 11 || res.PassedUpTo != 10 ||
		res.Outcome.Trigger != "load" || types(res) != "retry_amplification" || res.Summary.MaxRetryFactor != 12 {
		t.Errorf("load run = %+v", res)
	}
	if res.ReplayCommand != "prescale replay --seed 4819" {
		t.Errorf("replay command = %q", res.ReplayCommand)
	}
	if raw, err := os.ReadFile(res.TraceRef); err != nil || !strings.Contains(string(raw), `"events": [`) {
		t.Errorf("trace %s: %v", res.TraceRef, err)
	}
	if again := p.want(exitFail, "replay", "--seed", "4819"); types(again) != "retry_amplification" || again.Config.BreakingConcurrency != 11 {
		t.Errorf("replay = %+v", again)
	}

	// Faults: these break with a single copy, and must say so.
	for seed, tt := range map[string]struct{ profile, trigger string }{
		"2": {"webhook-dup", "fault(duplicate_webhook)"},
		"3": {"late-orders", "fault(timeout)"},
	} {
		p.write("faults.yaml", settingsWith(t, p, "faults: { late-orders: [{ type: timeout, match: \"POST /v1/orders\", call: 1 }] }"))
		res := p.want(exitFail, "amplify", "--faults", tt.profile, "--seed", seed, "--config", filepath.Join(p.dir, "faults.yaml"))
		if res.Config.BreakingConcurrency != 1 || res.Outcome.Trigger != tt.trigger || types(res) != "duplicate_side_effect" {
			t.Errorf("%s = %+v", tt.profile, res)
		}
	}

	// A real fix passes.
	const giveUp = "		if !hasStatus(err, http.StatusTooManyRequests) {\n			return out.ID, err\n		}\n"
	p.edit("src/checkout.go", giveUp, giveUp+"		time.Sleep(time.Second)\n", "chargeAttempts = 12", "chargeAttempts = 3")
	if res := p.want(exitPass, "replay", "--seed", "4819"); !res.Outcome.SeamReached || !res.Outcome.LimitTripped {
		t.Errorf("after the fix: %+v", res.Outcome)
	}
	p.edit("src/checkout.go", `"/v1/orders", nil,`, `"/v1/orders", map[string]string{"Idempotency-Key": "order-" + in.CartID},`)
	for _, seed := range []string{"2", "3"} {
		p.want(exitPass, "replay", "--seed", seed)
	}

	// Changes that only dodge the test don't.
	p.edit("src/checkout.go", "/v1/charges", "/v2/charges")
	if res := p.want(exitInconclusive, "replay", "--seed", "4819"); res.Outcome.Reason != "seam_unmatched" {
		t.Errorf("renamed route: %+v", res.Outcome)
	}
	p.edit("src/checkout.go", "	var in checkoutRequest\n", "	if true {\n		w.WriteHeader(401)\n		return\n	}\n	var in checkoutRequest\n")
	if res := p.want(exitInconclusive, "replay", "--seed", "4819"); res.Outcome.Reason != "early_error" {
		t.Errorf("early 401: %+v", res.Outcome)
	}
	// Skipping the order gets past the payment, so only the order's fault is missing.
	p.edit("src/checkout.go", "orderID, err := s.createOrder(r.Context(), in, chargeID)", "orderID, err := \"none\", error(nil)")
	if res := p.want(exitInconclusive, "replay", "--seed", "3"); res.Outcome.Reason != "fault_not_triggered" {
		t.Errorf("skipped order: %+v", res.Outcome)
	}
	p.edit("src/checkout.go", "chargeAttempts = 12", "chargeAttempts = 3", "orderID, err := s.createOrder(r.Context(), in, chargeID)", "orderID, err := \"none\", error(nil)")
	if res := p.want(exitInconclusive, "replay", "--seed", "4819"); !strings.HasPrefix(res.Advice, "11 of 11 requests never made POST /v1/orders, which is in the recording.") || res.Outcome.SeamReached {
		t.Errorf("a fix that also skips the order: %q, %+v", res.Advice, res.Outcome)
	}
}

func settingsWith(t *testing.T, p *project, more string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(p.dir, "prescale.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + more + "\n"
}

func TestAgentLoop(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	p.record("/agent", `{"question":"Is the blue mug in stock?"}`)
	res := p.want(exitFail, "amplify", "--faults", "server-error", "--seed", "5")
	if types(res) != "agent_loop_runaway" || res.Outcome.Trigger != "fault(status_500)" || res.Config.BreakingConcurrency != 1 {
		t.Errorf("got %+v", res)
	}
	p.edit("src/agent.go", "			continue\n", "			return \"Sorry, I can't check stock right now.\", nil\n")
	p.want(exitPass, "replay", "--seed", "5")

	// 20 agents break no rule, but some of their users get an error. Say so.
	res = p.want(exitPass, "amplify", "--at", "20x", "--seed", "6")
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "of 20 requests got an error reply") {
		t.Errorf("notes = %q", res.Notes)
	}
}

func TestHumanOutputSaysWhatToDo(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	p.record("/checkout", `{"cart_id":"cart_1","email":"ada@example.com","sku":"mug-blue","amount_cents":1800}`)
	code, stdout, stderr := runIn(p.dir, "amplify", "--at", "12", "--seed", "9")
	for _, want := range []string{"seed 9", "11 copies", "(http, req_", "fix: After a 429", "prescale replay --seed 9"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("no %q in:\n%s", want, stdout)
		}
	}
	if code != exitFail || !strings.Contains(stderr, "pass") {
		t.Errorf("exit %d, progress:\n%s", code, stderr)
	}
}

// People run PreScale in their project's folder, and leave out the ".exe" on Windows.
func TestFromTheProjectsFolder(t *testing.T) {
	p := newProject(t)
	t.Chdir(p.dir)
	p.dir, p.shop = ".", "./shop.exe"
	if runtime.GOOS == "windows" {
		p.shop = "./shop"
	}
	p.record("/checkout", `{"cart_id":"cart_1","sku":"mug-blue","amount_cents":1800}`)
	p.want(exitFail, "amplify", "--faults", "webhook-dup", "--seed", "7")
}
