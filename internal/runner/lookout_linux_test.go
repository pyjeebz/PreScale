package runner

import (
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
)

// elsewhere starts a service that the app calls past the proxy, and counts the calls.
func elsewhere(t *testing.T, ip string) (addr string, calls *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", ip+":0")
	if err != nil {
		t.Fatal(err)
	}
	calls = &atomic.Int32{}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
		time.Sleep(100 * time.Millisecond) // no service on the internet is quicker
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
	addr, calls := elsewhere(t, "127.0.0.2")
	_, err := amplify(t, r, flow, 50)
	var e *Error
	if !errors.As(err, &e) || e.Kind != Usage || !strings.Contains(e.Msg, addr) || !strings.Contains(e.Hint, "trust_env") {
		t.Fatalf("error = %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("%d calls got out, want no more than the first", n)
	}
}

func TestSaysWhenACallNearbyIsMissed(t *testing.T) {
	r, flow := setup(t, "sneaky", nil)
	addr, _ := elsewhere(t, "127.0.0.1")
	res, err := amplify(t, r, flow, 2)
	if err != nil || res.Run.Status != store.StatusPass || len(res.Notes) != 1 || !strings.Contains(res.Notes[0], addr) {
		t.Errorf("result = %+v, %v", res, err)
	}
	r, flow = setup(t, "plain", nil)
	if res, err := amplify(t, r, flow, 2); err != nil || len(res.Notes) != 0 {
		t.Errorf("an app that hides nothing: %q, %v", res.Notes, err)
	}
}

func TestDatabaseFarAwayIsRefused(t *testing.T) {
	pretendOutside(t)
	r, flow := setup(t, "database", nil)
	addr, _ := elsewhere(t, "127.0.0.2")
	was := databasePorts
	databasePorts = append([]uint16{netip.MustParseAddrPort(addr).Port()}, was...)
	t.Cleanup(func() { databasePorts = was })
	if _, err := amplify(t, r, flow, 1); err == nil || !strings.Contains(err.Error(), "connected to a database at "+addr) {
		t.Errorf("error = %v", err)
	}
}

func TestAddress(t *testing.T) {
	for in, want := range map[string]string{
		"0100007F:1F90":                         "127.0.0.1:8080",
		"0000000000000000FFFF00000100007F:0050": "127.0.0.1:80",
		"B80D0120000000000000000001000000:01BB": "[2001:db8::1]:443",
	} {
		if got, ok := address(in); !ok || got.String() != want {
			t.Errorf("%s = %v, %v; want %s", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "xyz:1", "0100007F", "01:0050"} {
		if got, ok := address(in); ok {
			t.Errorf("%q = %v", in, got)
		}
	}
}

func BenchmarkListSockets(b *testing.B) {
	for b.Loop() {
		listSockets()
	}
}
