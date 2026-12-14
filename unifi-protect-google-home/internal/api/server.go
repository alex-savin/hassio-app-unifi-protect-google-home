// the optional admin endpoints.
package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/ghome"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/hls"
	mp4srv "github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/mp4"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/oauth"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/streams"
	wrtc "github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/webrtc"
)

// Server hosts every public HTTP endpoint. Everything mounted here is
// reachable from the internet (the user reverse-proxies this listener so
// Google can call the fulfillment URL), so each route must either be
// authenticated or carry an HMAC-signed token. LAN-only conveniences like
// the discovery scan live on the ingress-only setup server instead.
type Server struct {
	PublicBaseURL     string
	StreamTokenSecret []byte

	OAuth    *oauth.Server
	Fulfill  *ghome.Handler
	Registry *streams.Registry
	WebRTC   *wrtc.Factory
	HLS      *hls.Server
	MP4      *mp4srv.Server

	// Allowed reports whether a camera is currently exposed to Google.
	// Checked on every signaling request so a URL minted just before the
	// user hid the camera cannot start a session. nil allows all.
	Allowed func(camID string) bool
}

// Request body caps for the public endpoints. Generous for real traffic
// (an SDP offer is a few KB, an intent request rarely tens of KB) while
// keeping a hostile client from streaming an unbounded body.
const (
	maxOAuthBody  = 64 << 10
	maxIntentBody = 1 << 20
	maxSignalBody = 256 << 10
)

// limitBody caps the request body at n bytes.
func limitBody(n int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, n)
		next.ServeHTTP(w, r)
	})
}

