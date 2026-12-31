//go:build linux || windows

package runner

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pyjeebz/prescale/internal/store"
	"github.com/pyjeebz/prescale/internal/testport"
)

// elsewhere starts a service that the app calls past the proxy, and counts the calls. It
// needs time to answer, as a service on the internet does. Where only one call may get out,
// give it plenty: with the race detector on a busy machine, one look can take 100 ms.
func elsewhere(t *testing.T, ip string, takes time.Duration) (addr string, calls *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", ip+":0")
	if err != nil {
		t.Fatal(err)
	}
	calls = &atomic.Int32{}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
		time.Sleep(takes)
	}))
	s.Listener.Close()
	s.Listener = l
	s.Start()
	t.Cleanup(s.Close)
	t.Setenv("SNEAK_TO", l.Addr().String())
	return l.Addr().String(), calls
}

// pretendOutside makes 127.0.0.2 count as the internet.
func pretendOutside(t *testing.T) {
	was := isOutside
	isOutside = func(a netip.Addr) bool { return a.String() == "127.0.0.2" }
	t.Cleanup(func() { isOutside = was })
}

func TestStopsWhenACallGetsOut(t *testing.T) {
	pretendOutside(t)
	r, flow := setup(t, "sneaky", nil)
	addr, calls := elsewhere(t, "127.0.0.2", 100*time.Millisecond)
	_, err := amplify(t, r, flow, 50)
	var e *Error
	if !errors.As(err, &e) || e.Kind != Usage || !strings.Contains(e.Msg, addr) || !strings.Contains(e.Hint, "trust_env") {
		t.Fatalf("error = %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("%d calls got out, want no more than the first", n)
	}
}

// An app can log in while it starts, and then use that connection for all its calls.
func TestStopsWhenACallGetsOutAtTheStart(t *testing.T) {
	pretendOutside(t)
	run := map[string]func(*Runner, store.Flow) error{
		"amplify": func(r *Runner, flow store.Flow) error {
			_, err := amplify(t, r, flow, 4)
			return err
		},
		"replay": func(r *Runner, flow store.Flow) error {
			_, err := r.Replay(t.Context(), store.Run{Config: store.RunConfig{BreakingConcurrency: 4}}, flow)
			return err
		},
		"record": func(r *Runner, flow store.Flow) error {
			r.Config.Seams.HTTPProxyPort = testport.Pick(t)
			// A recording makes the app's login for real. With no port in its address, it would go to
			// whatever has port 80 on this machine, such as IIS on GitHub's Windows, and wait for that.
			services := httptest.NewServer(http.NotFoundHandler())
			defer services.Close()
			_, port, _ := net.SplitHostPort(services.Listener.Addr().String())
			t.Setenv("PAY_PORT", port)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second) // nobody sends a request
			defer cancel()
			_, err := r.Record(ctx, RecordOptions{Command: flow.Target.Command, Port: flow.Target.Port})
			return err
		},
	}
	for _, tt := range []struct{ command, mode, next string }{
		{"amplify", "early", "reuse"},
		{"replay", "early", "reuse"},
		{"record", "early", "reuse"},
		{"amplify", "early", "close"},
		{"amplify", "early", "exit"},
		{"amplify", "early", "hang"},
		{"amplify", "starter", "reuse"}, // as with "npm start"
	} {
		t.Run(tt.command+" "+tt.mode+" "+tt.next, func(t *testing.T) {
			r, flow := setup(t, tt.mode, nil)
			addr, calls := elsewhere(t, "127.0.0.2", 500*time.Millisecond)
			t.Setenv("STARTS", "early")
			t.Setenv("NEXT", tt.next)
			began := time.Now()
			err := run[tt.command](r, flow)
			var e *Error
			if !errors.As(err, &e) || e.Kind != Usage || !strings.Contains(e.Msg, addr) || !strings.Contains(e.Hint, "trust_env") {
				t.Errorf("error = %v, after %d calls got out", err, calls.Load())
			}
			if n := calls.Load(); n > 1 {
				t.Errorf("%d calls got out, want no more than the first", n)
			}
			if took := time.Since(began); took > 10*time.Second {
				t.Errorf("it took %v", took)
			}
			// Had anything been left behind, it would take requests by then.
			time.Sleep(700 * time.Millisecond)
			if conn, err := net.Dial("tcp", testport.Addr(flow.Target.Port)); err == nil {
				conn.Close()
				t.Error("the app is still running")
			}
		})
	}
}

