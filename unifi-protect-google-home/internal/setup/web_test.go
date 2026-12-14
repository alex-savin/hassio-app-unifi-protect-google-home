package setup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/brand"
)

func serve(s *Server, method, path string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.Routes().ServeHTTP(rr, httptest.NewRequest(method, path, nil))
	return rr
}

// TestStaticAssets checks that the page and the files it references are
// served with types the browser accepts under nosniff, and are revalidated
// so an add-on update never runs a stale script.
func TestStaticAssets(t *testing.T) {
	s := &Server{}
	index := serve(s, http.MethodGet, "/")
	if index.Code != http.StatusOK {
		t.Fatalf("GET / status=%d", index.Code)
	}
	body := index.Body.String()
	for _, asset := range []struct{ path, ctype string }{
		{"/app.css", "text/css"},
		{"/app.js", "text/javascript"},
	} {
		if !strings.Contains(body, `"./`+strings.TrimPrefix(asset.path, "/")+`"`) {
			t.Errorf("index.html does not reference %s relatively", asset.path)
		}
		rr := serve(s, http.MethodGet, asset.path)
		if rr.Code != http.StatusOK {
			t.Errorf("GET %s status=%d", asset.path, rr.Code)
			continue
		}
		if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, asset.ctype) {
			t.Errorf("GET %s Content-Type=%q, want %s", asset.path, ct, asset.ctype)
		}
		if cc := rr.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("GET %s Cache-Control=%q", asset.path, cc)
		}
		if rr.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("GET %s missing nosniff", asset.path)
		}
	}
	if rr := serve(s, http.MethodGet, "/api/nope"); rr.Code != http.StatusNotFound {
		t.Errorf("GET /api/nope status=%d, want 404", rr.Code)
	}
	if rr := serve(s, http.MethodPost, "/"); rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST / status=%d, want 405", rr.Code)
	}
}

type fakeSnapshots struct {
	calls atomic.Int32
	err   error
}

func (f *fakeSnapshots) CameraSnapshot(_ context.Context, id string) ([]byte, error) {
	f.calls.Add(1)
	if f.err != nil {
		return nil, f.err
	}
	if id != "cam-1" {
		return nil, ErrUnknownCamera
	}
	return []byte("jpeg"), nil
}

func TestSnapshotHandler(t *testing.T) {
	s := &Server{}
	if rr := serve(s, http.MethodGet, "/api/cameras/cam-1/snapshot"); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("without a provider: status=%d, want 503", rr.Code)
	}

	p := &fakeSnapshots{}
	s.SetSnapshots(p)
	for i := 0; i < 2; i++ {
		rr := serve(s, http.MethodGet, "/api/cameras/cam-1/snapshot?t=1")
		if rr.Code != http.StatusOK || rr.Body.String() != "jpeg" {
			t.Fatalf("status=%d body=%q", rr.Code, rr.Body.String())
		}
		if ct := rr.Header().Get("Content-Type"); ct != "image/jpeg" {
			t.Fatalf("Content-Type=%q", ct)
		}
	}
	if n := p.calls.Load(); n != 1 {
		t.Errorf("provider called %d times for two requests within the TTL, want 1", n)
	}
	if rr := serve(s, http.MethodGet, "/api/cameras/other/snapshot"); rr.Code != http.StatusNotFound {
		t.Errorf("unknown camera: status=%d, want 404", rr.Code)
	}
	if rr := serve(s, http.MethodPost, "/api/cameras/cam-1/snapshot"); rr.Code == http.StatusOK {
		t.Errorf("POST snapshot answered 200")
	}

	failing := &Server{}
	fp := &fakeSnapshots{err: errors.New("snapshot: status 500")}
	failing.SetSnapshots(fp)
	for i := 0; i < 2; i++ {
		if rr := serve(failing, http.MethodGet, "/api/cameras/cam-1/snapshot"); rr.Code != http.StatusBadGateway {
			t.Fatalf("failing provider: status=%d, want 502", rr.Code)
		}
	}
	if n := fp.calls.Load(); n != 2 {
		t.Errorf("failures were cached: %d provider calls, want 2", n)
	}
}

func TestPublicCheck(t *testing.T) {
	decode := func(t *testing.T, rr *httptest.ResponseRecorder) publicCheckResponse {
		t.Helper()
		var out publicCheckResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %q: %v", rr.Body.String(), err)
		}
		return out
	}

	t.Run("not configured", func(t *testing.T) {
		out := decode(t, serve(&Server{}, http.MethodGet, "/api/public-check"))
		if out.OK || !strings.Contains(out.Error, "public_base_url") {
			t.Fatalf("got %+v", out)
		}
	})

	cases := []struct {
		name    string
		handler http.HandlerFunc
		ok      bool
		errHas  string
	}{
		{"bridge answers", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }, true, ""},
		{"proxy error", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "bad gateway", http.StatusBadGateway) }, false, "HTTP 502"},
		{"something else answers", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }, false, "not as this bridge"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			pub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				tc.handler(w, r)
			}))
			defer pub.Close()
			s := &Server{}
			s.SetStatus(staticStatus{s: StatusSnapshot{Bridge: BridgeStatus{PublicBaseURL: pub.URL + "/base/"}}})
			out := decode(t, serve(s, http.MethodGet, "/api/public-check"))
			if gotPath != "/base/healthz" {
				t.Errorf("checked path %q, want /base/healthz", gotPath)
			}
			if out.OK != tc.ok || !strings.Contains(out.Error, tc.errHas) {
				t.Errorf("got %+v, want ok=%v error containing %q", out, tc.ok, tc.errHas)
			}
		})
	}

	t.Run("unreachable", func(t *testing.T) {
		pub := httptest.NewServer(http.NotFoundHandler())
		url := pub.URL
		pub.Close()
		s := &Server{}
		s.SetStatus(staticStatus{s: StatusSnapshot{Bridge: BridgeStatus{PublicBaseURL: url}}})
		out := decode(t, serve(s, http.MethodGet, "/api/public-check"))
		if out.OK || out.Error == "" || strings.Contains(out.Error, `Get "`) {
			t.Fatalf("got %+v, want a bare network error", out)
		}
	})
}

