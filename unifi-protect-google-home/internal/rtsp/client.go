// Package rtsp implements a streams.Producer that pulls an RTSP/RTSPS feed
// using gortsplib and forwards H.264 access units to pion WebRTC tracks
// via TrackLocalStaticSample.
//
// We do no transcoding. Audio is intentionally not forwarded — Protect cameras
// emit AAC, which WebRTC does not accept. Video-only is the supported mode.
//
// Why samples instead of raw RTP forwarding: pion's outbound RTP path has a
// hardcoded 1200-byte MTU (see pion/webrtc/v4 constants.go outboundMTU). RTSP
// sources typically emit 1450-byte RTP packets sized for Ethernet UDP, which
// fail SRTP/ICE buffer checks with io.ErrShortBuffer. By depacketizing to
// H.264 access units and writing them through TrackLocalStaticSample, pion's
// internal H.264 payloader fragments NALUs into FU-A packets that respect
// the outbound MTU.
//
// Fast start: every viewer gets its own track, and the producer caches the
// access units since the most recent keyframe (one GOP). pion silently
// discards everything written to a track before that viewer's ICE/DTLS
// handshake completes — including the keyframe Protect sends when the RTSP
// session starts — so without help a new viewer could only start decoding at
// the camera's next keyframe, up to a whole keyframe interval later. When the
// viewer's media path comes up (and whenever it reports picture loss) the
// cached GOP is replayed to that viewer alone, with compressed timestamps, so
// the picture appears at once and is already at the live edge.
package rtsp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	gortsplib "github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/streams"
)

// annexBStartCode is the 4-byte Annex-B NALU start prefix.
var annexBStartCode = []byte{0x00, 0x00, 0x00, 0x01}

// h264NALUTypeIDR is the NAL unit type for an instantaneous decoder refresh
// (key frame). When we see one, we prepend SPS/PPS so downstream decoders
// (Chromecast / Google Home displays) have parameter sets to initialize.
const h264NALUTypeIDR = 5

const (
	// maxGOPBytes / maxGOPFrames bound the cached GOP. A replay is sent to
	// the viewer in one burst; past this size the burst would cost more
	// (Wi-Fi loss, decoder catch-up) than waiting for the next keyframe, so
	// the cache is dropped until the next keyframe arrives.
	maxGOPBytes  = 4 << 20
	maxGOPFrames = 600

	// replayFrameGap is the RTP timestamp spacing of replayed frames: the
	// viewer decodes them back to back and lands on the live edge instead
	// of playing a GOP's worth of the past at real speed.
	replayFrameGap = time.Millisecond

	// minReplayInterval rate-limits replays per viewer. Receivers repeat
	// PLIs while they wait for a keyframe; one replay answers them all.
	minReplayInterval = time.Second
)

// callbackHook, when set (tests only), runs inside the RTP callback for
// every decoded access unit. Tests use it to widen the window in which a
// callback is in flight while the producer is being stopped.
var callbackHook atomic.Pointer[func()]

// Producer is a streams.Producer backed by an RTSP/RTSPS source. Once
// started it keeps the upstream alive — reconnecting with backoff when the
// camera drops — until Stop is called or the start context is cancelled.
// Viewer tracks survive reconnects, so attached PeerConnections resume
// instead of freezing on the last frame.
type Producer struct {
	URL       string
	StreamID  string
	VerifyTLS bool

	// mu guards client, codec and closed. It is never held across
	// client.Close and never taken by the RTP callback: gortsplib's Close
	// waits for an in-flight callback to return, so a callback that
	// blocked on a lock held around Close would deadlock teardown.
	mu     sync.Mutex
	client *gortsplib.Client
	codec  webrtc.RTPCodecCapability
	closed bool

	fan fanout
}

// NewProducer returns an idle Producer. URL must be rtsp:// or rtsps://.
func NewProducer(streamID, url string, verifyTLS bool) *Producer {
	return &Producer{URL: url, StreamID: streamID, VerifyTLS: verifyTLS}
}