// What an app does nearby while it starts is its own business.
func TestCallNearbyAtTheStartIsFine(t *testing.T) {
	r, flow := setup(t, "early", nil)
	_, calls := elsewhere(t, "127.0.0.1", 100*time.Millisecond)
	for _, next := range []string{"close", "keep"} {
		t.Setenv("NEXT", next)
		if res, err := amplify(t, r, flow, 2); err != nil || res.Run.Status != store.StatusPass || len(res.Notes) != 0 {
			t.Errorf("%s: result = %+v, %v", next, res, err)
		}
	}
	if calls.Load() == 0 {
		t.Error("the app made no such call")
	}
}

// Asked to stop, many apps finish their requests first.
func TestDoesNotWaitForAPoliteApp(t *testing.T) {
	pretendOutside(t)
	r, flow := setup(t, "polite", nil)
	addr, calls := elsewhere(t, "127.0.0.2", 500*time.Millisecond)
	if _, err := amplify(t, r, flow, 1); err == nil || !strings.Contains(err.Error(), addr) {
		t.Errorf("error = %v", err)
	}
	if n := calls.Load(); n > 1 {
		t.Errorf("%d calls got out, want no more than the first", n)
	}
}

func TestSaysWhenACallNearbyIsMissed(t *testing.T) {
	r, flow := setup(t, "sneaky", nil)
	addr, _ := elsewhere(t, "127.0.0.1", 100*time.Millisecond)
	res, err := amplify(t, r, flow, 2)
	if err != nil || res.Run.Status != store.StatusPass || len(res.Notes) != 1 || !strings.Contains(res.Notes[0], addr) {
		t.Errorf("result = %+v, %v", res, err)
	}
	r, flow = setup(t, "plain", nil)
	if res, err := amplify(t, r, flow, 2); err != nil || len(res.Notes) != 0 {
		t.Errorf("an app that hides nothing: %q, %v", res.Notes, err)
	}
}

// On a busy machine, a call can come and go between two looks. Then a result can't say that
// there was none.
func TestSaysWhenItCouldNotLook(t *testing.T) {
	was := tooLong
	tooLong = 100 * time.Millisecond
	t.Cleanup(func() { tooLong, list = was, listSockets })
	for _, tt := range []struct {
		name string
		list func() []socket
	}{
		{"slow", func() []socket { time.Sleep(150 * time.Millisecond); return listSockets() }},
		{"failing", func() []socket { return nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			list = tt.list
			r, flow := setup(t, "plain", nil)
			res, err := amplify(t, r, flow, 2)
			if err != nil || res.Run.Status != store.StatusPass || len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "couldn't see the app's connections for up to 0.") {
				t.Errorf("amplify: %s %q, %v", res.Run.Status, res.Notes, err)
			}
		})
	}
}

// A gap lasts from the start of one good look to the end of the next.
func TestHowLongItWasBlind(t *testing.T) {
	t.Cleanup(func() { list = listSockets })
	ours := []socket{{local: netip.MustParseAddrPort("127.0.0.1:19090"), listening: true}}
	const ms = time.Millisecond
	for _, tt := range []struct {
		name        string
		takes       time.Duration // the third look
		fails       int           // how many looks fail from then on
		atLeast     time.Duration
		mayNotReach time.Duration
	}{
		{"a quiet machine", 0, 0, lookEvery, 400 * ms},
		{"one slow look", 500 * ms, 0, 500 * ms, time.Minute},
		{"looks that fail", 0, 30, 30 * lookEvery, time.Minute},
	} {
		looks := 0
		list = func() []socket {
			looks++
			if looks == 3 {
				time.Sleep(tt.takes)
			}
			if looks >= 3 && looks < 3+tt.fails {
				return nil
			}
			return ours
		}
		stop := watchConnections(nil, func(netip.AddrPort) bool { return false }, nil)
		time.Sleep(700*ms + tt.takes)
		if got := stop(); got < tt.atLeast || got >= tt.mayNotReach {
			t.Errorf("%s: blind for %v, want %v to %v", tt.name, got, tt.atLeast, tt.mayNotReach)
		}
	}
}

func TestDatabaseFarAwayIsRefused(t *testing.T) {
	pretendOutside(t)
	r, flow := setup(t, "database", nil)
	addr, _ := elsewhere(t, "127.0.0.2", 100*time.Millisecond)
	was := databasePorts
	databasePorts = append([]uint16{netip.MustParseAddrPort(addr).Port()}, was...)
	t.Cleanup(func() { databasePorts = was })
	if _, err := amplify(t, r, flow, 1); err == nil || !strings.Contains(err.Error(), "connected to a database at "+addr) {
		t.Errorf("error = %v", err)
	}
}

func BenchmarkListSockets(b *testing.B) {
	for b.Loop() {
		listSockets()
	}
}
