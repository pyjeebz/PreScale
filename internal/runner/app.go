package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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
	group  *group
	output *tail
	exited chan struct{} // closed when it has ended
	err    error         // how it ended
	blind  time.Duration // see lookout, while it started
}

// startApp runs a command and waits until it takes requests on port. ours are PreScale's
// own ports.
func (r *Runner) startApp(ctx context.Context, command []string, port int, env []string, ours []int, show io.Writer) (started *process, err error) {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	// Without this check, an app left running on the port would be tested instead.
	if err := waitFree(ctx, addr); err != nil {
		return nil, err
	}
	p := &process{output: &tail{also: show}, exited: make(chan struct{})}
	p.cmd = newCommand(context.WithoutCancel(ctx), command) // stop ends it
	// The whole path: Windows doesn't find "./shop" from a folder that is given as ".".
	dir, err := filepath.Abs(r.Dir)
	if err != nil {
		return nil, envErr("", "can't find the project's folder: %v", err)
	}
	p.cmd.Dir, p.cmd.Env = dir, env
	p.cmd.Stdout, p.cmd.Stderr = p.output, p.output
	p.cmd.WaitDelay = time.Second
	if p.group, err = startGroup(p.cmd); err != nil {
		return nil, envErr("", "can't start the app: %v", err)
	}
	go func() {
		p.err = p.cmd.Wait()
		close(p.exited)
	}()

	// An app can log in to a service now and use that connection for all its calls later.
	out := watch(p, ours, p.group.kill)
	defer func() {
		// This also explains why the app ended, or never got ready.
		_, escaped := out.stop()
		p.blind = out.blind
		if escaped != nil {
			p.stop()
			started, err = nil, escaped
		}
	}()

	deadline := time.After(startTimeout)
	for {
		if r.ready(ctx, addr) {
			return p, nil
		}
		select {
		case <-time.After(20 * time.Millisecond):
		case <-p.exited:
			p.stop() // what it started may still be running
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
var direct = client((&net.Dialer{}).DialContext)

// sender is the same for an app that is known to be up. If too many requests come at once
// for an app's queue, Linux and macOS let the rest wait, but Windows refuses them. So ask
// again for a while.
var sender = client(func(ctx context.Context, network, addr string) (net.Conn, error) {
	for deadline := time.Now().Add(stopTimeout); ; {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err == nil || !errors.Is(err, errRefused) || time.Now().After(deadline) {
			return conn, err
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
})

func client(dial func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Client {
	return &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true, DialContext: dial},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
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
	if p.group.ask() {
		select {
		case <-p.exited:
		case <-time.After(stopTimeout):
		}
	}
	p.group.kill() // the app, or anything it left behind
	select {
	case <-p.exited:
	case <-time.After(stopTimeout):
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
	const most = 2000
	// Mask first and cut after. The other way around, a value could lose the name in front
	// of it, or a private key its first line.
	text, _ := r.Redactor.Output(p.output.String())
	if len(text) > most {
		text = text[len(text)-most:]
		if _, rest, ok := strings.Cut(text, "\n"); ok {
			text = rest
		}
	}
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
	const most = 64 << 10 // more than is shown; see lastOutput
	t.text = append(t.text, b...)
	if len(t.text) > 2*most {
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