// Start opens the RTSP session, locates an H.264 video media, and begins
// forwarding access units to viewer tracks in a background goroutine.
func (p *Producer) Start(ctx context.Context) error {
	started := time.Now()
	c, videoFormat, err := p.connect()
	if err != nil {
		return err
	}
	log.Printf("rtsp[%s] connected in %s", p.StreamID, time.Since(started).Round(time.Millisecond))

	p.mu.Lock()
	p.client = c
	p.codec = webrtc.RTPCodecCapability{
		MimeType:    webrtc.MimeTypeH264,
		ClockRate:   90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=" + profileLevelIDFromSPS(videoFormat.SPS),
	}
	p.closed = false // producers are restartable (Acquire → release → Acquire)
	p.mu.Unlock()

	go p.run(ctx, c)
	return nil
}

// NewTrack attaches a new viewer. Its track only carries frames written
// after this call; RequestKeyframe backfills the current GOP.
func (p *Producer) NewTrack() (streams.Track, func(), error) {
	p.mu.Lock()
	codec, closed := p.codec, p.closed
	p.mu.Unlock()
	if closed || codec.MimeType == "" {
		return nil, nil, errors.New("producer not running")
	}
	sample, err := webrtc.NewTrackLocalStaticSample(codec, "video", p.StreamID)
	if err != nil {
		return nil, nil, fmt.Errorf("new track: %w", err)
	}
	t := &Track{TrackLocalStaticSample: sample, fan: &p.fan}
	p.fan.add(t)
	return t, func() { p.fan.remove(t) }, nil
}

// connect dials the source, finds the H.264 media, and starts playback.
// Decoded access units go to the fan-out, so sessions created by
// reconnects feed the tracks the viewers already hold.
func (p *Producer) connect() (*gortsplib.Client, *format.H264, error) {
	u, err := base.ParseURL(p.URL)
	if err != nil {
		return nil, nil, fmt.Errorf("parse url: %w", err)
	}

	protocol := gortsplib.ProtocolTCP
	c := &gortsplib.Client{
		TLSConfig: &tls.Config{InsecureSkipVerify: !p.VerifyTLS}, //nolint:gosec
		Protocol:  &protocol,
		Scheme:    u.Scheme,
		Host:      u.Host,
	}
	if err := c.Start(); err != nil {
		return nil, nil, fmt.Errorf("rtsp start: %w", err)
	}

	desc, _, err := c.Describe(u)
	if err != nil {
		c.Close()
		return nil, nil, fmt.Errorf("describe: %w", err)
	}

	var videoMedia *description.Media
	var videoFormat *format.H264
	for _, medi := range desc.Medias {
		for _, forma := range medi.Formats {
			if h264, ok := forma.(*format.H264); ok {
				videoMedia = medi
				videoFormat = h264
				break
			}
		}
		if videoFormat != nil {
			break
		}
	}
	if videoFormat == nil {
		c.Close()
		return nil, nil, errors.New("no H.264 video track in RTSP stream")
	}

	if err := c.SetupAll(desc.BaseURL, []*description.Media{videoMedia}); err != nil {
		c.Close()
		return nil, nil, fmt.Errorf("setup: %w", err)
	}

	rtpDec, err := videoFormat.CreateDecoder()
	if err != nil {
		c.Close()
		return nil, nil, fmt.Errorf("create h264 decoder: %w", err)
	}

	sps := videoFormat.SPS
	pps := videoFormat.PPS

	var (
		lastTS      uint32
		haveTS      bool
		fallback    = 33 * time.Millisecond // ~30fps default for the first sample
		playedAt    time.Time
		sawKeyframe bool
	)

	// A new session's frames must not extend a GOP cached from the
	// previous one: they do not reference its frames.
	p.fan.resetGOP()

	c.OnPacketRTP(videoMedia, videoFormat, func(pkt *rtp.Packet) {
		au, err := rtpDec.Decode(pkt)
		if err != nil {
			if errors.Is(err, rtph264.ErrMorePacketsNeeded) ||
				errors.Is(err, rtph264.ErrNonStartingPacketAndNoPrevious) {
				return
			}
			log.Printf("rtsp[%s] decode: %v", p.StreamID, err)
			return
		}

		if h := callbackHook.Load(); h != nil {
			(*h)()
		}

		// Inject SPS/PPS before any IDR so downstream decoders can init.
		au = injectParamSets(au, sps, pps)
		keyframe := containsIDR(au)
		if keyframe && !sawKeyframe {
			sawKeyframe = true
			log.Printf("rtsp[%s] first keyframe %s after PLAY", p.StreamID, time.Since(playedAt).Round(time.Millisecond))
		}

		// Compute sample duration from RTP timestamp delta (90kHz clock).
		var dur time.Duration
		if haveTS {
			delta := int32(pkt.Timestamp - lastTS) //nolint:gosec // wrap is intentional
			if delta <= 0 {
				dur = fallback
			} else {
				dur = time.Duration(delta) * time.Second / 90000
			}
		} else {
			dur = fallback
		}
		lastTS = pkt.Timestamp
		haveTS = true

		p.fan.write(media.Sample{Data: encodeAnnexB(au), Duration: dur}, keyframe)
	})

	playedAt = time.Now()
	if _, err := c.Play(nil); err != nil {
		c.Close()
		return nil, nil, fmt.Errorf("play: %w", err)
	}

	return c, videoFormat, nil
}

