// Package setup serves an ingress-only configuration UI that lets the user
// discover a UniFi Protect controller on the LAN, validate credentials, and
// write the result back to the add-on options via the Supervisor API.
//
// The handlers are bound to a dedicated port (not the public 8099) so that
// the option-mutating endpoints are only reachable through Home Assistant's
// authenticated ingress proxy — never directly from the network.
package setup

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/brand"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/config"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/discovery"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/unifi"
)

// webFiles is the status page: index.html plus its stylesheet and script.
// Everything is served from the binary, with relative URLs, so the page
// works under the ingress path prefix and needs nothing from the internet.
//
//go:embed web
var webFiles embed.FS

const (
	// snapshotTTL is how long a camera thumbnail is reused. Every open
	// status page asks for each camera's thumbnail every 30 s; the cache
	// keeps several open tabs from multiplying the load on Protect.
	snapshotTTL = 10 * time.Second
	// publicCheckTimeout bounds the public-URL reachability check.
	publicCheckTimeout = 8 * time.Second
)

// healthTimeout bounds a /healthz check, under the HEALTHCHECK's 8 s curl
// limit so a slow check answers 503 with its reason instead of timing out.
// A variable so tests can shorten it.
var healthTimeout = 5 * time.Second

// Server hosts the ingress setup UI.
type Server struct {
	// SupervisorURL is the base URL for the Supervisor REST API. Defaults
	// to http://supervisor (the in-cluster DNS name used inside add-on
	// containers); override for tests.
	SupervisorURL string
	// Token is the Bearer token Supervisor injects via $SUPERVISOR_TOKEN.
	Token string
	// HTTP is the client used to call Supervisor. Defaults to a 15s client.
	HTTP *http.Client
	// ScanTimeout caps each UDP discovery run. Defaults to 5s.
	ScanTimeout time.Duration

	// status is a swappable provider of live runtime state. Wired via
	// SetStatus from cmd/bridge once bootstrap completes. nil until then
	// (the handler returns SetupMode=true).
	status atomic.Value // holds StatusProvider
	// applier hot-applies camera exposure changes to the running bridge.
	// nil when the bridge is in setup-only mode — the /api/cameras handler
	// then persists the change for the next restart.
	applier atomic.Value // holds applierBox
	// wsLogApplier hot-applies bridge.ws_event_log changes to the running
	// reconciler. nil in setup-only mode.
	wsLogApplier atomic.Value // holds wsLogApplierBox
	// snapshots serves camera thumbnails. nil in setup-only mode.
	snapshots atomic.Value // holds snapshotBox
	// health answers the Supervisor's watchdog. nil in setup-only mode.
	health atomic.Value // holds healthBox
	// notice says why the bridge is in setup-only mode (see SetNotice).
	notice atomic.Pointer[Notice]

	snapMu    sync.Mutex
	snapCache map[string]cachedSnapshot

	// publicClient performs the public-URL check; nil means a default
	// client. Tests override it.
	publicClient *http.Client
}

type cachedSnapshot struct {
	img []byte
	at  time.Time
}

// SetStatus registers a live status provider. Safe to call concurrently
// with HTTP handlers — the value is swapped atomically.
func (s *Server) SetStatus(p StatusProvider) {
	if s == nil {
		return
	}
	s.status.Store(statusBox{p})
}

// SetCameraApplier registers the live camera-allowlist applier. Safe to
// call concurrently with HTTP handlers.
func (s *Server) SetCameraApplier(a CameraAllowlistApplier) {
	if s == nil {
		return
	}
	s.applier.Store(applierBox{a})
}

// SetWSLogApplier registers the live ws-event-log-level applier. Safe to
// call concurrently with HTTP handlers.
func (s *Server) SetWSLogApplier(a WSLogApplier) {
	if s == nil {
		return
	}
	s.wsLogApplier.Store(wsLogApplierBox{a})
}

