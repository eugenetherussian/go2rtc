package tutk

import (
	"testing"
	"time"
)

// Sound that starts a second after the video starts a second later on its timeline.
func TestLateSoundJoinsTheVideo(t *testing.T) {
	var video, sound tsTracker
	start := time.Now()
	video.update(500000)
	video.update(550000) // 50 ms of video
	video.at = start

	sound.join(&video, start.Add(time.Second))
	if got := sound.update(123456); got != 1050000 {
		t.Fatalf("the sound starts at %d µs, want 1050000", got)
	}
	if got := sound.update(143456); got != 1070000 {
		t.Fatalf("then %d µs, want 1070000", got)
	}

	// Once started, it keeps its own timeline.
	sound.join(&video, start.Add(5*time.Second))
	if got := sound.update(163456); got != 1090000 {
		t.Fatalf("then %d µs, want 1090000", got)
	}
}

func TestTheFirstOneStartsAtZero(t *testing.T) {
	var video, sound tsTracker
	video.join(&sound, time.Now())
	if got := video.update(777); got != 0 {
		t.Fatalf("started at %d", got)
	}
}
