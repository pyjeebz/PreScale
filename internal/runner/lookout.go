package runner

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
)

// lookout notices connections that the app under test opens past the proxy. Those calls
// aren't recorded, and a replay would make them for real.
//
// It looks many times a second, so it can miss a connection that is gone within a few
// milliseconds. One to a service on the internet takes longer than that. It works on
// Linux only.
type lookout struct {
	leaving func() // called at the first connection that leaves this network

	mu      sync.Mutex
	outside []string // addresses on the internet
	nearby  []string // on this machine or a private network
	end     func()
}

// databasePorts are where things listen that apps are expected to reach directly.
var databasePorts = []uint16{1433, 3306, 4222, 5432, 5672, 6379, 6380, 6543, 9042, 9092, 11211, 27017}

// isOutside is a variable so that tests don't have to call the internet.
var isOutside = func(a netip.Addr) bool { return public(a.String()) }

// watch starts looking. ours are PreScale's own ports. Connections that are already open
// belong to the app's start, and only matter if they go to a database far away.
func watch(p *process, ours []int, leaving func()) *lookout {
	l := &lookout{leaving: leaving}
	toUs := func(to netip.AddrPort) bool { return slices.Contains(ours, int(to.Port())) && to.Addr().IsLoopback() }
	l.end = watchConnections(p.cmd.Process.Pid, toUs, func(to netip.AddrPort, old bool) {
		database := slices.Contains(databasePorts, to.Port())
		l.mu.Lock()
		defer l.mu.Unlock()
		switch text := to.String(); {
		case isOutside(to.Addr()):
			if (!old || database) && !slices.Contains(l.outside, text) {
				l.outside = append(l.outside, text)
				l.leaving()
			}
		case !old && !database && !slices.Contains(l.nearby, text):
			l.nearby = append(l.nearby, text)
		}
	})
	return l
}

// stop ends the watch. It returns an error if the app reached something outside, and
// otherwise a note about services nearby.
func (l *lookout) stop() (note string, err error) {
	l.end()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.outside) > 0 {
		to := strings.Join(l.outside, ", ")
		if a, perr := netip.ParseAddrPort(l.outside[0]); perr == nil && slices.Contains(databasePorts, a.Port()) {
			return "", usageErr("point the app at a local test database", "the app is connected to a database at %s, and replaying many copies would write to it for real", to)
		}
		return "", usageErr("make that client use the proxy settings (in Python's aiohttp, trust_env=True; in a Go http.Transport, Proxy: http.ProxyFromEnvironment), or switch it off in test mode",
			"the app connected to %s without going through PreScale, so a replay would call it for real", to)
	}
	if len(l.nearby) > 0 {
		note = fmt.Sprintf("The app also connected to %s without going through PreScale. If that is a web service, its calls aren't in the recording, and replays call it for real.", strings.Join(l.nearby, ", "))
	}
	return note, nil
}
