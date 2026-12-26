package wyze

import (
	"time"

	"github.com/AlexxIT/go2rtc/pkg/h264"
	"github.com/AlexxIT/go2rtc/pkg/h264/annexb"
	"github.com/AlexxIT/go2rtc/pkg/h265"
	"github.com/AlexxIT/go2rtc/pkg/tutk"
)

// fullSizes are the codes for a full size, in the order they are tried. A camera
// that doesn't have the size it's asked for sends 360p: a 2K camera does that for
// 1080p, and the Bulb Cam for the usual 2K.
var fullSizes = []uint8{FrameSize1080P, FrameSize2K, FrameSizeFloodlight}

const (
	// fullWait is how long a size gets before it's judged. Pictures of the size
	// before it can still be on their way.
	fullWait = 3 * time.Second

	// smallHeight is the height up to which a picture counts as 360p. The
	// Doorbell v2 sends 640x480 for it.
	smallHeight = 480
)

// sizeFinder finds the code of a camera's full size, for a model that isn't known.
type sizeFinder struct {
	index         int       // into fullSizes
	asked         time.Time // when the camera was last asked for a size
	width, height int       // of the last full picture since then, 0 if none came
}

func (f *sizeFinder) size() uint8 { return fullSizes[f.index] }

// restart begins the wait anew, after the camera was asked for something else.
func (f *sizeFinder) restart(now time.Time) {
	f.asked, f.width, f.height = now, 0, 0
}

func (f *sizeFinder) see(width, height int) { f.width, f.height = width, height }

// check judges the size asked for. next tells that the camera should be asked for
// size now, and done that the search is over. It ends with the first size again if
// all of them give 360p.
func (f *sizeFinder) check(now time.Time) (next, done bool) {
	if f.height == 0 || now.Sub(f.asked) < fullWait {
		return false, false
	}
	if min(f.width, f.height) > smallHeight {
		return false, true
	}
	done = f.index == len(fullSizes)-1
	f.index = (f.index + 1) % len(fullSizes)
	return true, done
}

// pictureSize reads the size from a full picture, or returns 0 if it has none.
func pictureSize(pkt *tutk.Packet) (width, height int) {
	payload := annexb.EncodeToAVCC(pkt.Payload)
	for len(payload) > 4 {
		size := int(payload[0])<<24 | int(payload[1])<<16 | int(payload[2])<<8 | int(payload[3])
		if size <= 0 || size > len(payload)-4 {
			break
		}
		unit := payload[4 : 4+size]
		payload = payload[4+size:]
		var w, h uint16
		switch pkt.Codec {
		case tutk.CodecH264:
			if sps := h264.DecodeSPS(unit); sps != nil {
				w, h = sps.Size()
			}
		case tutk.CodecH265:
			if sps := h265.DecodeSPS(unit); sps != nil {
				w, h = sps.Size()
			}
		}
		if h > 0 {
			return int(w), int(h)
		}
	}
	return 0, 0
}

// findSize looks for the full size of a model that isn't known, while the camera is
// asked for it.
func (p *Producer) findSize(pkt *tutk.Packet) {
	f := p.client.finder
	if f == nil || p.quality == FrameSize360P || p.client.adapt.small() {
		return
	}
	if pkt.IsKeyframe {
		if width, height := pictureSize(pkt); height > 0 {
			f.see(width, height)
		}
	}
	width, height := f.width, f.height
	now := time.Now()
	next, done := f.check(now)
	if next {
		p.client.full = f.size()
		f.restart(now)
		p.asked = now
		p.client.AskResolution(p.quality)
	}
	if done {
		p.client.finder = nil
		if p.OnFullSize != nil {
			p.OnFullSize(p.client.full, width, height)
		}
	}
}
