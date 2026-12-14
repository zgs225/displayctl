package layout

import (
	"testing"

	"github.com/zgs225/displayctl/internal/fingerprint"
	"github.com/zgs225/displayctl/internal/profile"
)

// dockProfileMST mirrors a profile saved on an MST dock: the external monitor
// is recorded as DP-1-1 even though the current SST link enumerates it as DP-1.
func dockProfileMST() *profile.Profile {
	return &profile.Profile{
		Layout: "extend",
		Manage: "full",
		Outputs: map[string]*profile.OutputConfig{
			"eDP-1":  {Mode: "2560x1600", Pos: "0x0", Primary: true},
			"DP-1-1": {Mode: "3840x2160", Pos: "2560x0"},
		},
		DPI: profile.DPIConfig{Value: intPtr(168)},
	}
}

func countSeq(args []string, seq ...string) int {
	n := 0
	for i := 0; i+len(seq) <= len(args); i++ {
		match := true
		for j, s := range seq {
			if args[i+j] != s {
				match = false
				break
			}
		}
		if match {
			n++
		}
	}
	return n
}

// The reported bug: a name-insensitive EDID fingerprint matched a dock profile
// whose output key (DP-1-1) no longer existed, so the external screen was left
// untouched while apply still exited 0.
func TestBuildRemapsRenamedExternalOutput(t *testing.T) {
	plan, err := Build(dockProfileMST(), discovered(edp(), dp1()))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !hasSeq(plan.Args, "--output", "DP-1", "--mode", "3840x2160") {
		t.Errorf("external output DP-1 should get the profile's mode: %v", plan.Args)
	}
	if !hasSeq(plan.Args, "--pos", "2560x0") {
		t.Errorf("external output should keep the profile's geometry: %v", plan.Args)
	}
	if hasSeq(plan.Args, "--output", "DP-1", "--off") {
		t.Errorf("remapped output must not be switched off by manage=full: %v", plan.Args)
	}
	if plan.Reference != "eDP-1" {
		t.Errorf("reference = %q, want eDP-1", plan.Reference)
	}
	if plan.DPI != 168 {
		t.Errorf("DPI = %d, want 168", plan.DPI)
	}
}

// A profile carrying both SST and MST aliases (the old workaround) must still
// configure the live output exactly once.
func TestBuildAppliesAliasedKeyOnce(t *testing.T) {
	p := dockProfileMST()
	p.Outputs["DP-1"] = &profile.OutputConfig{Mode: "3840x2160", Pos: "2560x0"}

	plan, err := Build(p, discovered(edp(), dp1()))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if n := countSeq(plan.Args, "--output", "DP-1"); n != 1 {
		t.Errorf("DP-1 configured %d times, want 1: %v", n, plan.Args)
	}
	if hasSeq(plan.Args, "--output", "DP-1", "--off") {
		t.Errorf("aliased output must stay on: %v", plan.Args)
	}
}

// Renames that keep the EDID identical are resolved by EDID hash, not by role:
// the saved [match] outputs label is enough even when the key never matches.
func TestBuildRemapsByEDIDHash(t *testing.T) {
	p := &profile.Profile{
		Manage: "full",
		Match: &profile.Match{
			Outputs: []string{"eDP-1:" + fingerprint.EDIDHash("edidEDP"), "DP-2:" + fingerprint.EDIDHash("edidDP1")},
		},
		Outputs: map[string]*profile.OutputConfig{
			"eDP-1": {Mode: "2560x1600", Pos: "0x0", Primary: true},
			"DP-2":  {Mode: "3840x2160", Pos: "2560x0"},
		},
	}
	plan, err := Build(p, discovered(edp(), dp1()))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !hasSeq(plan.Args, "--output", "DP-1", "--mode", "3840x2160") {
		t.Errorf("EDID hash should map DP-2 onto the live DP-1: %v", plan.Args)
	}
}

// The role fallback must never push geometry onto a monitor that cannot show
// it: the output stays off, exactly as before this change.
func TestBuildRoleFallbackSkipsUnsupportedMode(t *testing.T) {
	p := &profile.Profile{
		Manage: "full",
		Outputs: map[string]*profile.OutputConfig{
			"HDMI-1": {Mode: "1920x1080", Pos: "0x0"},
		},
	}
	plan, err := Build(p, discovered(dp1()))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if hasSeq(plan.Args, "--mode", "1920x1080") {
		t.Errorf("unsupported mode must not be applied: %v", plan.Args)
	}
	if !hasSeq(plan.Args, "--output", "DP-1", "--off") {
		t.Errorf("unmatched output should be released: %v", plan.Args)
	}
}

// Ambiguous leftovers (two saved externals, one live external) are not paired.
func TestBuildRoleFallbackNeedsEqualCounts(t *testing.T) {
	p := &profile.Profile{
		Manage: "full",
		Outputs: map[string]*profile.OutputConfig{
			"HDMI-1": {Mode: "3840x2160", Pos: "0x0"},
			"HDMI-2": {Mode: "3840x2160", Pos: "3840x0"},
		},
	}
	plan, err := Build(p, discovered(dp1()))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if hasSeq(plan.Args, "--mode", "3840x2160") {
		t.Errorf("ambiguous leftovers must not be remapped: %v", plan.Args)
	}
}

// [dpi] reference is a profile key too: it has to follow the remap, or the
// global DPI would silently switch from "that panel decides" to the policy
// aggregate.
func TestBuildRemapsDPIReference(t *testing.T) {
	ref := func(key, ref string) *profile.Profile {
		return &profile.Profile{
			Outputs: map[string]*profile.OutputConfig{
				"eDP-1": {Mode: "2560x1600", Pos: "0x0", Primary: true},
				key:     {Mode: "3840x2160", Pos: "2560x0"},
			},
			DPI: profile.DPIConfig{Reference: ref, Tiers: boolPtr(false), Policy: "min"},
		}
	}

	want, err := Build(ref("DP-1", "DP-1"), discovered(edpMM(), dp1MM()))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	got, err := Build(ref("DP-1-1", "DP-1-1"), discovered(edpMM(), dp1MM()))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got.Reference != "DP-1" {
		t.Errorf("reference = %q, want remapped DP-1", got.Reference)
	}
	if got.DPI != want.DPI {
		t.Errorf("DPI = %d, want %d (reference must resolve to the live output)", got.DPI, want.DPI)
	}
	if got.HookEnv["DISPLAYCTL_OUTPUT"] != "DP-1" {
		t.Errorf("hook output = %q, want DP-1", got.HookEnv["DISPLAYCTL_OUTPUT"])
	}
}

// An output that is genuinely gone must not be invented: nothing is remapped
// when the counts do not line up, and the plan keeps the pre-fix behaviour.
func TestBuildSkipsMissingOutput(t *testing.T) {
	plan, err := Build(dockProfileMST(), discovered(edp()))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if hasSeq(plan.Args, "--mode", "3840x2160") {
		t.Errorf("no output to apply the external config to: %v", plan.Args)
	}
	if !hasSeq(plan.Args, "--output", "eDP-1", "--mode", "2560x1600") {
		t.Errorf("internal panel must still be configured: %v", plan.Args)
	}
}