// TestStatusNotice checks that the reason for setup mode reaches the page,
// and disappears once the bridge runs.
func TestStatusNotice(t *testing.T) {
	s := &Server{}
	s.SetNotice(Notice{Kind: NoticeConnecting, Host: "192.168.1.1", Detail: "no route to host"})
	var snap StatusSnapshot
	if err := json.Unmarshal(serve(s, http.MethodGet, "/api/status").Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if !snap.SetupMode || snap.Notice == nil || snap.Notice.Kind != NoticeConnecting || snap.Notice.Host != "192.168.1.1" {
		t.Fatalf("setup-mode status=%+v notice=%+v", snap, snap.Notice)
	}

	s.SetStatus(staticStatus{s: StatusSnapshot{UniFi: UniFiStatus{Connected: true}}})
	snap = StatusSnapshot{}
	if err := json.Unmarshal(serve(s, http.MethodGet, "/api/status").Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.SetupMode || snap.Notice != nil {
		t.Fatalf("running status still in setup mode: %+v", snap)
	}

	var nilServer *Server
	nilServer.SetNotice(Notice{Kind: NoticeAuth}) // must not panic: main calls it without a Supervisor
}

func TestWithPrefix(t *testing.T) {
	for _, tc := range []struct{ err, want string }{
		{"login: status 500: boom", "login: status 500: boom"},
		{"dial tcp: refused", "login: dial tcp: refused"},
		{"loginx", "login: loginx"},
	} {
		if got := withPrefix("login", errors.New(tc.err)); got != tc.want {
			t.Errorf("withPrefix(%q)=%q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestIconRoute(t *testing.T) {
	rr := serve(&Server{}, http.MethodGet, "/icon.svg")
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "image/svg+xml" {
		t.Errorf("Content-Type=%q", ct)
	}
	if rr.Body.String() != brand.IconSVG {
		t.Errorf("served icon differs from brand.IconSVG")
	}
	if body := serve(&Server{}, http.MethodGet, "/").Body.String(); !strings.Contains(body, `src="./icon.svg"`) {
		t.Errorf("page header does not use ./icon.svg")
	}
}

type fakeHealth struct {
	err   error
	block bool
}

func (f fakeHealth) Check(ctx context.Context) error {
	if f.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return f.err
}

// TestHealthz checks the endpoint the Dockerfile HEALTHCHECK, and so the
// Supervisor's watchdog, relies on.
func TestHealthz(t *testing.T) {
	running := staticStatus{s: StatusSnapshot{UniFi: UniFiStatus{Connected: true}}}

	t.Run("setup mode is healthy even with a failing checker", func(t *testing.T) {
		s := &Server{}
		s.SetNotice(Notice{Kind: NoticeAuth})
		s.SetHealth(fakeHealth{err: errors.New("broken")})
		if rr := serve(s, http.MethodGet, "/healthz"); rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%q, want 200: a restart cannot fix setup mode", rr.Code, rr.Body.String())
		}
	})
	t.Run("running and healthy", func(t *testing.T) {
		s := &Server{}
		s.SetStatus(running)
		s.SetHealth(fakeHealth{})
		if rr := serve(s, http.MethodGet, "/healthz"); rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%q", rr.Code, rr.Body.String())
		}
	})
	t.Run("running and stuck", func(t *testing.T) {
		s := &Server{}
		s.SetStatus(running)
		s.SetHealth(fakeHealth{err: errors.New("camera refresh loop stuck")})
		rr := serve(s, http.MethodGet, "/healthz")
		if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "refresh loop stuck") {
			t.Fatalf("status=%d body=%q, want 503 with the reason", rr.Code, rr.Body.String())
		}
	})
	t.Run("a hanging check answers 503 in time", func(t *testing.T) {
		old := healthTimeout
		healthTimeout = 50 * time.Millisecond
		defer func() { healthTimeout = old }()
		s := &Server{}
		s.SetStatus(running)
		s.SetHealth(fakeHealth{block: true})
		start := time.Now()
		rr := serve(s, http.MethodGet, "/healthz")
		if rr.Code != http.StatusServiceUnavailable || time.Since(start) > 2*time.Second {
			t.Fatalf("status=%d after %s", rr.Code, time.Since(start))
		}
	})
}
