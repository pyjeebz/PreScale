package runner

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"strconv"
	"syscall"
	"unsafe"
)

var getExtendedTCPTable = syscall.NewLazyDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

const (
	tableOwnerPIDAll = 5 // TCP_TABLE_OWNER_PID_ALL
	stateListen      = 2 // MIB_TCP_STATE_LISTEN
)

// listSockets asks Windows for every TCP connection. Each one comes with the ID of its
// process.
func listSockets() []socket {
	var out []socket
	add := func(state uint32, local, remote netip.AddrPort, pid uint32) {
		holder := strconv.FormatUint(uint64(pid), 10)
		out = append(out, socket{local, remote, state == stateListen, fmt.Sprint(holder, local, remote), holder})
	}
	number := binary.LittleEndian.Uint32
	port := func(b []byte) uint16 { return binary.BigEndian.Uint16(b) } // the other two bytes mean nothing

	// MIB_TCPROW_OWNER_PID: state, local address, port, remote address, port, process.
	for row := range rows(syscall.AF_INET, 24) {
		v4 := func(b []byte) netip.AddrPort { return netip.AddrPortFrom(netip.AddrFrom4([4]byte(b[:4])), port(b[4:])) }
		add(number(row), v4(row[4:]), v4(row[12:]), number(row[20:]))
	}
	// MIB_TCP6ROW_OWNER_PID: local address, scope, port, remote address, scope, port, state,
	// process.
	for row := range rows(syscall.AF_INET6, 56) {
		v6 := func(b []byte) netip.AddrPort {
			return netip.AddrPortFrom(netip.AddrFrom16([16]byte(b[:16])).Unmap(), port(b[20:]))
		}
		add(number(row[48:]), v6(row), v6(row[24:]), number(row[52:]))
	}
	return out
}

// rows goes through one of Windows's tables: a count, then the rows.
func rows(family uintptr, size int) func(yield func([]byte) bool) {
	return func(yield func([]byte) bool) {
		table := make([]byte, 16<<10)
		for {
			n := uint32(len(table))
			code, _, _ := getExtendedTCPTable.Call(uintptr(unsafe.Pointer(&table[0])), uintptr(unsafe.Pointer(&n)), 0, family, tableOwnerPIDAll, 0)
			if code == 0 {
				break
			}
			if syscall.Errno(code) != syscall.ERROR_INSUFFICIENT_BUFFER {
				return
			}
			table = make([]byte, n+n/4) // it can grow in the meantime
		}
		count := int(binary.LittleEndian.Uint32(table))
		for i := range count {
			if !yield(table[4+i*size : 4+(i+1)*size]) {
				return
			}
		}
	}
}

// holders returns the IDs of the processes in a group.
func holders(g *group) map[string]bool { return g.processes() }
