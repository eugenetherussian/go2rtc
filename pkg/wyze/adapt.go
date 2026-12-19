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
// Wyze's own clients do.
type adapter struct {
	fixed uint16        // the bitrate to stay at, or 0
	level int           // index into hdBitrates
	since time.Time     // when the current window began
	base  tutk.Stats    // what had arrived when it began
	late  bool          // the video came late in the current window
	clean time.Duration // how long the link has been clean
}

func (a *adapter) bitrate() uint16 {
	if a.fixed != 0 {
		return a.fixed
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
	late := a.late
	a.since, a.base, a.late = now, s, false

	heavy := late || broken > 0 || givenUp > 0 || (packets > 0 && float64(resent) > adaptResent*float64(packets))
	if heavy {
		a.clean = 0
		if a.level < len(hdBitrates)-1 {
			a.level++
			return true
		}
		return false
	}

	a.clean += adaptWindow
	if a.clean >= adaptRaise && a.level > 0 {
		a.level--
		a.clean = 0
		return true
	}
	return false
}
