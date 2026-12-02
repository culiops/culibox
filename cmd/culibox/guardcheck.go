package main

import (
	"context"
	"time"
)

// guardCheckEvery is how often the box layer compares each checked mount of a
// box that has sessions with the host (#400). One pass is a handful of stat
// calls and no docker call, so a box whose guard was replaced is flagged within
// about this long.
const guardCheckEvery = 5 * time.Second

// startGuardCheck runs c.CheckGuards every `every` in the background and
// returns the step that cancels the running pass and waits (bounded, like the
// other background steps) for the goroutine to end, so nothing runs after it
// returns unless a pass is stuck. The first pass is one interval in.
func startGuardCheck(c interface{ CheckGuards(context.Context) }, every time.Duration) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				c.CheckGuards(ctx)
			}
		}
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(retentionStopWait): // a stat stuck on a dead mount must not hold the shutdown
		}
	}
}