// run watches the current session and reconnects when it dies while
// consumers are still attached. It exits when ctx is cancelled (last
// consumer released) or Stop is called.
func (p *Producer) run(ctx context.Context, c *gortsplib.Client) {
	const maxBackoff = 30 * time.Second
	backoff := time.Second
	for {
		connectedAt := time.Now()
		errCh := make(chan error, 1)
		go func() { errCh <- c.Wait() }()
		select {
		case <-ctx.Done():
			c.Close()
			return
		case err := <-errCh:
			if err != nil && ctx.Err() == nil && !p.isClosed() {
				log.Printf("rtsp[%s] session ended: %v", p.StreamID, err)
			}
		}
		if time.Since(connectedAt) > 30*time.Second {
			backoff = time.Second
		}

		for {
			if ctx.Err() != nil || p.isClosed() {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < maxBackoff {
				backoff *= 2
			}
			nc, _, err := p.connect()
			if err != nil {
				log.Printf("rtsp[%s] reconnect: %v", p.StreamID, err)
				continue
			}
			// ctx, not just closed: Start resets closed when the stream is
			// restarted, and this loop belongs to the previous run, whose
			// ctx was cancelled before Stop.
			p.mu.Lock()
			stale := p.closed || ctx.Err() != nil
			if !stale {
				p.client = nc
			}
			p.mu.Unlock()
			if stale {
				nc.Close()
				return
			}
			log.Printf("rtsp[%s] reconnected", p.StreamID)
			c = nc
			break
		}
	}
}

func (p *Producer) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// Stop terminates the RTSP session and the reconnect loop.
func (p *Producer) Stop() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	c := p.client
	p.client = nil
	p.mu.Unlock()

	// Outside p.mu: Close waits for the RTP callback (see Producer.mu).
	if c != nil {
		c.Close()
	}
	p.fan.resetGOP()
	return nil
}

// Track is one viewer's track: its own packetizer, sequence numbers and
// timestamps, so a replay to it does not disturb other viewers.
type Track struct {
	*webrtc.TrackLocalStaticSample
	fan *fanout

	lastReplay time.Time // guarded by fan.mu
}

// RequestKeyframe replays the cached GOP to this viewer. See package doc.
func (t *Track) RequestKeyframe() { t.fan.replay(t) }

