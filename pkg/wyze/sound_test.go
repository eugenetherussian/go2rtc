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

func TestLastSoundIsPerCamera(t *testing.T) {
	// Cameras behind one base station can share its UID.
	porch, yard := &Client{uid: "UID", mac: "A"}, &Client{uid: "UID", mac: "B"}
	sounds.Store(porch.uid+porch.mac, sound{core.Codec{Name: core.CodecPCML, ClockRate: 16000, Channels: 1}, tutk.CodecPCML})
	t.Cleanup(sounds.Clear)

	got, ok := lastSound(porch)
	if !ok || got.codec.Name != core.CodecPCML || got.codec.ClockRate != 16000 || got.id != tutk.CodecPCML {
		t.Fatalf("porch: %+v, %v", got, ok)
	}
	if _, ok = lastSound(yard); ok {
		t.Fatal("a camera got another camera's sound")
	}
}

// Sound only goes past the track when the track has another format.
func TestSoundTrackFormat(t *testing.T) {
	pcml := &core.Codec{Name: core.CodecPCML, ClockRate: 16000, Channels: 1}
	p := &Producer{Connection: core.Connection{Medias: []*core.Media{
		{Kind: core.KindVideo, Direction: core.DirectionRecvonly, Codecs: []*core.Codec{{Name: core.CodecH264}}},
		{Kind: core.KindAudio, Direction: core.DirectionRecvonly, Codecs: []*core.Codec{pcml}},
	}}}
	if !p.hasTrack(&core.Codec{Name: core.CodecPCML, ClockRate: 16000, Channels: 1}) {
		t.Error("the same format has no track")
	}
	if p.hasTrack(&core.Codec{Name: core.CodecPCML, ClockRate: 8000, Channels: 1}) {
		t.Error("another rate has the track")
	}
	if (&Producer{}).hasTrack(pcml) {
		t.Error("no track, but it has one")
	}
}
