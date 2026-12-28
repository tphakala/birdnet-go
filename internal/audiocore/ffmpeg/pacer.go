package ffmpeg

import "time"

const (
	// pacerMaxLateness is how late a chunk may be before the schedule restarts
	// from it. Less than that is made up, so that late wakeups do not slow the
	// stream down. More means that the source stalled, and making that up would
	// deliver the next burst at once again.
	//
	// It is half of the shortest delay that the live stream takes for lost audio
	// (half of a one second segment), so that a restart of the schedule does not
	// break the timeline of a listener by itself.
	pacerMaxLateness = 250 * time.Millisecond

	// pacerSpeedupDivisor makes the schedule run faster than real time by one
	// thousandth. A backlog then shrinks by 3.6 s per hour, and a source clock
	// that is faster than the local one cannot build one up. It is also the
	// most that go-hls follows as clock drift; faster than that, the published
	// times would run ahead.
	pacerSpeedupDivisor = 1000
)

// pacer spreads audio that arrives in bursts over the time it lasts. An HLS
// source delivers a whole segment at once, and its last three at the start.
//
// The zero value is ready to use.
type pacer struct {
	due time.Time // when the next chunk is due; zero before the first one
}

// wait blocks until the next chunk is due and schedules the one after it, which
// is due when length has passed. It returns false as soon as done is closed while
// it blocks.
func (p *pacer) wait(length time.Duration, done <-chan struct{}) bool {
	now := time.Now()
	if now.Sub(p.due) > pacerMaxLateness {
		p.due = now
	}
	if early := p.due.Sub(now); early > 0 {
		select {
		case <-time.After(early):
		case <-done:
			return false
		}
	}
	p.due = p.due.Add(length - length/pacerSpeedupDivisor)
	return true
}
