## 0.6.1

The add-on works with Home Assistant's watchdog, and its pages show the new icon.

- **Watchdog support.** With the add-on's Watchdog switch on, Home Assistant now restarts it when the bridge gets stuck: when the camera refresh loop stops finishing, or the endpoint Google calls stops answering. The Docker health check behind the switch could never fail before: when the public endpoint did not answer, it fell back to the setup page, which always answers. It now uses a dedicated `/healthz`, which stays healthy while the add-on waits for its settings or for the console, and while Protect or the internet is down, since a restart fixes none of those.
- **The Web UI and the account-linking page show the add-on's icon**, the same as in the add-on store.

## 0.6.0

Faster live view on Nest displays, a redesigned Web UI, a fix for camera streams that could stop working until the add-on was restarted, and working aarch64 images.

### Streaming

- **Live view starts without waiting for the camera's next keyframe.** A viewer could only start decoding at a keyframe, and the one Protect sends when the stream opens arrived before the display's WebRTC connection was ready, so pion dropped it. The display then waited up to a full keyframe interval of black screen. The bridge now keeps the frames since the last keyframe and sends them to a new viewer the moment its connection is up (and whenever it reports a lost picture), compressed so it lands on the live edge. Each viewer has its own track, so this never disturbs viewers already watching.
- **Lost packets are now retransmitted.** The bridge never read the viewer's RTCP feedback, so retransmission requests (NACK) and keyframe requests (PLI) from Nest displays were ignored. A packet lost on Wi-Fi, often in the large first keyframe, meant waiting for the next keyframe, and mid-stream it meant smearing or a freeze.
- **The camera stream is opened as soon as Google asks for it.** Google requests the stream URL a moment before the display sends its WebRTC offer; the RTSP connection to Protect now starts then, instead of inside the offer. It is held for 15 s, so displays that request every camera for a grid don't keep streams open.
- **Streams stay open 30 s after the last viewer leaves**, so reopening a camera or switching between cameras skips the reconnect.
- **New `bridge.stream_quality` option** (`high`, `medium`, `low`; default `high`, as before). Nest Hub and Hub Max screens are 1024×600 and 1280×800; `medium` (720p) gives them much smaller keyframes, which arrive and decode faster. Falls back to `high` if RTSP isn't enabled on that channel in Protect.
- **ICE gathering is capped at 2 s.** If the STUN server is unreachable, the bridge answers with the candidates it already has instead of making each view wait for pion's STUN timeout.
- **Startup is visible in the log.** Each view logs RTSP connect time, the time to the first keyframe after PLAY, when the answer was ready, the connection states, and when the viewer's first RTCP arrived. Rejected WebRTC offers are now logged too; before, a bad token, an unknown camera or malformed JSON failed silently.

### Web UI

