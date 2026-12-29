// Package testport picks ports for tests.
package testport

import (
	"fmt"
	"math/rand/v2"
	"net"
	"sync"
	"testing"
)

var (
	mu   sync.Mutex
	used = map[int]bool{}
)

// Pick returns a free port of this machine. Asking the system for one (":0") gives a port
// from the range that it also uses for outgoing connections, so another test's connection
// can take it before it is used. No system has that range as low as these.
func Pick(t testing.TB) int {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	for range 100 {
		port := 20000 + rand.IntN(10000)
		if used[port] {
			continue
		}
		l, err := net.Listen("tcp", Addr(port))
		if err != nil {
			continue
		}
		l.Close()
		used[port] = true
		return port
	}
	t.Fatal("no free port between 20000 and 29999")
	return 0
}

// Addr returns a port's address on this machine.
func Addr(port int) string { return fmt.Sprintf("127.0.0.1:%d", port) }