// SetSnapshots registers the camera-thumbnail source. Safe to call
// concurrently with HTTP handlers.
func (s *Server) SetSnapshots(p SnapshotProvider) {
	if s == nil {
		return
	}
	s.snapshots.Store(snapshotBox{p})
}

// SetHealth registers the running bridge's health check, which /healthz
// (the Supervisor's watchdog) runs. Safe to call concurrently with HTTP
// handlers.
func (s *Server) SetHealth(h HealthChecker) {
	if s == nil {
		return
	}
	s.health.Store(healthBox{h})
}

// SetNotice records why the bridge is not running yet. The status page
// shows it while no StatusProvider is registered.
func (s *Server) SetNotice(n Notice) {
	if s == nil {
		return
	}
	s.notice.Store(&n)
}

// statusBox lets us store a typed nil through atomic.Value without panic.
type statusBox struct{ p StatusProvider }

// applierBox is the same trick as statusBox, for CameraAllowlistApplier.
type applierBox struct{ a CameraAllowlistApplier }

// wsLogApplierBox boxes a WSLogApplier so atomic.Value can carry a typed nil.
type wsLogApplierBox struct{ a WSLogApplier }

// snapshotBox boxes a SnapshotProvider so atomic.Value can carry a typed nil.
type snapshotBox struct{ p SnapshotProvider }

// healthBox boxes a HealthChecker so atomic.Value can carry a typed nil.
type healthBox struct{ h HealthChecker }

func (s *Server) loadStatus() StatusProvider {
	v, _ := s.status.Load().(statusBox)
	return v.p
}

func (s *Server) loadApplier() CameraAllowlistApplier {
	v, _ := s.applier.Load().(applierBox)
	return v.a
}

func (s *Server) loadWSLogApplier() WSLogApplier {
	v, _ := s.wsLogApplier.Load().(wsLogApplierBox)
	return v.a
}

func (s *Server) loadSnapshots() SnapshotProvider {
	v, _ := s.snapshots.Load().(snapshotBox)
	return v.p
}

func (s *Server) loadHealth() HealthChecker {
	v, _ := s.health.Load().(healthBox)
	return v.h
}

// New returns a Server configured from the standard add-on environment.
// Returns nil when $SUPERVISOR_TOKEN is unset — i.e. when running outside
// the HA Supervisor (local dev, tests) — so callers can branch on nil.
func New() *Server {
	tok := os.Getenv("SUPERVISOR_TOKEN")
	if tok == "" {
		return nil
	}
	return &Server{
		SupervisorURL: "http://supervisor",
		Token:         tok,
		HTTP:          &http.Client{Timeout: 15 * time.Second},
		ScanTimeout:   5 * time.Second,
	}
}

// Routes returns the http.Handler with all setup endpoints mounted.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", staticHandler())
	mux.HandleFunc("GET /icon.svg", iconHandler)
	mux.HandleFunc("GET /healthz", s.healthHandler)
	mux.HandleFunc("/api/status", s.statusHandler)
	mux.HandleFunc("/api/discover", s.discoverHandler)
	mux.HandleFunc("/api/validate", s.validateHandler)
	mux.HandleFunc("/api/save", s.saveHandler)
	mux.HandleFunc("/api/cameras", s.camerasHandler)
	mux.HandleFunc("GET /api/cameras/{id}/snapshot", s.snapshotHandler)
	mux.HandleFunc("GET /api/public-check", s.publicCheckHandler)
	mux.HandleFunc("/api/log-settings", s.logSettingsHandler)
	return mux
}

// staticHandler serves the embedded page. Assets are revalidated on every
// load (they carry no version in their names), so an add-on update never
// leaves a stale script running against a newer API.
func staticHandler() http.Handler {
	sub, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err) // the embed directive guarantees the directory exists
	}
	files := http.FileServerFS(sub)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		files.ServeHTTP(w, r)
	})
}

// iconHandler serves the add-on icon, for the page header and favicon.
func iconHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.WriteString(w, brand.IconSVG)
}

