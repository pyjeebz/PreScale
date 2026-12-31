package runner

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// lookout notices connections that the app under test opens past the proxy. Those calls
// aren't recorded, and a replay would make them for real.
//
// It looks many times a second, so it can miss a connection that is gone within about 30
// milliseconds. One to a service on the internet usually takes longer than that. On a busy
// machine, looks take longer too, and then it says so. It works on Linux and Windows.
type lookout struct {
	leaving func() // called at the first connection that leaves this network

	mu      sync.Mutex
	outside []string // addresses on the internet
	nearby  []string // on this machine or a private network
	direct  []string // Postgres servers there, reached without our proxy
	end     func() time.Duration

	blind time.Duration // the longest time without a look, known after stop
}

// tooLong is how long a look may be missing before it is worth a warning. A call to a real
// service usually takes longer than this. Quiet machines stay under 70 ms, and one with
// three times more work than processors had gaps of 270. It is a variable so that tests
// don't depend on how busy the machine is.
var tooLong = 100 * time.Millisecond

// blindNote warns that a call past the proxy may have come and gone between two looks.
func blindNote(blind time.Duration) string {
	if blind < tooLong {
		return ""
	}
	return fmt.Sprintf("PreScale couldn't see the app's connections for up to %.1f seconds, most likely because this machine is very busy. If the app made a short call to a real service then, without going through PreScale, it went unnoticed. To be sure, run this again when the machine has less to do.", blind.Seconds())
}

// databasePorts are where things listen that apps are expected to reach directly.
var databasePorts = []uint16{1433, 3306, 4222, 5432, 5672, 6379, 6380, 6543, 9042, 9092, 11211, 27017}

// postgresPorts are the usual ports of Postgres, a pooler, and Supabase's local setup.
var postgresPorts = []uint16{5432, 6543, 54322}

// dnsPort is where names are looked up. That takes a connection if the answer is long.
const dnsPort = 53

// isOutside is a variable so that tests don't have to call the internet.
var isOutside = func(a netip.Addr) bool { return public(a.String()) }

// watch starts looking. ours are PreScale's own ports. There is one watch while the app
// starts, for which only the outside matters, and another from when it is ready.
func watch(p *process, ours []int, leaving func()) *lookout {
	l := &lookout{leaving: leaving}
	toUs := func(to netip.AddrPort) bool { return slices.Contains(ours, int(to.Port())) && to.Addr().IsLoopback() }
	l.end = watchConnections(p.group, toUs, l.saw)
	return l
}

// saw notes a connection past the proxy. old is true if it was open before this watch
// began. To something nearby, that belongs to the app's start. To the outside it matters,
// because the app can go on using it.
func (l *lookout) saw(to netip.AddrPort, old bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch text := to.String(); {
	case to.Port() == dnsPort:
	case isOutside(to.Addr()):
		if !slices.Contains(l.outside, text) {
			l.outside = append(l.outside, text)
			l.leaving()
		}
	case slices.Contains(postgresPorts, to.Port()):
		if !slices.Contains(l.direct, text) {
			l.direct = append(l.direct, text)
		}
	case !old && !slices.Contains(databasePorts, to.Port()) && !slices.Contains(l.nearby, text):
		l.nearby = append(l.nearby, text)
	}
}

// stop ends the watch. It returns an error if the app reached something outside, and
// otherwise notes about what it reached nearby.
func (l *lookout) stop() (notes []string, err error) {
	l.blind = l.end()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.outside) > 0 {
		to := strings.Join(l.outside, ", ")
		if a, perr := netip.ParseAddrPort(l.outside[0]); perr == nil && slices.Contains(databasePorts, a.Port()) {
			return nil, usageErr("point the app at a local test database", "the app is connected to a database at %s, and replaying many copies would write to it for real", to)
		}
		return nil, usageErr("make that client use the proxy settings (in Python's aiohttp, trust_env=True; in a Go http.Transport, Proxy: http.ProxyFromEnvironment), or switch it off in test mode",
			"the app connected to %s without going through PreScale, so a replay would call it for real", to)
	}
	if len(l.nearby) > 0 {
		notes = append(notes, fmt.Sprintf("The app also connected to %s without going through PreScale. If that is a web service, its calls aren't in the recording, and replays call it for real.", strings.Join(l.nearby, ", ")))
	}
	if len(l.direct) > 0 {
		notes = append(notes, fmt.Sprintf("The app connected to the database at %s directly, so PreScale can't see or order its statements. Set its address in DATABASE_URL or PGHOST, in your terminal or in .env.", strings.Join(l.direct, ", ")))
	}
	return notes, nil
}
