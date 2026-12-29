package scheduler

import "time"

// The scheduler learns what the app does by waiting a moment for it to react. On a
// machine that is too busy, the reaction can come after that moment, and then things seem
// to happen in another order. Nothing in the events shows it. But our own timers are late
// then too, and that can be measured.
const (
	beat = 2 * time.Millisecond
	// late is how far behind a beat has to be to count. Quiet machines are often 1 or 2 ms
	// behind.
	late = 5 * time.Millisecond
	// longStall is a single delay that is enough to change what happens. One of 40 ms makes
	// the app's own delays look a whole step of gridMS longer. Quiet machines stay under 15.
	longStall = 30 * time.Millisecond
	// share is the part of a run, as one in so many, that may be lost to late beats. Quiet
	// machines stay under 5%. In tests with four times more work than processors, 1 to 5 in
	// 100 runs had another order, and all of those had lost more than this.
	share = 10
)

// pulse measures how much of a run was lost because the machine was too busy.
type pulse struct {
	began       time.Time
	worst, lost time.Duration
	stop, done  chan struct{}
}

func startPulse() *pulse {
	p := &pulse{began: time.Now(), stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(p.done)
		timer := time.NewTimer(beat)
		defer timer.Stop()
		for {
			asleep := time.Now()
			timer.Reset(beat)
			select {
			case <-timer.C:
				p.add(time.Since(asleep) - beat)
			case <-p.stop:
				return
			}
		}
	}()
	return p
}

func (p *pulse) add(behind time.Duration) {
	if behind > late {
		p.worst, p.lost = max(p.worst, behind), p.lost+behind
	}
}

// end stops measuring and reports whether the machine was too busy.
func (p *pulse) end() (starved bool) {
	close(p.stop)
	<-p.done
	return p.starved(time.Since(p.began))
}

func (p *pulse) starved(ran time.Duration) bool {
	return p.worst > longStall || p.lost > ran/share
}
