package webrtc

import (
	"context"
	"testing"
	"time"

	pion "github.com/pion/webrtc/v4"

	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/rtsp"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/rtsptest"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/streams"
)

// TestViewerGetsKeyframeWithoutWaitingForCamera is the startup-latency
// regression test. The camera sends a keyframe on PLAY and then only every
// 10 s — like a Protect channel with a long keyframe interval. The PLAY
// keyframe reaches the bridge before the viewer's ICE/DTLS handshake is
// done, and pion drops everything written before that; without the GOP
// replay the viewer could not start decoding until the camera's next
// keyframe, 10 s later.
func TestViewerGetsKeyframeWithoutWaitingForCamera(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end WebRTC session")
	}
	cam := rtsptest.StartGOP(t, 300) // 30 fps → keyframes 10 s apart
	stream := streams.NewStream("cam", rtsp.NewProducer("cam", cam.URL, false))

	// The viewer: a recv-only H.264 peer, standing in for a Nest display.
	rx, err := pion.NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rx.Close() }()
	if _, err := rx.AddTransceiverFromKind(pion.RTPCodecTypeVideo,
		pion.RTPTransceiverInit{Direction: pion.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	keyframe := make(chan time.Duration, 1)
	rx.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) {
		for {
			pkt, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			if carriesIDR(pkt.Payload) {
				keyframe <- time.Since(start)
				return
			}
		}
	})

	offer, err := rx.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := pion.GatheringCompletePromise(rx)
	if err := rx.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, answer, err := offlineFactory().Negotiate(ctx, stream, SignalingOffer{SDP: rx.LocalDescription().SDP, Type: "offer"})
	if err != nil {
		t.Fatalf("negotiate: %v", err)
	}
	defer sess.Close()
	if err := rx.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer.SDP}); err != nil {
		t.Fatal(err)
	}

	select {
	case d := <-keyframe:
		t.Logf("first keyframe at the viewer %s after the offer", d.Round(time.Millisecond))
	case <-time.After(4 * time.Second):
		t.Fatal("viewer got no keyframe within 4 s; it is waiting for the camera's next one")
	}
}

// carriesIDR reports whether an H.264 RTP payload carries (the start of)
// an IDR slice: as a single NAL unit, inside a STAP-A, or as the first
// FU-A fragment.
func carriesIDR(p []byte) bool {
	if len(p) == 0 {
		return false
	}
	switch p[0] & 0x1F {
	case 5:
		return true
	case 24: // STAP-A: 2-byte size before each NAL unit
		for i := 1; i+2 < len(p); {
			size := int(p[i])<<8 | int(p[i+1])
			i += 2
			if i < len(p) && p[i]&0x1F == 5 {
				return true
			}
			i += size
		}
	case 28: // FU-A
		return len(p) > 1 && p[1]&0x80 != 0 && p[1]&0x1F == 5
	}
	return false
}
