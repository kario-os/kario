package shell

import (
	"testing"
	"time"
)

// A loop latency sample still queued when a measurement's last pump ended
// is not the next measurement's: it waited through what the test did in
// between (TestHostileApps/toolong counted one of 0.45 s, waiting through
// a collection and an app's start). Here the loop's last closure runs past
// the pump's end, the samples posted meanwhile wait 300 ms for the next
// pump, and none counts for the measurement it makes.
func TestHostilePumpLeavesQueuedSamplesOut(t *testing.T) {
	r := &hostileRig{t: t, c: &Core{ev: make(chan func(), 512)}}
	for range 5 {
		r.c.ev <- func() { time.Sleep(200 * time.Millisecond) }
		r.pump(20 * time.Millisecond)
		if len(r.c.ev) > 0 {
			break
		}
	}
	if len(r.c.ev) == 0 {
		t.Fatal("no sample left queued: the case tells nothing")
	}
	r.loop, r.gen = nil, r.gen+1
	time.Sleep(300 * time.Millisecond)
	r.pump(50 * time.Millisecond)
	if m := quantile(r.loop, 1); m > 250*time.Millisecond {
		t.Fatalf("a sample queued before the measurement counted: %v", m)
	}
}
