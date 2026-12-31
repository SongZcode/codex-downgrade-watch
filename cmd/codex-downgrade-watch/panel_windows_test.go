//go:build windows && (amd64 || 386 || arm64)

package main

import (
	"bytes"
	"image/png"
	"testing"
)

func TestPanelMonitorScaling(t *testing.T) {
	work := panelRect{0, 0, 2560, 1368}
	for _, tc := range []struct{ dpi, w, h int32 }{{96, 332, 224}, {120, 415, 280}, {144, 498, 336}, {168, 581, 392}, {192, 664, 448}} {
		frame := panelPoint{22, 56}
		bounds := panelBounds(work, panelPoint{1280, 684}, tc.dpi, frame)
		if bounds.width()-frame.X != tc.w || bounds.height()-frame.Y != tc.h {
			t.Errorf("dpi %d produced client %dx%d", tc.dpi, bounds.width()-frame.X, bounds.height()-frame.Y)
		}
		if dx := bounds.Left + bounds.Right - 2560; dx < -1 || dx > 1 {
			t.Fatal("not horizontally centered", bounds)
		}
		if dy := bounds.Top + bounds.Bottom - 1368; dy < -1 || dy > 1 {
			t.Fatal("not vertically centered", bounds)
		}
	}
}

func TestPanelStaysInWorkArea(t *testing.T) {
	for _, area := range []panelRect{{-1920, 60, 0, 1080}, {0, -900, 1600, -48}, {100, 200, 465, 470}} {
		for _, at := range []panelPoint{{-5000, -3000}, {50, 70}, {3000, 3000}} {
			got := panelBounds(area, at, 144, panelPoint{22, 56})
			if got.Left < area.Left || got.Top < area.Top || got.Right > area.Right || got.Bottom > area.Bottom || got.width() != min(area.width(), 520) || got.height() != min(area.height(), 392) {
				t.Errorf("%+v escaped work area %+v", got, area)
			}
		}
	}
}

func TestPanelAcceptsOnlyLocalAddress(t *testing.T) {
	for _, address := range []string{"0.0.0.0:18765", "192.0.2.14:18765", "example.invalid:1234", "localhost:", "localhost:0", "localhost:70000", "127.0.0.1:80/example", "localhost:1234@remote.invalid", "127.0.0.1:1234?unexpected=true", "[::]:8000"} {
		if _, err := panelAddress(address); err == nil {
			t.Errorf("accepted %q", address)
		}
	}
	for _, address := range []string{"127.0.0.1:18765", "localhost:3000", "[::1]:8400"} {
		if got, err := panelAddress(address); err != nil || got != address {
			t.Errorf("panel address %q: %q, %v", address, got, err)
		}
	}
}

func TestPanelIcon(t *testing.T) {
	info, err := png.DecodeConfig(bytes.NewReader(panelLogo))
	if err != nil || info.Width != info.Height || info.Width < 48 {
		t.Fatalf("invalid icon: %v, %v", info, err)
	}
}
