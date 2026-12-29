package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/mcp"
	"github.com/pyjeebz/prescale/internal/runner"
)

// agent is a coding agent connected to "prescale mcp" for a project.
type agent struct {
	t     *testing.T
	p     *project
	in    *io.PipeWriter
	lines chan string
	ended chan error
}

func (p *project) connect() *agent {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	g := &agent{t: p.t, p: p, in: inW, lines: make(chan string, 1000), ended: make(chan error, 1)}
	a := &app{ctx: context.Background(), dir: p.dir, stdout: outW, stderr: &lockedBuffer{}}
	s := &mcp.Server{Version: version, Open: func() (*runner.Runner, error) { return a.runner("") }}
	go func() {
		g.ended <- s.Serve(context.Background(), inR, outW)
		outW.Close()
	}()
	go func() {
		defer close(g.lines)
		r := bufio.NewReader(outR)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			g.lines <- line
		}
	}()
	p.t.Cleanup(func() { inW.Close() })
	g.send(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
	g.answer("0")
	return g
}

func (g *agent) send(line string) {
	g.t.Helper()
	if _, err := io.WriteString(g.in, line+"\n"); err != nil {
		g.t.Fatal(err)
	}
}

func (g *agent) call(id int, tool, args string) {
	g.t.Helper()
	g.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s,"_meta":{"progressToken":"p%d"}}}`, id, tool, args, id))
}

// next returns the next message, whatever it is.
func (g *agent) next() string {
	g.t.Helper()
	select {
	case line, ok := <-g.lines:
		if !ok {
			g.t.Fatal("the server stopped")
		}
		return line
	case <-time.After(60 * time.Second):
		g.t.Fatal("no message for a minute")
	}
	return ""
}

// answer skips progress messages until the answer with this ID.
func (g *agent) answer(id string) (text string, isError bool, progress int) {
	g.t.Helper()
	for {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result struct {
				Content []struct{ Text string }
				IsError bool
			} `json:"result"`
		}
		line := g.next()
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			g.t.Fatalf("%v: %s", err, line)
		}
		if m.Method == "notifications/progress" {
			progress++
			continue
		}
		if string(m.ID) != id {
			g.t.Fatalf("want the answer to %s, got %s", id, line)
		}
		if len(m.Result.Content) > 0 {
			text = m.Result.Content[0].Text
		}
		return text, m.Result.IsError, progress
	}
}

func (g *agent) want(id int, tool, args string, isError bool, parts ...string) {
	g.t.Helper()
	g.call(id, tool, args)
	text, bad, _ := g.answer(fmt.Sprint(id))
	for _, part := range parts {
		if bad != isError || !strings.Contains(text, part) {
			g.t.Fatalf("%s %s: error %v, want %q in:\n%s", tool, args, bad, part, text)
		}
	}
}

// appIsGone checks that nothing listens on the app's port any more.
func (g *agent) appIsGone() {
	g.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		conn, err := net.Dial("tcp", g.p.app)
		if err != nil {
			return
		}
		conn.Close()
		if time.Now().After(deadline) {
			g.t.Fatal("the app is still running")
		}
	}
}

func (g *agent) waitForApp() {
	g.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if conn, err := net.Dial("tcp", g.p.app); err == nil {
			conn.Close()
			return
		}
		if time.Now().After(deadline) {
			g.t.Fatal("the app never started")
		}
	}
}

// waitForRun returns once a run has started, which its first progress message shows.
func (g *agent) waitForRun() {
	g.t.Helper()
	if line := g.next(); !strings.Contains(line, "notifications/progress") {
		g.t.Fatalf("want progress, got %s", line)
	}
}

func TestAgentFindsAndFixesTheBug(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	p.record("/checkout", `{"cart_id":"cart_1","sku":"mug-blue","amount_cents":1800}`)
	g := p.connect()

	g.want(1, "prescale_list_flows", `{}`, false, `"name":"checkout"`, "/v1/charges")
	g.want(2, "prescale_amplify", `{"at":20,"seed":4819}`, false, `"verdict":"FAIL: it breaks with 11 copies at once.`, `"breaking_concurrency":11`, "retry_amplification")
	g.want(3, "prescale_inspect_seed", `{"seed":4819}`, false, "After a 429, wait", `"status":"429"`, `"times":`)
	g.want(4, "prescale_replay", `{"seed":4819}`, false, `"verdict":"FAIL: it still breaks`)

	p.edit("src/checkout.go", "chargeAttempts = 12", "chargeAttempts = 3")
	g.want(5, "prescale_replay", `{"seed":4819}`, false, `"verdict":"PASS: seed 4819 no longer breaks.`)
	g.want(6, "prescale_inspect_seed", `{"seed":4819,"latest_replay":true}`, false, `"status":"pass"`)

	p.edit("src/checkout.go", "/v1/charges", "/v2/charges")
	g.want(7, "prescale_replay", `{"seed":4819}`, false, `"verdict":"INCONCLUSIVE: nothing was proved. This is not a pass`, "seam_unmatched")
}

func TestAgentCanStopARun(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	p.record("/checkout", `{"cart_id":"cart_1","sku":"mug-blue","amount_cents":1800}`)
	// A pause before each level makes a run take seconds, on any machine.
	pause := "sleep 0.3"
	if runtime.GOOS == "windows" {
		pause = "ping -n 2 127.0.0.1" // it has no sleep; this takes a second
	}
	p.write("prescale.yaml", strings.Replace(settingsWith(t, p, ""), "healthcheck: /healthz", "healthcheck: /healthz, reset_cmd: "+pause, 1))
	g := p.connect()

	// Other requests are answered during a run, but a second run isn't started.
	g.call(1, "prescale_amplify", `{"at":100}`)
	g.waitForRun()
	g.want(2, "prescale_replay", `{"seed":1}`, true, "another run is still going")
	g.want(3, "prescale_list_flows", `{}`, false, `"checkout"`)

	g.waitForApp()

	// After a cancellation there is no answer, and the app is gone.
	g.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	g.appIsGone()
	for id := 4; ; id++ { // the run may need a moment to end
		g.call(id, "prescale_amplify", `{"at":100,"max_seconds":1}`)
		text, isError, _ := g.answer(fmt.Sprint(id))
		if strings.Contains(text, "another run") {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if !isError || !strings.Contains(text, "no result after 1 seconds") {
			t.Fatalf("a run over its time limit: %v %s", isError, text)
		}
		break
	}
	g.appIsGone()

	// The same when the agent's program goes away.
	g.call(100, "prescale_amplify", `{"at":100}`)
	g.waitForRun()
	g.waitForApp()
	g.in.Close()
	select {
	case err := <-g.ended:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still serving after its input closed")
	}
	g.appIsGone()
}
