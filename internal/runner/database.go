package runner

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pyjeebz/prescale/internal/scheduler"
	httpseam "github.com/pyjeebz/prescale/internal/seam/http"
	pgseam "github.com/pyjeebz/prescale/internal/seam/pg"
	"github.com/pyjeebz/prescale/internal/store"
)

// openDatabase starts a proxy for the Postgres servers that the app would connect to. It
// returns nil if there are none. Servers on the internet are left out and named in far:
// they can be recorded against, but never replayed against.
func (r *Runner) openDatabase() (p *pgseam.Proxy, far []string, err error) {
	var near []*pgseam.Address
	for _, a := range pgseam.Find(append(os.Environ(), dotenv(r.Dir)...)) {
		if a.Network == "tcp" && public(a.Host()) {
			far = append(far, a.Host())
		} else {
			near = append(near, a)
		}
	}
	if len(near) == 0 {
		return nil, far, nil
	}
	p, err = pgseam.Listen(near, r.Config.Seams.Postgres.ListenPort)
	return p, far, err
}

// envFiles are files that apps and frameworks read settings from by themselves, the one
// that wins first. What is set in the environment beats them all.
var envFiles = []string{".env.development.local", ".env.local", ".env.development", ".env"}

var envLine = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*?)\s*$`)

// dotenv returns the settings in those files that the environment doesn't have. We need
// the database's address before the app reads it, to put our own in its place.
func dotenv(dir string) []string {
	var out []string
	seen := map[string]bool{}
	for _, name := range envFiles {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		for sc := bufio.NewScanner(bytes.NewReader(data)); sc.Scan(); {
			m := envLine.FindStringSubmatch(sc.Text())
			if m == nil || seen[m[1]] {
				continue
			}
			value := m[2]
			if quote := value[:min(1, len(value))]; quote == `"` || quote == "'" {
				value, _, _ = strings.Cut(value[1:], quote)
			} else {
				value, _, _ = strings.Cut(value, " #")
			}
			_, set := os.LookupEnv(m[1])
			if seen[m[1]] = true; !set && !strings.Contains(value, "${") {
				out = append(out, m[1]+"="+strings.TrimSpace(value))
			}
		}
	}
	return out
}

// databases are address types that don't go through the HTTP proxy, so a replay would
// really write to them.
var databases = map[string]bool{
	"postgres": true, "postgresql": true, "postgis": true, "mysql": true, "mysql2": true, "mariadb": true, "mongodb": true,
	"redis": true, "rediss": true, "amqp": true, "amqps": true, "nats": true, "kafka": true,
}

// checkDatabases refuses to replay against a database that isn't on this machine or a
// private network.
func (r *Runner) checkDatabases() error {
	if err := checkDatabases(os.Environ(), ""); err != nil {
		return err
	}
	return checkDatabases(dotenv(r.Dir), "a .env file")
}

func checkDatabases(env []string, where string) error {
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		scheme, _, ok := strings.Cut(strings.TrimPrefix(value, "jdbc:"), "://")
		// SQLAlchemy writes "postgresql+asyncpg", and MongoDB "mongodb+srv".
		scheme, _, _ = strings.Cut(strings.ToLower(scheme), "+")
		if !ok || !databases[scheme] {
			continue
		}
		host := ""
		if u, err := url.Parse(value); err == nil {
			host = u.Hostname()
		}
		for _, a := range pgseam.Find([]string{kv}) { // it copes with more kinds of password
			host = a.Host()
		}
		if !public(host) {
			continue
		}
		hint := "point " + name + " at a local test database"
		if where != "" {
			where, hint = " (in "+where+")", "set "+name+" to a local test database in your terminal, which beats the file"
		}
		return usageErr(hint, "%s%s points to %s, and replaying many copies would write to it for real", name, where, host)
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

// statementRecorder notes statements for a recording. It lets each one through at once,
// apart from a short hold: without that, two statements sent side by side could look like
// one after the other.
type statementRecorder struct {
	rec *httpseam.Recorder

	mu   sync.Mutex
	open map[*pgseam.Statement]func(func(*store.Call))
}

const statementHold = 5 * time.Millisecond

func (s *statementRecorder) Do(ctx context.Context, c scheduler.Call) scheduler.Answer {
	st := c.Detail.(*pgseam.Statement)
	if done := s.rec.NoteStatement(c.Seam); done != nil {
		s.mu.Lock()
		s.open[st] = done
		s.mu.Unlock()
		select {
		case <-time.After(statementHold):
		case <-ctx.Done():
			return scheduler.Answer{Action: scheduler.Closed}
		}
	}
	return scheduler.Answer{Action: scheduler.Respond}
}

func (s *statementRecorder) Release(string, string) {}
func (s *statementRecorder) Opening(bool)           {}

func (s *statementRecorder) done(st *pgseam.Statement) {
	s.mu.Lock()
	done := s.open[st]
	delete(s.open, st)
	s.mu.Unlock()
	if done == nil {
		return
	}
	done(func(c *store.Call) {
		c.Statement = &store.Statement{Operation: st.Operation, SQL: st.SQL, Shape: st.Shape}
		c.DurationMS = st.Took().Milliseconds()
	})
}

func recordStatements(rec *httpseam.Recorder) *pgseam.Run {
	s := &statementRecorder{rec: rec, open: map[*pgseam.Statement]func(func(*store.Call)){}}
	return &pgseam.Run{Gate: s, Done: s.done}
}

// statementsByShape says how long each statement took in a recording, and how often it ran.
func statementsByShape(flow store.Flow) func(shape string) (ms int64, times int) {
	took, times := map[string]int64{}, map[string]int{}
	for _, c := range flow.Calls {
		if c.Statement != nil {
			took[c.Statement.Shape] = max(took[c.Statement.Shape], c.DurationMS)
			times[c.Statement.Shape]++
		}
	}
	return func(shape string) (int64, int) { return took[shape], times[shape] }
}

// matters reports whether a call can do something that a rule is about. Reading rows and
// opening a transaction can't. An app that only got as far as looking up a session hasn't
// reached the code under test.
func matters(seam, operation string) bool {
	verb, _, _ := strings.Cut(operation, " ")
	return seam != pgseam.Seam || !slices.Contains([]string{"SELECT", "BEGIN", "COMMIT", "ROLLBACK"}, verb)
}

func writes(flow store.Flow) bool {
	return slices.ContainsFunc(flow.Calls, func(c store.Call) bool {
		return c.Statement != nil && matters(c.Seam, c.Statement.Operation)
	})
}

// resetNote warns about what a database remembers from one run to the next.
func (r *Runner) resetNote(flow store.Flow) string {
	if r.Config.Target.ResetCmd != "" || !writes(flow) {
		return ""
	}
	return "The app writes to its database, and rows from earlier runs are still there, so it may act differently each time. Set target.reset_cmd to a command that empties the tables."
}

func farNote(far []string) string {
	if len(far) == 0 {
		return ""
	}
	return fmt.Sprintf("The database at %s isn't on this machine, so its statements weren't recorded, and amplify will refuse to run. Record again with a local test database.", strings.Join(far, ", "))
}
