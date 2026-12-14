package unifi

import "testing"

func TestRTSPChannel(t *testing.T) {
	cam := Camera{Channels: []Channel{
		{ID: 0, Name: "High", Width: 2688, Height: 1512, RTSPAlias: "hi", IsRTSPEnabled: true},
		{ID: 1, Name: "Medium", Width: 1280, Height: 720, RTSPAlias: "med", IsRTSPEnabled: true},
		{ID: 2, Name: "Low", Width: 640, Height: 360},
		{ID: 3, Name: "Package Camera", Width: 1600, Height: 1200, RTSPAlias: "pkg", IsRTSPEnabled: true},
	}}
	for quality, want := range map[string]string{
		"":       "hi",
		"high":   "hi",
		"medium": "med",
		"MEDIUM": "med",
		"low":    "hi", // RTSP off on Low: fall back to the best channel
		"bogus":  "hi",
	} {
		ch := cam.RTSPChannel(quality)
		if ch == nil || ch.RTSPAlias != want {
			t.Errorf("RTSPChannel(%q) = %+v, want alias %q", quality, ch, want)
		}
	}
	if ch := (Camera{}).RTSPChannel("medium"); ch != nil {
		t.Errorf("camera without RTSP channels returned %+v", ch)
	}
}
