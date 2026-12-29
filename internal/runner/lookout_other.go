//go:build !linux && !windows

package runner

import "net/netip"

// Other systems have no simple way to list a process's connections.
func watchConnections(*group, func(netip.AddrPort) bool, func(netip.AddrPort, bool)) (stop func()) {
	return func() {}
}
