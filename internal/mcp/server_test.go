package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/config"
	"github.com/pyjeebz/prescale/internal/runner"
	"github.com/pyjeebz/prescale/internal/store"
)

// client talks to a server the way a coding agent's program does.
type client struct {
	t     *testing.T
	in    *io.PipeWriter
	lines chan string
	ended chan error
	dir   string
}

func connect(t *testing.T) *client {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &client{t: t, in: inW, lines: make(chan string, 100), ended: make(chan error, 1), dir: t.TempDir()}
	s := &Server{Version: "test", Open: func() (*runner.Runner, error) {
		cfg, err := config.Load(filepath.Join(c.dir, "prescale.yaml"), true)
		return &runner.Runner{Dir: c.dir, Config: cfg, Store: c.store()}, err
	}}
	go func() {
		err := s.Serve(context.Background(), inR, outW)
		outW.Close()
		c.ended <- err
	}()
	go func() {
		defer close(c.lines)
		for sc := bufio.NewScanner(outR); sc.Scan(); {
			c.lines <- sc.Text()
		}
	}()
	t.Cleanup(func() { inW.Close() })
	return c
}

func (c *client) store() *store.Store { return store.Open(filepath.Join(c.dir, store.DefaultDir), nil) }

func (c *client) send(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, line+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

type reply struct {
	ID     json.RawMessage `json:"id"`
	Result map[string]any  `json:"result"`
	Error  *rpcError       `json:"error"`
}

func (c *client) read() reply {
	c.t.Helper()
	select {
	case line, ok := <-c.lines:
		if !ok {
			c.t.Fatal("the server stopped")
		}
		var r reply
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			c.t.Fatalf("not JSON: %v\n%s", err, line)
		}
		return r
	case <-time.After(10 * time.Second):
		c.t.Fatal("no answer")
	}
	return reply{}
}

func (c *client) ask(line string) reply {
	c.t.Helper()
	c.send(line)
	return c.read()
}

func (c *client) greet() {
	c.t.Helper()
	c.ask(`{"jsonrpc":"2.0","id":"hi","method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	c.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
}

// use calls a tool and returns its text and whether it is an error.
func (c *client) use(tool, args string) (string, bool) {
	c.t.Helper()
	r := c.ask(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args))
	if r.Error != nil {
		c.t.Fatalf("%s: %+v", tool, r.Error)
	}
	content := r.Result["content"].([]any)[0].(map[string]any)["text"].(string)
	if s, ok := r.Result["structuredContent"]; ok {
		var fromText any
		if err := json.Unmarshal([]byte(content), &fromText); err != nil || fmt.Sprint(fromText) != fmt.Sprint(s) {
			c.t.Errorf("%s: the text and the data differ", tool)
		}
	}
	return content, r.Result["isError"].(bool)
}

func TestHandshake(t *testing.T) {
	for asked, want := range map[string]string{"2025-11-25": "2025-11-25", "2025-06-18": "2025-06-18", "2024-11-05": "2025-11-25"} {
		c := connect(t)
		if r := c.ask(`{"jsonrpc":"2.0","id":0,"method":"tools/list"}`); r.Error == nil || r.Error.Code != codeParams {
			t.Errorf("a list before initialize: %+v", r)
		}
		r := c.ask(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + asked + `","capabilities":{}}}`)
		if r.Result["protocolVersion"] != want || string(r.ID) != "1" {
			t.Errorf("asked for %s: %+v", asked, r)
		}
		if r := c.ask(`{"jsonrpc":"2.0","id":2,"method":"ping"}`); r.Error != nil || len(r.Result) != 0 {
			t.Errorf("ping: %+v", r)
		}
		r = c.ask(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
		if _, extra := r.Result["resultType"]; extra || len(r.Result["tools"].([]any)) != 4 {
			t.Errorf("list: %+v", r)
		}
	}
}

func TestWithoutHandshake(t *testing.T) {
	c := connect(t)
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	r := c.ask(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{` + meta + `}}`)
	if r.Result["resultType"] != "complete" || r.Result["ttlMs"] == nil || fmt.Sprint(r.Result["supportedVersions"]) != "[2026-07-28]" {
		t.Errorf("discover: %+v", r)
	}
	r = c.ask(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"prescale_list_flows","arguments":{},` + meta + `}}`)
	if r.Result["resultType"] != "complete" || r.Result["isError"] != false {
		t.Errorf("call: %+v", r)
	}
	r = c.ask(`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2030-01-01"}}}`)
	if r.Error == nil || r.Error.Code != codeBadVersion {
		t.Errorf("unknown version: %+v", r)
	}
	if r := c.ask(`{"jsonrpc":"2.0","id":4,"method":"initialize","params":{` + meta + `}}`); r.Error == nil || r.Error.Code != codeMethod {
		t.Errorf("initialize in the new version: %+v", r)
	}
}

