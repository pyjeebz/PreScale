package runner

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pyjeebz/prescale/internal/redact"
	httpseam "github.com/pyjeebz/prescale/internal/seam/http"
	"github.com/pyjeebz/prescale/internal/store"
)

// RecordOptions are the choices for Record.
type RecordOptions struct {
	Name    string // empty takes the name from the request's path
	Command []string
	Port    int // where the app listens
}

// Recorded is the outcome of Record.
type Recorded struct {
	Flow  store.Flow
	Path  string
	Notes []string
}

// Record runs the app, waits for one request to come in through PreScale's port, and
// saves it with the calls it caused.
func (r *Runner) Record(ctx context.Context, o RecordOptions) (Recorded, error) {
	if r.Config.Seams.HTTPProxyPort == o.Port {
		return Recorded{}, usageErr("change seams.http_proxy_port in prescale.yaml", "the app and PreScale can't both use port %d", o.Port)
	}
	// Rows from an earlier run could make the app stop halfway, as in "already ordered". Then
	// the recording would lack the calls that a replay, which starts clean, does make.
	if err := r.reset(ctx); err != nil {
		return Recorded{}, err
	}
	app := &url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(o.Port)}
	rec := httpseam.NewRecorder(app, r.Config.Target.Healthcheck, r.Config.Seams.LLMUpstreamMatch)
	proxy, env, tmp, err := r.openProxy("127.0.0.1:"+strconv.Itoa(r.Config.Seams.HTTPProxyPort), rec.Inbound(), rec.Outbound())
	defer os.RemoveAll(tmp)
	if err != nil {
		return Recorded{}, err
	}
	defer proxy.Close()
	ours := proxy.Ports()
	database, far, err := r.openDatabase()
	if err != nil {
		return Recorded{}, envErr("", "can't open a port for the database: %v", err)
	}
	if database != nil {
		defer database.Close()
		database.Use(recordStatements(rec))
		env, ours = append(env, database.Env()...), append(ours, database.Ports()...)
	}
	p, err := r.startApp(ctx, o.Command, o.Port, env, ours, r.AppOutput)
	if err != nil {
		return Recorded{}, err
	}
	defer p.stop()
	rec.Ready()
	r.say("the app is ready")
	r.say("now send one normal request to %s instead of port %d", proxy.URL(), o.Port)

	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	out := watch(p, ours, func() {})
	go func() {
		select {
		case <-p.exited:
			cancel()
		case <-waiting.Done():
		}
	}()
	got, err := rec.Wait(waiting)
	nearby, escaped := out.stop()
	switch {
	case !p.running():
		return Recorded{}, r.crashed(p, "the app stopped while recording")
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		return Recorded{}, err
	case errors.Is(err, context.Canceled):
		return Recorded{}, usageErr("give the request more time, such as curl without -m", "whoever sent the request left before the app replied, so nothing was saved")
	case err != nil:
		text, _ := r.Redactor.Text(err.Error()) // it names the address
		return Recorded{}, envErr("", "the recording isn't usable: %s", text)
	case escaped != nil:
		return Recorded{}, escaped
	}
	if s := got.Trigger.Response.Status; s >= 400 {
		return Recorded{}, usageErr("record a request that works", "the app replied %d, so nothing was saved", s)
	}

	name := o.Name
	if name == "" {
		address, _ := r.Redactor.URL(got.Trigger.Request.URL)
		name = nameFor(strings.ReplaceAll(address, redact.Mask, ""))
	}
	path, flow, err := r.Store.SaveFlow(store.Flow{
		PrescaleVersion: r.Version, Name: name, RecordedAt: time.Now().UTC().Truncate(time.Second),
		Target:  store.FlowTarget{Command: o.Command, Port: o.Port},
		Startup: got.Startup, Trigger: got.Trigger, Calls: got.Calls, Parallel: got.Parallel,
	})
	if err != nil {
		return Recorded{}, envErr("", "can't save the flow: %v", err)
	}
	notes := append(r.recordNotes(flow), nearby...)
	for _, note := range []string{blindNote(max(p.blind, out.blind)), farNote(far), r.resetNote(flow)} {
		if note != "" {
			notes = append(notes, note)
		}
	}
	return Recorded{Flow: flow, Path: path, Notes: notes}, nil
}

func (r *Runner) recordNotes(flow store.Flow) []string {
	var notes []string
	if len(flow.Calls) == 0 {
		notes = append(notes, "No outside calls were seen, so there is nothing to test. If the app did make some, its HTTP client ignores the proxy settings: in Python's aiohttp, set trust_env=True; in a Go http.Transport, set Proxy: http.ProxyFromEnvironment. Go apps also never use a proxy for localhost, so use a name ending in .localhost.")
	}
	for _, c := range slices.Concat(flow.Startup, flow.Calls) {
		if enc := store.Compression(c.Request.Header); enc != "" {
			notes = append(notes, fmt.Sprintf("The body of %s was compressed with %s. PreScale can't search that for secrets, so it was left out.", c.Name(), enc))
		}
	}
	if strings.Contains(flow.Trigger.Request.URL, redact.Mask) {
		notes = append(notes, "The request's address had a secret in it, which was masked. If the app checks it, switch that check off in test mode.")
	}
	for name, values := range flow.Trigger.Request.Header {
		if len(values) > 0 && values[0] == redact.Mask && !r.hasReplayHeader(name) {
			notes = append(notes, "The "+name+" header was masked. If the route needs it, set target.replay_headers in prescale.yaml.")
		}
	}
	return notes
}

func (r *Runner) hasReplayHeader(name string) bool {
	for n := range r.Config.Target.ReplayHeaders {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

var notInName = regexp.MustCompile(`[^A-Za-z0-9]+`)

// nameFor makes a flow name from a path: "/api/v1/checkout" becomes "api-v1-checkout".
func nameFor(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "flow"
	}
	name := strings.Trim(notInName.ReplaceAllString(u.Path, "-"), "-")
	if len(name) > 64 {
		name = strings.Trim(name[:64], "-")
	}
	if name == "" {
		return "root"
	}
	return name
}
