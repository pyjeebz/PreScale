//go:build !windows

// Package action holds the scripts of the GitHub Action. The tests run them, and the
// installer they use, against a pretend GitHub.
package action

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var root, prescale string

func TestMain(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "prescale-action")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		if root, err = filepath.Abs(".."); err != nil {
			panic(err)
		}
		prescale = filepath.Join(dir, "prescale")
		if out, err := exec.Command("go", "build", "-o", prescale, "../cmd/prescale").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "building prescale: %v\n%s", err, out)
			return 1
		}
		return m.Run()
	}())
}

// job is the part of a GitHub job that the scripts can see.
type job struct {
	t   *testing.T
	dir string
	env []string
}

func newJob(t *testing.T) *job {
	j := &job{t: t, dir: t.TempDir()}
	j.write("summary", "", 0o600)
	j.write("output", "", 0o600)
	j.set("PATH", j.path("bin")+":"+os.Getenv("PATH"))
	j.set("HOME", j.dir)
	j.set("RUNNER_TEMP", j.path("temp"))
	j.set("GITHUB_ACTION_PATH", root)
	j.set("GITHUB_STEP_SUMMARY", j.path("summary"))
	j.set("GITHUB_OUTPUT", j.path("output"))
	j.set("GITHUB_WORKFLOW", "checks")
	j.set("GITHUB_JOB", "prescale")
	j.set("GITHUB_REPOSITORY", "ada/shop")
	j.set("MATRIX", "null")
	j.set("PRESCALE_ARGS", "amplify --at 50x --seed 1")
	j.set("PRESCALE_FOLDER", ".")
	return j
}

func (j *job) path(name string) string { return filepath.Join(j.dir, name) }

func (j *job) set(name, value string) { j.env = append(j.env, name+"="+value) }

func (j *job) write(name, content string, mode os.FileMode) {
	j.t.Helper()
	if err := os.MkdirAll(filepath.Dir(j.path(name)), 0o700); err != nil {
		j.t.Fatal(err)
	}
	if err := os.WriteFile(j.path(name), []byte(content), mode); err != nil {
		j.t.Fatal(err)
	}
}

func (j *job) read(name string) string {
	j.t.Helper()
	b, err := os.ReadFile(j.path(name))
	if err != nil {
		j.t.Fatal(err)
	}
	return string(b)
}

// run starts a script and returns its exit code and what it printed.
func (j *job) run(script string) (int, string) {
	j.t.Helper()
	cmd := exec.Command(filepath.Join(root, script))
	cmd.Dir, cmd.Env = j.dir, j.env
	return finish(j.t, cmd)
}

func finish(t *testing.T, cmd *exec.Cmd) (int, string) {
	t.Helper()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), out.String()
}

// pretend puts a prescale in place that prints a result and ends with a code. Turning
// the result into a comment is left to the real one.
func (j *job) pretend(result string, code int) {
	j.write("result.json", result, 0o600)
	j.write("tools/prescale", fmt.Sprintf(`#!/bin/sh
if [ "$1" = comment ]; then exec '%s' "$@"; fi
echo "$PWD: $*" >>'%s'
cat '%s'
exit %d
`, prescale, j.path("calls"), j.path("result.json"), code), 0o700)
	j.set("PRESCALE_BINARY", "tools/prescale")
}

const passed = `{
  "status": "pass",
  "exit_code": 0,
  "flow_name": "checkout",
  "seed": 4819,
  "config": {"fault_profile": "load-threshold", "multiplier": 50},
  "outcome": {"trigger": "none"},
  "passed_up_to": 50
}
`

var (
	failed       = strings.NewReplacer(`"pass"`, `"fail"`, `"exit_code": 0`, `"exit_code": 1`, `"multiplier": 50`, `"multiplier": 50, "breaking_concurrency": 11`, `"none"`, `"load"`).Replace(passed)
	inconclusive = strings.NewReplacer(`"pass"`, `"inconclusive"`, `"exit_code": 0`, `"exit_code": 4`).Replace(passed)
)

