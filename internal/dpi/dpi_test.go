package dpi

import (
	"math"
	"strings"
	"testing"

	"github.com/zgs225/displayctl/internal/xrandr"
)

// Panel fixtures using real `xrandr --query` conventions: active mode WxH and
// the physical size in mm that xrandr reports on the output's first line.
func out(name, mode string, wmm, hmm int) xrandr.Output {
	return xrandr.Output{Name: name, Connected: true, Mode: mode, WidthMM: wmm, HeightMM: hmm}
}

// The eight hardware combinations from the design doc §5.5 minimax study.
func laptop() xrandr.Output { return out("eDP-1", "2560x1600", 344, 215) }
func ext4k() xrandr.Output  { return out("DP-1-1", "3840x2160", 619, 348) }
func fhd24() xrandr.Output  { return out("HDMI-1", "1920x1080", 531, 299) }
func fhd24b() xrandr.Output { return out("HDMI-2", "1920x1080", 531, 299) }
func qhd27() xrandr.Output  { return out("DP-2", "2560x1440", 597, 336) }
func tv4k55() xrandr.Output { return out("DP-3", "3840x2160", 1218, 685) }
func uhd27() xrandr.Output  { return out("DP-4", "3840x2160", 597, 336) }

func near(a, b float64) bool { return math.Abs(a-b) < 0.05 }

func TestPPIDiagonal(t *testing.T) {
	for _, tc := range []struct {
		name           string
		w, h, wmm, hmm int
		want           float64
	}{
		{"laptop 2560x1600 @344x215", 2560, 1600, 344, 215, 189.0},
		{"external 3840x2160 @619x348", 3840, 2160, 619, 348, 157.6},
		{"1080p 24\" @531x299", 1920, 1080, 531, 299, 91.8},
		{"1440p 27\" @597x336", 2560, 1440, 597, 336, 108.9},
		{"4K 55\" TV @1218x685", 3840, 2160, 1218, 685, 80.1},
		{"4K 27\" @597x336", 3840, 2160, 597, 336, 163.4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PPI(tc.w, tc.h, tc.wmm, tc.hmm); !near(got, tc.want) {
				t.Errorf("PPI = %.3f, want ~%.1f", got, tc.want)
			}
		})
	}
}

// mm == 0 is the VM / RDP / Virtual-1 / EDID-less case: PPI must be 0, never a
// divide-by-zero panic.
func TestPPIUnknownPhysicalSize(t *testing.T) {
	for _, tc := range []struct{ wmm, hmm int }{{0, 0}, {344, 0}, {0, 215}, {-1, -1}} {
		if got := PPI(2560, 1600, tc.wmm, tc.hmm); got != 0 {
			t.Errorf("PPI(2560,1600,%d,%d) = %v, want 0", tc.wmm, tc.hmm, got)
		}
	}
	if got := PPI(0, 0, 344, 215); got != 0 {
		t.Errorf("PPI with no mode = %v, want 0", got)
	}
}

func TestSnapLadderTiesRoundDown(t *testing.T) {
	for _, tc := range []struct {
		x    float64
		want int
	}{
		{0, 96},
		{50, 96},
		{96, 96},
		{107.9, 96},
		{108, 96}, // tie: 96|120 midpoint rounds DOWN
		{108.1, 120},
		{120, 120},
		{132, 120}, // tie
		{144, 144},
		{156, 144}, // tie
		{168, 168},
		{180, 168}, // tie
		{189.05, 192},
		{192, 192},
		{204, 192}, // tie
		{216, 216},
		{300, 216}, // clamp
	} {
		if got := SnapLadder(tc.x); got != tc.want {
			t.Errorf("SnapLadder(%v) = %d, want %d", tc.x, got, tc.want)
		}
	}
}

