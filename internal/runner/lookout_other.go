//go:build !linux

package runner

import "net/netip"

// Other systems have no simple way to list a process's connections.
func watchConnections(int, func(netip.AddrPort) bool, func(netip.AddrPort, bool)) (stop func()) {
	return func() {}
}
