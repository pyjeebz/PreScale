package runner

import (
	"net/netip"
	"slices"
	"testing"
)

// This part is the same on every system, and needs no real connections.
func TestSaw(t *testing.T) {
	for _, tt := range []struct {
		to   string
		old  bool
		list string // where it is noted
	}{
		{"203.0.113.5:443", false, "outside"},
		{"203.0.113.5:443", true, "outside"},
		{"203.0.113.5:5432", true, "outside"},
		{"[2001:db8::1]:443", true, "outside"},
		{"203.0.113.5:53", false, ""},
		{"127.0.0.1:9000", false, "nearby"},
		{"192.168.1.5:9000", false, "nearby"},
		{"127.0.0.1:9000", true, ""},
		{"127.0.0.1:53", false, ""},
		{"127.0.0.1:6379", false, ""},
		{"10.0.0.5:5432", true, "direct"},
	} {
		left := 0
		l := &lookout{leaving: func() { left++ }}
		for range 2 { // and only once
			l.saw(netip.MustParseAddrPort(tt.to), tt.old)
		}
		for list, got := range map[string][]string{"outside": l.outside, "nearby": l.nearby, "direct": l.direct} {
			var want []string
			if list == tt.list {
				want = []string{tt.to}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s, old %v: %s = %v, want %v", tt.to, tt.old, list, got, want)
			}
		}
		if stopped := left == 1; stopped != (tt.list == "outside") || left > 1 {
			t.Errorf("%s, old %v: leaving was called %d times", tt.to, tt.old, left)
		}
	}
}
