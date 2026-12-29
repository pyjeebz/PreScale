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
)

// listSockets reads /proc/net/tcp.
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
				inode := string(f[9])
				out = append(out, socket{local, remote, string(f[3]) == "0A", inode, inode})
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

// holders returns the inodes of the sockets held by the processes in a group.
func holders(g *group) map[string]bool {
	held := map[string]bool{}
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, path := range stats {
		stat, err := os.ReadFile(path)
		if err != nil {
			continue // it has ended
		}
		// "pid (name) state parent group ...", and the name can hold anything.
		f := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		if len(f) < 3 || f[2] != strconv.Itoa(g.id) {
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
