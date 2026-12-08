package config

import (
	"os"
	"path/filepath"

	toml "github.com/pelletier/go-toml/v2"
)

// Settings is the optional <config>/config.toml. It lets a machine pin the
// global DPI that generated profiles (auto-arrange, quick layouts, temporary
// modes) must use instead of deriving one from the reference width.
//
// X11 has exactly one global DPI (Xft.dpi), so a width-tier fallback renders
// the same panel at a different size depending on which outputs happen to be
// connected — e.g. 144 on a 2560px laptop panel when an unknown dock is
// plugged in, but 168 on the same panel in single-screen mode.
type Settings struct {
	Defaults Defaults `toml:"defaults"`
}

// Defaults holds machine-wide fallbacks.
type Defaults struct {
	// DPI is the global DPI generated physical profiles must pin. 0 (or a
	// missing key) keeps the historical width-tier behaviour and should only
	// be used for virtual outputs (XRDP/Sunshine), whose resolution is
	// genuinely unknown until the client connects.
	DPI int `toml:"dpi"`

	// Policy is the PPI aggregation used when a profile does not set one:
	// "min" (default, least dense wins) | "geomean" | "max".
	Policy string `toml:"policy,omitempty"`
	// SpreadLimit warns when max(ppi)/min(ppi) on the active outputs exceeds
	// it. 0 disables the check.
	SpreadLimit float64 `toml:"spread_limit,omitempty"`
	// MaxScale is a machine-wide upper bound on the SCALE (dpi/96), not on the
	// dpi: 2.25 caps at 216 dpi, 1.5 at 144. Unset (nil) = no ceiling. A profile
	// that sets [dpi] max_scale wins over this value.
	MaxScale *float64 `toml:"max_scale,omitempty"`
}

// LoadSettings reads <config>/config.toml. A missing or unparsable file yields
// zero Settings so callers fall back to tier-based DPI.
func LoadSettings() Settings {
	var s Settings
	data, err := os.ReadFile(filepath.Join(ConfigDir(), "config.toml"))
	if err != nil {
		return Settings{}
	}
	if err := toml.Unmarshal(data, &s); err != nil {
		return Settings{}
	}
	return s
}

// FixedDPI returns the pinned DPI, or 0 when it is unset.
func (s Settings) FixedDPI() int {
	if s.Defaults.DPI > 0 {
		return s.Defaults.DPI
	}
	return 0
}

// Policy returns the machine-wide PPI aggregation policy ("" when unset; the
// dpi package treats an empty policy as "min").
func (s Settings) Policy() string { return s.Defaults.Policy }

// SpreadLimit returns the machine-wide ppi-ratio warning threshold, 0 = off.
func (s Settings) SpreadLimit() float64 { return s.Defaults.SpreadLimit }

// MaxScale returns the machine-wide scale ceiling (dpi/96), nil when unset.
// This is a scale, not a dpi: 2.25 means "never above 216 dpi".
func (s Settings) MaxScale() *float64 { return s.Defaults.MaxScale }
