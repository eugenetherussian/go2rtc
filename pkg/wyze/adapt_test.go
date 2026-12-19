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

func TestWantResend(t *testing.T) {
	for _, tc := range []struct {
		param, model string
		want         bool
	}{
		{"", "HL_PAN3", true},
		{"", "HL_DB2", false},
		{"true", "HL_DB2", true},
		{"false", "HL_PAN3", false},
	} {
		if got := wantResend(tc.param, tc.model); got != tc.want {
			t.Errorf("wantResend(%q, %q) = %v, want %v", tc.param, tc.model, got, tc.want)
		}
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
