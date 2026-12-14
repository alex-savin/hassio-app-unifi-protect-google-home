package bridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHealthzURL(t *testing.T) {
	for addr, want := range map[string]string{
		"0.0.0.0:8099":   "http://127.0.0.1:8099/healthz",
		":8099":          "http://127.0.0.1:8099/healthz",
		"[::]:9000":      "http://127.0.0.1:9000/healthz",
		"10.0.0.5:8099":  "http://10.0.0.5:8099/healthz",
		"not-an-address": "http://127.0.0.1:8099/healthz",
	} {
		if got := healthzURL(addr); got != want {
			t.Errorf("healthzURL(%q)=%q, want %q", addr, got, want)
		}
	}
}

// TestHealthCheck covers what makes the watchdog restart the add-on: a
// stuck refresh loop or a public endpoint that stopped answering, and
// nothing else.
func TestHealthCheck(t *testing.T) {
	f := newFakeController(t)
	r, _, _ := newTestReconciler(t, f)
	ctx := context.Background()
	if _, err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer public.Close()
	h := NewHealth(r, strings.TrimPrefix(public.URL, "http://"))

	if err := h.Check(ctx); err != nil {
		t.Fatalf("healthy bridge: %v", err)
	}

	// A failed refresh (Protect unreachable) still counts as the loop
	// running: it must not fail the check.
	f.srv.Close()
	if _, err := r.Refresh(ctx); err == nil {
		t.Fatal("refresh against a closed controller succeeded")
	}
	if err := h.Check(ctx); err != nil {
		t.Fatalf("unreachable Protect failed the check: %v", err)
	}

	// A loop that stopped finishing refreshes fails it.
	r.refreshedAt.Store(time.Now().Add(-refreshStaleAfter - time.Minute).UnixNano())
	if err := h.Check(ctx); err == nil || !strings.Contains(err.Error(), "refresh loop stuck") {
		t.Fatalf("stale loop: err=%v", err)
	}
	r.refreshedAt.Store(time.Now().UnixNano())

	// So does a public endpoint that stopped answering.
	public.Close()
	if err := h.Check(ctx); err == nil || !strings.Contains(err.Error(), "public endpoint") {
		t.Fatalf("dead public endpoint: err=%v", err)
	}
}
