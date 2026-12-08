package cmd

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/zgs225/displayctl/internal/layout"
	"github.com/zgs225/displayctl/internal/profile"
	"github.com/zgs225/displayctl/internal/xrandr"
)

// captureStderr runs fn with os.Stderr redirected into a pipe and returns what
// was written, so the warn-only paths can be asserted without a live X server.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stderr = w
	defer func() { os.Stderr = old }()

	fn()

	if err := w.Close(); err != nil {
		t.Fatalf("close stderr pipe: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read stderr pipe: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("close stderr reader: %v", err)
	}
	return string(out)
}

// resizeStubs replaces the resize path's side effects with recorders so
// refreshDPI can be exercised without a live X server or real hooks.
type resizeStubs struct {
	dpi        int
	xcursor    int
	hookEnv    map[string]string
	hookCalled bool
}

func stubResize(t *testing.T) *resizeStubs {
	t.Helper()
	s := &resizeStubs{}
	origXrandr, origXft, origCursor, origHook := setXrandrDPI, setXftDPI, setXcursorSize, runPostSwitch
	t.Cleanup(func() {
		setXrandrDPI, setXftDPI, setXcursorSize, runPostSwitch = origXrandr, origXft, origCursor, origHook
	})
	setXrandrDPI = func(v int) error { s.dpi = v; return nil }
	setXftDPI = func(v int) error { return nil }
	setXcursorSize = func(v int) error { s.xcursor = v; return nil }
	runPostSwitch = func(dir string, env map[string]string) error {
		s.hookCalled = true
		s.hookEnv = env
		return nil
	}
	return s
}

func intPtr(v int) *int { return &v }

// activePrimary is a mm-less active primary output: it exercises the width-tier
// fallback (Virtual-1 / RDP / EDID-less panels).
func activePrimary(mode string) []xrandr.Output {
	return []xrandr.Output{
		{Name: "eDP-1", Connected: true, Primary: true, Mode: mode},
	}
}

// activeDock is the real docked pair: 189.0 ppi laptop panel + 157.6 ppi 4K
// external, both reporting their physical size.
func activeDock() []xrandr.Output {
	return []xrandr.Output{
		{Name: "eDP-1", Connected: true, Primary: true, Mode: "2560x1600", WidthMM: 344, HeightMM: 215},
		{Name: "DP-1-1", Connected: true, Mode: "3840x2160", WidthMM: 619, HeightMM: 348},
	}
}

// A profile with a fixed [dpi] value must be honored on a pure resize, even
// when the width-based tier would pick something else (2560px → 144).
func TestRefreshDPIResizeHonorsProfileFixedValue(t *testing.T) {
	s := stubResize(t)
	lastProfile = &profile.Profile{DPI: profile.DPIConfig{Value: intPtr(168)}}
	t.Cleanup(func() { lastProfile = nil })

	refreshDPI(t.TempDir(), activePrimary("2560x1600"))

	if s.dpi != 168 {
		t.Errorf("refreshDPI dpi = %d, want 168 (profile fixed value)", s.dpi)
	}
	if s.xcursor != 42 { // 24 * 168 / 96
		t.Errorf("xcursor size = %d, want 42", s.xcursor)
	}
	if !s.hookCalled {
		t.Fatal("post-switch hooks were not run")
	}
	if got := s.hookEnv["DISPLAYCTL_DPI"]; got != "168" {
		t.Errorf("hook DISPLAYCTL_DPI = %q, want 168", got)
	}
}

// Legacy [output] profiles (e.g. virtual-default / xrdp) are recorded the same
// way, so their fixed DPI also survives a resize.
func TestRefreshDPIResizeHonorsLegacyProfileFixedValue(t *testing.T) {
	s := stubResize(t)
	lastProfile = &profile.Profile{
		Output: &profile.LegacyOutput{Name: "eDP-1", Mode: "current"},
		DPI:    profile.DPIConfig{Value: intPtr(192)},
	}
	t.Cleanup(func() { lastProfile = nil })

	refreshDPI(t.TempDir(), activePrimary("2560x1600"))

	if s.dpi != 192 {
		t.Errorf("refreshDPI dpi = %d, want 192 (legacy profile fixed value)", s.dpi)
	}
	if got := s.hookEnv["DISPLAYCTL_DPI"]; got != "192" {
		t.Errorf("hook DISPLAYCTL_DPI = %q, want 192", got)
	}
}

// Tier-based (or unknown) profiles keep the historical width-based behaviour.
func TestRefreshDPIResizeFallsBackToTiers(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string
		want int
	}{
		{"2560px -> 144", "2560x1600", 144},
		{"3840px -> 192", "3840x2160", 192},
		{"1920px -> 96", "1920x1080", 96},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := stubResize(t)
			tiers := true
			lastProfile = &profile.Profile{DPI: profile.DPIConfig{Tiers: &tiers}}
			t.Cleanup(func() { lastProfile = nil })

			refreshDPI(t.TempDir(), activePrimary(tc.mode))

			if s.dpi != tc.want {
				t.Errorf("refreshDPI dpi = %d, want %d (tiers)", s.dpi, tc.want)
			}
		})
	}
}

// No remembered profile at all (e.g. no profile resolved yet) → tiers.
func TestEffectiveDPINilProfileUsesTiers(t *testing.T) {
	if got := effectiveDPI(nil, activePrimary("2560x1600")); got != 144 {
		t.Errorf("effectiveDPI(nil, mm-less 2560x1600) = %d, want 144", got)
	}
}

