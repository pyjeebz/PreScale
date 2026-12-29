package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pyjeebz/prescale/internal/store"
)

func runIn(dir string, args ...string) (code int, stdout, stderr string) {
	return runWith("", dir, args...)
}

func runWith(stdin, dir string, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	a := &app{ctx: context.Background(), dir: dir, stdin: strings.NewReader(stdin), stdout: &out, stderr: &errOut}
	code = a.run(args)
	return code, out.String(), errOut.String()
}

func saveFlow(t *testing.T, dir, name string) {
	t.Helper()
	st := store.Open(filepath.Join(dir, store.DefaultDir), nil)
	call := store.Call{Seq: 1, Seam: "http", Exchange: store.Exchange{Request: store.Request{Method: "POST", URL: "http://pay.test/v1/charges"}}}
	_, _, err := st.SaveFlow(store.Flow{Name: name, Trigger: store.Exchange{Request: store.Request{Method: "POST", URL: "http://x/checkout"}}, Calls: []store.Call{call}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestExitCodesAndMessages(t *testing.T) {
	empty, oneFlow, twoFlows, badConfig := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	saveFlow(t, oneFlow, "checkout")
	saveFlow(t, twoFlows, "checkout")
	saveFlow(t, twoFlows, "refund")
	if err := os.WriteFile(filepath.Join(badConfig, "prescale.yaml"), []byte("schema_version: \"1\"\nflwo: x"), 0o600); err != nil {
		t.Fatal(err)
	}

	// PreScale's usual port may be in use on the machine that runs the tests.
	ownPort := t.TempDir()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf("schema_version: \"1\"\nseams: { http_proxy_port: %d }\n", l.Addr().(*net.TCPAddr).Port)
	l.Close()
	if err := os.WriteFile(filepath.Join(ownPort, "prescale.yaml"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		dir  string
		args []string
		code int
		want string // in stdout or stderr
	}{
		{"no arguments", empty, nil, 2, "Usage:"},
		{"help", empty, []string{"help"}, 0, "Exit codes:"},
		{"command help", empty, []string{"amplify", "-h"}, 0, "-faults"},
		{"version", empty, []string{"version"}, 0, version},
		{"version flag", empty, []string{"--version"}, 0, version},
		{"unknown command", empty, []string{"dashboard"}, 2, `unknown command "dashboard"`},
		{"unknown flag", empty, []string{"replay", "--sede", "1"}, 2, "flag provided but not defined"},
		{"stray word", empty, []string{"amplify", "100x"}, 2, `unexpected argument "100x"`},

		{"record without --", empty, []string{"record"}, 2, "no command to run"},
		{"record, nothing after --", empty, []string{"record", "--"}, 2, "no command to run"},
		{"record bad port", empty, []string{"record", "--port", "99999", "--", "./app"}, 2, "port 99999"},
		{"record unsafe name", empty, []string{"record", "--flow", "../x", "--", "./app"}, 2, "isn't valid"},
		{"record can't start the app", ownPort, []string{"record", "--port", "1", "--", "./no-such-app", "--nope"}, 3, "can't start the app"},

		{"amplify without a flow", empty, []string{"amplify"}, 2, "no recorded flows yet"},
		{"amplify bad --at", oneFlow, []string{"amplify", "--at", "0x"}, 2, "isn't between 1x and 1000x"},
		{"amplify bad seed", oneFlow, []string{"amplify", "--seed", "-1"}, 2, "whole number"},
		{"amplify picks the only flow", oneFlow, []string{"amplify", "--at", "100x"}, 2, "doesn't say how to start the app"},
		{"amplify unknown faults", oneFlow, []string{"amplify", "--faults", "gremlins"}, 2, "load-threshold, disconnect, rate-limit, server-error, timeout, webhook-dup"},
		{"amplify asks which flow", twoFlows, []string{"amplify"}, 2, "checkout, refund"},
		{"amplify wrong flow", twoFlows, []string{"amplify", "--flow", "nope"}, 2, `no recorded flow named "nope"`},
		{"amplify bad config", badConfig, []string{"amplify"}, 2, "field flwo not found"},
		{"amplify missing config file", oneFlow, []string{"amplify", "--config", "nope.yaml"}, 2, "nope.yaml"},

		{"replay without a seed", empty, []string{"replay"}, 2, "--seed is required"},
		{"replay unknown seed", empty, []string{"replay", "--seed", "4819"}, 2, "no saved run for seed 4819"},
		{"mcp ends when its input does", empty, []string{"mcp"}, 0, ""},
		{"mcp stray word", empty, []string{"mcp", "serve"}, 2, `unexpected argument "serve"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runIn(tt.dir, tt.args...)
			if code != tt.code || !strings.Contains(stdout+stderr, tt.want) {
				t.Errorf("exit %d, want %d mentioning %q\nstdout: %s\nstderr: %s", code, tt.code, tt.want, stdout, stderr)
			}
		})
	}
}

func TestErrorsAsJSON(t *testing.T) {
	for _, args := range [][]string{
		{"replay", "--seed", "1", "--json"},
		{"replay", "--json", "--bogus"},
		{"dashboard", "--json"},
	} {
		code, stdout, stderr := runIn(t.TempDir(), args...)
		var got struct {
			SchemaVersion string `json:"schema_version"`
			Status        string `json:"status"`
			ExitCode      int    `json:"exit_code"`
			Error         string `json:"error"`
		}
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Errorf("%v: stdout isn't JSON: %v\n%s", args, err, stdout)
			continue
		}
		if got.SchemaVersion != "1" || got.Status != "error" || got.ExitCode != code || code != 2 || got.Error == "" {
			t.Errorf("%v: exit %d, got %+v", args, code, got)
		}
		if stderr != "" {
			t.Errorf("%v: wrote to stderr too: %s", args, stderr)
		}
	}
}

func TestJSONFlagBelongsToWhoeverOwnsIt(t *testing.T) {
	_, stdout, stderr := runIn(t.TempDir(), "record", "--port", "1", "--", "./app", "--json")
	if stdout != "" || !strings.Contains(stderr, "prescale: ") {
		t.Errorf("the app's --json changed our output\nstdout: %s\nstderr: %s", stdout, stderr)
	}
}

func TestReplayListsSavedSeeds(t *testing.T) {
	dir := t.TempDir()
	st := store.Open(filepath.Join(dir, store.DefaultDir), nil)
	run := store.Run{FlowName: "checkout", Seed: 7, Status: store.StatusPass, Outcome: store.Outcome{SeamReached: true}}
	if _, err := st.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runIn(dir, "replay", "--seed", "8"); code != 2 || !strings.Contains(stderr, "saved seeds: 7") {
		t.Errorf("exit %d: %s", code, stderr)
	}
	if code, _, stderr := runIn(dir, "replay", "--seed", "7"); code != 2 || !strings.Contains(stderr, `no recorded flow named "checkout"`) {
		t.Errorf("a seed without its flow should say so; exit %d: %s", code, stderr)
	}
}

func TestInit(t *testing.T) {
	dir := t.TempDir()
	if code, _, stderr := runIn(dir, "init"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	path := filepath.Join(dir, "prescale.yaml")
	if err := os.WriteFile(path, []byte("schema_version: \"1\"\nflow: mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runIn(dir, "init"); code != 2 || !strings.Contains(stderr, "already exists") {
		t.Errorf("second init: exit %d: %s", code, stderr)
	}
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), "flow: mine") {
		t.Error("init overwrote an existing file")
	}
}

// The GitHub Action pipes what a run printed straight into "prescale comment".
func TestCommentReadsWhatARunPrints(t *testing.T) {
	_, result, _ := runIn(t.TempDir(), "amplify", "--json")
	code, md, stderr := runWith(result, t.TempDir(), "comment", "--id", "42")
	if code != exitPass || !strings.HasPrefix(md, "<!-- prescale-comment:42 -->\n## PreScale could not run") {
		t.Errorf("exit %d\n%s%s", code, md, stderr)
	}
	for _, in := range []string{"", "not JSON", "{}"} {
		if code, out, _ := runWith(in, t.TempDir(), "comment"); code != exitUsage || out != "" {
			t.Errorf("%q: exit %d, printed %q", in, code, out)
		}
	}
	if _, usage, _ := runIn(t.TempDir(), "help"); strings.Contains(usage, "prescale comment") {
		t.Error("the usage text lists a command that people don't need")
	}
}
