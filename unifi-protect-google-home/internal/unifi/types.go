// Package unifi is a minimal client for the UniFi Protect controller.
//
// Auth flow (UniFi OS):
//  1. POST /api/auth/login   { username, password }   → sets TOKEN cookie + X-CSRF-Token header
//  2. GET  /proxy/protect/api/bootstrap               → cameras, NVR, lastUpdateId
//  3. GET  /proxy/protect/api/cameras/{id}/snapshot   → JPEG
//
// RTSPS URLs are constructed from each camera's channels[].rtspAlias:
//
//	rtsps://<host>:7441/<rtspAlias>
package unifi

import "strings"

// Camera is the minimal projection of a Protect camera we care about.
type Camera struct {
	ID         string
	Name       string
	MAC        string
	Model      string
	Type       string
	Online     bool
	HasMic     bool
	HasSpeaker bool
	Channels   []Channel
}

// Channel is a stream quality variant exposed by a Protect camera.
type Channel struct {
	ID            int
	Name          string // "High", "Medium", "Low"
	Width         int
	Height        int
	FPS           int
	Bitrate       int
	RTSPAlias     string // empty if RTSP is disabled for this channel
	IsRTSPEnabled bool
}

// BestRTSPChannel returns the highest-resolution channel that has RTSP enabled,
// or nil if none.
func (c Camera) BestRTSPChannel() *Channel {
	var best *Channel
	for i := range c.Channels {
		ch := &c.Channels[i]
		if !ch.IsRTSPEnabled || ch.RTSPAlias == "" {
			continue
		}
		if best == nil || ch.Width*ch.Height > best.Width*best.Height {
			best = ch
		}
	}
	return best
}

// RTSPChannel returns the channel to stream for the given quality:
// "medium" or "low" pick the Protect channel of that name when RTSP is
// enabled on it; "high", an empty quality, or a named channel without RTSP
// fall back to BestRTSPChannel. Returns nil if no channel has RTSP enabled.
//
// Lower channels matter for Google displays: a Nest Hub (1024x600) or Hub
// Max (1280x800) gains nothing from a 2K/4K feed, while its keyframes are
// several times larger — slower to deliver over Wi-Fi and to decode, which
// is what a viewer waits for before the first picture.
func (c Camera) RTSPChannel(quality string) *Channel {
	if q := strings.ToLower(strings.TrimSpace(quality)); q == "medium" || q == "low" {
		for i := range c.Channels {
			ch := &c.Channels[i]
			if strings.EqualFold(ch.Name, q) && ch.IsRTSPEnabled && ch.RTSPAlias != "" {
				return ch
			}
		}
	}
	return c.BestRTSPChannel()
}
