//go:build linux || windows

package runner

import (
	"net/netip"
	"sync"
	"time"
)

// lookEvery is how often connections are listed.
const lookEvery = 20 * time.Millisecond

// socket is one end of a connection, or something that waits for them.
type socket struct {
	local, remote netip.AddrPort
	listening     bool
	id            string // tells it apart from all others
	holder        string // says whose it is; see holders
}

// watchConnections calls found once for each connection made by the processes in a
// group, except those that skip knows. old is true for those open from the start. The
// returned function takes a last look and stops.
func watchConnections(g *group, skip func(to netip.AddrPort) bool, found func(to netip.AddrPort, old bool)) (stop func()) {
	seen := map[string]bool{}
	look := func(old bool) {
		sockets := listSockets()
		listeners := map[uint16]string{}
		for _, s := range sockets {
			if s.listening {
				listeners[s.local.Port()] = s.holder
			}
		}
		// Going through every process is slow, so do it once at most, and only if needed.
		held := sync.OnceValue(func() map[string]bool { return holders(g) })
		for _, s := range sockets {
			if s.listening || seen[s.id] {
				continue
			}
			seen[s.id] = true
			if _, incoming := listeners[s.local.Port()]; incoming || skip(s.remote) || !held()[s.holder] {
				continue
			}
			// An app made of several processes also talks to itself.
			if holder, ok := listeners[s.remote.Port()]; ok && s.remote.Addr().IsLoopback() && held()[holder] {
				continue
			}
			found(s.remote, old)
		}
	}
	look(true)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		tick := time.NewTicker(lookEvery)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				look(false)
			case <-done:
				look(false)
				return
			}
		}
	})
	return sync.OnceFunc(func() { close(done); wg.Wait() })
}
