package wyze

import (
	"sync"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/tutk"
)

// hdBitrates are the bitrates asked for in HD, best first. Wyze's own clients
// ask for 180 by default, not the camera's top value of 240. On a weak Wi-Fi
// link, the top value loses so many packets that the video freezes.
var hdBitrates = []uint16{0xB4, 0x78, 0x3C} // 180, 120, 60

const (
	adaptWindow = 5 * time.Second // how long the loss is measured before a decision
	adaptRaise  = 5 * time.Second // how long the link stays clean before the bitrate goes up again
	adaptResent = 0.10            // share of packets sent again that counts as heavy loss

	// 360p, for when even the lowest HD bitrate is too much
	smallAfter   = 2                // windows in a row that lose too much, before it's used
	smallMissing = 0.10             // share of packets that never came, which is too much
	smallClean   = 0.02             // the share at which the link counts as good again
	smallWait    = 30 * time.Second // how long it must be good before HD is tried again
	smallWaitMax = 4 * time.Minute  // the same if HD keeps failing
	smallAgain   = 2 * time.Minute  // HD failed if 360p is needed again this soon
)

// maxBehind is how late the video may come. A camera that can't send its video
// fast enough may keep it and send it late, instead of losing it: behind a base
// station the picture can fall 40 seconds behind.
const maxBehind = 2 * time.Second

// lastLevels has the level that each camera had last, by UID and MAC. Its next
// connection starts there.
var lastLevels sync.Map

// adapter lowers the bitrate while the link loses many packets or the video
// comes late, and raises it again once the link has been clean for a while, as
// Wyze's own clients do. With fallback, it goes on to 360p below the lowest bitrate.
type adapter struct {
	fixed    uint16 // the bitrate to stay at, or 0
	fallback bool   // whether 360p may be used

	level int           // index into hdBitrates, or the one after the last for 360p
	since time.Time     // when the current window began
	base  tutk.Stats    // what had arrived when it began
	late  bool          // the video came late in the current window
	clean time.Duration // how long the link has been clean
	bad   int           // windows in a row that lost too much at the lowest bitrate
	wait  time.Duration // how long 360p stays at least
	left  time.Time     // when 360p was last left
}

// small tells whether the camera is asked for 360p instead of HD.
func (a *adapter) small() bool {
	return a.fixed == 0 && a.level >= len(hdBitrates)
}

// start sets the level to begin with.
func (a *adapter) start(level int) {
	a.level = min(level, a.lowest())
	a.wait = smallWait
}

func (a *adapter) lowest() int {
	if a.fallback {
		return len(hdBitrates)
	}
	return len(hdBitrates) - 1
}

func (a *adapter) bitrate() uint16 {
	if a.fixed != 0 {
		return a.fixed
	}
	if a.small() {
		return BitrateSD
	}
	return hdBitrates[a.level]
}

// check returns true when the bitrate changed and the camera should be told.
func (a *adapter) check(now time.Time, s tutk.Stats) bool {
	if a.fixed != 0 {
		return false
	}
	if a.since.IsZero() {
		a.since, a.base = now, s
		return false
	}
	// Late video goes to the lowest bitrate at once: the change only shows after
	// everything that is still on its way.
	a.late = a.late || s.Behind > maxBehind
	if lowest := len(hdBitrates) - 1; a.late && a.level < lowest {
		a.level, a.clean, a.late = lowest, 0, false
		a.since, a.base = now, s
		return true
	}
	if now.Sub(a.since) < adaptWindow {
		return false
	}

	broken := s.Broken - a.base.Broken
	givenUp := s.GivenUp - a.base.GivenUp
	resent := s.Resent - a.base.Resent
	packets := s.Packets - a.base.Packets
	missing := s.Missing - a.base.Missing
	late := a.late
	a.since, a.base, a.late = now, s, false

	tooMuch := func(share float64) bool {
		return late || float64(missing) > share*float64(packets+missing)
	}
	if a.small() {
		if tooMuch(smallClean) {
			a.clean = 0
			return false
		}
		if a.clean += adaptWindow; a.clean < a.wait {
			return false
		}
		a.level--
		a.clean, a.bad, a.left = 0, 0, now
		return true
	}

	heavy := late || broken > 0 || givenUp > 0 || (packets > 0 && float64(resent) > adaptResent*float64(packets))
	if heavy {
		a.clean = 0
		if a.level < len(hdBitrates)-1 {
			a.level++
			a.bad = 0
			return true
		}
		if !tooMuch(smallMissing) {
			a.bad = 0
			return false
		}
		if a.bad++; !a.fallback || a.bad < smallAfter {
			return false
		}
		if !a.left.IsZero() && now.Sub(a.left) < smallAgain {
			a.wait = min(2*a.wait, smallWaitMax)
		} else {
			a.wait = smallWait
		}
		a.level++
		return true
	}
	a.bad = 0

	a.clean += adaptWindow
	if a.clean >= adaptRaise && a.level > 0 {
		a.level--
		a.clean = 0
		return true
	}
	return false
}
