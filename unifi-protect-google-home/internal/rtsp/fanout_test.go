package rtsp

import (
	"sync"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

var testCodec = webrtc.RTPCodecCapability{
	MimeType:    webrtc.MimeTypeH264,
	ClockRate:   90000,
	SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
}

// capture is a viewer's wire: it records the RTP timestamp of the last
// packet of every access unit (pion marks it) written to a bound track.
type capture struct {
	mu     sync.Mutex
	frames []uint32
}

func (c *capture) WriteRTP(h *rtp.Header, _ []byte) (int, error) {
	if h.Marker {
		c.mu.Lock()
		c.frames = append(c.frames, h.Timestamp)
		c.mu.Unlock()
	}
	return 0, nil
}

func (c *capture) Write(b []byte) (int, error) { return len(b), nil }

func (c *capture) got() []uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]uint32(nil), c.frames...)
}

// fakeContext binds a track the way a connected PeerConnection would.
type fakeContext struct{ w *capture }

func (fakeContext) CodecParameters() []webrtc.RTPCodecParameters {
	return []webrtc.RTPCodecParameters{{RTPCodecCapability: testCodec, PayloadType: 102}}
}
func (fakeContext) HeaderExtensions() []webrtc.RTPHeaderExtensionParameter { return nil }
func (fakeContext) SSRC() webrtc.SSRC                                      { return 1 }
func (fakeContext) SSRCRetransmission() webrtc.SSRC                        { return 0 }
func (fakeContext) SSRCForwardErrorCorrection() webrtc.SSRC                { return 0 }
func (f fakeContext) WriteStream() webrtc.TrackLocalWriter                 { return f.w }
func (fakeContext) ID() string                                             { return "ctx" }
func (fakeContext) RTCPReader() interceptor.RTCPReader                     { return nil }

// attach adds a bound viewer track to f and returns its wire.
func attach(t *testing.T, f *fanout) (*Track, *capture) {
	t.Helper()
	sample, err := webrtc.NewTrackLocalStaticSample(testCodec, "video", "cam")
	if err != nil {
		t.Fatal(err)
	}
	w := &capture{}
	if _, err := sample.Bind(fakeContext{w: w}); err != nil {
		t.Fatal(err)
	}
	tr := &Track{TrackLocalStaticSample: sample, fan: f}
	f.add(tr)
	return tr, w
}

func frame(keyframe bool, n byte) media.Sample {
	nal := []byte{0x41, 0x9a, n} // non-IDR slice
	if keyframe {
		nal = []byte{0x65, 0x88, n} // IDR slice
	}
	return media.Sample{Data: encodeAnnexB([][]byte{nal}), Duration: 33 * time.Millisecond}
}

// TestFanoutReplayToRequesterOnly: a keyframe request replays the cached
// GOP (keyframe first) to that viewer alone, with compressed timestamps,
// and is rate-limited.
func TestFanoutReplayToRequesterOnly(t *testing.T) {
	var f fanout
	a, wa := attach(t, &f)
	_, wb := attach(t, &f)

	f.write(frame(true, 0), true)
	f.write(frame(false, 1), false)
	f.write(frame(false, 2), false)
	if n := len(wa.got()); n != 3 {
		t.Fatalf("viewer A got %d live frames, want 3", n)
	}

	a.RequestKeyframe()
	ga := wa.got()
	if len(ga) != 6 {
		t.Fatalf("viewer A got %d frames after replay, want 3 live + 3 replayed", len(ga))
	}
	if n := len(wb.got()); n != 3 {
		t.Fatalf("viewer B got %d frames, want 3 (replay must not reach it)", n)
	}
	// Replayed frames are 1 ms (90 ticks) apart so the viewer decodes them
	// back to back instead of re-living the GOP at real speed.
	for i := 4; i < 6; i++ {
		if d := ga[i] - ga[i-1]; d != 90 {
			t.Errorf("replayed frame %d spacing = %d ticks, want 90", i, d)
		}
	}

	a.RequestKeyframe() // within minReplayInterval: ignored
	if n := len(wa.got()); n != 6 {
		t.Fatalf("second request within %s replayed again (%d frames)", minReplayInterval, n)
	}
}

// TestFanoutCacheAnchorsOnKeyframe: frames before the first keyframe are
// not replayable, a new keyframe restarts the cache, and an oversized GOP
// is dropped until the next keyframe.
func TestFanoutCacheAnchorsOnKeyframe(t *testing.T) {
	var f fanout
	a, wa := attach(t, &f)

	f.write(frame(false, 1), false)
	f.write(frame(false, 2), false)
	a.RequestKeyframe()
	if n := len(wa.got()); n != 2 {
		t.Fatalf("replay without a cached keyframe sent frames (%d total)", n)
	}

	f.write(frame(true, 3), true)
	f.write(frame(false, 4), false)
	f.write(frame(true, 5), true) // new GOP: cache restarts here
	if got := len(f.gop); got != 1 {
		t.Fatalf("cached GOP length = %d after a new keyframe, want 1", got)
	}

	for i := 0; i < maxGOPFrames; i++ {
		f.write(frame(false, byte(i)), false)
	}
	if got := len(f.gop); got != 0 {
		t.Fatalf("oversized GOP kept %d frames, want it dropped", got)
	}
	f.write(frame(false, 0), false)
	if got := len(f.gop); got != 0 {
		t.Fatal("frame cached without a keyframe after overflow")
	}
	f.write(frame(true, 0), true)
	if got := len(f.gop); got != 1 {
		t.Fatalf("cache did not restart on keyframe after overflow (len %d)", got)
	}
}

// TestFanoutDetachedTrackGetsNothing: a removed viewer gets neither live
// frames nor replays.
func TestFanoutDetachedTrackGetsNothing(t *testing.T) {
	var f fanout
	a, wa := attach(t, &f)
	f.write(frame(true, 0), true)
	f.remove(a)
	f.write(frame(false, 1), false)
	a.RequestKeyframe()
	if n := len(wa.got()); n != 1 {
		t.Fatalf("detached viewer got %d frames, want only the one before detaching", n)
	}
}