func TestProtocolErrors(t *testing.T) {
	c := connect(t)
	c.greet()
	for line, code := range map[string]int{
		`{"jsonrpc":"2.0","id":1,`:                                                                          codeParse,
		`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`:                                                        codeRequest,
		`{"jsonrpc":"2.0","id":null,"method":"ping"}`:                                                       codeRequest,
		`{"jsonrpc":"2.0","id":{},"method":"ping"}`:                                                         codeRequest,
		`{"id":1,"method":"ping"}`:                                                                          codeRequest,
		`{"jsonrpc":"2.0","id":1,"method":"resources/list"}`:                                                codeMethod,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"rm"}}`:                             codeParams,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"prescale_replay","arguments":[]}}`: codeParams,
	} {
		if r := c.ask(line); r.Error == nil || r.Error.Code != code {
			t.Errorf("%s\n got %+v, want code %d", line, r.Error, code)
		}
	}
	// None of these get an answer, so the next one is for the ping.
	c.send(`{"jsonrpc":"2.0","method":"notifications/unheard-of"}`)
	c.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":99}}`)
	c.send(`{"jsonrpc":"2.0","id":5,"result":{}}`)
	c.send(``)
	if r := c.ask(`{"jsonrpc":"2.0","id":"last","method":"ping"}`); string(r.ID) != `"last"` {
		t.Errorf("got an answer to a notification: %+v", r)
	}
}

func TestSchemasAreUsable(t *testing.T) {
	for _, tool := range tools {
		if tool.InputSchema["type"] != "object" || tool.InputSchema["additionalProperties"] != false || tool.Description == "" || tool.answer == nil {
			t.Errorf("%s: %+v", tool.Name, tool)
		}
		properties := tool.InputSchema["properties"].(map[string]any)
		required, _ := tool.InputSchema["required"].([]string)
		for _, name := range required {
			if properties[name] == nil {
				t.Errorf("%s requires %s, which it doesn't describe", tool.Name, name)
			}
		}
	}
}

func TestBadArgumentsSayWhatToDo(t *testing.T) {
	c := connect(t)
	c.greet()
	for _, tt := range []struct{ tool, args, want string }{
		{"prescale_list_flows", `{"x":1}`, `unknown field "x"`},
		{"prescale_amplify", `{}`, "prescale record --"},
		{"prescale_amplify", `{"flow":"../../etc/passwd"}`, "isn't valid"},
		{"prescale_amplify", `{"at":0}`, "between 1 and 1000"},
		{"prescale_amplify", `{"at":"100x"}`, "at can't be a string"},
		{"prescale_amplify", `{"at":1.5}`, "at can't be a number 1.5"},
		{"prescale_amplify", `{"seed":-1}`, "between 0 and"},
		{"prescale_amplify", `{"max_seconds":0}`, "between 1 and 3600"},
		{"prescale_amplify", `{"copies":5}`, `unknown field "copies"`},
		{"prescale_replay", `{}`, "seed is required"},
		{"prescale_replay", `{"seed":4819}`, "no saved run for seed 4819"},
		{"prescale_inspect_seed", `{"seed":4819}`, "no saved run for seed 4819"},
		{"prescale_inspect_seed", `{"seed":1,"max_events":100000}`, "between 1 and 500"},
	} {
		if got, isError := c.use(tt.tool, tt.args); !isError || !strings.Contains(got, tt.want) {
			t.Errorf("%s %s: error %v, want %q in:\n%s", tt.tool, tt.args, isError, tt.want, got)
		}
	}
	if err := os.WriteFile(filepath.Join(c.dir, "prescale.yaml"), []byte("flwo: x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, isError := c.use("prescale_list_flows", `{}`); !isError || !strings.Contains(got, "flwo") {
		t.Errorf("settings are read again for each call, so this should fail: %s", got)
	}
}

// storm is a saved failure with thousands of events, most of them about other requests.
func storm() store.Run {
	run := store.Run{
		FlowName: "checkout", Seed: 7, Status: store.StatusFail,
		Config:  store.RunConfig{Multiplier: 1000, BreakingConcurrency: 11, FaultProfile: "load-threshold"},
		Outcome: store.Outcome{MinFailingConcurrency: 11, Trigger: "load", SeamReached: true, LimitTripped: true, PeakInFlight: 11},
	}
	add := func(at int64, request, direction, operation, status string) string {
		id := fmt.Sprintf("evt_%d", len(run.Events)+1)
		run.Events = append(run.Events, store.Event{ID: id, Seq: len(run.Events) + 1, VirtualTSMS: at, LogicalRequestID: request, Seam: "http", Direction: direction, Operation: operation, Status: status})
		return id
	}
	var ids []string
	add(0, "req_11", "inbound", "POST /checkout", "502")
	for i := range 300 {
		for r := 1; r <= 10; r++ {
			add(int64(i), fmt.Sprintf("req_%d", r), "outbound", "POST /v1/charges", "ok")
		}
		ids = append(ids, add(int64(i), "req_11", "outbound", "POST /v1/charges", "429"))
	}
	run.Violations = []store.Violation{{
		ID: "viol_01", Type: "retry_amplification", Severity: "error", Seam: "http", Operation: "POST /v1/charges",
		LogicalRequestID: "req_11", EventIDs: ids, Message: "300 calls for 1 request", RecoveryHint: "Wait for Retry-After.",
	}}
	return run
}

func TestInspectIsShort(t *testing.T) {
	c := connect(t)
	c.greet()
	if _, err := c.store().SaveRun(storm()); err != nil {
		t.Fatal(err)
	}
	got, isError := c.use("prescale_inspect_seed", `{"seed":7}`)
	if isError || len(got) > 3000 {
		t.Fatalf("error %v, %d bytes:\n%s", isError, len(got), got)
	}
	for _, want := range []string{`"times":300`, `"last_at_ms":299`, `"events_in_the_whole_run":3301`, "Wait for Retry-After.", `"status":"502"`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in:\n%s", want, got)
		}
	}
	if strings.Contains(got, `"req_1"`) {
		t.Error("tells about a request that broke nothing")
	}

	if got, isError := c.use("prescale_inspect_seed", `{"seed":7,"latest_replay":true}`); !isError || !strings.Contains(got, "prescale_replay first") {
		t.Errorf("without a replay: %s", got)
	}
	// After a fix, follow the request that used to break.
	fixed := storm()
	fixed.Status, fixed.Violations, fixed.Events = store.StatusPass, nil, fixed.Events[:12]
	fixed.Config.BreakingConcurrency, fixed.Outcome.MinFailingConcurrency = 0, 0
	if _, err := c.store().SaveReplay(fixed); err != nil {
		t.Fatal(err)
	}
	got, isError = c.use("prescale_inspect_seed", `{"seed":7,"latest_replay":true}`)
	if isError || !strings.Contains(got, `"status":"pass"`) || strings.Count(got, `"req_11"`) != 2 {
		t.Errorf("replay: %s", got)
	}
}

