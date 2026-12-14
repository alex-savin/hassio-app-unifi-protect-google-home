// Package webrtc creates pion PeerConnections that consume a streams.Stream
// and deliver media to Google Home.
//
// Google CameraStream WebRTC flow (Cloud-to-Cloud):
//  1. Google calls EXECUTE action.devices.commands.GetCameraStream.
//  2. We return cameraStreamSignalingUrl + ICE servers + cameraStreamProtocol="webrtc".
//  3. Google POSTs an SDP offer to the signaling URL.
//  4. We create a pion PeerConnection, attach a per-session track of the
//     stream, set the remote description, create an answer, gather ICE, and
//     return the answer.
//
// Trickle ICE is disabled — we wait for ICE gathering to complete (bounded
// by GatherTimeout) and return a full SDP answer, which is the simplest mode
// Google accepts.
package webrtc

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/pion/rtcp"
	pion "github.com/pion/webrtc/v4"

	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/streams"
)

// SignalingOffer is the SDP offer JSON Google posts to the signaling URL.
type SignalingOffer struct {
	SDP  string `json:"sdp"`
	Type string `json:"type"` // usually "offer"
}

// SignalingAnswer is the SDP answer we return to Google.
type SignalingAnswer struct {
	SDP  string `json:"sdp"`
	Type string `json:"type"` // "answer"
}

// ICEServer is the JSON shape Google expects in cameraStreamIceServers.
type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

// defaultGatherTimeout caps how long Negotiate waits for ICE gathering
// before answering with the candidates found so far. Gathering normally
// completes in tens of milliseconds; an unreachable STUN server would
// otherwise hold every answer for pion's full STUN timeout.
const defaultGatherTimeout = 2 * time.Second

// connectedReplayDelay is how long after the Connected state the first
// keyframe replay is sent; see Negotiate.
const connectedReplayDelay = 50 * time.Millisecond

// Factory builds Sessions on demand. Sessions own their lifecycle: each
// one closes itself (and releases its stream ref) when its peer connection
// fails or closes, so the Factory deliberately keeps no session list.
type Factory struct {
	ICEServers []ICEServer
	// GatherTimeout bounds the ICE gathering wait; 0 means
	// defaultGatherTimeout.
	GatherTimeout time.Duration
}

// NewFactory returns a Factory with a default Google STUN server.
func NewFactory() *Factory {
	return &Factory{
		ICEServers: []ICEServer{
			{URLs: []string{"stun:stun.l.google.com:19302"}},
		},
	}
}

// Session is one active WebRTC PeerConnection.
type Session struct {
	pc      *pion.PeerConnection
	release func()
	closed  bool
	mu      sync.Mutex
}