// The resize path uses the same PPI aggregation as apply: laptop 189.0 ppi +
// external 157.6 ppi → min policy → 168 ("least dense output decides").
func TestEffectiveDPIFromPPIAggregation(t *testing.T) {
	tiers := true
	for _, tc := range []struct {
		name   string
		policy string
		want   int
	}{
		{"min (default)", "", 168},
		{"min", "min", 168},
		{"geomean", "geomean", 168},
		{"max", "max", 192},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &profile.Profile{DPI: profile.DPIConfig{Tiers: &tiers, Policy: tc.policy}}
			if got := effectiveDPI(p, activeDock()); got != tc.want {
				t.Errorf("effectiveDPI(%s) = %d, want %d", tc.name, got, tc.want)
			}
		})
	}
}

// A fixed [dpi] value still beats any policy, even when the policy would pick
// a denser ladder step for the single connected panel.
func TestEffectiveDPIValueBeatsPolicy(t *testing.T) {
	tiers := true
	p := &profile.Profile{DPI: profile.DPIConfig{Value: intPtr(168), Tiers: &tiers, Policy: "max"}}
	laptopAlone := []xrandr.Output{
		{Name: "eDP-1", Connected: true, Primary: true, Mode: "2560x1600", WidthMM: 344, HeightMM: 215},
	}
	if got := effectiveDPI(p, laptopAlone); got != 168 {
		t.Errorf("effectiveDPI = %d, want 168 (pin beats policy; 189 ppi would snap to 192)", got)
	}
}

// refreshDPI must aggregate the whole active set, not just the primary's mode
// width: the 4K external drags the dock down from 192 to 168.
func TestRefreshDPIResizeUsesPPIAggregation(t *testing.T) {
	s := stubResize(t)
	tiers := true
	lastProfile = &profile.Profile{DPI: profile.DPIConfig{Tiers: &tiers, Policy: "min"}}
	t.Cleanup(func() { lastProfile = nil })

	refreshDPI(t.TempDir(), activeDock())

	if s.dpi != 168 {
		t.Errorf("refreshDPI dpi = %d, want 168 (min ppi of 189.0/157.6)", s.dpi)
	}
	if got := s.hookEnv["DISPLAYCTL_DPI"]; got != "168" {
		t.Errorf("hook DISPLAYCTL_DPI = %q, want 168", got)
	}
}

// mm == 0 (Virtual-1 / RDP) on the resize path: fall back to the width tiers,
// warn once, never panic.
func TestRefreshDPIResizeMMLessWarnsAndFallsBackToTiers(t *testing.T) {
	s := stubResize(t)
	tiers := true
	lastProfile = &profile.Profile{DPI: profile.DPIConfig{Tiers: &tiers, Policy: "min"}}
	t.Cleanup(func() { lastProfile = nil })

	stderr := captureStderr(t, func() {
		refreshDPI(t.TempDir(), activePrimary("2560x1600"))
	})

	if s.dpi != 144 {
		t.Errorf("refreshDPI dpi = %d, want 144 (width tiers fallback)", s.dpi)
	}
	if n := strings.Count(stderr, "WidthMM=0"); n != 1 {
		t.Errorf("WidthMM=0 warnings = %d, want exactly 1; stderr=%q", n, stderr)
	}
}

// A spread_limit breach is warn-only: the DPI is whatever the policy says.
func TestRefreshDPIResizeSpreadLimitWarnsOnly(t *testing.T) {
	s := stubResize(t)
	tiers := true
	lastProfile = &profile.Profile{DPI: profile.DPIConfig{Tiers: &tiers, Policy: "min", SpreadLimit: 1.5}}
	t.Cleanup(func() { lastProfile = nil })

	outs := []xrandr.Output{
		{Name: "eDP-1", Connected: true, Primary: true, Mode: "2560x1600", WidthMM: 344, HeightMM: 215},
		{Name: "DP-3", Connected: true, Mode: "3840x2160", WidthMM: 1218, HeightMM: 685},
	}
	stderr := captureStderr(t, func() { refreshDPI(t.TempDir(), outs) })

	if s.dpi != 96 {
		t.Errorf("refreshDPI dpi = %d, want 96 (min policy, spread 2.36 warned about but not acted on)", s.dpi)
	}
	if n := strings.Count(stderr, "spread_limit"); n != 1 {
		t.Errorf("spread_limit warnings = %d, want exactly 1; stderr=%q", n, stderr)
	}
}

// A generated profile pinned by layout.PinDPI must survive a pure resize with
// the fixed DPI. This is the dock/unknown-combo path: the plan is 168, so a
// later RandR resize must not snap back to the 144 tier.
func TestRefreshDPIResizeHonorsPinnedGeneratedProfile(t *testing.T) {
	s := stubResize(t)
	tiers := true
	lastProfile = &profile.Profile{DPI: profile.DPIConfig{Tiers: &tiers}}
	layout.PinDPI(lastProfile, 168)
	t.Cleanup(func() { lastProfile = nil })

	refreshDPI(t.TempDir(), activePrimary("2560x1600"))

	if s.dpi != 168 {
		t.Errorf("refreshDPI dpi = %d, want pinned 168", s.dpi)
	}
	if got := s.hookEnv["DISPLAYCTL_DPI"]; got != "168" {
		t.Errorf("hook DISPLAYCTL_DPI = %q, want 168", got)
	}
}
