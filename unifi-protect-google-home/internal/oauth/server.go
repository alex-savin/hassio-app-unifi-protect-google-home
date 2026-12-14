// Package oauth implements the minimal OAuth 2.0 authorization-code server
// required by Google account linking for Smart Home Actions.
//
// Endpoints (mounted under the public base URL):
//
//	GET  /oauth/authorize  — consent form (shared password); 302s to redirect_uri with ?code
//	POST /oauth/token      — grant_type=authorization_code | refresh_token → access_token
//
// Single-tenant: the only "user" is whoever owns the configured consent
// password. Tokens are kept in-memory; restart re-issues them via the linking
// flow.
package oauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	codeTTL = 10 * time.Minute
	// accessTokenTTL is short-lived; Google refreshes via the refresh token.
	accessTokenTTL = 60 * time.Minute
	// refreshTokenTTL is effectively "never expires" — Google's smart home
	// account linking expects refresh tokens that don't lapse, otherwise
	// the user gets silently unlinked.
	refreshTokenTTL = 10 * 365 * 24 * time.Hour

	// Consent-password brute-force limits. The endpoint is internet-exposed
	// (Google must reach it), so failed attempts are rate limited per IP
	// with a global backstop (X-Forwarded-For is client-controlled, so a
	// per-IP limit alone could be rotated around).
	pwFailWindow = 15 * time.Minute
	pwMaxPerIP   = 5
	pwMaxGlobal  = 20
)

// token kinds
const (
	tokenKindAccess  = "a"
	tokenKindRefresh = "r"
)

// Server is an OAuth 2.0 authorization server.
//
// Authorization codes are kept in memory (one-time, 10-minute TTL — used
// immediately during the link flow, so process restarts mid-link are not a
// real-world concern). Access and refresh tokens are *stateless*: HMAC-signed
// strings with an embedded expiry, so they survive add-on restarts without
// needing on-disk storage. This prevents Google from de-binding the user
// when our short in-memory cache is wiped by a restart.
type Server struct {
	ClientID     string
	ClientSecret string
	UserPassword string // gates the consent page; required
	TokenSecret  []byte // HMAC-SHA256 key for signing access/refresh tokens

	mu      sync.Mutex
	codes   map[string]codeEntry
	pwFails map[string][]time.Time // failed consent attempts per client IP
}

type codeEntry struct {
	RedirectURI string
	Expires     time.Time
}

// New constructs a Server. consentPassword and tokenSecret must be non-empty
// in production.
func New(clientID, clientSecret, consentPassword string, tokenSecret []byte) *Server {
	return &Server{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		UserPassword: consentPassword,
		TokenSecret:  tokenSecret,
		codes:        map[string]codeEntry{},
		pwFails:      map[string][]time.Time{},
	}
}

// validRedirectURI accepts only Google's account-linking redirector
// (https://oauth-redirect[-sandbox].googleusercontent.com/r/<project-id>).
// Accepting arbitrary URIs would make this internet-exposed endpoint an
// open redirect and let an authorization code be delivered to an
// attacker-controlled destination.
func validRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return false
	}
	switch u.Hostname() {
	case "oauth-redirect.googleusercontent.com",
		"oauth-redirect-sandbox.googleusercontent.com":
		return true
	}
	return false
}

// clientIP extracts the requester's IP, trusting the first X-Forwarded-For
// hop when present (the bridge sits behind the user's reverse proxy).
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if i := strings.IndexByte(xff, ','); i >= 0 {
			xff = xff[:i]
		}
		return strings.TrimSpace(xff)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// tooManyFailures prunes expired entries and reports whether ip (or the