// Routes returns an http.Handler with all endpoints mounted.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/oauth/authorize", limitBody(maxOAuthBody, http.HandlerFunc(s.OAuth.Authorize)))
	mux.Handle("/oauth/token", limitBody(maxOAuthBody, http.HandlerFunc(s.OAuth.Token)))
	mux.Handle("/smarthome", s.authMiddleware(limitBody(maxIntentBody, s.Fulfill)))
	mux.Handle("/webrtc/signal", limitBody(maxSignalBody, http.HandlerFunc(s.signalHandler)))
	if s.HLS != nil {
		mux.HandleFunc("/hls/", s.hlsHandler)
	}
	if s.MP4 != nil {
		mux.HandleFunc("/mp4/", s.mp4Handler)
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

// authMiddleware validates the OAuth bearer token Google sends on fulfillment.
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		if !strings.HasPrefix(h, "Bearer ") {
			http.Error(w, "missing bearer", http.StatusUnauthorized)
			return
		}
		tok := strings.TrimPrefix(h, "Bearer ")
		if err := s.OAuth.Validate(tok); err != nil {
			http.Error(w, "invalid token", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// warmFor is how long a stream warmed by WarmStream stays up waiting for
// the viewer's offer. Google posts the offer within a second or two of
// fetching the stream URL; displays that fetch every camera's URL for a
// grid but never open some of them release theirs after this.
const warmFor = 15 * time.Second

// WarmStream starts the camera's upstream in the background so that the
// WebRTC offer Google is about to post finds it connected, with a keyframe
// cached. No-op for unknown cameras.
func (s *Server) WarmStream(camID string) {
	if s.Registry == nil {
		return
	}
	if st, ok := s.Registry.Get(camID); ok {
		st.Warm(warmFor)
	}
}

// SignalingURL builds a signed, short-lived URL Google will POST the SDP offer to.
func (s *Server) SignalingURL(camID string) (string, error) {
	exp := time.Now().Add(2 * time.Minute).Unix()
	tok := s.signToken(purposeSignal, camID, exp)
	return fmt.Sprintf("%s/webrtc/signal?cam=%s&exp=%d&t=%s",
		strings.TrimRight(s.PublicBaseURL, "/"), camID, exp, tok), nil
}

// HLSURL builds a signed, longer-lived URL pointing at the camera's HLS
// playlist. The expiry is generous (1 h) because mobile players keep a
// playlist URL around across reloads and a too-short window forces the
// Home app to refetch the EXECUTE response mid-playback.
//
// The token lives in the URL path (not the query string) so the relative
// segment URIs gohlslib emits inside the playlist automatically inherit
// it without any rewriting.
func (s *Server) HLSURL(camID string) (string, error) {
	exp := time.Now().Add(1 * time.Hour).Unix()
	tok := s.signToken(purposeHLS, camID, exp)
	return fmt.Sprintf("%s/hls/%s/%d/%s/index.m3u8",
		strings.TrimRight(s.PublicBaseURL, "/"), camID, exp, tok), nil
}

// ProgressiveMP4URL builds the camera's stream URL plus a bearer token
// suitable for Google's CameraStream `cameraStreamAuthToken` field.
//
// Google passes the auth token in the Authorization header on the GET to
// `cameraStreamAccessUrl`, so we keep the URL itself clean of credentials
// and embed the expiry + HMAC inside the token.
//
// Token format: "<unix-exp>.<base64url-hmac(camID|exp)>".
func (s *Server) ProgressiveMP4URL(camID string) (url string, token string, err error) {
	exp := time.Now().Add(1 * time.Hour).Unix()
	sig := s.signToken(purposeMP4, camID, exp)
	url = fmt.Sprintf("%s/mp4/%s/stream.mp4",
		strings.TrimRight(s.PublicBaseURL, "/"), camID)
	token = fmt.Sprintf("%d.%s", exp, sig)
	return url, token, nil
}

// Token purposes. Each protocol's tokens sign their purpose, so one
// cannot be replayed against another: an hour-long HLS URL (whose token
// sits in the path, and so in proxy access logs) or MP4 bearer token must
// not open a WebRTC session, whose signaling URLs are meant to live two
// minutes.
const (
	purposeSignal = "signal"
	purposeHLS    = "hls"
	purposeMP4    = "mp4"
)

func (s *Server) signToken(purpose, camID string, exp int64) string {
	mac := hmac.New(sha256.New, s.StreamTokenSecret)
	_, _ = fmt.Fprintf(mac, "%s|%s|%d", purpose, camID, exp)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) verifyToken(purpose, camID, expStr, tok string) error {
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil {
		return errors.New("bad exp")
	}
	if time.Now().Unix() > exp {
		return errors.New("token expired")
	}
	want := s.signToken(purpose, camID, exp)
	if !hmac.Equal([]byte(want), []byte(tok)) {
		return errors.New("bad signature")
	}
	return nil
}

// signalHandler accepts the SDP offer from Google and returns an SDP answer.
//
// Chromecast / Nest Hub clients issue a CORS preflight (OPTIONS) from
// https://www.gstatic.com before the actual POST, so we must answer it with
// the standard Access-Control-Allow-* headers. The URL itself is already
// HMAC-token-protected, so the CORS origin check adds no real security.
func (s *Server) signalHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
	w.Header().Set("Access-Control-Max-Age", "600")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Every rejection is logged: a display that asked for a stream
	// (EXECUTE) and then shows nothing is otherwise impossible to tell
	// apart from one that never posted its offer.
	q := r.URL.Query()
	camID := q.Get("cam")
	if err := s.verifyToken(purposeSignal, camID, q.Get("exp"), q.Get("t")); err != nil {
		log.Printf("signaling: rejected offer for camera %q: %v", camID, err)
		http.Error(w, "unauthorized: "+err.Error(), http.StatusUnauthorized)
		return
	}
	stream, ok := s.Registry.Get(camID)
	if !ok || (s.Allowed != nil && !s.Allowed(camID)) {
		log.Printf("signaling: rejected offer for camera %s: no stream registered or camera not exposed", camID)
		http.Error(w, "unknown camera", http.StatusNotFound)
		return
	}

	var raw map[string]any
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		log.Printf("signaling: rejected offer for camera %s: bad JSON: %v", camID, err)
		http.Error(w, "bad offer", http.StatusBadRequest)
		return
	}
	offerSDP, shape := extractOfferSDP(raw)
	if offerSDP == "" {
		log.Printf("signaling: empty offer (keys=%v)", mapKeys(raw))
		http.Error(w, "bad offer: no sdp", http.StatusBadRequest)
		return
	}
	log.Printf("signaling: camera %s offer shape=%s (sdp %d bytes)", camID, shape, len(offerSDP))

	_, answer, err := s.WebRTC.Negotiate(r.Context(), stream, wrtc.SignalingOffer{SDP: offerSDP, Type: "offer"})
	if err != nil {
		log.Printf("signaling: camera %s negotiate: %v", camID, err)
		http.Error(w, "negotiate: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(buildAnswer(shape, answer.SDP))
}

// signalingShape is the request style used by the calling client. Each
// shape has a corresponding response style so the client can decode the
// answer it expects.
type signalingShape int

const (
	// shapeTypeSDP is the RFC-WebRTC shape: {"type":"offer","sdp":"..."}.
	// Used by Cast/Hub Max.
	shapeTypeSDP signalingShape = iota
	// shapeActionSDP is the Google Smart Home / Scrypted shape:
	// {"action":"offer","sdp":"..."}. Used by the Home phone app.
	shapeActionSDP
	// shapeOffer is the simplest shape from Google's published samples:
	// {"offer":"<sdp string>"}.
	shapeOffer
)

func (s signalingShape) String() string {
	switch s {
	case shapeActionSDP:
		return "action+sdp"
	case shapeOffer:
		return "offer"
	default:
		return "type+sdp"
	}
}

func extractOfferSDP(raw map[string]any) (string, signalingShape) {
	if v, ok := raw["action"].(string); ok && strings.EqualFold(v, "offer") {
		if sdp, ok := raw["sdp"].(string); ok && sdp != "" {
			return sdp, shapeActionSDP
		}
	}
	if v, ok := raw["offer"].(string); ok && v != "" {
		return v, shapeOffer
	}
	if sdp, ok := raw["sdp"].(string); ok && sdp != "" {
		return sdp, shapeTypeSDP
	}
	return "", shapeTypeSDP
}

func buildAnswer(shape signalingShape, sdp string) map[string]any {
	switch shape {
	case shapeActionSDP:
		return map[string]any{"action": "answer", "sdp": sdp}
	case shapeOffer:
		return map[string]any{"answer": sdp}
	default:
		return map[string]any{"type": "answer", "sdp": sdp}
	}
}

func mapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// hlsHandler validates the path-embedded HMAC token and forwards the
// request to the HLS server with the token segments stripped so gohlslib
// sees a clean "/<camID>/<rest>" path.
//
// Path layout: /hls/<camID>/<exp>/<sig>/<rest>
func (s *Server) hlsHandler(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/hls/")
	parts := strings.SplitN(trimmed, "/", 4)
	if len(parts) < 4 {
		http.Error(w, "bad hls path", http.StatusBadRequest)
		return
	}
	camID, expStr, sig, rest := parts[0], parts[1], parts[2], parts[3]
	if err := s.verifyToken(purposeHLS, camID, expStr, sig); err != nil {
		http.Error(w, "unauthorized: "+err.Error(), http.StatusUnauthorized)
		return
	}
	r2 := *r
	u := *r.URL
	u.Path = "/" + camID + "/" + rest
	r2.URL = &u
	s.HLS.ServeHTTP(w, &r2)
}

// mp4Handler validates the bearer token Google passes in the Authorization
// header, then forwards the request to the progressive_mp4 server.
//
// URL layout: /mp4/<camID>/stream.mp4
// Authorization: Bearer <exp>.<hmac>
//
// We accept GET (Google's normal path) and also tolerate the rare HEAD
// the Test Suite uses for capability probes.
func (s *Server) mp4Handler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/mp4/")
	parts := strings.SplitN(trimmed, "/", 2)
	if len(parts) < 2 {
		http.Error(w, "bad mp4 path", http.StatusBadRequest)
		return
	}
	camID := parts[0]

	hdr := r.Header.Get("Authorization")
	tok := strings.TrimPrefix(hdr, "Bearer ")
	if tok == hdr || tok == "" {
		http.Error(w, "missing bearer", http.StatusUnauthorized)
		return
	}
	dot := strings.IndexByte(tok, '.')
	if dot <= 0 {
		http.Error(w, "bad token", http.StatusUnauthorized)
		return
	}
	expStr, sig := tok[:dot], tok[dot+1:]
	if err := s.verifyToken(purposeMP4, camID, expStr, sig); err != nil {
		http.Error(w, "unauthorized: "+err.Error(), http.StatusUnauthorized)
		return
	}

	r2 := *r
	u := *r.URL
	u.Path = "/" + camID + "/" + parts[1]
	r2.URL = &u
	s.MP4.ServeHTTP(w, &r2)
}