// Golden policy table (design doc §5.5, verification V13).
func TestCalculateFromOutputsGoldenTable(t *testing.T) {
	for _, tc := range []struct {
		name         string
		outs         []xrandr.Output
		min, geomean int
		max          int
	}{
		{"laptop alone (189.0 ppi)", []xrandr.Output{laptop()}, 192, 192, 192},
		{"laptop + external 4K (189.0 + 157.6)", []xrandr.Output{laptop(), ext4k()}, 168, 168, 192},
		{"laptop + 1080p24 (189.0 + 91.8)", []xrandr.Output{laptop(), fhd24()}, 96, 120, 192},
		{"laptop + 1440p27 (189.0 + 108.9)", []xrandr.Output{laptop(), qhd27()}, 120, 144, 192},
		{"laptop + 4K55 TV (189.0 + 80.1)", []xrandr.Output{laptop(), tv4k55()}, 96, 120, 192},
		{"external alone (157.6)", []xrandr.Output{ext4k()}, 168, 168, 168},
		{"two 1080p24 (91.8 + 91.8)", []xrandr.Output{fhd24(), fhd24b()}, 96, 96, 96},
		{"4K27 + 4K55 TV (163.4 + 80.1)", []xrandr.Output{uhd27(), tv4k55()}, 96, 120, 168},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for policy, want := range map[string]int{
				PolicyMin:     tc.min,
				PolicyGeomean: tc.geomean,
				PolicyMax:     tc.max,
			} {
				if got := CalculateFromOutputs(tc.outs, policy); got != want {
					t.Errorf("CalculateFromOutputs(%s) = %d, want %d", policy, got, want)
				}
			}
			// An empty policy is documented to mean min.
			if got := CalculateFromOutputs(tc.outs, ""); got != tc.min {
				t.Errorf("CalculateFromOutputs(\"\") = %d, want %d (min default)", got, tc.min)
			}
		})
	}
}

// Inactive outputs never participate, and a group with no mm yields 0 so the
// caller can fall back to the width tiers.
func TestCalculateFromOutputsIgnoresInactiveAndMMLess(t *testing.T) {
	off := xrandr.Output{Name: "DP-9", Connected: true, Mode: "", WidthMM: 0, HeightMM: 0}
	if got := CalculateFromOutputs([]xrandr.Output{laptop(), off}, PolicyMin); got != 192 {
		t.Errorf("inactive output must not change the result: got %d, want 192", got)
	}
	mmLess := xrandr.Output{Name: "Virtual-1", Connected: true, Mode: "1920x1080"}
	if got := CalculateFromOutputs([]xrandr.Output{mmLess}, PolicyMin); got != 0 {
		t.Errorf("mm-less group = %d, want 0 (caller falls back to tiers)", got)
	}
}

func TestSpread(t *testing.T) {
	if got := Spread([]xrandr.Output{laptop(), ext4k()}); !near(got, 1.20) {
		t.Errorf("Spread(laptop+external) = %.3f, want 1.20", got)
	}
	if got := Spread([]xrandr.Output{laptop(), tv4k55()}); !near(got, 2.36) {
		t.Errorf("Spread(laptop+TV) = %.3f, want 2.36", got)
	}
	if got := Spread([]xrandr.Output{laptop()}); got != 0 {
		t.Errorf("Spread(single output) = %v, want 0", got)
	}
}

// value always wins, whatever the policy or the panels say.
func TestResolveValueBeatsPolicy(t *testing.T) {
	dec := Resolve([]xrandr.Output{laptop(), ext4k()}, Config{Value: 168, Policy: PolicyMax})
	if dec.DPI != 168 || dec.Source != SourceValue {
		t.Errorf("Resolve = %d/%s, want 168/value (explicit pin beats policy)", dec.DPI, dec.Source)
	}
}

func TestResolveReferenceDecidesSingleOutput(t *testing.T) {
	outs := []xrandr.Output{laptop(), ext4k()}
	dec := Resolve(outs, Config{Reference: "eDP-1", Policy: PolicyMin, Tiers: true})
	if dec.DPI != 192 || dec.Source != SourceReference {
		t.Errorf("Resolve(reference=eDP-1) = %d/%s, want 192/reference (189 ppi snaps to 192)", dec.DPI, dec.Source)
	}
	dec = Resolve(outs, Config{Reference: "DP-1-1", Policy: PolicyMin, Tiers: true})
	if dec.DPI != 168 || dec.Source != SourceReference {
		t.Errorf("Resolve(reference=DP-1-1) = %d/%s, want 168/reference (157.6 ppi snaps to 168)", dec.DPI, dec.Source)
	}
}