// instance globally) has exceeded the failed-consent budget.
func (s *Server) tooManyFailures(ip string) bool {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for k, ts := range s.pwFails {
		kept := ts[:0]
		for _, t := range ts {
			if now.Sub(t) < pwFailWindow {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(s.pwFails, k)
			continue
		}
		s.pwFails[k] = kept
		total += len(kept)
	}
	return len(s.pwFails[ip]) >= pwMaxPerIP || total >= pwMaxGlobal
}

func (s *Server) recordFailure(ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pwFails == nil {
		s.pwFails = map[string][]time.Time{}
	}
	s.pwFails[ip] = append(s.pwFails[ip], time.Now())
}

// Authorize handles GET/POST /oauth/authorize.
//
// GET shows a consent form. POST validates the password, mints a one-time
// code, and 302s to redirect_uri?code=...&state=...
func (s *Server) Authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")
	state := q.Get("state")
	respType := q.Get("response_type")

	if clientID != s.ClientID {
		http.Error(w, "invalid client_id", http.StatusBadRequest)
		return
	}
	if respType != "code" {
		http.Error(w, "unsupported response_type", http.StatusBadRequest)
		return
	}
	if redirectURI == "" {
		http.Error(w, "missing redirect_uri", http.StatusBadRequest)
		return
	}
	if !validRedirectURI(redirectURI) {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}

	data := consentData{ClientID: clientID, RedirectURI: redirectURI, State: state}
	if r.Method == http.MethodGet {
		renderConsent(w, http.StatusOK, data)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	ip := clientIP(r)
	if s.tooManyFailures(ip) {
		data.Locked = true
		data.Error = "Too many incorrect passwords. Try again in 15 minutes."
		renderConsent(w, http.StatusTooManyRequests, data)
		return
	}
	pw := r.PostFormValue("password")
	if subtle.ConstantTimeCompare([]byte(pw), []byte(s.UserPassword)) != 1 {
		s.recordFailure(ip)
		data.Error = "Incorrect password. Try again."
		renderConsent(w, http.StatusUnauthorized, data)
		return
	}

	code := randomToken(24)
	s.mu.Lock()
	s.codes[code] = codeEntry{RedirectURI: redirectURI, Expires: time.Now().Add(codeTTL)}
	s.mu.Unlock()

	u, err := url.Parse(redirectURI)
	if err != nil {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	rq := u.Query()
	rq.Set("code", code)
	if state != "" {
		rq.Set("state", state)
	}
	u.RawQuery = rq.Encode()
	// Not an open redirect: redirectURI was validated against Google's
	// fixed account-linking hosts by validRedirectURI above.
	http.Redirect(w, r, u.String(), http.StatusFound) //nolint:gosec
}

// Token handles POST /oauth/token.
func (s *Server) Token(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		writeTokenError(w, "invalid_request", "bad form")
		return
	}

	clientID, clientSecret, ok := basicOrFormCreds(r)
	if !ok || clientID != s.ClientID ||
		subtle.ConstantTimeCompare([]byte(clientSecret), []byte(s.ClientSecret)) != 1 {
		writeTokenError(w, "invalid_client", "bad credentials")
		return
	}

	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		s.exchangeCode(w, r)
	case "refresh_token":
		s.refreshAccess(w, r)
	default:
		writeTokenError(w, "unsupported_grant_type", "")
	}
}

func (s *Server) exchangeCode(w http.ResponseWriter, r *http.Request) {
	code := r.PostFormValue("code")
	redirectURI := r.PostFormValue("redirect_uri")

	s.mu.Lock()
	entry, ok := s.codes[code]
	if ok {
		delete(s.codes, code) // one-time
	}
	s.mu.Unlock()
	if !ok || time.Now().After(entry.Expires) || entry.RedirectURI != redirectURI {
		writeTokenError(w, "invalid_grant", "code invalid or expired")
		return
	}

	access, err := s.mintToken(tokenKindAccess, accessTokenTTL)
	if err != nil {
		writeTokenError(w, "server_error", "mint access")
		return
	}
	refresh, err := s.mintToken(tokenKindRefresh, refreshTokenTTL)
	if err != nil {
		writeTokenError(w, "server_error", "mint refresh")
		return
	}
	writeTokenJSON(w, access, refresh)
}

