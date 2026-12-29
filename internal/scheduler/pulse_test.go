package scheduler

import (
	"testing"
	"time"
)

func TestPulse(t *testing.T) {
	ms := time.Millisecond
	for _, tt := range []struct {
		name   string
		behind []time.Duration
		ran    time.Duration
		want   bool
	}{
		{"quiet", []time.Duration{ms, 2 * ms, 13 * ms, 4 * ms}, time.Second, false},
		{"many small delays that don't count", repeat(4*ms, 100), time.Second, false},
		{"one long stall", []time.Duration{40 * ms}, 5 * time.Second, true},
		{"late all the time", repeat(15*ms, 10), time.Second, true},
		{"late now and then in a long run", repeat(15*ms, 10), 5 * time.Second, false},
	} {
		p := &pulse{}
		for _, d := range tt.behind {
			p.add(d)
		}
		if got := p.starved(tt.ran); got != tt.want {
			t.Errorf("%s: starved = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func repeat(d time.Duration, n int) (all []time.Duration) {
	for range n {
		all = append(all, d)
	}
	return all
}

func TestPulseEnds(t *testing.T) {
	p := startPulse()
	time.Sleep(20 * time.Millisecond)
	p.end()
	select {
	case <-p.done:
	default:
		t.Error("it is still running")
	}
}
