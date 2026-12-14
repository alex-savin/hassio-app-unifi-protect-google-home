# Documentation

## Configuration

All options live under three top-level groups: `unifi`, `google`, and
`bridge`.

### `unifi`

| Option       | Type     | Required | Description                                    |
|--------------|----------|----------|------------------------------------------------|
| `host`       | string   | yes      | Hostname or IP of the UniFi Protect controller |
| `username`   | string   | yes      | Local Protect account (NOT a Ubiquiti SSO user)|
| `password`   | password | yes      | Password for the above account                 |
| `verify_tls` | bool     | yes      | Verify the controller TLS certificate          |

Create a dedicated local user in **UniFi OS → Users → Add User → Limited
Admin → Viewer (Protect)**. SSO accounts will not authenticate via the API.

### `google`

| Option                  | Type     | Required | Description                                            |
|-------------------------|----------|----------|--------------------------------------------------------|
| `project_id`            | string   | yes      | Google Cloud project ID hosting the Smart Home action  |
| `service_account_json`  | string   | no       | Service account key (JSON) for Home Graph API          |
| `oauth_client_id`       | string   | yes      | OAuth 2.0 client ID configured in Actions Console      |
| `oauth_client_secret`   | password | yes      | OAuth 2.0 client secret                                |
| `enable_homegraph`      | bool     | no       | Send `RequestSync` / `ReportState` (default `true`)    |

If `enable_homegraph` is `false` (or `service_account_json` is empty),
discovery still works via cold `SYNC` requests, but online/offline pushes and
post-rename re-syncs are skipped.

### `bridge`

| Option                | Type     | Required | Description                                                                  |
|-----------------------|----------|----------|------------------------------------------------------------------------------|
| `public_base_url`     | url      | yes      | Public HTTPS URL (used in signed signaling URLs and OAuth redirect)          |
| `listen_addr`         | string   | yes      | Listen address (default `0.0.0.0:8099`)                                      |
| `stream_token_secret` | password | no       | Master HMAC secret for signing stream URLs and OAuth tokens. Leave blank — the bridge generates and persists a strong random secret on first start |
| `consent_password`    | password | yes      | Password shown on the OAuth consent page (minimum 8 characters)              |
| `agent_user_id`       | string   | yes      | Stable opaque ID for the linked user (default `unifi-protect-bridge`)        |
| `log_level`           | enum     | no       | `debug`, `info`, `warn`, or `error` (default `info`)                         |
| `exposed_cameras`     | list     | no       | Allow-list of camera IDs advertised to Google Home; empty = all cameras. Manageable from the Web UI without a restart |
| `ws_event_log`        | enum     | no       | Protect websocket log verbosity: `off`, `interesting` (default), or `all`    |
| `stream_quality`      | enum     | no       | Protect channel streamed to Google: `high` (default), `medium`, or `low`. See below |

#### Choosing `stream_quality`

`high` streams the highest-resolution Protect channel that has RTSP enabled
(2K or 4K on most cameras). Nest Hub (1024×600) and Nest Hub Max (1280×800)
screens gain nothing from that, but its keyframes are several times larger,
which makes the first picture slower to arrive and decode. `medium` (720p on
most cameras) is the better fit for Nest displays and phones; `low` (360p)
is for weak Wi-Fi. The setting applies to every protocol (WebRTC, HLS, MP4).

RTSP must be enabled on that channel in Protect (camera → Settings →
Advanced → RTSP). If it is not, the bridge falls back to `high`. The log
line `registered camera … <channel> channel <width>x<height>` shows which
channel each camera uses.

## Google Cloud / Actions Console setup

1. Create a project at <https://console.cloud.google.com>.
2. Enable the **HomeGraph API**.
3. In the **Actions on Google Console**, create a **Smart Home** project.
4. Set the **fulfillment URL** to `<public_base_url>/smarthome`.
5. Create OAuth credentials:
   - **Authorization URL**: `<public_base_url>/oauth/authorize`
   - **Token URL**: `<public_base_url>/oauth/token`
   - Scopes: leave default.
6. Create a service account, download the JSON key, paste it into
   `google.service_account_json`.
7. Link the account in the Google Home app via **Add device → Works with
   Google → search for your action name**.

## Ports

