package wyze

import (
	"testing"

	"github.com/AlexxIT/go2rtc/pkg/core"
	"github.com/AlexxIT/go2rtc/pkg/tutk"
)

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