func TestRunAndFinish(t *testing.T) {
	for _, tt := range []struct {
		name, result string
		code         int
		allow        string
		output       string
		summary      string
		end          int
		log          string
	}{
		{"pass", passed, 0, "false", "status=pass\nseed=4819\nexit-code=0\n", "## PreScale Passed", 0, "PreScale Passed"},
		{"fail", failed, 1, "false", "status=fail\nseed=4819\nexit-code=1\n", "## PreScale Failed: breaks at 11 copies at once", 1, "::error title=PreScale::PreScale Failed: breaks at 11 copies at once."},
		{"inconclusive", inconclusive, 4, "false", "status=inconclusive\nseed=4819\nexit-code=4\n", "## PreScale Inconclusive", 4, "::error title=PreScale::PreScale Inconclusive"},
		{"inconclusive allowed", inconclusive, 4, "true", "status=inconclusive\nseed=4819\nexit-code=4\n", "## PreScale Inconclusive", 0, "::warning title=PreScale::PreScale Inconclusive"},
		{"allowing inconclusive doesn't allow a failure", failed, 1, "true", "status=fail\nseed=4819\nexit-code=1\n", "## PreScale Failed", 1, "::error"},
		{"no result", "", 137, "false", "status=error\nseed=\nexit-code=137\n", "it stopped without a result", 137, "::error"},
		{"no result but no error either", "hello\n", 0, "false", "status=error\nseed=\nexit-code=3\n", "it stopped without a result", 3, "::error"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			j := newJob(t)
			j.pretend(tt.result, tt.code)
			if code, out := j.run("action/run.sh"); code != 0 {
				t.Fatalf("run.sh ended with %d:\n%s", code, out)
			}
			if got := j.read("output"); got != tt.output {
				t.Errorf("outputs:\n%s\nwant:\n%s", got, tt.output)
			}
			if got := j.read("summary"); !strings.Contains(got, tt.summary) {
				t.Errorf("summary doesn't say %q:\n%s", tt.summary, got)
			}
			if got, want := j.read("calls"), ": amplify --at 50x --seed 1 --json\n"; !strings.HasSuffix(got, want) {
				t.Errorf("ran %q, want %q", got, want)
			}
			_, exit, _ := strings.Cut(strings.TrimSpace(j.read("output")), "exit-code=")
			j.set("EXIT_CODE", exit)
			j.set("ALLOW_INCONCLUSIVE", tt.allow)
			if code, out := j.run("action/finish.sh"); code != tt.end || !strings.Contains(out, tt.log) {
				t.Errorf("finish.sh ended with %d, want %d, and %q in:\n%s", code, tt.end, tt.log, out)
			}
		})
	}
}

func TestArgsAreOnlyWords(t *testing.T) {
	j := newJob(t)
	j.pretend(passed, 0)
	j.write("shop/x.txt", "", 0o600)
	j.set("PRESCALE_FOLDER", "shop")
	j.set("PRESCALE_ARGS", "replay --seed 7\n  --config $(touch hacked);`touch hacked` *")
	if code, out := j.run("action/run.sh"); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got, want := j.read("calls"), "/shop: replay --seed 7 --config $(touch hacked);`touch hacked` * --json\n"; !strings.HasSuffix(got, want) {
		t.Errorf("ran %q, want %q", got, want)
	}
	for _, name := range []string{"hacked", "shop/hacked"} {
		if _, err := os.Stat(j.path(name)); err == nil {
			t.Error("the args ran a command")
		}
	}
}

