package wyze

import (
	"net/url"
	"testing"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/tutk"
)

func TestAdapterStartsBelowTheTop(t *testing.T) {
	var a adapter
	if a.bitrate() != 180 {
		t.Fatalf("bitrate %d, want 180", a.bitrate())
	}
	c := &Client{}
	if _, bitrate := c.resolution(0); bitrate != 180 {
		t.Fatalf("HD bitrate %d, want 180", bitrate)
	}
	if _, bitrate := c.resolution(FrameSize360P); bitrate != BitrateSD {
		t.Fatalf("SD bitrate %d, want %d", bitrate, BitrateSD)
	}
}

func TestAdapterStepsDownAndUp(t *testing.T) {
	var a adapter
	now := time.Unix(0, 0)
	s := tutk.Stats{}
	step := func(packets, resent, broken int) bool {
		now = now.Add(adaptWindow)
		s.Packets += packets
		s.Resent += resent
		s.Broken += broken
		return a.check(now, s)
	}

	a.check(now, s) // starts the first window

	// A little loss keeps the bitrate.
	if step(1000, 50, 0) {
		t.Fatal("5% resent lowered the bitrate")
	}
	// Heavy loss lowers it, one step per window, down to the lowest.
	if !step(1000, 200, 0) || a.bitrate() != 120 {
		t.Fatalf("20%% resent: bitrate %d, want 120", a.bitrate())
	}
	if !step(1000, 0, 1) || a.bitrate() != 60 {
		t.Fatalf("a broken picture: bitrate %d, want 60", a.bitrate())
	}
	if step(1000, 500, 1) || a.bitrate() != 60 {
		t.Fatalf("went below the lowest: bitrate %d", a.bitrate())
	}

	// A clean link raises it again, but only after a while.
	for i := 0; i < int(adaptRaise/adaptWindow)-1; i++ {
		if step(1000, 10, 0) {
			t.Fatalf("raised after %d clean windows", i+1)
		}
	}
	if !step(1000, 10, 0) || a.bitrate() != 120 {
		t.Fatalf("after a clean while: bitrate %d, want 120", a.bitrate())
	}

	// Loss during the clean while starts the wait over.
	for i := 0; i < int(adaptRaise/adaptWindow)-1; i++ {
		step(1000, 0, 0)
	}
	if !step(1000, 300, 0) || a.bitrate() != 60 {
		t.Fatalf("heavy loss: bitrate %d, want 60", a.bitrate())
	}
}

func TestAdapterWaitsForAWholeWindow(t *testing.T) {
	var a adapter
	now := time.Unix(0, 0)
	a.check(now, tutk.Stats{})
	if a.check(now.Add(adaptWindow/2), tutk.Stats{Packets: 100, Broken: 5}) {
		t.Fatal("changed before the window ended")
	}
	if !a.check(now.Add(adaptWindow), tutk.Stats{Packets: 100, Broken: 5}) {
		t.Fatal("kept the bitrate after a window with broken pictures")
	}
}

func TestAdapterWhenVideoComesLate(t *testing.T) {
	var a adapter
	now := time.Unix(0, 0)
	a.check(now, tutk.Stats{})
	now = now.Add(time.Second) // less than a window
	if a.check(now, tutk.Stats{Behind: maxBehind}) {
		t.Fatal("a short delay changed the bitrate")
	}
	if !a.check(now, tutk.Stats{Behind: maxBehind + 1}) || a.bitrate() != 60 {
		t.Fatalf("late video: bitrate %d, want 60 at once", a.bitrate())
	}
	// It stays there while the video is late, and then goes up step by step.
	for i := 0; i < 5; i++ {
		now = now.Add(adaptWindow)
		if a.check(now, tutk.Stats{Behind: 10 * time.Second}) {
			t.Fatal("changed while the video is late")
		}
	}
	a.check(now.Add(time.Second), tutk.Stats{Behind: 10 * time.Second})
	now = now.Add(adaptWindow)
	if a.check(now, tutk.Stats{}) { // the camera has just skipped the late video
		t.Fatal("raised after a single picture on time")
	}
	for _, want := range []uint16{120, 180} {
		now = now.Add(adaptRaise)
		if !a.check(now, tutk.Stats{}) || a.bitrate() != want {
			t.Fatalf("on time again: bitrate %d, want %d", a.bitrate(), want)
		}
	}
}

func TestFixedBitrate(t *testing.T) {
	a := adapter{fixed: parseBitrate(url.Values{"bitrate": {"60"}})}
	now := time.Unix(0, 0)
	for i := 0; i < 10; i++ {
		now = now.Add(adaptWindow)
		late := time.Duration(i%2) * 10 * time.Second
		if a.check(now, tutk.Stats{Behind: late, Broken: i / 3}) || a.bitrate() != 60 {
			t.Fatal("a fixed bitrate changed:", a.bitrate())
		}
	}
	for in, want := range map[string]uint16{"": 0, "x": 0, "-1": 0, "180": 180, "9999": BitrateMax} {
		if got := parseBitrate(url.Values{"bitrate": {in}}); got != want {
			t.Errorf("bitrate %q: %d, want %d", in, got, want)
		}
	}
}

func TestAdapterFallsBackTo360P(t *testing.T) {
	c := &Client{adapt: adapter{fallback: true}}
	a := &c.adapt
	a.start(len(hdBitrates) - 1)
	now := time.Unix(0, 0)
	s := tutk.Stats{}
	step := func(missing int) bool { // of 100 packets
		now = now.Add(adaptWindow)
		s.Packets += 100 - missing
		s.Missing += missing
		if missing > 0 {
			s.Broken++
		}
		return a.check(now, s)
	}
	fall := func() {
		t.Helper()
		if step(50) || !step(50) || !a.small() {
			t.Fatal("360p must come after two bad windows, level", a.level)
		}
	}
	a.check(now, s)

	step(50)
	step(5) // a little loss in between starts over
	if step(50) || a.small() {
		t.Fatal("fell back after bad windows that weren't in a row")
	}
	step(5)
	fall()
	if size, bitrate := c.resolution(0); size != FrameSize360P || bitrate != BitrateSD {
		t.Fatalf("size %d, bitrate %d", size, bitrate)
	}
	if step(90) || !a.small() {
		t.Fatal("there is nothing below 360p")
	}

	// Each time HD fails again soon, it takes longer until the next try.
	for _, wait := range []time.Duration{smallWait, 2 * smallWait, 4 * smallWait, smallWaitMax, smallWaitMax} {
		for i := time.Duration(1); i < wait/adaptWindow; i++ {
			if step(1) {
				t.Fatalf("back to HD after %s, want %s", i*adaptWindow, wait)
			}
		}
		if !step(1) || a.small() || a.bitrate() != 60 {
			t.Fatalf("no HD at the lowest bitrate after %s", wait)
		}
		fall()
	}

	// Without the option, and with a fixed bitrate, the size never changes.
	for _, other := range []adapter{{}, {fixed: 60, fallback: true}} {
		other.start(9)
		s, now := tutk.Stats{}, time.Unix(0, 0)
		for i := 0; i < 5; i++ {
			other.check(now, s)
			now = now.Add(adaptWindow)
			s.Missing, s.Broken = s.Missing+100, s.Broken+1
		}
		if other.small() || other.bitrate() != 60 {
			t.Fatal("fell back without being asked to")
		}
	}
}
