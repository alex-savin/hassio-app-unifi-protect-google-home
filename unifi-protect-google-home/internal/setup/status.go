package setup

import (
	"context"
	"errors"
)

// StatusSnapshot is the JSON payload returned by GET /api/status. It is a
// best-effort, point-in-time view of the running bridge. Fields stay zero
// when the bridge has not finished bootstrapping yet (setup-only mode).
type StatusSnapshot struct {
	// Version is the add-on version reported by Supervisor (`/addons/self/info`).
	// Filled in by the status handler, not the provider.
	Version string `json:"version,omitempty"`
	// SetupMode is true when the bridge has not loaded a valid config and
	// is only serving the setup UI. The frontend uses this to highlight
	// the configure-credentials section.
	SetupMode bool `json:"setup_mode"`
	// Notice says why the bridge is in setup mode (see SetNotice). Only
	// set while SetupMode is true.
	Notice  *Notice      `json:"notice,omitempty"`
	UniFi   UniFiStatus  `json:"unifi"`
	Cameras []CameraInfo `json:"cameras"`
	Google  GoogleStatus `json:"google"`
	Bridge  BridgeStatus `json:"bridge"`
}

// UniFiStatus captures the configured controller and live connection state.
type UniFiStatus struct {
	Host       string `json:"host,omitempty"`
	Connected  bool   `json:"connected"`
	NVRMAC     string `json:"nvr_mac,omitempty"`
	NVRVersion string `json:"nvr_version,omitempty"`
}

// CameraInfo is one entry in StatusSnapshot.Cameras.
type CameraInfo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Model    string `json:"model,omitempty"`
	Online   bool   `json:"online"`
	Doorbell bool   `json:"doorbell"`
	// Exposed reports whether this camera is currently advertised to
	// Google Home. When false the camera is hidden from SYNC and refused
	// at EXECUTE — the user has explicitly opted it out of cloud
	// playback via the ingress "Camera exposure" panel.
	Exposed bool `json:"exposed"`
	// Streamable is true when the bridge has an RTSP channel to stream
	// for this camera. A camera without one is still listed in Google
	// Home but cannot play.
	Streamable bool `json:"streamable"`
	// Channel, Width and Height describe the Protect channel the bridge
	// streams (chosen by bridge.stream_quality). Empty if not streamable.
	Channel string `json:"channel,omitempty"`
	Width   int    `json:"width,omitempty"`
	Height  int    `json:"height,omitempty"`
}

// GoogleStatus describes the Google Home / HomeGraph integration.
type GoogleStatus struct {
	// HomeGraphEnabled mirrors options.google.enable_homegraph (defaults true).
	HomeGraphEnabled bool `json:"homegraph_enabled"`
	// HomeGraphConfigured is true when a service-account JSON parsed successfully.
	HomeGraphConfigured bool   `json:"homegraph_configured"`
	ProjectID           string `json:"project_id,omitempty"`
	ServiceAccountEmail string `json:"service_account_email,omitempty"`
	// ProjectIDMismatch is true when google.project_id does not equal the
	// service-account's embedded project_id. RequestSync fails in this case.
	ProjectIDMismatch bool `json:"project_id_mismatch"`
	// OAuthConfigured is true when both client_id and client_secret are set.
	OAuthConfigured bool `json:"oauth_configured"`
	// OAuthClientID is google.oauth_client_id. It is not a secret (it is
	// sent in every authorization URL); the page shows it next to the
	// URLs to paste into the Google Home Developer Console.
	OAuthClientID string `json:"oauth_client_id,omitempty"`
}

// BridgeStatus carries bridge-level options that affect Google reachability.
type BridgeStatus struct {
	PublicBaseURL   string `json:"public_base_url,omitempty"`
	PublicURLSet    bool   `json:"public_url_set"`
	AgentUserID     string `json:"agent_user_id,omitempty"`
	ListenAddr      string `json:"listen_addr,omitempty"`
	SyncStateKnown  bool   `json:"sync_state_known"`
	SyncFingerprint string `json:"sync_fingerprint,omitempty"`
	// WSEventLog mirrors the live bridge.ws_event_log setting so the UI
	// can pre-select the dropdown. One of "off", "interesting", "all".
	WSEventLog string `json:"ws_event_log,omitempty"`
	// StreamQuality mirrors bridge.stream_quality: "high", "medium", "low".
	StreamQuality string `json:"stream_quality,omitempty"`
}

// Notice kinds, for SetNotice.
const (
	// NoticeUnconfigured: no UniFi console or account is set up yet.
	NoticeUnconfigured = "unconfigured"
	// NoticeConfig: another required option is missing or invalid;
	// Detail is the validation error.
	NoticeConfig = "config"
	// NoticeConnecting: the console has not answered yet and the bridge is
	// still retrying; Detail is the last error.
	NoticeConnecting = "connecting"
	// NoticeAuth: UniFi OS rejected the configured account.
	NoticeAuth = "auth"
	// NoticeCloudAccount: the account is a Ubiquiti cloud (SSO) account,
	// which Protect's API refuses.
	NoticeCloudAccount = "cloud_account"
)

// Notice tells the setup page why the bridge is not running yet, so it can
// say "waiting for your console" instead of showing a first-run wizard to
// someone whose settings are fine.
type Notice struct {
	Kind   string `json:"kind"`
	Host   string `json:"host,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// SnapshotProvider returns a current JPEG still of one camera, for the
// thumbnails on the status page.
type SnapshotProvider interface {
	// CameraSnapshot returns ErrUnknownCamera for an ID the bridge does
	// not know, so the page cannot be used to reach other Protect paths.
	CameraSnapshot(ctx context.Context, camID string) ([]byte, error)
}

// HealthChecker is implemented by the running bridge for /healthz, the
// check behind the Supervisor's watchdog: Check returns an error only for a
// fault a restart can fix (a hung loop or server), never for an unreachable
// console or internet.
type HealthChecker interface {
	Check(ctx context.Context) error
}

// ErrUnknownCamera is returned by SnapshotProvider for an unknown camera ID.
var ErrUnknownCamera = errors.New("unknown camera")

// StatusProvider is implemented by the bridge to expose live runtime state
// to the setup UI. It is registered via Server.SetStatus and queried on
// every GET /api/status. Returning a fresh value each call is fine — the
// implementation can read from atomic snapshots cheaply.
type StatusProvider interface {
	Status() StatusSnapshot
}

// CameraAllowlistApplier is implemented by the running bridge so the
// setup UI can hot-apply changes to bridge.exposed_cameras without
// restarting the add-on. Implementations should update the in-memory
// allow-list (so SYNC/QUERY/EXECUTE filter immediately) and, when
// HomeGraph is wired, fire a RequestSync so Google re-pulls the device
// list. Persistence of the change to options.json is the responsibility
// of the setup server, not the applier.
type CameraAllowlistApplier interface {
	ApplyExposedCameras(ids []string)
}

// WSLogApplier is implemented by the running bridge so the setup UI can
// change bridge.ws_event_log (Protect websocket log verbosity) without
// a restart. Level is one of "off", "interesting", "all"; unknown values
// fall back to "interesting".
type WSLogApplier interface {
	ApplyWSEventLog(level string)
}