func TestMistakesInTheWorkflow(t *testing.T) {
	for _, tt := range []struct{ name, key, value, want string }{
		{"another command", "PRESCALE_ARGS", "record -- ./shop", "have to start with amplify or replay"},
		{"no args", "PRESCALE_ARGS", "", "have to start with amplify or replay"},
		{"no such folder", "PRESCALE_FOLDER", "nope", "working-directory"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			j := newJob(t)
			j.pretend(passed, 0)
			j.set(tt.key, tt.value)
			if code, out := j.run("action/run.sh"); code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			if got := j.read("summary"); !strings.Contains(got, tt.want) {
				t.Errorf("summary doesn't say %q:\n%s", tt.want, got)
			}
			if got := j.read("output"); got != "status=error\nseed=\nexit-code=2\n" {
				t.Errorf("outputs:\n%s", got)
			}
		})
	}
	t.Run("no such program", func(t *testing.T) {
		j := newJob(t)
		j.set("PRESCALE_BINARY", "./nope")
		if code, out := j.run("action/run.sh"); code == 0 || !strings.Contains(out, "::error") {
			t.Errorf("exit %d:\n%s", code, out)
		}
	})
}

// Two checks must not share a comment: a pass would replace a failure.
func TestEachCheckHasItsOwnComment(t *testing.T) {
	marker := func(name, value string) string {
		j := newJob(t)
		j.pretend(passed, 0)
		if name != "" {
			j.set(name, value)
		}
		if code, out := j.run("action/run.sh"); code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		line, _, _ := strings.Cut(j.read("temp/prescale/comment.md"), "\n")
		return line
	}
	first := marker("", "")
	if again := marker("", ""); again != first {
		t.Errorf("the same check got %q, then %q", first, again)
	}
	for name, value := range map[string]string{
		"PRESCALE_ARGS": "amplify --faults webhook-dup --seed 1", "GITHUB_JOB": "other", "GITHUB_WORKFLOW": "other", "MATRIX": `{"node": 22}`,
	} {
		if marker(name, value) == first {
			t.Errorf("another %s got the same comment", name)
		}
	}
}

func TestComment(t *testing.T) {
	const marker = "<!-- prescale-comment:42 -->"
	for _, tt := range []struct {
		name, status, old, broken string
		calls, log                string
	}{
		{name: "first failure", status: "fail", calls: "POST repos/ada/shop/issues/7/comments"},
		{name: "another failure", status: "fail", old: "123\n456", calls: "PATCH repos/ada/shop/issues/comments/123"},
		{name: "fixed", status: "pass", old: "123", calls: "PATCH repos/ada/shop/issues/comments/123"},
		{name: "nothing wrong", status: "pass", log: "nothing to say"},
		{name: "inconclusive", status: "inconclusive", calls: "POST repos/ada/shop/issues/7/comments"},
		{name: "a fork can't write", status: "fail", broken: "-X", calls: "POST repos/ada/shop/issues/7/comments", log: "::notice title=PreScale::Couldn't comment"},
		{name: "can't even read", status: "fail", broken: "graphql", log: "::notice title=PreScale::Couldn't comment"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			j := newJob(t)
			j.write("temp/prescale/comment.md", marker+"\n## PreScale says something\n", 0o600)
			j.write("bin/gh", `#!/bin/sh
if [ "$2" = "$BROKEN" ]; then echo 'gh: Resource not accessible by integration (HTTP 403)' >&2; exit 1; fi
if [ "$2" = graphql ]; then echo "$MARKER" >seen; echo "$OLD"; exit; fi
echo "$3 $4" >>calls
[ "$5 $6" = "-F body=@$RUNNER_TEMP/prescale/comment.md" ] || echo "wrong body: $5 $6" >>calls
`, 0o700)
			j.set("OLD", tt.old)
			j.set("BROKEN", tt.broken)
			j.set("STATUS", tt.status)
			j.set("PULL_REQUEST", "7")
			j.write("calls", "", 0o600)
			code, out := j.run("action/comment.sh")
			if code != 0 {
				t.Errorf("commenting must never fail the check, but it ended with %d", code)
			}
			calls := strings.TrimSpace(j.read("calls"))
			if tt.broken != "" {
				tt.calls = "" // it was refused
			}
			if calls != tt.calls || !strings.Contains(out, tt.log) {
				t.Errorf("called %q, want %q, and %q in:\n%s", calls, tt.calls, tt.log, out)
			}
			if tt.broken != "graphql" && strings.TrimSpace(j.read("seen")) != marker {
				t.Errorf("looked for %q", j.read("seen"))
			}
		})
	}
}