// healthHandler is the Dockerfile HEALTHCHECK's check, on which the
// Supervisor's watchdog restarts the add-on (with its Watchdog switch on).
// It runs on this server because this server is up in every state, setup
// mode included. In setup mode it always answers 200: the bridge is waiting
// for settings or for the console, and a restart fixes neither; failing
// would restart the add-on every few minutes, and with rejected
// credentials each restart would be another failed UniFi OS login. Once
// the bridge runs, it answers 503 when the bridge's check fails.
func (s *Server) healthHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	h := s.loadHealth()
	if h == nil || s.loadStatus() == nil {
		_, _ = io.WriteString(w, "ok (setup mode)\n")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), healthTimeout)
	defer cancel()
	if err := h.Check(ctx); err != nil {
		log.Printf("watchdog: health check failed: %v", err)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	_, _ = io.WriteString(w, "ok\n")
}

// statusHandler returns a JSON snapshot of the running bridge. When no
// StatusProvider has been registered (bridge still initializing or running
// in setup-only mode), SetupMode is true and the other fields are zero.
func (s *Server) statusHandler(w http.ResponseWriter, r *http.Request) {
	var snap StatusSnapshot
	if p := s.loadStatus(); p != nil {
		snap = p.Status()
	} else {
		snap.SetupMode = true
		snap.Notice = s.notice.Load()
	}
	// Best-effort: enrich with the add-on version from Supervisor. Failures
	// here are non-fatal — the rest of the snapshot is still useful.
	if s.Token != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if info, err := s.supervisorJSON(ctx, http.MethodGet, "/addons/self/info", nil); err == nil {
			if data, ok := info["data"].(map[string]any); ok {
				if v, _ := data["version"].(string); v != "" {
					snap.Version = v
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) discoverHandler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.ScanTimeout+5*time.Second)
	defer cancel()
	devs, err := discovery.Scan(ctx, s.ScanTimeout)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if devs == nil {
		devs = []discovery.Device{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devs})
}

// validateRequest carries credentials submitted from the setup UI.
type validateRequest struct {
	Host      string `json:"host"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	VerifyTLS bool   `json:"verify_tls"`
}

// validateResponse is returned by /api/validate and /api/save (on the
// validation pass that happens before the write).
type validateResponse struct {
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
	NVRVersion string `json:"nvr_version,omitempty"`
	NVRMAC     string `json:"nvr_mac,omitempty"`
	Cameras    int    `json:"cameras"`
	CloudUser  bool   `json:"cloud_user"`
}

// probe logs in and bootstraps the controller. Returns a populated
// validateResponse — ok=false means a user-visible error is in resp.Error.
func probe(ctx context.Context, req validateRequest) validateResponse {
	if req.Host == "" || req.Username == "" || req.Password == "" {
		return validateResponse{Error: "host, username and password are required"}
	}
	cli := unifi.New(config.UniFi{
		Host:      req.Host,
		Username:  req.Username,
		Password:  req.Password,
		VerifyTLS: req.VerifyTLS,
	})
	if err := cli.Login(ctx); err != nil {
		return validateResponse{Error: withPrefix("login", err)}
	}
	cams, _, err := cli.Bootstrap(ctx)
	if err != nil {
		return validateResponse{Error: withPrefix("bootstrap", err)}
	}
	v, mac := cli.NVRInfo()
	resp := validateResponse{
		OK:         true,
		NVRVersion: v,
		NVRMAC:     mac,
		Cameras:    len(cams),
		CloudUser:  cli.AuthUserCloudOnly(),
	}
	if resp.CloudUser {
		resp.OK = false
		resp.Error = "this is a Ubiquiti cloud (SSO) account; create a local UniFi OS admin user with at least Viewer access to Protect"
	}
	return resp
}

// withPrefix names the failing step, unless the error already does.
func withPrefix(step string, err error) string {
	msg := err.Error()
	if strings.HasPrefix(msg, step+":") {
		return msg
	}
	return step + ": " + msg
}

func (s *Server) validateHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req validateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, validateResponse{Error: "bad request: " + err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, probe(ctx, req))
}

// saveRequest is the body of /api/save. When Restart is true the add-on
// container is restarted via Supervisor after the options write succeeds.
type saveRequest struct {
	validateRequest
	Restart bool `json:"restart"`
}

type saveResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (s *Server) saveHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req saveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, saveResponse{Error: "bad request: " + err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	// Always validate before writing — refuse to persist credentials that
	// would put the add-on into a failure loop.
	pr := probe(ctx, req.validateRequest)
	if !pr.OK {
		writeJSON(w, http.StatusOK, saveResponse{Error: pr.Error})
		return
	}

	if err := s.writeOptions(ctx, req.validateRequest); err != nil {
		writeJSON(w, http.StatusInternalServerError, saveResponse{Error: err.Error()})
		return
	}
	if req.Restart {
		if err := s.restartAddon(ctx); err != nil {
			writeJSON(w, http.StatusInternalServerError, saveResponse{Error: "restart: " + err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, saveResponse{OK: true})
}

// writeOptions merges the supplied UniFi credentials into the current
// add-on options and POSTs the result back to Supervisor. Other option
// groups (google.*, bridge.*) are left untouched.
func (s *Server) writeOptions(ctx context.Context, req validateRequest) error {
	info, err := s.supervisorJSON(ctx, http.MethodGet, "/addons/self/info", nil)
	if err != nil {
		return fmt.Errorf("supervisor info: %w", err)
	}
	data, _ := info["data"].(map[string]any)
	opts, _ := data["options"].(map[string]any)
	if opts == nil {
		opts = map[string]any{}
	}
	unifiOpts, _ := opts["unifi"].(map[string]any)
	if unifiOpts == nil {
		unifiOpts = map[string]any{}
	}
	unifiOpts["host"] = req.Host
	unifiOpts["username"] = req.Username
	unifiOpts["password"] = req.Password
	unifiOpts["verify_tls"] = req.VerifyTLS
	opts["unifi"] = unifiOpts

	// Supervisor validates optional URL fields (url?) against a URL regex
	// when the value is an empty string instead of treating "" as unset.
	// Strip known url? fields when blank so the POST passes validation.
	if bridgeOpts, ok := opts["bridge"].(map[string]any); ok {
		if v, ok := bridgeOpts["public_base_url"].(string); ok && v == "" {
			delete(bridgeOpts, "public_base_url")
		}
	}

	body, _ := json.Marshal(map[string]any{"options": opts})
	if _, err := s.supervisorJSON(ctx, http.MethodPost, "/addons/self/options", body); err != nil {
		return fmt.Errorf("save options: %w", err)
	}
	return nil
}

func (s *Server) restartAddon(ctx context.Context) error {
	_, err := s.supervisorJSON(ctx, http.MethodPost, "/addons/self/restart", nil)
	return err
}

// camerasRequest is the body of POST /api/cameras. ExposedCameraIDs is the
// new allow-list; nil/empty restores "all cameras allowed".
type camerasRequest struct {
	ExposedCameraIDs []string `json:"exposed_camera_ids"`
}

type camerasResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// camerasHandler persists the exposure allow-list to add-on options and
// hot-applies it to the running bridge so the change takes effect without
// a restart. Google sees the new device list on its next SYNC (we trigger
// RequestSync from the applier).
func (s *Server) camerasHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req camerasRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, camerasResponse{Error: "bad request: " + err.Error()})
		return
	}
	// Normalise: drop empties and de-dup.
	seen := map[string]bool{}
	ids := make([]string, 0, len(req.ExposedCameraIDs))
	for _, id := range req.ExposedCameraIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	if err := s.writeExposedCameras(ctx, ids); err != nil {
		writeJSON(w, http.StatusInternalServerError, camerasResponse{Error: err.Error()})
		return
	}
	if a := s.loadApplier(); a != nil {
		a.ApplyExposedCameras(ids)
	}
	writeJSON(w, http.StatusOK, camerasResponse{OK: true})
}

// writeExposedCameras merges bridge.exposed_cameras into the current
// add-on options. An empty slice writes an empty list (meaning "all
// cameras allowed" by the bridge's interpretation).
func (s *Server) writeExposedCameras(ctx context.Context, ids []string) error {
	info, err := s.supervisorJSON(ctx, http.MethodGet, "/addons/self/info", nil)
	if err != nil {
		return fmt.Errorf("supervisor info: %w", err)
	}
	data, _ := info["data"].(map[string]any)
	opts, _ := data["options"].(map[string]any)
	if opts == nil {
		opts = map[string]any{}
	}
	bridgeOpts, _ := opts["bridge"].(map[string]any)
	if bridgeOpts == nil {
		bridgeOpts = map[string]any{}
	}
	// JSON marshal []string -> []any so Supervisor sees a real list.
	list := make([]any, 0, len(ids))
	for _, id := range ids {
		list = append(list, id)
	}
	bridgeOpts["exposed_cameras"] = list
	if v, ok := bridgeOpts["public_base_url"].(string); ok && v == "" {
		delete(bridgeOpts, "public_base_url")
	}
	opts["bridge"] = bridgeOpts

	body, _ := json.Marshal(map[string]any{"options": opts})
	if _, err := s.supervisorJSON(ctx, http.MethodPost, "/addons/self/options", body); err != nil {
		return fmt.Errorf("save options: %w", err)
	}
	return nil
}

// supervisorJSON performs a Supervisor REST call and decodes the response.
// Returns the decoded JSON body or an error containing the upstream status.
func (s *Server) supervisorJSON(ctx context.Context, method, path string, body []byte) (map[string]any, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.SupervisorURL+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, string(bytes.TrimSpace(raw)))
	}
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return out, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// snapshotHandler serves a camera thumbnail as JPEG.
func (s *Server) snapshotHandler(w http.ResponseWriter, r *http.Request) {
	p := s.loadSnapshots()
	if p == nil {
		http.Error(w, "the bridge is not running", http.StatusServiceUnavailable)
		return
	}
	img, err := s.snapshot(r.Context(), p, r.PathValue("id"))
	switch {
	case errors.Is(err, ErrUnknownCamera):
		http.NotFound(w, r)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=10")
	_, _ = w.Write(img)
}

// snapshot returns a cached thumbnail younger than snapshotTTL, or fetches
// a new one. Only successful fetches are cached, and only for IDs the
// provider recognised, so the cache is bounded by the number of cameras.
func (s *Server) snapshot(ctx context.Context, p SnapshotProvider, id string) ([]byte, error) {
	s.snapMu.Lock()
	c, ok := s.snapCache[id]
	s.snapMu.Unlock()
	if ok && time.Since(c.at) < snapshotTTL {
		return c.img, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	img, err := p.CameraSnapshot(ctx, id)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	s.snapMu.Lock()
	if s.snapCache == nil {
		s.snapCache = map[string]cachedSnapshot{}
	}
	for k, v := range s.snapCache {
		if now.Sub(v.at) >= snapshotTTL {
			delete(s.snapCache, k)
		}
	}
	s.snapCache[id] = cachedSnapshot{img: img, at: now}
	s.snapMu.Unlock()
	return img, nil
}

// publicCheckResponse is the body of GET /api/public-check.
type publicCheckResponse struct {
	OK        bool   `json:"ok"`
	URL       string `json:"url,omitempty"`
	Status    int    `json:"status,omitempty"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
	Error     string `json:"error,omitempty"`
}

// publicCheckHandler fetches <public_base_url>/healthz the way Google
// would reach the bridge: through the user's DNS, reverse proxy and TLS
// certificate. It runs from the Home Assistant host, so a router without
// NAT loopback can fail it even when the URL works from the internet; the
// page says so.
func (s *Server) publicCheckHandler(w http.ResponseWriter, r *http.Request) {
	var base string
	if p := s.loadStatus(); p != nil {
		base = p.Status().Bridge.PublicBaseURL
	}
	if base == "" {
		writeJSON(w, http.StatusOK, publicCheckResponse{Error: "bridge.public_base_url is not set"})
		return
	}
	target := strings.TrimRight(base, "/") + "/healthz"
	out := publicCheckResponse{URL: target}

	ctx, cancel := context.WithTimeout(r.Context(), publicCheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		out.Error = err.Error()
		writeJSON(w, http.StatusOK, out)
		return
	}
	client := s.publicClient
	if client == nil {
		client = &http.Client{Timeout: publicCheckTimeout}
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drop the `Get "<url>":` prefix; the page shows the URL
		}
		out.Error = err.Error()
		writeJSON(w, http.StatusOK, out)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
	out.Status = resp.StatusCode
	out.LatencyMS = time.Since(start).Milliseconds()
	switch {
	case resp.StatusCode != http.StatusOK:
		out.Error = fmt.Sprintf("answered with HTTP %d", resp.StatusCode)
	case strings.TrimSpace(string(body)) != "ok":
		out.Error = "answered, but not as this bridge (check where the reverse proxy forwards to)"
	default:
		out.OK = true
	}
	writeJSON(w, http.StatusOK, out)
}

// ErrSupervisorUnavailable indicates the running process has no $SUPERVISOR_TOKEN.
var ErrSupervisorUnavailable = errors.New("supervisor token not set")

// logSettingsRequest is the body of POST /api/log-settings. WSEventLog
// is one of "off", "interesting", "all". Empty or unknown values fall
// back to "interesting" on both the persistence and the apply path.
type logSettingsRequest struct {
	WSEventLog string `json:"ws_event_log"`
}

type logSettingsResponse struct {
	OK         bool   `json:"ok"`
	WSEventLog string `json:"ws_event_log,omitempty"`
	Error      string `json:"error,omitempty"`
}

// logSettingsHandler persists bridge.ws_event_log via the Supervisor
// options API and hot-applies it to the running bridge. No restart.
func (s *Server) logSettingsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req logSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, logSettingsResponse{Error: "bad request: " + err.Error()})
		return
	}
	level := normalizeWSEventLog(req.WSEventLog)

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	if err := s.writeWSEventLog(ctx, level); err != nil {
		writeJSON(w, http.StatusInternalServerError, logSettingsResponse{Error: err.Error()})
		return
	}
	if a := s.loadWSLogApplier(); a != nil {
		a.ApplyWSEventLog(level)
	}
	writeJSON(w, http.StatusOK, logSettingsResponse{OK: true, WSEventLog: level})
}

