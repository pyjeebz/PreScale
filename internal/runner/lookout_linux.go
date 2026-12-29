package runner

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// lookEvery is how often connections are listed.
const lookEvery = 20 * time.Millisecond

// socket is one line of /proc/net/tcp.
type socket struct {
	local, remote netip.AddrPort
	listening     bool
	inode         string
}

// watchConnections calls found once for each connection made by the processes in a
// group, except those that skip knows. old is true for those open from the start. The
// returned function takes a last look and stops.
func watchConnections(group int, skip func(to netip.AddrPort) bool, found func(to netip.AddrPort, old bool)) (stop func()) {
	seen := map[string]bool{}
	look := func(old bool) {
		sockets := listSockets()
		listeners := map[uint16]string{}
		for _, s := range sockets {
			if s.listening {
				listeners[s.local.Port()] = s.inode
			}
		}
		// Going through every process is slow, so do it once at most, and only if needed.
		held := sync.OnceValue(func() map[string]bool { return socketsOf(group) })
		for _, s := range sockets {
			if s.listening || seen[s.inode] {
				continue
			}
			seen[s.inode] = true
			if _, incoming := listeners[s.local.Port()]; incoming || skip(s.remote) || !held()[s.inode] {
				continue
			}
			// An app made of several processes also talks to itself.
			if inode, ok := listeners[s.remote.Port()]; ok && s.remote.Addr().IsLoopback() && held()[inode] {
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

func listSockets() []socket {
	var out []socket
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		for line := range bytes.Lines(data) {
			// sl, local, remote, state, queues, timer, retransmits, uid, timeout, inode
			f := bytes.Fields(line)
			if len(f) < 10 || string(f[9]) == "0" || string(f[9]) == "inode" {
				continue // a header, or a connection that nobody holds any more
			}
			local, ok1 := address(string(f[1]))
			remote, ok2 := address(string(f[2]))
			if ok1 && ok2 {
				out = append(out, socket{local, remote, string(f[3]) == "0A", string(f[9])})
			}
		}
	}
	return out
}

// address reads "0100007F:1F90". The kernel prints the address as 32-bit numbers in the
// machine's own byte order.
func address(s string) (netip.AddrPort, bool) {
	host, port, _ := strings.Cut(s, ":")
	b, err := hex.DecodeString(host)
	n, perr := strconv.ParseUint(port, 16, 16)
	if err != nil || perr != nil || len(b)%4 != 0 {
		return netip.AddrPort{}, false
	}
	for i := 0; i < len(b); i += 4 {
		binary.NativeEndian.PutUint32(b[i:], binary.BigEndian.Uint32(b[i:]))
	}
	a, ok := netip.AddrFromSlice(b)
	return netip.AddrPortFrom(a.Unmap(), uint16(n)), ok
}

// socketsOf returns the inodes of the sockets held by the processes in a group.
func socketsOf(group int) map[string]bool {
	held := map[string]bool{}
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, path := range stats {
		stat, err := os.ReadFile(path)
		if err != nil {
			continue // it has ended
		}
		// "pid (name) state parent group ...", and the name can hold anything.
		f := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		if len(f) < 3 || f[2] != strconv.Itoa(group) {
			continue
		}
		dir := filepath.Join(filepath.Dir(path), "fd")
		files, _ := os.ReadDir(dir)
		for _, file := range files {
			to, err := os.Readlink(filepath.Join(dir, file.Name()))
			if inode, ok := strings.CutPrefix(to, "socket:["); ok && err == nil {
				held[strings.TrimSuffix(inode, "]")] = true
			}
		}
	}
	return held
}