// fanout delivers access units to every attached viewer track and keeps
// the GOP cache. Its lock is the only one the RTP callback takes.
type fanout struct {
	mu     sync.Mutex
	tracks map[*Track]struct{}
	// gop holds the access units since the last keyframe, gop[0] being the
	// keyframe; empty when there is nothing replayable.
	gop      []media.Sample
	gopBytes int
}

func (f *fanout) add(t *Track) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tracks == nil {
		f.tracks = make(map[*Track]struct{})
	}
	f.tracks[t] = struct{}{}
}

func (f *fanout) remove(t *Track) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.tracks, t)
}

func (f *fanout) resetGOP() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gop = f.gop[:0]
	f.gopBytes = 0
}

// write caches s and sends it to every viewer. Writes to a viewer whose
// handshake has not completed are dropped by pion; RequestKeyframe makes
// up for them.
func (f *fanout) write(s media.Sample, keyframe bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cacheLocked(s, keyframe)
	for t := range f.tracks {
		// An error means the viewer's PeerConnection is closing; its
		// session detaches the track on its own.
		_ = t.WriteSample(s)
	}
}

func (f *fanout) cacheLocked(s media.Sample, keyframe bool) {
	if keyframe {
		f.gop = f.gop[:0]
		f.gopBytes = 0
	} else if len(f.gop) == 0 {
		return // nothing to anchor this frame to until the next keyframe
	}
	if len(f.gop) >= maxGOPFrames || f.gopBytes+len(s.Data) > maxGOPBytes {
		f.gop = f.gop[:0]
		f.gopBytes = 0
		return
	}
	f.gop = append(f.gop, s)
	f.gopBytes += len(s.Data)
}

// replay sends the cached GOP to t alone. Holding f.mu for the burst keeps
// live frames from interleaving with it, so the frame after the replay is
// exactly the one that follows the cache.
func (f *fanout) replay(t *Track) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.tracks[t]; !ok || len(f.gop) == 0 {
		return
	}
	now := time.Now()
	if now.Sub(t.lastReplay) < minReplayInterval {
		return
	}
	t.lastReplay = now
	last := len(f.gop) - 1
	for i, s := range f.gop {
		if i < last {
			s.Duration = replayFrameGap
		}
		if err := t.WriteSample(s); err != nil {
			return
		}
	}
}

// containsIDR reports whether the access unit carries an IDR slice.
func containsIDR(au [][]byte) bool {
	for _, nalu := range au {
		if len(nalu) > 0 && nalu[0]&0x1F == h264NALUTypeIDR {
			return true
		}
	}
	return false
}

// encodeAnnexB concatenates NAL units with 4-byte Annex-B start codes.
func encodeAnnexB(au [][]byte) []byte {
	size := 0
	for _, nalu := range au {
		size += 4 + len(nalu)
	}
	out := make([]byte, 0, size)
	for _, nalu := range au {
		out = append(out, annexBStartCode...)
		out = append(out, nalu...)
	}
	return out
}

// injectParamSets prepends SPS/PPS to the access unit if it contains an IDR
// and the AU doesn't already carry parameter sets. Returns the AU unchanged
// if no IDR is present or SPS/PPS are unavailable.
func injectParamSets(au [][]byte, sps, pps []byte) [][]byte {
	if len(sps) == 0 || len(pps) == 0 {
		return au
	}
	hasIDR, hasSPS, hasPPS := false, false, false
	for _, nalu := range au {
		if len(nalu) == 0 {
			continue
		}
		switch nalu[0] & 0x1F {
		case h264NALUTypeIDR:
			hasIDR = true
		case 7: // SPS
			hasSPS = true
		case 8: // PPS
			hasPPS = true
		}
	}
	if !hasIDR || (hasSPS && hasPPS) {
		return au
	}
	prefix := make([][]byte, 0, 2+len(au))
	if !hasSPS {
		prefix = append(prefix, sps)
	}
	if !hasPPS {
		prefix = append(prefix, pps)
	}
	return append(prefix, au...)
}