// One mm-less output (Virtual-1, RDP, EDID-less) makes the whole group fall back
// to the width tiers, with exactly one warning and no panic.
func TestResolveFallsBackToTiersWhenMMMissing(t *testing.T) {
	virt := xrandr.Output{Name: "Virtual-1", Connected: true, Mode: "2560x1600"}
	dec := Resolve([]xrandr.Output{virt}, Config{Policy: PolicyMin, Tiers: true})
	if dec.DPI != 144 || dec.Source != SourceTiers {
		t.Errorf("Resolve(mm-less 2560px) = %d/%s, want 144/tiers", dec.DPI, dec.Source)
	}
	if len(dec.Warnings) != 1 || !strings.Contains(dec.Warnings[0], "WidthMM=0") {
		t.Errorf("warnings = %v, want exactly one WidthMM=0 warning", dec.Warnings)
	}

	// Mixed group: one real panel + one mm-less output still falls back.
	dec = Resolve([]xrandr.Output{laptop(), virt}, Config{Policy: PolicyMin, Tiers: true})
	if dec.DPI != 144 || dec.Source != SourceTiers {
		t.Errorf("Resolve(laptop+mm-less) = %d/%s, want 144/tiers", dec.DPI, dec.Source)
	}
	if len(dec.Warnings) != 1 {
		t.Errorf("warnings = %v, want exactly one", dec.Warnings)
	}
}

// spread_limit breach is warn-only: the DPI is unchanged.
func TestResolveSpreadLimitWarnsOnly(t *testing.T) {
	outs := []xrandr.Output{laptop(), tv4k55()}
	loose := Resolve(outs, Config{Policy: PolicyMin, Tiers: true, SpreadLimit: 1.5})
	if loose.DPI != 96 {
		t.Fatalf("DPI with spread_limit = %d, want 96 (min policy)", loose.DPI)
	}
	if len(loose.Warnings) != 1 || !strings.Contains(loose.Warnings[0], "spread_limit") {
		t.Fatalf("warnings = %v, want one spread_limit warning", loose.Warnings)
	}

	// A dock-like pair under the limit must not warn, and the DPI matches the
	// unlimited result exactly.
	dock := []xrandr.Output{laptop(), ext4k()}
	withLimit := Resolve(dock, Config{Policy: PolicyMin, Tiers: true, SpreadLimit: 1.5})
	noLimit := Resolve(dock, Config{Policy: PolicyMin, Tiers: true})
	if withLimit.DPI != noLimit.DPI || withLimit.DPI != 168 {
		t.Errorf("spread_limit changed the DPI: %d vs %d, want both 168", withLimit.DPI, noLimit.DPI)
	}
	if len(withLimit.Warnings) != 0 {
		t.Errorf("warnings = %v, want none under the limit", withLimit.Warnings)
	}
}

// A bare [dpi] table (no value, tiers, policy or reference) keeps the current
// DPI: 0 = leave unchanged, as before this phase.
func TestResolveBareConfigLeavesDPIAttached(t *testing.T) {
	if dec := Resolve([]xrandr.Output{laptop()}, Config{}); dec.DPI != 0 || dec.Source != SourceNone {
		t.Errorf("Resolve(bare) = %d/%s, want 0/none", dec.DPI, dec.Source)
	}
	if dec := Resolve(nil, Config{Value: 168}); dec.DPI != 168 {
		t.Errorf("explicit value must survive an empty output list: got %d", dec.DPI)
	}
}

// hiPPI is a ~405.7 ppi panel (1920x1080 on 120x68 mm): far past the ladder's
// 216 clamp, so only max_scale can bring it down further.
func hiPPI() xrandr.Output { return out("DP-9", "1920x1080", 120, 68) }

func scalePtr(v float64) *float64 { return &v }

// max_scale is a ceiling on the SCALE (dpi/96), not on the dpi. It is applied to
// the raw PPI before the ladder snap, only ever lowers a value, and never
// touches an explicit pin.
func TestResolveMaxScaleCeiling(t *testing.T) {
	for _, tc := range []struct {
		name string
		outs []xrandr.Output
		cfg  Config
		want int
	}{
		{
			name: "no ceiling: 405.7 ppi -> ladder clamp 216",
			outs: []xrandr.Output{hiPPI()},
			cfg:  Config{Tiers: true, Policy: PolicyMin},
			want: 216,
		},
		{
			name: "max_scale=1.5: 405.7 ppi -> 144",
			outs: []xrandr.Output{hiPPI()},
			cfg:  Config{Tiers: true, Policy: PolicyMin, MaxScale: scalePtr(1.5)},
			want: 144,
		},
		{
			name: "max_scale=2.25: 189.0 ppi (snaps to 192) -> 192, ceiling above value",
			outs: []xrandr.Output{laptop()},
			cfg:  Config{Tiers: true, Policy: PolicyMin, MaxScale: scalePtr(2.25)},
			want: 192,
		},
		{
			name: "max_scale=1.5 never raises: 91.8 ppi -> 96",
			outs: []xrandr.Output{fhd24()},
			cfg:  Config{Tiers: true, Policy: PolicyMin, MaxScale: scalePtr(1.5)},
			want: 96,
		},
		{
			name: "value=168 beats any ceiling",
			outs: []xrandr.Output{hiPPI()},
			cfg:  Config{Value: 168, Tiers: true, Policy: PolicyMax, MaxScale: scalePtr(1.0)},
			want: 168,
		},
		{
			name: "ceiling applies to the explicit-reference path too",
			outs: []xrandr.Output{laptop(), ext4k()},
			cfg:  Config{Tiers: true, Reference: "eDP-1", MaxScale: scalePtr(1.5)},
			want: 144,
		},
		{
			name: "ceiling applies to the mm-less width-tier fallback",
			outs: []xrandr.Output{{Name: "Virtual-1", Connected: true, Mode: "3840x2160"}},
			cfg:  Config{Tiers: true, Policy: PolicyMin, MaxScale: scalePtr(1.5)},
			want: 144, // tiers(3840)=192, capped to 1.5x
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Resolve(tc.outs, tc.cfg).DPI; got != tc.want {
				t.Errorf("Resolve max_scale=%v = %d, want %d", tc.cfg.MaxScale, got, tc.want)
			}
		})
	}
}

