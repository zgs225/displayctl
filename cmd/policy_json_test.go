package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/zgs225/displayctl/internal/fingerprint"
	"github.com/zgs225/displayctl/internal/xrandr"
)

// writeConfigDir creates a DISPLAYCTL_DIR with config.toml + profiles.
func writeConfigDir(t *testing.T, configTOML string, profiles map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if configTOML != "" {
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(configTOML), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pdir := filepath.Join(dir, "profiles")
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range profiles {
		if err := os.WriteFile(filepath.Join(pdir, name+".toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DISPLAYCTL_DIR", dir)
	return dir
}

// max_scale is a scale, not a dpi: it is reported as a float and omitted
// entirely when unset, exactly like spread_limit.
func TestListJSONExposesMaxScale(t *testing.T) {
	writeConfigDir(t, "", map[string]string{
		"capped": `default = false
layout = "single"

[outputs.eDP-1]
mode = "2560x1600"
primary = true

[dpi]
tiers = true
policy = "min"
spread_limit = 1.5
max_scale = 2.25
`,
		"uncapped": `default = false
layout = "single"

[outputs.eDP-1]
mode = "2560x1600"
primary = true

[dpi]
tiers = true
policy = "min"
`,
	})

	cmd := newListCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("list --json: %v", err)
	}

	var got []map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal %q: %v", buf.String(), err)
	}
	byName := map[string]map[string]any{}
	for _, p := range got {
		byName[p["name"].(string)] = p
	}
	if v, ok := byName["capped"]["max_scale"]; !ok || v.(float64) != 2.25 {
		t.Errorf("capped max_scale = %v (present=%v), want 2.25", v, ok)
	}
	if _, ok := byName["uncapped"]["max_scale"]; ok {
		t.Errorf("uncapped profile must omit max_scale, got %v", byName["uncapped"]["max_scale"])
	}
	// Sanity: policy is still reported alongside.
	if got := byName["capped"]["policy"]; got != "min" {
		t.Errorf("policy = %v, want min", got)
	}
}

// effectivePolicy (what `current --json` reports) takes the profile's knobs and
// falls back to [defaults]; a profile-level max_scale wins over the default.
func TestEffectivePolicyMaxScaleMerge(t *testing.T) {
	laptop := []xrandr.Output{
		{Name: "eDP-1", Connected: true, Primary: true, Mode: "2560x1600", WidthMM: 344, HeightMM: 215, EDID: "edidEDP"},
	}

	writeConfigDir(t, "[defaults]\ndpi = 168\npolicy = \"min\"\nspread_limit = 1.5\nmax_scale = 1.5\n", nil)
	policy, limit, maxScale := effectivePolicy(laptop)
	if policy != "min" || limit != 1.5 {
		t.Errorf("policy/limit = %q/%v, want min/1.5", policy, limit)
	}
	if maxScale == nil || *maxScale != 1.5 {
		t.Errorf("max_scale = %v, want 1.5 from [defaults]", maxScale)
	}

	// A matching profile that sets max_scale wins over [defaults]. The ids are
	// computed from the synthetic output set so the profile really matches.
	refs := fingerprint.FromOutputs(laptop)
	matched := fmt.Sprintf(`default = false
layout = "single"

[match]
id = %q
ids = [%q]

[outputs.eDP-1]
mode = "2560x1600"
primary = true

[dpi]
value = 168
policy = "min"
max_scale = 2.25
`, fingerprint.Compute(refs), fingerprint.ComputeEDIDs(refs))
	writeConfigDir(t, "[defaults]\ndpi = 168\npolicy = \"min\"\nmax_scale = 1.5\n", map[string]string{
		"laptop-only": matched,
	})
	_, _, maxScale = effectivePolicy(laptop)
	if maxScale == nil || *maxScale != 2.25 {
		t.Errorf("max_scale = %v, want 2.25 (profile wins over [defaults])", maxScale)
	}

	// Nothing set anywhere: nil, so the JSON key is omitted.
	writeConfigDir(t, "[defaults]\ndpi = 168\n", nil)
	policy, _, maxScale = effectivePolicy(laptop)
	if maxScale != nil {
		t.Errorf("max_scale = %v, want nil", maxScale)
	}
	if policy != "min" {
		t.Errorf("policy = %q, want min (dpi package default)", policy)
	}
}
