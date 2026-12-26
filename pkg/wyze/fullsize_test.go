package wyze

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/tutk"
	"github.com/stretchr/testify/require"
)

// findWith searches with a camera that sends 360p for all codes but good.
func findWith(good uint8) (asked []uint8, found uint8, took time.Duration) {
	begin := time.Now()
	f := &sizeFinder{asked: begin}
	asked = []uint8{f.size()}
	for now := begin; ; now = now.Add(100 * time.Millisecond) {
		since := now.Sub(f.asked)
		if since == 500*time.Millisecond {
			f.see(640, 360) // from before
		}
		if since == time.Second && f.size() == good {
			f.see(2560, 1440)
		}
		next, done := f.check(now)
		if next {
			asked = append(asked, f.size())
			f.restart(now)
		}
		if done {
			return asked, f.size(), now.Sub(begin)
		}
	}
}

func TestFindFullSize(t *testing.T) {
	for _, c := range []struct {
		good  uint8
		asked []uint8
	}{
		{FrameSize1080P, []uint8{0}},
		{FrameSize2K, []uint8{0, 3}},
		{FrameSizeFloodlight, []uint8{0, 3, 4}},
	} {
		asked, found, took := findWith(c.good)
		require.Equal(t, c.asked, asked)
		require.Equal(t, c.good, found)
		require.Equal(t, time.Duration(len(c.asked))*fullWait, took)
	}
	asked, found, _ := findWith(99) // none works
	require.Equal(t, []uint8{0, 3, 4, 0}, asked)
	require.Equal(t, uint8(FrameSize1080P), found)
}

func TestFindWaitsForAPicture(t *testing.T) {
	now := time.Now()
	f := &sizeFinder{asked: now}
	next, done := f.check(now.Add(time.Minute))
	require.False(t, next || done)
	f.see(640, 480) // the Doorbell v2's 360p
	next, done = f.check(now.Add(time.Minute))
	require.True(t, next)
	require.False(t, done)
}

func TestFullSizeOfTheURL(t *testing.T) {
	for _, c := range []struct {
		model, full string
		want        uint8
	}{
		{"HL_CAM4", "", FrameSize2K}, {"HL_CFL2", "", FrameSizeFloodlight}, {"HL_NEW", "", FrameSize1080P},
		{"HL_NEW", "find", FrameSize1080P}, {"HL_NEW", "3", FrameSize2K}, {"HL_NEW", "4", FrameSizeFloodlight},
		{"HL_NEW", "bad", FrameSize1080P},
	} {
		client := &Client{model: c.model}
		client.setFull(c.full)
		size, _ := client.resolution(0)
		require.Equal(t, c.want, size, c)
		require.Equal(t, c.full == "find", client.finder != nil)
		size, _ = client.resolution(FrameSize360P)
		require.Equal(t, uint8(FrameSize360P), size)
	}
}

func TestPictureSize(t *testing.T) {
	const start = "\x00\x00\x00\x01"
	sps, err := base64.StdEncoding.DecodeString("Z0IAMukAUAHjQgAAB9IAAOqcCAA=")
	require.NoError(t, err)
	picture := &tutk.Packet{Codec: tutk.CodecH264, Payload: []byte(start + string(sps) + start + "\x68\xee\x3c\x80" + start + "\x65\x88\x84")}
	width, height := pictureSize(picture)
	require.Equal(t, 2560, width)
	require.Equal(t, 1920, height)

	for _, payload := range []string{"", "\x00", start, start + "\x65\x88\x84", start + "\x67"} {
		width, height = pictureSize(&tutk.Packet{Codec: tutk.CodecH264, Payload: []byte(payload)})
		require.Zero(t, width+height)
	}
}