// A non-ladder-aligned ceiling must never leak an off-ladder DPI: the raw value
// is clamped BEFORE the snap, so 1.8x (172.8 dpi) still lands on 168.
func TestResolveMaxScaleOffLadderStaysOnLadder(t *testing.T) {
	got := Resolve([]xrandr.Output{hiPPI()}, Config{Tiers: true, Policy: PolicyMin, MaxScale: scalePtr(1.8)}).DPI
	if got != 168 {
		t.Errorf("max_scale=1.8 -> %d, want 168 (raw clamped to 172.8, then snapped down)", got)
	}
	for _, v := range Ladder {
		if got == v {
			return
		}
	}
	t.Errorf("max_scale produced off-ladder DPI %d", got)
}

// Machine defaults ([defaults] in config.toml) are inherited only where the
// profile leaves a knob unset; profile-level values win.
func TestConfigWithDefaults(t *testing.T) {
	defaults := Config{Policy: PolicyMax, SpreadLimit: 1.5, MaxScale: scalePtr(1.5)}
	outs := []xrandr.Output{laptop()} // 189.0 ppi

	for _, tc := range []struct {
		name       string
		profile    Config
		wantPolicy string
		wantLimit  float64
		wantScale  *float64
		wantDPI    int
	}{
		{
			name:       "bare profile inherits every default",
			profile:    Config{Tiers: true},
			wantPolicy: PolicyMax,
			wantLimit:  1.5,
			wantScale:  scalePtr(1.5),
			wantDPI:    144, // 189.0 clamped to 1.5x
		},
		{
			name:       "profile max_scale overrides the default",
			profile:    Config{Tiers: true, MaxScale: scalePtr(2.25)},
			wantPolicy: PolicyMax,
			wantLimit:  1.5,
			wantScale:  scalePtr(2.25),
			wantDPI:    192,
		},
		{
			name:       "profile policy overrides the default",
			profile:    Config{Tiers: true, Policy: PolicyMin, MaxScale: scalePtr(2.25)},
			wantPolicy: PolicyMin,
			wantLimit:  1.5,
			wantScale:  scalePtr(2.25),
			wantDPI:    192,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merged := tc.profile.WithDefaults(defaults)
			if merged.Policy != tc.wantPolicy || merged.SpreadLimit != tc.wantLimit {
				t.Errorf("merged policy/limit = %q/%v, want %q/%v",
					merged.Policy, merged.SpreadLimit, tc.wantPolicy, tc.wantLimit)
			}
			if (merged.MaxScale == nil) != (tc.wantScale == nil) ||
				(merged.MaxScale != nil && *merged.MaxScale != *tc.wantScale) {
				t.Fatalf("merged max_scale = %v, want %v", merged.MaxScale, tc.wantScale)
			}
			if got := Resolve(outs, merged).DPI; got != tc.wantDPI {
				t.Errorf("DPI = %d, want %d", got, tc.wantDPI)
			}
		})
	}

	// No defaults at all: nothing changes (nil ceiling == old behaviour).
	if got := Resolve(outs, Config{Tiers: true}.WithDefaults(Config{})).DPI; got != 192 {
		t.Errorf("empty defaults changed the DPI: got %d, want 192", got)
	}
}
