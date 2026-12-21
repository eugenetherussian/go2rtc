package wyze

import (
	"testing"

	"github.com/AlexxIT/go2rtc/pkg/core"
	"github.com/AlexxIT/go2rtc/pkg/tutk"
)

func TestSoundCodecs(t *testing.T) {
	for _, c := range []struct {
		id       byte
		name     string
		rate     uint32
		channels uint8
	}{
		{tutk.CodecPCML, core.CodecPCML, 16000, 1},
		{tutk.CodecPCMA, core.CodecPCMA, 8000, 1},
		{codecOutdoor, core.CodecPCMA, 16000, 1},
		{tutk.CodecPCMU, core.CodecPCMU, 8000, 1},
		{tutk.CodecAACADTS, core.CodecAAC, 16000, 1},
		{tutk.CodecOpus, core.CodecOpus, 48000, 2},
	} {
		got := soundCodec(c.id, c.rate, c.channels)
		if got == nil || got.Name != c.name || got.ClockRate != c.rate || got.Channels != c.channels {
			t.Errorf("0x%02x: %+v", c.id, got)
		}
	}
	if got := soundCodec(tutk.CodecH264, 16000, 1); got != nil {
		t.Errorf("video was taken for sound: %+v", got)
	}
}