// normalizeWSEventLog clamps an arbitrary user input to one of the three
// valid values. Empty / unknown -> "interesting".
func normalizeWSEventLog(s string) string {
	switch s {
	case "off", "all":
		return s
	default:
		return "interesting"
	}
}

// writeWSEventLog merges bridge.ws_event_log into the current add-on
// options via the Supervisor REST API. Same shape as writeExposedCameras.
func (s *Server) writeWSEventLog(ctx context.Context, level string) error {
	info, err := s.supervisorJSON(ctx, http.MethodGet, "/addons/self/info", nil)
	if err != nil {
		return fmt.Errorf("supervisor info: %w", err)
	}
	data, _ := info["data"].(map[string]any)
	opts, _ := data["options"].(map[string]any)
	if opts == nil {
		opts = map[string]any{}
	}
	bridgeOpts, _ := opts["bridge"].(map[string]any)
	if bridgeOpts == nil {
		bridgeOpts = map[string]any{}
	}
	bridgeOpts["ws_event_log"] = level
	if v, ok := bridgeOpts["public_base_url"].(string); ok && v == "" {
		delete(bridgeOpts, "public_base_url")
	}
	opts["bridge"] = bridgeOpts

	body, _ := json.Marshal(map[string]any{"options": opts})
	if _, err := s.supervisorJSON(ctx, http.MethodPost, "/addons/self/options", body); err != nil {
		return fmt.Errorf("save options: %w", err)
	}
	return nil
}
