package layout

import (
	"strings"
	"testing"

	"github.com/zgs225/displayctl/internal/dpi"
	"github.com/zgs225/displayctl/internal/fingerprint"
	"github.com/zgs225/displayctl/internal/profile"
	"github.com/zgs225/displayctl/internal/xrandr"
)

func boolPtr(b bool) *bool { return &b }
func intPtr(i int) *int    { return &i }

func discovered(outputs ...xrandr.Output) []xrandr.Output { return outputs }

// edp/dp1 are the mm-less fixtures (no WidthMM/HeightMM, as on Virtual-1,
// RDP, Sunshine and EDID-less panels): they deliberately exercise the
// width-tier fallback, not the PPI aggregation.
func edp() xrandr.Output {
	return xrandr.Output{
		Name: "eDP-1", Connected: true, Primary: true, Mode: "2560x1600",
		EDID:  "edidEDP",
		Modes: []xrandr.Mode{{Name: "2560x1600", Preferred: true, Current: true}},
	}
}

func dp1() xrandr.Output {
	return xrandr.Output{
		Name: "DP-1", Connected: true, Mode: "3840x2160", PosX: 2560,
		EDID:  "edidDP1",
		Modes: []xrandr.Mode{{Name: "3840x2160", Preferred: true, Current: true}},
	}
}

// edpMM/dp1MM are the same panels with the physical sizes xrandr reports:
// 189.0 ppi laptop + 157.6 ppi 4K external.
func edpMM() xrandr.Output {
	o := edp()
	o.WidthMM, o.HeightMM = 344, 215
	return o
}

func dp1MM() xrandr.Output {
	o := dp1()
	o.WidthMM, o.HeightMM = 619, 348
	return o
}

func dockProfile() *profile.Profile {
	return &profile.Profile{
		Layout: "extend",
		Outputs: map[string]*profile.OutputConfig{
			"eDP-1": {Mode: "2560x1600", Pos: "0x0", Primary: true, Rate: 120},
			"DP-1":  {Mode: "3840x2160", Pos: "2560x0"},
		},
		DPI: profile.DPIConfig{Tiers: boolPtr(true), Reference: "eDP-1"},
	}
}

