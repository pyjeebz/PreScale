package runner

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pyjeebz/prescale/internal/redact"
)

const (
	startTimeout = 60 * time.Second
	stopTimeout  = 2 * time.Second
)

// process is the app under test, running with its outside calls sent to our proxy.
type process struct {
	cmd    *exec.Cmd
	output *tail
	exited chan struct{} // closed when it has ended
	err    error         // how it ended
}

// startApp runs a command and waits until it takes requests on port.
func (r *Runner) startApp(ctx context.Context, command []string, port int, env []string, show io.Writer) (*process, error) {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	// Without this check, an app left running on the port would be tested instead.
	if err := waitFree(ctx, addr); err != nil {
		return nil, err
	}
	p := &process{output: &tail{also: show}, exited: make(chan struct{})}
	p.cmd = exec.Command(command[0], command[1:]...)
	p.cmd.Dir, p.cmd.Env = r.Dir, env
	p.cmd.Stdout, p.cmd.Stderr = p.output, p.output
	// A group of its own, so that stopping "npm run dev" also stops what it started.
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.cmd.WaitDelay = time.Second
	if err := p.cmd.Start(); err != nil {
		return nil, envErr("", "can't start the app: %v", err)
	}
	go func() {
		p.err = p.cmd.Wait()
		close(p.exited)
	}()

	deadline := time.After(startTimeout)
	for {
		if r.ready(ctx, addr) {
			return p, nil
		}
		select {
		case <-time.After(20 * time.Millisecond):
		case <-p.exited:
			return nil, r.crashed(p, "the app stopped before it was ready")
		case <-ctx.Done():
			p.stop()
			return nil, ctx.Err()
		case <-deadline:
			p.stop()
			return nil, envErr("use --port if the app listens somewhere else", "the app didn't answer on port %d within %v%s", port, startTimeout, r.lastOutput(p))
		}
	}
}

func (r *Runner) ready(ctx context.Context, addr string) bool {
	if r.Config.Target.Healthcheck == "" {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+r.Config.Target.Healthcheck, nil)
	if err != nil {
		return false
	}
	resp, err := direct.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode < 300
}

// direct talks to the app without any proxy, and leaves redirects to the caller.
var direct = &http.Client{
	Transport:     &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func waitFree(ctx context.Context, addr string) error {
	for deadline := time.Now().Add(stopTimeout); ; {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			return nil
		}
		conn.Close()
		if time.Now().After(deadline) {
			_, port, _ := net.SplitHostPort(addr)
			return envErr("stop it, or give the app another port and pass --port", "something is already running on port %s", port)
		}
		select {
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// stop ends the app and everything it started: politely, then not.
func (p *process) stop() {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		_ = syscall.Kill(-p.cmd.Process.Pid, sig) // it may have gone already
		select {
		case <-p.exited:
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL) // anything it left behind
			return
		case <-time.After(stopTimeout):
		}
	}
}

func (p *process) running() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

func (r *Runner) crashed(p *process, what string) error {
	how := "it exited normally"
	if p.err != nil {
		how = p.err.Error()
	}
	return envErr("", "%s (%s)%s", what, how, r.lastOutput(p))
}

func (r *Runner) lastOutput(p *process) string {
	text, _ := r.Redactor.Text(p.output.String())
	if text == "" {
		return ""
	}
	return "\nits last output was:\n" + text
}

// tail keeps the end of what the app printed, for when it crashes.
type tail struct {
	mu   sync.Mutex
	text []byte
	also io.Writer
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	const most = 2000
	t.text = append(t.text, b...)
	if len(t.text) > most {
		t.text = append([]byte(nil), t.text[len(t.text)-most:]...)
	}
	if t.also != nil {
		_, _ = t.also.Write(b) // showing it is a courtesy
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.text))
}

// safeEnv prepares the environment for a replay. Keys for paid services are replaced
// by stand-ins, in case the app makes a call that gets past the proxy.
func safeEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		if decoy, ok := redact.Decoy(value); ok {
			kv = name + "=" + decoy
		}
		out = append(out, kv)
	}
	return out
}

// databases are address types that don't go through the HTTP proxy, so a replay would
// really write to them.
var databases = map[string]bool{
	"postgres": true, "postgresql": true, "mysql": true, "mariadb": true, "mongodb": true, "mongodb+srv": true,
	"redis": true, "rediss": true, "amqp": true, "amqps": true, "nats": true, "kafka": true,
}

// checkDatabases refuses to replay against a database that isn't on this machine or a
// private network.
func checkDatabases(env []string) error {
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		scheme, _, ok := strings.Cut(value, "://")
		if !ok || !databases[strings.ToLower(scheme)] {
			continue
		}
		u, err := url.Parse(value)
		if err != nil || !public(u.Hostname()) {
			continue
		}
		return usageErr("point "+name+" at a local test database",
			"%s points to %s, and replaying many copies would write to it for real", name, u.Hostname())
	}
	return nil
}

func public(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsUnspecified() && !ip.IsLinkLocalUnicast()
	}
	// A name with no dot, such as "db", is a container or a machine nearby.
	return strings.Contains(host, ".") && !strings.HasSuffix(host, ".localhost") && !strings.HasSuffix(host, ".local") && !strings.HasSuffix(host, ".internal")
}

// Kind says whose problem an Error is.
type Kind int

// The kinds of Error.
const (
	Usage       Kind = iota // the command or the settings
	Environment             // the app or the machine
)

// Error is a problem that stopped a run before it had a result.
type Error struct {
	Kind Kind
	Msg  string
	Hint string // what to do next, if there is something
}

func (e *Error) Error() string { return e.Msg }

func usageErr(hint, format string, args ...any) error {
	return &Error{Usage, fmt.Sprintf(format, args...), hint}
}

func envErr(hint, format string, args ...any) error {
	return &Error{Environment, fmt.Sprintf(format, args...), hint}
}