- **A redesigned status page.** It opens with a summary of whether everything works, and lists each problem with how to fix it: a missing public URL or OAuth client, a service account from the wrong project, cameras with RTSP turned off (Google lists them but can't play them), offline cameras. It follows the system's light or dark theme and works on a phone.
- **Cameras show a live thumbnail**, the resolution they stream at, and a switch for Google Home. Changes are collected in a save bar instead of a separate Save button, and saving with every camera unchecked is no longer possible: an empty list means "all cameras", so it used to share every one of them.
- **The public URL is checked from the page.** It fetches `<public_base_url>/healthz` through your reverse proxy and certificate, and reports the reason when it fails.
- **The values for the Google Home Developer Console** (fulfillment, authorization and token URLs, client ID) are listed with copy buttons.
- **Connecting to Protect is a three-step wizard** with clearer errors (wrong password, unreachable console, certificate problems, cloud accounts). After saving, the page waits for the add-on to restart and reloads itself.
- **The page explains why the bridge isn't running.** While the console is unreachable at startup it says so and keeps checking, instead of showing the first-run wizard to someone whose settings are fine. Rejected credentials, cloud accounts, and other missing options such as `public_base_url`, which the wizard cannot set, each get their own message.
- **The Google account-linking page works on phones.** It had no mobile viewport, so the Google Home app showed it zoomed out. It now has a show-password button, a clear message when too many wrong passwords lock it, and headers that stop other sites from framing it.

### Security

- **Stream links only work for their own protocol.** WebRTC signaling links (2 minutes), HLS links (1 hour) and MP4 tokens were all signed the same way. A token from an HLS link, which sits in the URL path and so ends up in reverse-proxy access logs, could open WebRTC sessions for an hour. Links issued before the upgrade stop working; Google fetches new ones on the next view.
- **The add-on no longer asks for the Supervisor `manager` role.** The setup page only reads and writes its own options and restarts itself, which every add-on may do. The manager role also granted access to other add-ons' configuration, backups, and Core and Docker control, to a process exposed to the internet.

### Reliability

- **The add-on no longer stops for good when UniFi Protect is unreachable at startup.** After a power cut Home Assistant is usually back well before a UDM or UNVR. The add-on used to exit, and the Supervisor halted it until someone restarted it by hand. It now retries with backoff (5 s up to 2 min). Rejected credentials are not retried, because UniFi OS throttles failed logins; the add-on stays up on its setup page instead, so they can be fixed from the Web UI.
- **Fixed a deadlock that could leave a camera's WebRTC stream dead until the add-on restarted.** When the last viewer left while a video packet was being processed, stopping the RTSP session waited on that packet's handler, which in turn waited on the lock that stop was holding. Every later view of that camera then hung.

### Build & project

- **The aarch64 image actually contains an aarch64 binary.** The release workflow built both architectures on an x86 runner, and the Home Assistant builder builds for the runner's own platform, so the 0.5.0 aarch64 image was an amd64 build and could not run on Raspberry Pi, Home Assistant Green or Yellow. Releases now build each architecture on a native runner, as CI already did.
- Updated Go dependencies: pion/webrtc 4.2.30, gortsplib 5.7.1, mediacommon 2.10.1, gohlslib 2.4.9, pion/rtp 1.10.6 and golang.org/x/*. CI now tests with the latest Go 1.27 patch, the same toolchain the image is built with; before, it tested with exactly Go 1.26.0.
- CI: golangci-lint v2.16.0, and a govulncheck job that must pass before images are built.

## 0.5.0

Security and reliability fixes from a follow-up code review, plus a migration of the RTSP client library and refreshed dependencies.

### Security

- **Hiding a camera now really stops its streams.** 0.4.0 checked the allow-list only when a camera's HLS/MP4 pipeline was first created, so links already handed out kept streaming for up to an hour, and a signed WebRTC signaling URL could still start a session. Every request is now checked, and hiding a camera immediately disconnects its HLS/MP4 viewers.
- **The setup UI only accepts requests through Home Assistant ingress.** It listens on all interfaces and has no login of its own, so any container on the hassio network could previously rewrite the add-on options and restart it.
- **The public listener rejects slow and oversized requests.** It now has read and idle timeouts, and request bodies are capped (OAuth 64 KB, fulfillment 1 MB, WebRTC offer 256 KB), so a client can no longer tie up connections by sending a request byte by byte.

### Reliability

- **Changed RTSP addresses are picked up without a restart.** Turning RTSP off and on for a camera in Protect issues a new stream address. The bridge used to keep dialing the old, dead one until it was restarted. Cameras whose RTSP gets disabled, or that are removed from Protect, are now unregistered completely.
- **Camera refreshes no longer overlap.** The periodic refresh and the websocket-triggered refresh could run at the same time, which caused duplicate HomeGraph syncs and briefly reported a camera that had just gone offline as online again.
- **Viewers who drop off are disconnected within seconds.** A phone that leaves Wi-Fi without closing its MP4 stream used to keep the camera feed open for up to ~15 minutes.

### Internals & project

- Migrated from `gortsplib/v4` (frozen; its last tag was an empty stub) to `gortsplib/v5`. New end-to-end tests stream H.264 from an in-process RTSPS camera through the real RTSP client, the HLS muxer and the MP4 muxer.
- Updated Go dependencies (pion/webrtc 4.2.24, gohlslib 2.4.6, mediacommon 2.9.6, golang.org/x/*) and replaced an MP4 helper that mediacommon has deprecated.
- Runtime base image moved from Alpine 3.22 to 3.24.

## 0.4.0

Hardening release: a full-codebase review (security, media pipeline, control plane, project hygiene) fixed every confirmed finding.

### Security

- **`/admin/discover` removed from the public listener.** The internet-exposed API server (the one you reverse-proxy for Google) no longer serves an unauthenticated LAN-discovery endpoint; discovery lives exclusively in the HA-authenticated ingress setup UI.
- **`bridge.stream_token_secret` is now optional and auto-generated.** When blank, the bridge generates 32 random bytes on first start and persists them next to `options.json` (`/data/stream_secret`), so users are never pushed to invent a weak secret. Existing configured secrets keep working.
- **OAuth tokens and stream URLs now use separate signing keys**, derived from the master secret via HMAC-SHA256 domain separation — a leaked stream URL can never be parlayed into an OAuth token or vice versa. *Note: existing Google account links and in-flight stream URLs are invalidated once by this change; re-link the action in the Google Home app after upgrading.*
- **`redirect_uri` is validated** on `/oauth/authorize`: only Google's fixed account-linking redirector (`oauth-redirect[-sandbox].googleusercontent.com`) is accepted, closing an open-redirect / code-exfiltration vector.
- **Consent password brute-force protection**: failed attempts on the consent page are rate limited (5 per IP / 20 globally per 15 minutes), and `bridge.consent_password` now requires at least 8 characters.

### Reliability

- **Fixed a panic + RTSP connection leak in the progressive-MP4 muxer** when a camera offers a non-H.264 track (H.265 "Enhanced" encoding, or audio listed first in the SDP).
- **Fixed idle watchdogs (MP4 + HLS) silently dying** when a viewer re-attached during the stop race — the upstream RTSPS session to Protect then stayed open until restart.
- **Fixed data races and a latent deadlock in the MP4 muxer** by moving all demux state onto a dedicated goroutine; the RTP callback no longer touches the muxer lock (gortsplib's `Close` joins in-flight callbacks, so callback-side locking could deadlock teardown).
- **WebRTC streams now survive camera drops**: the RTSP producer reconnects with backoff and keeps feeding the same pion track, so viewers resume instead of freezing forever. Transient `Disconnected` peer states no longer kill the session (pion promotes real failures to `Failed` on its own). Also removed an unbounded per-negotiation session list.
- **Fixed HLS playback stalling after ~6.6 hours** (32-bit RTP timestamp wrap made the PTS jump negative); both muxers now accumulate signed deltas. The MP4 muxer also harvests in-band SPS/PPS, so cameras that omit `sprop-parameter-sets` from the SDP now stream.
- **Protect websocket reconnects are storm-proof**: backoff is only reset after a connection survives 30 s, and a 401/403 on the WS dial invalidates the session so the next attempt re-logins instead of redialing with a dead cookie. The WS dialer also honours the DirectConnect TLS-verify override that the HTTP client already applied.
- **Startup no longer burns HomeGraph RequestSync quota**: the first refresh no longer counts every camera as "added" (which bypassed the fingerprint gate added in 0.3.22 and re-created the 0.3.21 429 risk on every restart).
- **`agent_user_id` is honoured in SYNC.** Previously the SYNC response hardcoded the default while ReportState/RequestSync used the configured value — overriding the option silently broke state reporting.
- **Allow-list edges closed**: hiding a camera now also invalidates already-issued HLS/MP4 URLs at serving time (previously valid up to an hour), and re-exposing a camera pushes a fresh ReportState so Google's cache doesn't stay stale.
- **Fixed a data race on the hot-applied `ws_event_log` setting** between the setup UI and the status endpoint.

### Internals & project

- Extracted the control plane (`reconciler`, `CameraSource`, setup-UI glue, secrets) from `cmd/bridge/main.go` (992 lines) into a new `internal/bridge` package; `main.go` is now wiring only.
- Added test suites for the previously untested security and protocol surface: `internal/oauth`, `internal/api`, `internal/ghome` (EXECUTE protocol ladder), `internal/config`, `internal/streams`, plus `internal/bridge`.
- **aarch64 builds.** `Dockerfile` now respects the builder's `BUILD_FROM` (build.yaml was previously dead config), and config/CI/release build amd64 + aarch64.
- Supervisor **watchdog** enabled against the existing `/healthz` endpoint.
- CI: Go module caching fixed, ShellCheck actually checks the s6 scripts (as bash), golangci-lint pinned and extended with `gosec`, `bodyclose`, `errorlint`.
- Dependabot now watches the add-on subdirectory for Go-module and Docker updates (it was pointed at the empty repo root since the layout change).
- Releases created by the version-bump workflow now trigger the image build automatically (GITHUB_TOKEN-created releases never fire `release: published`); the workflow fails instead of inserting a placeholder changelog entry.
- DOCS.md corrected: fulfillment URL is `/smarthome`, no `/oauth/callback` exists, host port is 8199, and the `exposed_cameras` / `ws_event_log` options are documented.

## 0.3.27

- **Protect WS event log verbosity is now configurable.** New `bridge.ws_event_log` add-on option (one of `off`, `interesting`, `all`; default `interesting`) controls how chatty the `protect ws: camera … action=update fields=[…]` lines are. On a busy NVR each camera emits several telemetry-only frames per minute (`phyRate`, `wifiConnectionState`, `stats`, `nvrMac`, `uptime`, `lastSeen`, `uplinkDevice`, `isRecording`, …) that the bridge does not act on — at the default `interesting` level those frames are dropped from the log and only events touching a field the bridge actually reacts to (`state`, `isConnected`, `isAdopted`, `name`, `channels`, `lastRing`, `lastMotion`, `isMotionDetected`) are written. `all` restores the legacy behavior for diagnosing firmware regressions; `off` silences the category entirely.
- **Side-panel control + hot-apply.** The Bridge card in the ingress page now has a dropdown plus an *Apply* button. Saving POSTs to a new `/api/log-settings` endpoint that persists `bridge.ws_event_log` via the Supervisor options API and hot-applies it to the running reconciler through a new `setup.WSLogApplier` interface — no add-on restart needed; the change takes effect on the very next websocket frame.

## 0.3.26

- **Per-camera exposure control.** New `bridge.exposed_cameras` add-on option (list of camera IDs) lets the user pick exactly which Protect cameras get advertised to Google Home. Hidden cameras are dropped from the SYNC device list, return `online=false` in QUERY, and `GetCameraStream` EXECUTE is refused (`deviceOffline`) — so their video never leaves the LAN even if Google still has a cached device entry from before the list was trimmed. The reconciler also stops firing HomeGraph `ReportState` / `RequestSync` for hidden cameras, keeping ReportState submissions valid (HomeGraph rejects entries for IDs it never received via SYNC). An empty list keeps the historical "all cameras allowed" default, so existing installs upgrade transparently.
- **Side-panel UI for camera exposure.** The Cameras card in the ingress page now renders a checkbox per camera plus Save / Select all / Select none controls. Saving POSTs to a new `/api/cameras` endpoint that (a) persists `bridge.exposed_cameras` via the Supervisor options API and (b) hot-applies the change to the running bridge through a new `setup.CameraAllowlistApplier` interface — no add-on restart needed. When HomeGraph is wired the applier also fires `RequestSync` so Google re-pulls the device list immediately.
- **`CameraInfo.exposed` field** in the `/api/status` JSON so the UI can show a per-camera `exposed / hidden` pill alongside the existing `online / offline` pill and the doorbell flag.

## 0.3.25

- **Side-panel page is now a live status dashboard.** The ingress UI used to be a setup-only wizard. It now fetches `/api/status` on load and renders the running bridge's state: UniFi controller (host, NVR MAC, Protect version, connected/disconnected), the live camera list (name, model, online/offline, doorbell flag), Google linkage (HomeGraph enabled / service-account loaded / OAuth client configured / `project_id` mismatch warning), and bridge wiring (public base URL, listen address, agent user ID, persisted SYNC fingerprint). The reconfigure-credentials wizard is preserved behind a collapsible section that opens automatically when the bridge is in setup-only mode or UniFi is disconnected. A new `setup.StatusProvider` interface is wired from `cmd/bridge/main.go` so the page reflects the same in-memory state the fulfillment handler serves to Google.
- **Dependencies bumped to latest** within compatible majors: `pion/interceptor` 0.1.45, `pion/turn/v5` 5.0.4, `golang.org/x/{crypto,net,sys,time}` to their May 2026 releases. `gortsplib` held at v4.16.2 — upstream tagged v4.16.3 as a deprecation stub and moved to v5.x, which is a breaking refactor of the format/description packages we use across `internal/{rtsp,hls,mp4}` and will be migrated separately.
- **Repo cleanup.** Removed seven dead files (`Dockerfile`, `config.yaml`, `go.mod`, and four `internal/*.go`) at the workspace root that were stale duplicates of the add-on's real sources under `unifi-protect-google-home/`. CI was already pointing at the subdir; nothing shipped to users changes.

## 0.3.24

- **Cosmetic log fix.** `SyncFingerprint()` is called once per startup to decide whether to issue `HomeGraph RequestSync`, and it used to internally invoke `sync("")` which always emitted `ghome sync: returning N device(s) cameraStreamSupportedProtocols=[...]`. Production logs therefore showed an extra "sync returning" line at startup that looked like Google had sent a real SYNC intent when it hadn't. Refactored: the device-list builder is now a separate `buildSyncDevices()` helper that returns the slice without logging, and only the real `sync()` intent path logs.

## 0.3.23

- **Re-advertise HLS alongside `progressive_mp4` and `webrtc`.** The Android Home app on phones does not decode `progressive_mp4` or `webrtc` natively for cloud-to-cloud camera integrations — it only renders **HLS**. v0.3.20 dropped HLS to match Scrypted, which explained why production logs after v0.3.20–v0.3.22 showed Google running `SYNC` and `QUERY` but never `EXECUTE / GetCameraStream` when the user tapped a tile in the phone Home app: the phone's `SupportedStreamProtocols` had no overlap with `["progressive_mp4","webrtc"]`, so Home silently fell back to "preview only". This is exactly how Arlo's first-party Google Home integration works on the phone (it advertises HLS too). SYNC now emits `cameraStreamSupportedProtocols: ["hls", "progressive_mp4", "webrtc"]`.
- **EXECUTE protocol selection** updated to a clearer priority ladder:
  1. surface lists only `webrtc` → WebRTC (Nest Hub Max),
  2. surface lists `hls` → HLS (phone Home app),
  3. surface lists `progressive_mp4` (or sends an empty list) → progressive MP4 (Chromecast / non-Max Nest Hub Cast playback),
  4. otherwise `functionNotSupported`.
  The HLS branch returns `cameraStreamAccessUrl` pointing at the same path-tokenized `/hls/<camID>/<exp>/<sig>/index.m3u8` endpoint the bridge has shipped since 0.3.17, plus a placeholder `cameraStreamAuthToken` to honour `cameraStreamNeedAuthToken: true`.

## 0.3.22

- **Gate startup HomeGraph `RequestSync` on a device-list fingerprint.** Every add-on restart was unconditionally firing `RequestSync` to HomeGraph, which has a small per-project rate limit (a handful of calls per minute, a few hundred per day). Restart loops — common during the v0.3.17→v0.3.21 debugging — quickly burnt that quota and earned `429 RESOURCE_EXHAUSTED`, which appeared verbatim in production logs. The bridge now computes a SHA-256 fingerprint over the exact SYNC device list (IDs, names, manufacturer/model, traits, advertised `cameraStreamSupportedProtocols`, `cameraStreamNeedAuthToken`, doorbell type) and persists it next to `options.json` (typically `/data/sync_state.json`). On startup it only fires `RequestSync` when the fingerprint changed; otherwise it logs `homegraph requestSync (startup): skipped, fingerprint unchanged (<hash>)` and stays silent. The reconciler still fires `RequestSync` live whenever cameras are added or removed.
- **Operational note: `action.devices.DISCONNECT` means manual re-link.** When the bridge logs `ghome intent: action.devices.DISCONNECT` after a long quiet period, the Google account has been unlinked from the test/release project — typically because a previous OAuth client was revoked or the integration was removed in the Home app. Google will not send any further SYNC/QUERY/EXECUTE intents until the user re-adds the test action in the Home app. v0.3.22 does not attempt to recover automatically; the handler returns the spec-mandated empty payload and exits.

## 0.3.21

- **QUERY response logging.** v0.3.20 SYNC advertises `[progressive_mp4, webrtc]` correctly, but production logs show Google running SYNC + QUERY in quick succession and then never firing EXECUTE — strongly suggests QUERY is returning `online: false` for some cameras and the phone Home app then refuses to ask for a stream. The bridge now logs `ghome query: N device(s) [<id>=online|<id>=OFFLINE ...]` per QUERY so we can see exactly which devices Google thinks are unreachable.
- **`cameraStreamReceiverAppId` in EXECUTE.** Matched Scrypted exactly: progressive_mp4 EXECUTE responses now include `cameraStreamReceiverAppId: "00F7C5DD"` (the standard Google Cast Camera Stream receiver), in addition to `cameraStreamAccessUrl`, `cameraStreamAuthToken`, and `cameraStreamProtocol`. Phones use the Cast SDK to actually decode the MP4, so a missing receiver app id can silently break playback on some surfaces.
- **Lint cleanup.** Dropped use of the deprecated `fmp4.CodecH264` / `fmp4.NewSampleH264` symbols in `internal/mp4/muxer.go` in favour of the modern `mp4codecs.H264` type and `(*fmp4.Sample).FillH264` method. Unblocks `golangci-lint` (staticcheck SA1019) in CI.

## 0.3.20

- **Pivot from HLS to `progressive_mp4`.** The 0.3.17 HLS path turned out not to be reachable from the Pixel Home app: after v0.3.18 forced a HomeGraph RequestSync and v0.3.19 confirmed `cameraStreamSupportedProtocols: ["webrtc","hls"]` was making it into SYNC, the phone tile still never produced an EXECUTE — only the Hub Max did, and only ever for WebRTC. Cross-checked against the Scrypted google-home plugin and confirmed it advertises `["progressive_mp4","webrtc"]` with `cameraStreamNeedAuthToken: true` (hls/dash/smooth_stream are explicitly commented out as not consumed by cloud-to-cloud Smart Home actions). The bridge now matches that shape exactly.
- **`internal/mp4` package.** New on-demand RTSP→fragmented-MP4 muxer per camera, built on `mediacommon/v2` `pkg/formats/fmp4`. Opens an RTSPS session on the first subscriber, builds one ftyp+moov init segment from the discovered SPS/PPS, then fans an unbounded sequence of moof+mdat fragments out to every connected HTTP client. Auto-injects SPS/PPS in front of every IDR so the stream is seekable from any keyframe; closes the upstream session after 30 s of idle. Audio is dropped (consistent with Nest Cam preview behavior).
- **Bearer-token auth.** SYNC now declares `cameraStreamNeedAuthToken: true`. EXECUTE returns a clean URL (`/mp4/<camID>/stream.mp4`) plus a `cameraStreamAuthToken` of the form `<unix-exp>.<base64url-hmac>`. Google sends it as `Authorization: Bearer <token>` on the GET, the server verifies the HMAC against the camID embedded in the path, and the request is then handed to the muxer. This is the model the Smart Home spec actually documents — the path-token URLs we used for HLS were a fallback that some Google surfaces ignore.
- **EXECUTE routing.** Same rule as before but with `progressive_mp4` instead of `hls`: clients that list **only** `webrtc` (Cast / Hub Max) get WebRTC; everything else (phones, web) gets progressive_mp4. A request with no overlap returns `functionNotSupported`.
- **HLS route retained.** `internal/hls` and `/hls/...` are kept in the binary for now but are no longer advertised in SYNC or selectable from EXECUTE. They'll be removed in a future release if there is no use for them.

## 0.3.19

- **SYNC response logging.** Added `ghome sync: returning N device(s) cameraStreamSupportedProtocols=[...]` so we can confirm what attribute set the bridge actually advertises to Google on each SYNC. Without this it's impossible to tell from the logs whether HLS made it into the response or the running binary is still pre-0.3.17.

## 0.3.18

- **Startup HomeGraph RequestSync.** After 0.3.17 added HLS to `cameraStreamSupportedProtocols`, existing users saw no change in the phone Home app because Google's cached SYNC still listed only `webrtc` — and the reconciler only triggers RequestSync on camera add/remove, never on pure attribute changes. The bridge now fires one RequestSync per process startup (idempotent, well below HomeGraph's per-day budget) so capability changes propagate without requiring `"Hey Google, sync my devices"`. Look for `homegraph requestSync (startup): ok` in the log.

## 0.3.17

- **HLS support for the Google Home phone app.** Tapping a camera tile in the phone Home app previously returned `functionNotSupported` (as of 0.3.15) because the only protocol we advertised — WebRTC — is not in the phone's `SupportedStreamProtocols` list. The bridge now ships an embedded RTSP→HLS muxer (built on `gohlslib/v2`) and a new HMAC-signed route `/hls/<camID>/<exp>/<sig>/index.m3u8`. SYNC declares `cameraStreamSupportedProtocols: ["webrtc","hls"]` and EXECUTE branches per Scrypted's rule:
  - clients that list **only** `webrtc` (Cast / Hub Max) → existing WebRTC path;
  - everything else (phones, web, fallback surfaces) → HLS, returned as `cameraStreamProtocol: "hls"` with a per-camera signed `cameraStreamAccessUrl`.
- **Pragmatic HLS pipeline.** Each first request to a camera's playlist spins up a dedicated `gortsplib` session against the upstream Protect RTSP URL (TCP transport, honouring `unifi.verify_tls`), pulls H.264 access units, re-injects SPS/PPS in front of every IDR, and emits MPEG-TS segments via gohlslib (7-segment window, 1 s min duration). Per-camera muxers shut themselves down after 30 s of idle so we don't pin a Protect session for cameras nobody is watching. Token lives in the URL path so the relative segment URIs in the playlist inherit auth automatically.
- **No regression for Hub Max / Cast.** The WebRTC path is untouched — Hub Max still gets its existing `cameraStreamSignalingUrl`. Only surfaces that explicitly declined WebRTC are routed to HLS.



- **Intent-level log line.** `Handler.handle()` now logs `ghome intent: <intent> (reqID=...)` for every Smart Home POST so SYNC / QUERY / EXECUTE / DISCONNECT traffic is visible in the add-on log alongside the existing nginx access log. Closes a diagnostic gap discovered while investigating the blank phone tile.

## 0.3.15

- **Diagnostic logging for `GetCameraStream` requests.** `execute()` now parses and logs the `SupportedStreamProtocols` array Google sends per EXECUTE — the field that tells us what the calling surface (Hub Max vs. phone Home app vs. Chromecast) can play back. Logged as `ghome execute: GetCameraStream devices=[...] SupportedStreamProtocols=[...]`.
- **Honest error when client can't play WebRTC.** Previously we always returned `cameraStreamProtocol: "webrtc"` regardless of what the client said it supported. The Google Home phone app sends `SupportedStreamProtocols=["hls","dash",...]` — it does **not** list `webrtc` — so handing it a WebRTC signaling URL silently failed and the tile fell back to showing only the device info pane. EXECUTE now returns `errorCode: "functionNotSupported"` for those devices so the Home app stops trying instead of opening a dead tile. (Adding HLS support is the next step — see roadmap.)
- **`cameraStreamAuthToken: ""`** added to the WebRTC success states, matching Scrypted's google-home plugin shape; some receivers reportedly require the field even when empty.

## 0.3.14

- **Phone Home app camera feed.** Tapping a camera in the Google Home app on Android/iOS previously opened only the device info pane — no live video — even though the same camera streamed fine on Nest Hub Max. Root cause: the WebRTC signaling endpoint only accepted the RFC-style `{"type":"offer","sdp":"..."}` shape (what Cast/Hub Max uses). The phone Home app instead posts the Google Smart Home shape `{"action":"offer","sdp":"..."}` (matching how Scrypted's `google-home` plugin handles it). The signaling handler now accepts all three documented offer shapes (`type+sdp`, `action+sdp`, and `{"offer":"<sdp>"}`) and mirrors the matching response shape (`{"type":"answer",...}`, `{"action":"answer",...}`, or `{"answer":"..."}`) so each client decodes the answer it expects. Logs now record `signaling: camera <id> offer shape=<...> (sdp N bytes)` for visibility.
- **Dropped the bogus `cameraStreamSupportsPreview` SYNC attribute** — not part of the official `CameraStream` trait spec and may confuse some clients.

## 0.3.13

- **Camera “back online” detection hardened.** The Test Suite's OnlineOffline “make it online” step was timing out at ~40s because Protect doesn't always emit a `state` field on reconnect — some firmwares send `isConnected: true` or re-emit the camera under an `"add"` action instead of `"update"`. The WS handler now decodes online state via a `decodeOnline()` helper that accepts both `state` (`"CONNECTED"`/`"DISCONNECTED"`) and `isConnected` (bool), and reacts to both `"update"` and `"add"` actions. Also widened the field-filter so `isConnected`-only updates still trigger a refresh.
- **Safety-net bootstrap loop shortened from 60s to 10s** so the fallback path converges well within the Test Suite's window even when the WS misses an event entirely.
- **WS event logging.** Every camera-scoped WS frame now logs `protect ws: camera <id> action=<add|update> fields=[...]`, making it possible to diagnose which field Protect actually toggles on your firmware if any future regression appears.

## 0.3.12

- **Immediate online/offline propagation.** When the UniFi Protect updates WebSocket emits a camera `state` change, the bridge now decodes it directly from the WS frame and pushes a `ReportState({online})` to HomeGraph synchronously — no longer waiting for the debounced bootstrap re-fetch. The in-memory snapshot is also updated in place so subsequent `QUERY` intents see the new value within milliseconds. Fixes Google Home Test Suite “OnlineOffline” failing to observe the device going offline.
- **Safety-net bootstrap loop reduced from 5 min to 60 s** as a defence-in-depth fallback in case a WS event is missed.

## 0.3.11

- **Doorbell ring notifications.** The bridge now watches the UniFi Protect updates WebSocket for changes to a camera's `lastRing` field and pushes a Google Home `ObjectDetection` notification (`objects.named: ["Doorbell Press"]`) to HomeGraph. Combined with the `DOORBELL` device type and `notificationSupportedByAgent: true` from 0.3.10, this gives you a phone push and a doorbell-tile ring badge in the Home app when someone presses the G4 Doorbell. New `HomeGraph.Notify()` helper posts to `reportStateAndNotification` with an `eventId` for dedupe, and doorbells now also declare `action.devices.traits.ObjectDetection` in SYNC so Google knows to accept these events.

## 0.3.10

- **Polish pass against Scrypted's `google-home` plugin.** Added three things that plugin gets right and we were missing:
  - **`action.devices.DISCONNECT` intent handler.** When the user unlinks UniFi Protect from the Home app, Google posts a DISCONNECT to `/smarthome`. We were returning an empty body with no `requestId`; Google would log it as malformed. Now we 200 with the proper requestId echo.
  - **`notificationSupportedByAgent: true`** on every device in SYNC. Required for doorbell ring notifications and any future ObjectDetection events.
  - **`action.devices.types.DOORBELL`** for cameras whose model or name contains "doorbell" (your G4 Doorbell). The Home app renders these as a doorbell tile with a ring badge instead of a generic camera tile.

## 0.3.9

- **Fix: `reportStateAndNotification` 400 `INVALID_ARGUMENT`.** The reconciler was including `"status": "SUCCESS"` alongside `online` in each per-device state map. That key is part of the QUERY response schema, not ReportState — HomeGraph rejects the whole batch when it appears. ReportState payloads now contain only the actual state fields.

## 0.3.8

- **Fix: Test Suite "Device is not online before the test" failure.** The Google Smart Home Test Suite reads device online status from HomeGraph's ReportState cache, not by calling QUERY. Previously the bridge only pushed `reportStateAndNotification` when a camera's online state *changed*, so on a freshly linked account the cache was empty and every device appeared offline. The reconciler now pushes an initial ReportState entry for every camera the first time it observes it, populating the cache as soon as the bridge starts.

## 0.3.7

- **Fix: HomeGraph `requestSync` 500 / cameras disappearing after restart.** OAuth access and refresh tokens were previously kept only in memory, so every add-on restart silently invalidated the tokens Google held for our integration. The first SYNC callback after restart would return `401` from `/smarthome`, the follow-up refresh would `400` from `/oauth/token`, and Google would purge the `agentUserId` binding — causing `requestSync` to fail with `500 INTERNAL` and the cameras to drop out of the Home app. Tokens are now stateless HMAC-signed strings (using `bridge.stream_token_secret`) with an embedded expiry; they survive restarts. Refresh tokens are valid for ten years, matching Google's expectation that they only expire when explicitly revoked.

## 0.3.6

- **HomeGraph startup diagnostics.** Bridge now logs the service account's `client_email` and `project_id` at startup, and warns when `google.project_id` (add-on option) disagrees with the `project_id` inside the service account JSON. The `requestSync: 500 INTERNAL` error from HomeGraph almost always means the service account belongs to a different GCP project than the one that owns the Smart Home action in the Actions Console — this surfaces the mismatch without needing to inspect the JSON manually.

## 0.3.5

- **Drop invalid `cameraStreamIceServers: ""` field from EXECUTE response.** Google's schema for `GetCameraStream` requires `cameraStreamIceServers` to be either omitted or a JSON-encoded array string. Sending an empty string is treated as a malformed state by some Home app builds and can cause the camera tile to silently fall back to "device details" UI instead of the live-preview tile.

## 0.3.4

- **Cameras now show live preview tiles in the Google Home app.** Set `cameraStreamSupportsPreview: true` in the SYNC attributes so each camera renders as an interactive tile with a live WebRTC preview when tapped in the Home app (previously they appeared as devices but could only be streamed via voice to a Cast display). Same signaling pipeline — no additional endpoints required.
- After updating, trigger a re-SYNC: unlink and re-link the service in the Home app (Settings → Works with Google → Unifi Protect Bridge → Unlink, then Add), or wait for HomeGraph's periodic refresh.

## 0.3.3

- **Fix black-screen streams (`write rtp: short buffer` flood).** The bridge previously forwarded RTSP RTP packets verbatim through pion's `TrackLocalStaticRTP`. pion's outbound RTP path has a hardcoded `outboundMTU = 1200` byte buffer, so UniFi Protect's ~1450-byte RTP packets failed every SRTP/ICE write with `io.ErrShortBuffer`. The display would show the green LIVE indicator but no frames. Switched to `TrackLocalStaticSample` fed by gortsplib's `rtph264.Decoder`: incoming RTP is depacketized into H.264 access units, SPS/PPS are injected before each IDR, and pion's built-in H.264 payloader re-fragments NAL units into FU-A packets that respect the 1200-byte MTU.
- Producer interface generalized from `[]*webrtc.TrackLocalStaticRTP` to `[]webrtc.TrackLocal` to support sample-based tracks.

## 0.3.2

- **WebRTC signaling: handle CORS preflight.** Chromecast / Nest Hub clients issue an `OPTIONS` request from `https://www.gstatic.com` before POSTing the SDP offer. The signaling handler now answers preflights with `Access-Control-Allow-*` headers and returns `204`, so streams start playing on Google smart displays. Without this, displays reported "Camera feed is not available".

## 0.3.1

- **Default host port changed from 8099 → 8199** to avoid collisions on hosts where 8099 is already taken. Update your reverse-proxy `proxy_pass` accordingly. The container still listens internally on 8099 (configurable via `bridge.listen_addr`).
- **Setup save fix**: `writeOptions` now drops the optional `bridge.public_base_url` from the payload when it's blank, so Supervisor's `url?` schema validator no longer rejects the save with `expected a URL`.

## 0.3.0

- **Ingress setup UI.** The add-on now ships an in-Home-Assistant configuration panel (Web UI button on the add-on page). It scans the local network for UniFi consoles via UBNT UDP discovery, lets the user pick one, validates credentials against the Protect API, then writes the result back to the add-on options through the Supervisor REST API and triggers a restart — no manual YAML editing required.
- New `internal/setup` package (`setup.html` + `Server`) serves `GET /`, `GET /api/discover`, `POST /api/validate`, `POST /api/save` on a dedicated ingress port (default `8100`). The public bridge port (`8099`) is untouched, so the option-mutating endpoints are reachable only through HA's authenticated ingress proxy.
- `config.yaml`: enabled `ingress: true` + `ingress_port: 8100` + `panel_icon`/`panel_title`, and added `hassio_api: true` / `hassio_role: manager` so the add-on can call `/addons/self/{info,options,restart}`.
- Setup-only mode: when `config.Load` fails (fresh install, blank UniFi credentials) and `$SUPERVISOR_TOKEN` is set, the bridge stays alive serving only the setup UI instead of exiting. Once the user saves valid settings the Supervisor restarts the add-on into normal operation.
- The save flow refuses to persist credentials that fail validation (bad login, bootstrap failure, or Ubiquiti cloud/SSO account), preventing crash-restart loops.

## 0.2.0

- UBNT UDP discovery (`internal/discovery`): pure-Go translation of the upstream `unifi-discovery` library — broadcasts V1+V2 to `255.255.255.255:10001` and `233.89.188.1:10001`, parses TLV responses (hw_addr, hostname, platform, model, product_name, version, uptime).
- New `GET /admin/discover` endpoint returns discovered UniFi consoles on the local network as JSON — useful for finding the correct `unifi.host` before reconfiguring the add-on.
- Cloud-user guardrail: after the initial bootstrap the bridge refuses to start when the configured UniFi account is a Ubiquiti SSO/cloud user (Protect rejects API access for cloud accounts). Clear error message points the user at creating a local admin account.
- DirectConnect (`*.ui.direct`) hostnames now automatically enable TLS verification regardless of `unifi.verify_tls` — those endpoints terminate on a publicly-trusted certificate.
- Bootstrap parser now also captures the NVR version + MAC and logs `connected to NVR <mac> (Protect <version>)` at startup.

## 0.1.1

- Make `bridge.public_base_url` optional in the schema (`url?`) so settings can be saved before a public URL is wired up. The bridge still validates the URL at startup when needed.

## 0.1.0

- Restructured as a Home Assistant add-on repository (add-on lives in `unifi-protect-google-home/`).
- Switched to s6-overlay supervision via `rootfs/etc/services.d/bridge` (`run` + `finish`).
- Converted all add-on manifests (`config`, `build`, `repository`) from JSON to YAML.
- Migrated CI/Release pipelines to the new Home Assistant Builder composite actions (`@2026.03.2`).
- Resolved all `golangci-lint` findings (errcheck, gocritic, staticcheck SA1019/S1016); `cmd/bridge` refactored into a `run() int` entrypoint.
- Removed deprecated `boot` field from `config.yaml` to satisfy the add-on linter.

## 0.0.1

- Initial release.
- WebRTC bridge between UniFi Protect cameras and Google Home (Cloud-to-Cloud CameraStream).
- OAuth fulfillment endpoint, SYNC + EXECUTE handlers, RTSP → WebRTC offer flow.
- Optional Home Graph SYNC requests via service account JWT.
- Configurable log level (`debug`, `info`, `warn`, `error`).
