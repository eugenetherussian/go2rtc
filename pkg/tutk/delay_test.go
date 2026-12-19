package tutk

import (
	"testing"
	"time"
)

func TestDelay(t *testing.T) {
	const begin = 1700000000
	at := func(ms int) time.Time { return time.UnixMilli(begin*1000 + int64(ms)) }
	var d delay
	// shot and come in milliseconds; the camera's clock is 44 s ahead.
	see := func(shot, come int) time.Duration {
		shot += 44000
		return d.update(at(come), uint32(begin+shot/1000), uint32(shot%1000*1000))
	}

	if got := see(0, 500); got != 0 {
		t.Fatal("the first frame is behind:", got)
	}
	if got := see(50, 3550); got != 3*time.Second {
		t.Fatal("a late frame:", got)
	}
	if got := see(4000, 4400); got != 0 {
		t.Fatal("caught up, fresher than ever:", got)
	}
	if got := see(4950, 5350); got != 0 {
		t.Fatal("on time:", got)
	}
	// A resolution change steps back within a second.
	see(5990, 6390)
	if got := see(5100, 7500); got != 2*time.Second {
		t.Fatal("after a resolution change:", got)
	}
	// The clock is set back by an hour.
	if got := see(8000-3600000, 8400); got != 0 {
		t.Fatal("clock set back:", got)
	}
	if got := see(9000-3600000, 10400); got != time.Second {
		t.Fatal("late by the new clock:", got)
	}
}

func TestDelayWithoutAClock(t *testing.T) {
	now := time.Unix(1700000000, 0)
	var unset delay
	for i := 0; i < 100; i++ {
		if got := unset.update(now.Add(time.Duration(i)*time.Second), 5, 0); got != 0 {
			t.Fatal("a camera whose clock isn't set:", got)
		}
	}
	var stuck delay // the field is the same in all frames
	for i := 0; i < 200; i++ {
		got := stuck.update(now.Add(time.Duration(i)*50*time.Millisecond), 1700000000, uint32(i%20*50000))
		if got > time.Second {
			t.Fatal("seconds that don't move:", got)
		}
	}
}
