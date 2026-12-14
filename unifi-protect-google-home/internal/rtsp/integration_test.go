package rtsp

import (
	"context"
	"testing"
	"time"

	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/rtsptest"
)

// TestProducerStartsAgainstRTSPS checks DESCRIBE/SETUP/PLAY over RTSPS
// with the real gortsplib client, that a viewer track can be attached, and
// that Stop releases the session.
func TestProducerStartsAgainstRTSPS(t *testing.T) {
	cam := rtsptest.Start(t)
	p := NewProducer("cam-1", cam.URL, false)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if n := cam.Plays.Load(); n != 1 {
		t.Fatalf("camera PLAYs=%d want 1", n)
	}
	track, detach, err := p.NewTrack()
	if err != nil {
		t.Fatal(err)
	}
	if track.Kind().String() != "video" {
		t.Fatalf("track kind = %s, want video", track.Kind())
	}
	// Let a few frames flow through the decode callback; the camera sends
	// a keyframe right after PLAY, so the GOP cache must be primed.
	time.Sleep(300 * time.Millisecond)
	p.fan.mu.Lock()
	cached := len(p.fan.gop)
	p.fan.mu.Unlock()
	if cached == 0 {
		t.Fatal("no GOP cached after the camera's keyframe")
	}
	detach()
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.NewTrack(); err == nil {
		t.Fatal("NewTrack succeeded on a stopped producer")
	}
}

// TestProducerStopUnderLoad: Stop must return while RTP callbacks are
// running. gortsplib's Close waits for the in-flight callback, so a
// callback that needs a lock Stop holds would deadlock — the 0.5.0
// producer did exactly that, wedging the camera's WebRTC stream until
// the add-on restarted.
func TestProducerStopUnderLoad(t *testing.T) {
	cam := rtsptest.StartGOP(t, 2)
	// Keep each callback in flight for 10 ms (a third of every frame
	// interval) so Stop reliably lands while one is running.
	hook := func() { time.Sleep(10 * time.Millisecond) }
	callbackHook.Store(&hook)
	t.Cleanup(func() { callbackHook.Store(nil) })
	p := NewProducer("cam-1", cam.URL, false)
	for i := 0; i < 15; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		if err := p.Start(ctx); err != nil {
			cancel()
			t.Fatalf("start %d: %v", i, err)
		}
		_, detach, err := p.NewTrack()
		if err != nil {
			cancel()
			t.Fatalf("track %d: %v", i, err)
		}
		time.Sleep(40 * time.Millisecond)
		detach()
		cancel()
		done := make(chan struct{})
		go func() {
			_ = p.Stop()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("Stop deadlocked on iteration %d", i)
		}
	}
}
