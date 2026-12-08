package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSettingsMissingFileIsZero(t *testing.T) {
	t.Setenv("DISPLAYCTL_DIR", t.TempDir())
	if got := LoadSettings().FixedDPI(); got != 0 {
		t.Errorf("FixedDPI() = %d, want 0 (no config.toml)", got)
	}
}

func TestLoadSettingsPinnedDPI(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[defaults]\ndpi = 168\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPLAYCTL_DIR", dir)
	if got := LoadSettings().FixedDPI(); got != 168 {
		t.Errorf("FixedDPI() = %d, want 168", got)
	}
}

func TestLoadSettingsBadTOMLIsZero(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("not = [valid"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPLAYCTL_DIR", dir)
	if got := LoadSettings().FixedDPI(); got != 0 {
		t.Errorf("FixedDPI() = %d, want 0 on parse error", got)
	}
}

func TestLoadSettingsPolicyAndSpreadLimit(t *testing.T) {
	dir := t.TempDir()
	body := "[defaults]\ndpi = 168\npolicy = \"min\"\nspread_limit = 1.5\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPLAYCTL_DIR", dir)
	s := LoadSettings()
	if got := s.FixedDPI(); got != 168 {
		t.Errorf("FixedDPI() = %d, want 168", got)
	}
	if got := s.Policy(); got != "min" {
		t.Errorf("Policy() = %q, want min", got)
	}
	if got := s.SpreadLimit(); got != 1.5 {
		t.Errorf("SpreadLimit() = %v, want 1.5", got)
	}
}

// An old config.toml with only [defaults] dpi keeps parsing; the policy falls
// back to the dpi package default (empty == min).
func TestLoadSettingsPolicyDefaultsEmpty(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[defaults]\ndpi = 168\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPLAYCTL_DIR", dir)
	s := LoadSettings()
	if got := s.Policy(); got != "" {
		t.Errorf("Policy() = %q, want empty (min is applied by the dpi package)", got)
	}
	if got := s.SpreadLimit(); got != 0 {
		t.Errorf("SpreadLimit() = %v, want 0 (disabled)", got)
	}
}

// max_scale is a machine-wide SCALE ceiling (dpi/96), nil when unset.
func TestLoadSettingsMaxScale(t *testing.T) {
	dir := t.TempDir()
	body := "[defaults]\ndpi = 168\npolicy = \"min\"\nspread_limit = 1.5\nmax_scale = 2.25\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPLAYCTL_DIR", dir)
	s := LoadSettings()
	if s.MaxScale() == nil || *s.MaxScale() != 2.25 {
		t.Errorf("MaxScale() = %v, want 2.25", s.MaxScale())
	}
	if got := s.FixedDPI(); got != 168 {
		t.Errorf("FixedDPI() = %d, want 168", got)
	}

	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "config.toml"), []byte("[defaults]\ndpi = 168\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPLAYCTL_DIR", dir2)
	if got := LoadSettings().MaxScale(); got != nil {
		t.Errorf("MaxScale() = %v, want nil (no ceiling)", got)
	}
}