func (s *Server) refreshAccess(w http.ResponseWriter, r *http.Request) {
	rt := r.PostFormValue("refresh_token")
	if err := s.verifyToken(rt, tokenKindRefresh); err != nil {
		writeTokenError(w, "invalid_grant", "refresh_token "+err.Error())
		return
	}
	access, err := s.mintToken(tokenKindAccess, accessTokenTTL)
	if err != nil {
		writeTokenError(w, "server_error", "mint access")
		return
	}
	writeTokenJSON(w, access, "")
}

// Validate returns nil if accessToken is currently valid.
func (s *Server) Validate(accessToken string) error {
	return s.verifyToken(accessToken, tokenKindAccess)
}

// mintToken builds an HMAC-signed, self-describing token of the form
//
//	<kind>.<exp_unix>.<nonce_b64url>.<hmac_b64url>
//
// The HMAC covers "<kind>.<exp>.<nonce>". Tokens are stateless, so they
// survive add-on restarts without on-disk storage.
func (s *Server) mintToken(kind string, ttl time.Duration) (string, error) {
	if len(s.TokenSecret) == 0 {
		return "", errors.New("oauth: token secret not configured")
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	exp := time.Now().Add(ttl).Unix()
	payload := fmt.Sprintf("%s.%d.%s", kind, exp, base64.RawURLEncoding.EncodeToString(nonce))
	mac := hmac.New(sha256.New, s.TokenSecret)
	_, _ = mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig, nil
}

// verifyToken parses, checks expiry, and verifies the HMAC of an issued token.
func (s *Server) verifyToken(tok, wantKind string) error {
	if len(s.TokenSecret) == 0 {
		return ErrInvalidToken
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 4 {
		return ErrInvalidToken
	}
	kind, expStr, nonce, sig := parts[0], parts[1], parts[2], parts[3]
	if kind != wantKind {
		return ErrInvalidToken
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil {
		return ErrInvalidToken
	}
	if time.Now().Unix() > exp {
		return ErrInvalidToken
	}
	payload := kind + "." + expStr + "." + nonce
	mac := hmac.New(sha256.New, s.TokenSecret)
	_, _ = mac.Write([]byte(payload))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(want), []byte(sig)) != 1 {
		return ErrInvalidToken
	}
	return nil
}

// ErrInvalidToken is returned by Validate for unknown/expired tokens.
var ErrInvalidToken = errors.New("oauth: invalid or expired token")

// --- helpers ---

func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func basicOrFormCreds(r *http.Request) (id, secret string, ok bool) {
	if u, p, hasBasic := r.BasicAuth(); hasBasic {
		return u, p, true
	}
	id = r.PostFormValue("client_id")
	secret = r.PostFormValue("client_secret")
	if id == "" {
		return "", "", false
	}
	return id, secret, true
}

func writeTokenJSON(w http.ResponseWriter, access, refresh string) {
	w.Header().Set("Content-Type", "application/json")
	resp := map[string]any{
		"access_token": access,
		"token_type":   "Bearer",
		"expires_in":   int(accessTokenTTL.Seconds()),
	}
	if refresh != "" {
		resp["refresh_token"] = refresh
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func writeTokenError(w http.ResponseWriter, code, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	body := map[string]string{"error": code}
	if desc != "" {
		body["error_description"] = desc
	}
	_ = json.NewEncoder(w).Encode(body)
}

// renderConsent writes the consent page. The page is internet-facing and
// takes a password, so it may not be framed (clickjacking) or cached.
func renderConsent(w http.ResponseWriter, status int, d consentData) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "frame-ancestors 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = consentTpl.Execute(w, d)
}

func init() {
	consentTpl = template.Must(template.New("consent").Parse(consentHTML))
}

var consentTpl *template.Template

type consentData struct {
	ClientID    string
	RedirectURI string
	State       string
	Error       string
	// Locked replaces the form with Error after too many failed attempts.
	Locked bool
}

// consentHTML is the page Google opens, usually in the Google Home app on a
// phone, when the user links their account. Self-contained: no external
// fonts, scripts or images.
const consentHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<meta name="robots" content="noindex, nofollow">
<title>Link Google Home</title>
<style>
:root {
  color-scheme: light dark;
  --bg: #f4f5f7; --surface: #fff; --border: #e4e7ec; --border-strong: #d0d5dd;
  --text: #141820; --text-2: #586070;
  --accent: #1f6feb; --accent-btn: #1f6feb; --accent-hover: #185bc7; --accent-soft: rgba(31,111,235,.12);
  --err: #c4231c; --err-soft: rgba(212,43,34,.09);
  --shadow: 0 18px 40px rgba(16,24,40,.10), 0 2px 6px rgba(16,24,40,.05);
}
@media (prefers-color-scheme: dark) {
  :root {
    --bg: #0e1013; --surface: #161a1f; --border: #272d36; --border-strong: #353c47;
    --text: #e8ebf0; --text-2: #a2abb8;
    --accent: #4c8dff; --accent-btn: #2563eb; --accent-hover: #3b74f0; --accent-soft: rgba(76,141,255,.18);
    --err: #ff7369; --err-soft: rgba(255,115,105,.13);
    --shadow: 0 18px 44px rgba(0,0,0,.5);
  }
}
* { box-sizing: border-box; }
body {
  margin: 0; min-height: 100vh; min-height: 100dvh;
  display: grid; place-items: center; padding: 24px 16px;
  background: var(--bg); color: var(--text);
  font: 15px/1.5 system-ui, -apple-system, "Segoe UI", Roboto, "Helvetica Neue", Arial, sans-serif;
  -webkit-font-smoothing: antialiased;
}
main {
  width: 100%; max-width: 400px; padding: 32px 28px 28px;
  background: var(--surface); border: 1px solid var(--border); border-radius: 20px;
  box-shadow: var(--shadow);
}
.marks { display: flex; align-items: center; justify-content: center; gap: 10px; margin-bottom: 22px; color: var(--text-2); }
.marks .brand { width: 48px; height: 48px; border-radius: 13px; }
.marks .home {
  display: grid; place-items: center; width: 48px; height: 48px; border-radius: 50%;
  background: var(--accent-soft); color: var(--accent);
}
.marks .dots { width: 34px; height: 8px; }
h1 { margin: 0 0 8px; font-size: 21px; line-height: 1.3; text-align: center; letter-spacing: -.01em; }
.lead { margin: 0 0 24px; color: var(--text-2); text-align: center; }
label { display: block; margin-bottom: 6px; font-size: 13px; font-weight: 600; }
.field { position: relative; }
.field input {
  width: 100%; height: 48px; padding: 0 50px 0 14px;
  border: 1px solid var(--border-strong); border-radius: 12px;
  background: var(--surface); color: var(--text);
  font: inherit; font-size: 16px;
}
.field input:focus { outline: none; border-color: var(--accent); box-shadow: 0 0 0 3px var(--accent-soft); }
.field input[aria-invalid="true"] { border-color: var(--err); }
.toggle {
  position: absolute; right: 6px; top: 6px; width: 36px; height: 36px; padding: 0;
  display: grid; place-items: center; border: 0; border-radius: 9px;
  background: transparent; color: var(--text-2); cursor: pointer;
}
.toggle:hover { background: var(--accent-soft); color: var(--text); }
.err {
  display: flex; gap: 10px; align-items: flex-start; margin-top: 14px; padding: 11px 13px;
  border-radius: 11px; background: var(--err-soft); font-size: 14px;
}
.err .icon { color: var(--err); margin-top: 1px; }
.submit {
  width: 100%; height: 48px; margin-top: 20px; border: 0; border-radius: 12px;
  background: var(--accent-btn); color: #fff; font: inherit; font-weight: 600; cursor: pointer;
}
.submit:hover { background: var(--accent-hover); }
.submit:disabled { opacity: .7; cursor: progress; }
:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.fine { margin: 20px 0 0; color: var(--text-2); font-size: 13px; text-align: center; }
.icon { width: 20px; height: 20px; flex: none; fill: none; stroke: currentColor; stroke-width: 1.8; stroke-linecap: round; stroke-linejoin: round; }
</style>
</head>
<body>
<main>
  <div class="marks" aria-hidden="true">
    <svg class="brand" viewBox="0 0 40 40">
      <defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#2d7ff9"/><stop offset="1" stop-color="#14b8a6"/></linearGradient></defs>
      <rect width="40" height="40" rx="11" fill="url(#g)"/>
      <rect x="8.5" y="13.5" width="16" height="13" rx="3.2" fill="#fff"/>
      <path d="M24.5 18.2 31.5 14.5v11l-7-3.7z" fill="#fff"/>
      <circle cx="16.5" cy="20" r="3.1" fill="url(#g)"/>
    </svg>
    <svg class="dots" viewBox="0 0 34 8"><circle cx="4" cy="4" r="2" fill="currentColor"/><circle cx="17" cy="4" r="2" fill="currentColor"/><circle cx="30" cy="4" r="2" fill="currentColor"/></svg>
    <span class="home"><svg class="icon" viewBox="0 0 24 24"><path d="M4 10.5 12 4l8 6.5"/><path d="M6 9v11h12V9"/><path d="M10 20v-5.5h4V20"/></svg></span>
  </div>
  <h1>Link Google Home to your cameras</h1>
  <p class="lead">Google is asking for access to your UniFi Protect cameras. Enter the consent password from the add-on's configuration to allow it.</p>
{{if .Locked}}
  <div class="err" role="alert">
    <svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 7.6v5.2"/><path d="M12 16.3h.01"/></svg>
    <span>{{.Error}}</span>
  </div>
{{else}}
  <form method="POST" id="consent">
    <label for="password">Consent password</label>
    <div class="field">
      <input id="password" type="password" name="password" autocomplete="current-password" autofocus required{{if .Error}} aria-invalid="true" aria-describedby="error"{{end}}>
      <button type="button" class="toggle" id="toggle" aria-label="Show password" aria-pressed="false">
        <svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12Z"/><circle cx="12" cy="12" r="3"/></svg>
      </button>
    </div>
{{if .Error}}
    <div class="err" id="error" role="alert">
      <svg class="icon" viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 7.6v5.2"/><path d="M12 16.3h.01"/></svg>
      <span>{{.Error}}</span>
    </div>
{{end}}
    <input type="hidden" name="client_id" value="{{.ClientID}}">
    <input type="hidden" name="redirect_uri" value="{{.RedirectURI}}">
    <input type="hidden" name="state" value="{{.State}}">
    <button type="submit" class="submit" id="submit">Allow access</button>
  </form>
{{end}}
  <p class="fine">Google sees only the cameras you share in the add-on. You can unlink at any time in the Google Home app.</p>
</main>
<script>
(function () {
  var form = document.getElementById('consent');
  if (!form) return;
  var pw = document.getElementById('password');
  var toggle = document.getElementById('toggle');
  var submit = document.getElementById('submit');
  toggle.addEventListener('click', function () {
    var show = pw.type === 'password';
    pw.type = show ? 'text' : 'password';
    toggle.setAttribute('aria-pressed', String(show));
    toggle.setAttribute('aria-label', show ? 'Hide password' : 'Show password');
    pw.focus();
  });
  form.addEventListener('submit', function () {
    submit.disabled = true;
    submit.textContent = 'Linking…';
  });
  // Coming back with the browser's Back button restores the page as it was.
  window.addEventListener('pageshow', function () {
    submit.disabled = false;
    submit.textContent = 'Allow access';
  });
})();
</script>
</body>
</html>`