func TestLongStoriesLoseTheirMiddle(t *testing.T) {
	var all []moment
	for i := range 100 {
		all = append(all, moment{AtMS: int64(i), Times: 2})
	}
	for _, most := range []int{1, 2, 5, 40, 99, 100, 500} {
		got := shorten(all, most)
		shown, left := 0, 0
		for _, e := range got {
			if g, ok := e.(gap); ok {
				left += g.LeftOut
			} else {
				shown++
			}
		}
		if shown != min(most, 100) || left != (100-shown)*2 {
			t.Errorf("most %d: %d shown, %d left out", most, shown, left)
		}
		if got[0].(moment).AtMS != 0 {
			t.Errorf("most %d: the start is missing", most)
		}
	}
}

func TestListShowsWhatIsSaved(t *testing.T) {
	c := connect(t)
	c.greet()
	if got, _ := c.use("prescale_list_flows", `{}`); !strings.Contains(got, `"flows":[]`) || !strings.Contains(got, "prescale record --") {
		t.Errorf("nothing saved: %s", got)
	}
	call := store.Call{Seq: 1, Seam: "http", Exchange: store.Exchange{Request: store.Request{Method: "POST", URL: "https://pay.test/v1/charges"}}}
	if _, _, err := c.store().SaveFlow(store.Flow{Name: "checkout", Trigger: store.Exchange{Request: store.Request{Method: "POST", URL: "http://x/checkout"}}, Calls: []store.Call{call}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store().SaveRun(storm()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.dir, ".prescale", "flows", "damaged.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, isError := c.use("prescale_list_flows", `{}`)
	for _, want := range []string{`"request":"POST http://x/checkout"`, "POST https://pay.test/v1/charges", `"seed":7`, `"violations":["retry_amplification"]`, "webhook-dup", "damaged", "prescale_replay"} {
		if isError || !strings.Contains(got, want) {
			t.Errorf("no %s in:\n%s", want, got)
		}
	}
}

func TestStopsWhenTheClientGoes(t *testing.T) {
	c := connect(t)
	c.greet()
	c.in.Close()
	select {
	case err := <-c.ended:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("still serving after its input closed")
	}

	s := &Server{Open: func() (*runner.Runner, error) { return nil, errors.New("not needed") }}
	err := s.Serve(context.Background(), io.MultiReader(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), blocked{}), broken{})
	if err == nil || !strings.Contains(err.Error(), "can't answer the client") {
		t.Errorf("a closed output: %v", err)
	}
}

func TestOutputIsOneMessagePerLine(t *testing.T) {
	var out bytes.Buffer
	s := &Server{Open: func() (*runner.Runner, error) { return nil, errors.New("two\nlines <b>") }}
	in := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"prescale_list_flows"}}`
	if err := s.Serve(context.Background(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "\n"); n != 2 || !strings.Contains(out.String(), `two\nlines <b>`) {
		t.Errorf("%d lines:\n%s", n, &out)
	}
}

type broken struct{}

func (broken) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type blocked struct{}

func (blocked) Read([]byte) (int, error) { select {} }
