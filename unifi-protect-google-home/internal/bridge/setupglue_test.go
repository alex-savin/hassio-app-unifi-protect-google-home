package bridge

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/config"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/setup"
)

// TestStatusStreamInfo checks what the status page is told about each
// camera's stream: the channel it streams, and no channel once RTSP is
// turned off in Protect (the camera stays listed, but cannot play).
func TestStatusStreamInfo(t *testing.T) {
	f := newFakeController(t)
	r, _, src := newTestReconciler(t, f)
	ctx := context.Background()
	if _, err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Bridge.StreamQuality = "medium"
	st := NewStatus(cfg, r.unifi, src, nil, nil, r, "")

	snap := st.Status()
	if snap.Bridge.StreamQuality != "medium" {
		t.Errorf("stream_quality=%q, want medium", snap.Bridge.StreamQuality)
	}
	if len(snap.Cameras) != 1 {
		t.Fatalf("cameras=%+v", snap.Cameras)
	}
	if c := snap.Cameras[0]; !c.Streamable || c.Width != 1920 || c.Height != 1080 {
		t.Errorf("streaming camera reported as %+v", c)
	}

	f.update(func(f *fakeController) { f.rtspOn = false })
	if _, err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if c := st.Status().Cameras[0]; c.Streamable || c.Width != 0 {
		t.Errorf("camera without RTSP reported as %+v", c)
	}
}

// TestStatusCameraSnapshot checks that thumbnails are fetched scaled down,
// and only for cameras from the bootstrap: the ID is put into a Protect
// API path called with the add-on's credentials.
func TestStatusCameraSnapshot(t *testing.T) {
	f := newFakeController(t)
	r, _, src := newTestReconciler(t, f)
	ctx := context.Background()
	if _, err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	st := NewStatus(&config.Config{}, r.unifi, src, nil, nil, r, "")

	img, err := st.CameraSnapshot(ctx, "cam-1")
	if err != nil || string(img) != "jpeg" {
		t.Fatalf("snapshot=%q err=%v", img, err)
	}
	for _, id := range []string{"cam-2", "../nvr", ""} {
		if _, err := st.CameraSnapshot(ctx, id); !errors.Is(err, setup.ErrUnknownCamera) {
			t.Errorf("CameraSnapshot(%q) err=%v, want ErrUnknownCamera", id, err)
		}
	}

	f.mu.Lock()
	reqs := append([]string(nil), f.snapReqs...)
	f.mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("controller got %d snapshot requests, want 1: %v", len(reqs), reqs)
	}
	if !strings.HasPrefix(reqs[0], "/proxy/protect/api/cameras/cam-1/snapshot?") || !strings.Contains(reqs[0], "w=640") {
		t.Errorf("snapshot request %q", reqs[0])
	}
}