- `8099/tcp` (container) — HTTP endpoint (fulfillment, OAuth, WebRTC
  signaling). Mapped to host port **8199** by default. Put a reverse proxy
  in front (NGINX Proxy Manager, Cloudflare Tunnel, HA's own reverse proxy,
  etc.) pointing at host port 8199 so that `public_base_url` resolves to it
  over HTTPS.

## The Web UI

Open the add-on page in Home Assistant and click **Open Web UI**, or use
the *UniFi Protect* entry in the sidebar. The page follows your light or
dark system theme and works on a phone.

- **Status at a glance.** A banner says whether everything works, and
  lists anything that needs attention with how to fix it: a missing public
  URL or OAuth client, a service account from the wrong project, cameras
  with RTSP turned off (Google lists them but can't play them), offline
  cameras. Four tiles show the UniFi Protect connection, the Google Home
  setup, public access and the camera count.
- **Public URL check.** The page fetches `<public_base_url>/healthz`
  through your DNS, reverse proxy and certificate, as Google would. It runs
  from the Home Assistant host, so a router without NAT loopback can fail
  it even when the URL works from the internet.
- **Cameras.** Every camera with a live thumbnail, the resolution it
  streams at, and a switch for whether Google Home shows it. Changes are
  saved together from the bar at the bottom and apply without a restart.
- **Settings.** The current `stream_quality`, and the Protect event log
  level, which applies immediately.
- **Google Home Developer Console values.** The fulfillment,
  authorization and token URLs and the client ID, each with a copy button.

### Connecting to your UniFi console

The page also connects the add-on to Protect: on a new install it opens
on the connection wizard, and later **Change console** opens it again. It
scans the local network via UBNT UDP discovery and lists the consoles it
finds (or you type the address), validates the account against the
Protect API, and writes the result into the add-on options, followed by
an automatic restart. No YAML editing required.

If the console is unreachable when the add-on starts, for example after a
power cut, the page says it is waiting for the console instead of asking
for the settings again. The bridge keeps retrying and the page switches
to the dashboard by itself once it connects.

Discovery is only available through the ingress UI: the public port serves
exclusively the internet-facing endpoints Google needs (fulfillment, OAuth,
signed stream URLs), so it deliberately exposes no LAN-scanning routes.

## Watchdog

Turn on **Watchdog** on the add-on's Info tab and Home Assistant restarts
the add-on when it stops, and when its health check fails three times in a
row. The check runs every minute, so a stuck bridge is restarted after about
three minutes. It fails only for problems a restart fixes:

- the camera refresh loop, which re-reads the camera list from Protect every
  10 seconds, has not finished a refresh in 3 minutes: it is stuck;
- the endpoint Google calls (port 8099) no longer answers.

It never fails while the add-on waits for its settings or for the UniFi
console, or while Protect or the internet is down: a restart fixes none of
those, and restarting with rejected credentials would only get the add-on
locked out by UniFi OS. Before a restart the log says why, in a line
starting `watchdog: health check failed:`.

## Troubleshooting

- **Cameras don't appear** — Check `unifi.host`, credentials, and that the
  local account has Viewer access to Protect. Tail logs with `log_level:
  debug`.
- **Stream times out** — Verify your reverse proxy passes through WebSocket
  upgrades and that `public_base_url` is reachable from Google's servers.
- **Live view is slow to start** — Each WebRTC view logs its timeline:
  `signaling: camera … offer`, `rtsp[…] connected in …`,
  `webrtc[…] answer ready in …`, `webrtc[…] state=connected (+…)`, and
  `webrtc[…] first RTCP from viewer (+…)`. A `ghome execute` line with no
  `signaling:` line after it means the display never posted its offer to
  the bridge (or it was rejected; rejections are logged too). If the
  connected time is fine but the picture is still slow, try
  `stream_quality: medium`. Note that `ws_event_log: interesting` logs every
  motion event, which on a busy NVR pushes the streaming lines out of the
  Supervisor log view quickly; `off` keeps them visible.
- **OAuth fails** — Confirm the client ID/secret match the Actions Console
  values. The redirect URI is Google's own
  (`https://oauth-redirect.googleusercontent.com/r/<project-id>`); the
  bridge only accepts redirects to that host, so no redirect URI needs to
  be configured on the bridge side.