func hasSeq(args []string, seq ...string) bool {
	for i := 0; i+len(seq) <= len(args); i++ {
		match := true
		for j, s := range seq {
			if args[i+j] != s {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func TestPlanExtendArgs(t *testing.T) {
	plan, err := Build(dockProfile(), discovered(edp(), dp1()))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if !hasSeq(plan.Args, "--output", "eDP-1", "--mode", "2560x1600") {
		t.Errorf("missing eDP-1 mode args: %v", plan.Args)
	}
	if !hasSeq(plan.Args, "--pos", "0x0") || !hasSeq(plan.Args, "--primary") {
		t.Errorf("eDP-1 should have pos 0x0 and primary: %v", plan.Args)
	}
	if !hasSeq(plan.Args, "--rate", "120") {
		t.Errorf("eDP-1 should have rate 120: %v", plan.Args)
	}
	if !hasSeq(plan.Args, "--output", "DP-1", "--mode", "3840x2160") {
		t.Errorf("missing DP-1 mode args: %v", plan.Args)
	}
	if !hasSeq(plan.Args, "--pos", "2560x0") {
		t.Errorf("DP-1 should have pos 2560x0: %v", plan.Args)
	}
}

// mm-less fixtures (mm = 0): the aggregation cannot derive a PPI and must fall
// back to the historical width tiers, keyed off the reference output.
func TestPlanDPIFromReference(t *testing.T) {
	plan, err := Build(dockProfile(), discovered(edp(), dp1()))
	if err != nil {
		t.Fatal(err)
	}
	if plan.DPI != 144 { // tiers(2560) = 144
		t.Errorf("DPI = %d, want 144 (tiers off eDP-1 width 2560)", plan.DPI)
	}
	if len(plan.Warnings) != 1 {
		t.Errorf("warnings = %v, want one WidthMM=0 warning", plan.Warnings)
	}

	// Reference the 4K output instead
	p := dockProfile()
	p.DPI.Reference = "DP-1"
	plan2, _ := Build(p, discovered(edp(), dp1()))
	if plan2.DPI != 192 { // tiers(3840) = 192
		t.Errorf("DPI = %d, want 192 (tiers off DP-1 width 3840)", plan2.DPI)
	}
}

// With physical sizes available the aggregation sees every profile output and
// follows the locked policy ladder (min = least dense wins).
func TestPlanDPIFromPPIAggregation(t *testing.T) {
	for _, tc := range []struct {
		policy string
		want   int
	}{
		{"min", 168},     // 157.6 ppi (external) decides
		{"geomean", 168}, // 172.6 ppi snaps to 168
		{"max", 192},     // 189.0 ppi (laptop) decides
	} {
		p := dockProfile()
		p.DPI = profile.DPIConfig{Tiers: boolPtr(true), Policy: tc.policy}
		plan, err := Build(p, discovered(edpMM(), dp1MM()))
		if err != nil {
			t.Fatalf("%s: %v", tc.policy, err)
		}
		if plan.DPI != tc.want {
			t.Errorf("policy %s: DPI = %d, want %d", tc.policy, plan.DPI, tc.want)
		}
		if len(plan.Warnings) != 0 {
			t.Errorf("policy %s: unexpected warnings %v", tc.policy, plan.Warnings)
		}
	}
}

// An explicit [dpi] reference still lets that single output decide.
func TestPlanDPIExplicitReferenceSingleOutput(t *testing.T) {
	p := dockProfile()
	p.DPI = profile.DPIConfig{Tiers: boolPtr(true), Policy: "min", Reference: "eDP-1"}
	plan, err := Build(p, discovered(edpMM(), dp1MM()))
	if err != nil {
		t.Fatal(err)
	}
	if plan.DPI != 192 { // 189.0 ppi → 192, the external must not pull it down
		t.Errorf("DPI = %d, want 192 (explicit reference eDP-1 decides)", plan.DPI)
	}

	p.DPI.Reference = "DP-1"
	plan, _ = Build(p, discovered(edpMM(), dp1MM()))
	if plan.DPI != 168 { // 157.6 ppi → 168
		t.Errorf("DPI = %d, want 168 (explicit reference DP-1 decides)", plan.DPI)
	}
}

// value > reference > policy: the pin always wins.
func TestPlanDPIFixedValue(t *testing.T) {
	p := dockProfile()
	p.DPI = profile.DPIConfig{Value: intPtr(168), Tiers: boolPtr(true), Policy: "max", Reference: "eDP-1"}
	plan, _ := Build(p, discovered(edpMM(), dp1MM()))
	if plan.DPI != 168 {
		t.Errorf("DPI = %d, want fixed 168", plan.DPI)
	}

	// Same pin on a mm-less fixture: still 168, no fallback applied.
	plan, _ = Build(p, discovered(edp(), dp1()))
	if plan.DPI != 168 {
		t.Errorf("DPI = %d, want fixed 168 on a mm-less fixture", plan.DPI)
	}
}

// spread_limit breach is warn-only: it must not change the DPI.
func TestPlanDPISpreadLimitWarnsOnly(t *testing.T) {
	tv := dp1MM()
	tv.WidthMM, tv.HeightMM = 1218, 685 // 80.1 ppi 4K TV

	p := dockProfile()
	p.DPI = profile.DPIConfig{Tiers: boolPtr(true), Policy: "min", SpreadLimit: 1.5}
	plan, err := Build(p, discovered(edpMM(), tv))
	if err != nil {
		t.Fatal(err)
	}
	if plan.DPI != 96 {
		t.Errorf("DPI = %d, want 96 (min policy unaffected by the warning)", plan.DPI)
	}
	if len(plan.Warnings) != 1 || !strings.Contains(plan.Warnings[0], "spread_limit") {
		t.Errorf("warnings = %v, want one spread_limit warning", plan.Warnings)
	}
}

func TestPlanTurnsOffUnlistedWhenFull(t *testing.T) {
	hdmi := xrandr.Output{Name: "HDMI-1-0", Connected: true, EDID: "edidHDMI"}
	plan, err := Build(dockProfile(), discovered(edp(), dp1(), hdmi))
	if err != nil {
		t.Fatal(err)
	}
	if !hasSeq(plan.Args, "--output", "HDMI-1-0", "--off") {
		t.Errorf("manage=full should turn off unlisted HDMI-1-0: %v", plan.Args)
	}
}

func TestPlanReleasesDisconnectedCRTC(t *testing.T) {
	// Hotplug race: DP-1 physically disconnected but X still holds its CRTC
	// (Mode != ""). Build must emit --off for it so eDP-1 can claim the CRTC.
	dp1Ghost := xrandr.Output{
		Name: "DP-1", Connected: false, Mode: "3840x2160",
		EDID:  "edidDP1",
		Modes: []xrandr.Mode{{Name: "3840x2160", Preferred: true}},
	}
	// laptop-only profile: only eDP-1 configured, manage=full.
	p := &profile.Profile{
		Layout: "single",
		Manage: "full",
		Outputs: map[string]*profile.OutputConfig{
			"eDP-1": {Mode: "2560x1600", Pos: "0x0", Primary: true},
		},
		DPI: profile.DPIConfig{Tiers: boolPtr(true), Reference: "eDP-1"},
	}
	plan, err := Build(p, discovered(edp(), dp1Ghost))
	if err != nil {
		t.Fatal(err)
	}
	if !hasSeq(plan.Args, "--output", "DP-1", "--off") {
		t.Errorf("disconnected-but-active DP-1 must be --off to free CRTC: %v", plan.Args)
	}
}

func TestPlanPartialKeepsUnlisted(t *testing.T) {
	p := dockProfile()
	p.Manage = "partial"
	hdmi := xrandr.Output{Name: "HDMI-1-0", Connected: true, EDID: "edidHDMI"}
	plan, _ := Build(p, discovered(edp(), dp1(), hdmi))
	if hasSeq(plan.Args, "--output", "HDMI-1-0", "--off") {
		t.Errorf("manage=partial must NOT turn off unlisted outputs: %v", plan.Args)
	}
}

func TestPlanPreferredModeResolved(t *testing.T) {
	p := &profile.Profile{
		Outputs: map[string]*profile.OutputConfig{
			"DP-1": {Mode: "preferred", Pos: "0x0", Primary: true},
		},
		DPI: profile.DPIConfig{Tiers: boolPtr(true)},
	}
	plan, err := Build(p, discovered(dp1()))
	if err != nil {
		t.Fatal(err)
	}
	if !hasSeq(plan.Args, "--output", "DP-1", "--mode", "3840x2160") {
		t.Errorf("preferred should resolve to 3840x2160: %v", plan.Args)
	}
}

func TestPlanOffOutput(t *testing.T) {
	p := &profile.Profile{
		Outputs: map[string]*profile.OutputConfig{
			"eDP-1": {Mode: "2560x1600", Pos: "0x0", Primary: true},
			"DP-1":  {Mode: "off"},
		},
		DPI: profile.DPIConfig{Tiers: boolPtr(true)},
	}
	plan, _ := Build(p, discovered(edp(), dp1()))
	if !hasSeq(plan.Args, "--output", "DP-1", "--off") {
		t.Errorf("mode=off should emit --off: %v", plan.Args)
	}
}

func TestAutoArrangeExtend(t *testing.T) {
	p := AutoArrange(discovered(edp(), dp1()))
	if p.Layout != "extend" {
		t.Errorf("layout = %q, want extend", p.Layout)
	}
	if len(p.Outputs) != 2 {
		t.Fatalf("outputs = %d, want 2", len(p.Outputs))
	}
	edpCfg := p.Outputs["eDP-1"]
	if edpCfg == nil || !edpCfg.Primary || edpCfg.Pos != "0x0" {
		t.Errorf("eDP-1 (internal) should be primary at 0x0: %+v", edpCfg)
	}
	if edpCfg.Mode != "2560x1600" {
		t.Errorf("eDP-1 mode = %q, want preferred 2560x1600", edpCfg.Mode)
	}
	dpCfg := p.Outputs["DP-1"]
	if dpCfg == nil || dpCfg.Pos != "2560x0" {
		t.Errorf("DP-1 should be placed right of eDP-1 at 2560x0: %+v", dpCfg)
	}
	if dpCfg.Mode != "3840x2160" {
		t.Errorf("DP-1 mode = %q, want preferred 3840x2160", dpCfg.Mode)
	}
}

func TestAutoArrangeSingle(t *testing.T) {
	p := AutoArrange(discovered(edp()))
	if p.Layout != "single" {
		t.Errorf("layout = %q, want single", p.Layout)
	}
	if len(p.Outputs) != 1 {
		t.Errorf("outputs = %d, want 1", len(p.Outputs))
	}
}

func TestResolveAutoVirtualUsesDefault(t *testing.T) {
	def := &profile.Profile{Default: true, Output: &profile.LegacyOutput{Name: "Virtual-1", Mode: "current"}}
	virt := xrandr.Output{Name: "Virtual-1", Connected: true, Mode: "1920x1080", EDID: ""}
	profiles := map[string]*profile.Profile{"monitor": def}

	d := ResolveAuto(discovered(virt), profiles, def)
	if d.Reason != ReasonVirtualDefault {
		t.Errorf("reason = %q, want %q", d.Reason, ReasonVirtualDefault)
	}
	if d.Profile != def {
		t.Error("virtual session should use the default profile")
	}
}

func TestResolveAutoFingerprintMatch(t *testing.T) {
	dock := dockProfile()
	// Compute the fingerprint that ResolveAuto would produce for edp+dp1
	id := fingerprint.Compute(fingerprint.FromOutputs(discovered(edp(), dp1())))
	dock.Match = &profile.Match{ID: id}

	profiles := map[string]*profile.Profile{"dock": dock}
	d := ResolveAuto(discovered(edp(), dp1()), profiles, nil)
	if d.Reason != ReasonFingerprintMatch {
		t.Errorf("reason = %q, want %q", d.Reason, ReasonFingerprintMatch)
	}
	if d.Name != "dock" || d.Generated {
		t.Errorf("should match dock profile, got name=%q generated=%v", d.Name, d.Generated)
	}
}

func TestResolveAutoGeneratesWhenNoMatch(t *testing.T) {
	profiles := map[string]*profile.Profile{} // no profiles
	d := ResolveAuto(discovered(edp(), dp1()), profiles, nil)
	if d.Reason != ReasonAutoArranged {
		t.Errorf("reason = %q, want %q", d.Reason, ReasonAutoArranged)
	}
	if !d.Generated || d.Profile == nil {
		t.Error("should auto-arrange a generated profile")
	}
	if d.Profile.Layout != "extend" {
		t.Errorf("generated layout = %q, want extend", d.Profile.Layout)
	}
}

// A dock that re-enumerates the same panels under another output name (DP-1 in
// SST mode, DP-1-1 through an MST branch) must still match its saved profile
// through the name-independent EDID-set id instead of falling back to
// auto-arrangement (which historically recomputed a tier DPI of 144).
func TestResolveAutoMatchesEDIDSetDespiteRename(t *testing.T) {
	outs := []xrandr.Output{edp(), dp1()}
	outs[1].Name = "DP-1-1"
	refs := fingerprint.FromOutputs(outs)

	dock := dockProfile()
	dock.Match = &profile.Match{
		ID:  "stale-name-based-id",
		IDs: []string{fingerprint.ComputeEDIDs(refs)},
	}
	profiles := map[string]*profile.Profile{"dock-extend": dock}

	d := ResolveAuto(discovered(outs...), profiles, nil)
	if d.Reason != ReasonFingerprintMatch || d.Name != "dock-extend" || d.Generated {
		t.Fatalf("should match dock-extend by EDID set, got name=%q reason=%q generated=%v",
			d.Name, d.Reason, d.Generated)
	}
}

// A generated unknown combo is pinned to the configured DPI by pinDPI before
// Build, so the same panel never renders at a tier-derived size.
func TestPinDPIFixesGeneratedTierDPI(t *testing.T) {
	outs := []xrandr.Output{edp(), dp1()}
	p := AutoArrange(discovered(outs...))
	PinDPI(p, 168)
	plan, err := Build(p, discovered(outs...))
	if err != nil {
		t.Fatal(err)
	}
	if plan.DPI != 168 {
		t.Errorf("plan DPI = %d, want pinned 168 (was tiers)", plan.DPI)
	}
}

// BuildWith folds in machine-wide [defaults] (config.toml) while Build stays a
// pure function with no settings: a profile-level max_scale wins over the
// default, and the default applies when the profile leaves it unset.
func TestPlanDPIMaxScaleFromDefaults(t *testing.T) {
	// 189.0 ppi laptop panel alone: no ceiling → 192.
	p := dockProfile()
	p.Outputs = map[string]*profile.OutputConfig{"eDP-1": {Mode: "2560x1600", Pos: "0x0", Primary: true}}
	p.DPI = profile.DPIConfig{Tiers: boolPtr(true), Policy: "min"}

	plain, err := Build(p, discovered(edpMM()))
	if err != nil {
		t.Fatal(err)
	}
	if plain.DPI != 192 {
		t.Fatalf("Build DPI = %d, want 192 (no ceiling; Build must not read settings)", plain.DPI)
	}

	defaults := dpi.Config{MaxScale: f64Ptr(1.5)}
	withDefaults, err := BuildWith(p, discovered(edpMM()), defaults)
	if err != nil {
		t.Fatal(err)
	}
	if withDefaults.DPI != 144 {
		t.Errorf("BuildWith default max_scale=1.5 → DPI %d, want 144", withDefaults.DPI)
	}

	// Profile-level ceiling wins over the machine default.
	p.DPI.MaxScale = f64Ptr(2.25)
	override, err := BuildWith(p, discovered(edpMM()), defaults)
	if err != nil {
		t.Fatal(err)
	}
	if override.DPI != 192 {
		t.Errorf("profile max_scale=2.25 → DPI %d, want 192 (profile wins over defaults)", override.DPI)
	}
}

// A pinned value is absolute: no ceiling can move it.
func TestPlanDPIMaxScaleNeverOverridesPin(t *testing.T) {
	p := dockProfile()
	p.DPI = profile.DPIConfig{Value: intPtr(168), Tiers: boolPtr(true), MaxScale: f64Ptr(1.0)}
	plan, err := BuildWith(p, discovered(edpMM(), dp1MM()), dpi.Config{MaxScale: f64Ptr(1.0)})
	if err != nil {
		t.Fatal(err)
	}
	if plan.DPI != 168 {
		t.Errorf("DPI = %d, want 168 (pin beats every ceiling)", plan.DPI)
	}
}

func f64Ptr(v float64) *float64 { return &v }