// Negotiate accepts Google's offer, acquires the stream, attaches a track,
// and returns the SDP answer (after ICE gathering completes).
func (f *Factory) Negotiate(ctx context.Context, s *streams.Stream, offer SignalingOffer) (*Session, SignalingAnswer, error) {
	if offer.SDP == "" {
		return nil, SignalingAnswer{}, errors.New("empty offer SDP")
	}
	start := time.Now()

	cfg := pion.Configuration{
		ICEServers: toPionICE(f.ICEServers),
	}
	// NewAPI registers pion's default interceptors (NACK responder, RTCP
	// reports); they only see the viewer's RTCP if it is read, which
	// readRTCP below does.
	api := pion.NewAPI()
	pc, err := api.NewPeerConnection(cfg)
	if err != nil {
		return nil, SignalingAnswer{}, fmt.Errorf("new peer: %w", err)
	}

	track, release, err := s.Acquire(ctx)
	if err != nil {
		_ = pc.Close()
		return nil, SignalingAnswer{}, fmt.Errorf("acquire stream: %w", err)
	}
	acquired := time.Since(start)
	sess := &Session{pc: pc, release: release}

	transceiver, err := pc.AddTransceiverFromTrack(track,
		pion.RTPTransceiverInit{Direction: pion.RTPTransceiverDirectionSendonly},
	)
	if err != nil {
		sess.Close()
		return nil, SignalingAnswer{}, fmt.Errorf("add track: %w", err)
	}
	go readRTCP(transceiver.Sender(), track, s.Name, start)

	pc.OnConnectionStateChange(func(state pion.PeerConnectionState) {
		log.Printf("webrtc[%s] state=%s (+%s)", s.Name, state.String(), time.Since(start).Round(time.Millisecond))
		switch state {
		case pion.PeerConnectionStateConnected:
			// Hand the viewer its keyframe without waiting for its first
			// RTCP. pion reports Connected just before the SRTP session
			// is up (writes until then are dropped), hence the short
			// delay; if this replay is lost anyway, readRTCP's triggers
			// still recover.
			time.AfterFunc(connectedReplayDelay, track.RequestKeyframe)
		// Disconnected is deliberately not handled: it's transient (a
		// Wi-Fi blip on the Hub bounces Disconnected → Connected), and
		// pion promotes it to Failed on its own if it doesn't recover.
		case pion.PeerConnectionStateFailed,
			pion.PeerConnectionStateClosed:
			sess.Close()
		}
	})

	if err := pc.SetRemoteDescription(pion.SessionDescription{
		Type: pion.SDPTypeOffer,
		SDP:  offer.SDP,
	}); err != nil {
		sess.Close()
		return nil, SignalingAnswer{}, fmt.Errorf("set remote: %w", err)
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		sess.Close()
		return nil, SignalingAnswer{}, fmt.Errorf("create answer: %w", err)
	}

	gathered := pion.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		sess.Close()
		return nil, SignalingAnswer{}, fmt.Errorf("set local: %w", err)
	}

	gatherTimeout := f.GatherTimeout
	if gatherTimeout <= 0 {
		gatherTimeout = defaultGatherTimeout
	}
	gatherTimer := time.NewTimer(gatherTimeout)
	defer gatherTimer.Stop()
	partial := false
	select {
	case <-gathered:
	case <-gatherTimer.C:
		// Answer with what we have: host candidates are gathered first,
		// and a LAN display reaches us through them (or peer-reflexive).
		partial = true
	case <-ctx.Done():
		sess.Close()
		return nil, SignalingAnswer{}, ctx.Err()
	}

	final := pc.LocalDescription()
	if final == nil {
		sess.Close()
		return nil, SignalingAnswer{}, errors.New("no local description after gather")
	}
	note := ""
	if partial {
		note = " (gather timed out, partial candidates)"
	}
	log.Printf("webrtc[%s] answer ready in %s (stream %s, %d candidate(s))%s",
		s.Name, time.Since(start).Round(time.Millisecond), acquired.Round(time.Millisecond),
		strings.Count(final.SDP, "a=candidate:"), note)

	return sess, SignalingAnswer{SDP: final.SDP, Type: "answer"}, nil
}

// readRTCP drains the viewer's RTCP. Reading is what runs pion's
// interceptors (the NACK responder retransmits lost packets only for NACKs
// read here), and it is how the bridge learns that the viewer needs a
// keyframe: the first RTCP packet proves the viewer's SRTP path is up —
// anything written before that was dropped — and PLI/FIR mean it lost the
// picture. Both are answered with a GOP replay. Returns when the sender
// stops.
func readRTCP(sender *pion.RTPSender, track streams.Track, name string, start time.Time) {
	first := true
	for {
		pkts, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		want := first
		for _, pkt := range pkts {
			switch pkt.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				want = true
			}
		}
		if first {
			first = false
			log.Printf("webrtc[%s] first RTCP from viewer (+%s)", name, time.Since(start).Round(time.Millisecond))
		}
		if want {
			track.RequestKeyframe()
		}
	}
}

// Close tears down the peer connection and releases the stream ref.
func (s *Session) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	if s.pc != nil {
		_ = s.pc.Close()
	}
	if s.release != nil {
		s.release()
	}
}

func toPionICE(in []ICEServer) []pion.ICEServer {
	out := make([]pion.ICEServer, 0, len(in))
	for _, s := range in {
		ps := pion.ICEServer{URLs: s.URLs}
		if s.Username != "" {
			ps.Username = s.Username
			ps.Credential = s.Credential
		}
		out = append(out, ps)
	}
	return out
}
