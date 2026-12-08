// Package layout turns display profiles into concrete xrandr invocations and
// implements the auto-selection logic: fingerprint matching for known hardware
// combinations, default-profile fallback for virtual sessions, and on-the-fly
// auto-arrangement for unknown combinations.
package layout

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/zgs225/displayctl/internal/dpi"
	"github.com/zgs225/displayctl/internal/fingerprint"
	"github.com/zgs225/displayctl/internal/profile"
	"github.com/zgs225/displayctl/internal/xrandr"
)

// Plan is a fully-resolved display change ready to execute.
type Plan struct {
	Args      []string          // xrandr arguments (excluding the "xrandr" binary)
	DPI       int               // resolved global DPI; 0 = leave unchanged
	Mode      string            // reference output's resolved mode (for hooks/display)
	Reference string            // output name the DPI was keyed off
	Warnings  []string          // non-fatal DPI warnings (mm-less fallback, ppi spread)
	HookEnv   map[string]string // environment for post-switch hooks
}

// Plan resolves a v2 profile against the currently discovered outputs into a
// concrete xrandr argument list and DPI value. It is a pure function; use
// BuildWith to fold in machine-wide [defaults] from config.toml.
func Build(p *profile.Profile, disc []xrandr.Output) (*Plan, error) {
	return BuildWith(p, disc, dpi.Config{})
}

// BuildWith is Build plus machine-wide dpi defaults (config.toml [defaults]:
// policy, spread_limit, max_scale). Profile-level [dpi] fields always win over
// the defaults. Passing a zero defaults Config is exactly Build.
func BuildWith(p *profile.Profile, disc []xrandr.Output, defaults dpi.Config) (*Plan, error) {
	byName := make(map[string]xrandr.Output, len(disc))
	var connected []string
	for _, o := range disc {
		byName[o.Name] = o
		if o.Connected {
			connected = append(connected, o.Name)
		}
	}

	var args []string
	resolvedModes := make(map[string]string)
	// dpiOutputs is the (mode, WidthMM, HeightMM) view of every output this
	// profile actually turns on: the DPI aggregation needs physical sizes, so
	// the resolved mode and the panel's mm must travel together.
	var dpiOutputs []xrandr.Output

	for _, name := range p.OutputNames() {
		cfg := p.Outputs[name]
		out, isConn := byName[name]
		if !isConn || !out.Connected {
			// Cannot configure an output that isn't connected; skip it.
			continue
		}
		resolved, off, skipMode, err := resolveMode(cfg.Mode, out)
		if err != nil {
			return nil, err
		}
		resolvedModes[name] = resolved

		args = append(args, "--output", name)
		if off {
			args = append(args, "--off")
			continue
		}
		dpiOutputs = append(dpiOutputs, xrandr.Output{
			Name:      name,
			Connected: true,
			Primary:   cfg.Primary,
			Mode:      resolved,
			WidthMM:   out.WidthMM,
			HeightMM:  out.HeightMM,
		})
		if !skipMode && resolved != "" {
			args = append(args, "--mode", resolved)
			if cfg.Rate > 0 {
				args = append(args, "--rate", strconv.Itoa(cfg.Rate))
			}
		}
		if cfg.Pos != "" {
			args = append(args, "--pos", cfg.Pos)
		}
		if cfg.Rotate != "" {
			args = append(args, "--rotate", cfg.Rotate)
		}
		if cfg.Scale > 0 && cfg.Scale != 1 {
			s := strconv.FormatFloat(cfg.Scale, 'f', -1, 64)
			args = append(args, "--scale", s+"x"+s)
		}
		if cfg.Primary {
			args = append(args, "--primary")
		}
	}

	// Release CRTC from disconnected-but-active outputs.
	// Hotplug race: kernel reports disconnected but X still holds the CRTC;
	// without --off the CRTC is never freed → another output's --auto/--primary
	// fails with BadMatch (no free CRTC) → black screen.
	for _, o := range disc {
		if !o.Connected && o.Mode != "" {
			args = append(args, "--output", o.Name, "--off")
		}
	}

	// manage=full: disable connected outputs the profile does not mention.
	if p.ManageMode() == "full" {
		sort.Strings(connected)
		for _, name := range connected {
			if _, inProfile := p.Outputs[name]; !inProfile {
				args = append(args, "--output", name, "--off")
			}
		}
	}

	refName := resolveReference(p, resolvedModes)
	dpiValue := 0
	var warnings []string
	if len(dpiOutputs) > 0 {
		// One shared decision for every caller (v2 apply, daemon, legacy apply):
		// value > reference > policy > tiers > 0, then the max_scale ceiling.
		decision := dpi.Resolve(dpiOutputs, DPIConfigWith(p, defaults))
		dpiValue, warnings = decision.DPI, decision.Warnings
	}

	return &Plan{
		Args:      args,
		DPI:       dpiValue,
		Mode:      resolvedModes[refName],
		Reference: refName,
		Warnings:  warnings,
		HookEnv: map[string]string{
			"DISPLAYCTL_OUTPUT":       refName,
			"DISPLAYCTL_MODE":         resolvedModes[refName],
			"DISPLAYCTL_DPI":          strconv.Itoa(dpiValue),
			"DISPLAYCTL_XCURSOR_SIZE": strconv.Itoa(dpi.CalculateXcursorSize(dpiValue)),
		},
	}, nil
}

func resolveMode(mode string, out xrandr.Output) (resolved string, off, skipMode bool, err error) {
	switch mode {
	case "off":
		return "", true, false, nil
	case "current":
		return out.Mode, false, true, nil
	case "preferred", "auto", "":
		pm := out.PreferredMode()
		if pm == "" {
			return "", false, false, fmt.Errorf("output %s has no preferred mode", out.Name)
		}
		return pm, false, false, nil
	default:
		return mode, false, false, nil
	}
}

// DPIConfig converts a profile's [dpi] table into the shared dpi.Config so the
// v2 apply path, the daemon and the legacy apply path all decide identically.
// A zero value for policy/spread_limit/max_scale means "unset".
func DPIConfig(p *profile.Profile) dpi.Config {
	return DPIConfigWith(p, dpi.Config{})
}

// DPIConfigWith is DPIConfig with machine-wide defaults merged in: profile-level
// [dpi] values win, unset knobs are inherited from defaults.
func DPIConfigWith(p *profile.Profile, defaults dpi.Config) dpi.Config {
	cfg := dpi.Config{
		Reference:   p.DPI.Reference,
		Policy:      p.DPI.Policy,
		SpreadLimit: p.DPI.SpreadLimit,
		MaxScale:    p.DPI.MaxScale,
		Tiers:       p.DPI.Tiers != nil && *p.DPI.Tiers,
	}
	if p.DPI.Value != nil {
		cfg.Value = *p.DPI.Value
	}
	return cfg.WithDefaults(defaults)
}

// resolveReference returns the output the DPI/hook reporting is keyed off. The
// aggregation itself sees every profile output; only an explicitly configured
// [dpi] reference restricts the decision to a single output.
func resolveReference(p *profile.Profile, resolvedModes map[string]string) string {
	refName := p.DPI.Reference
	if refName == "" {
		for _, name := range p.OutputNames() {
			if p.Outputs[name].Primary {
				refName = name
				break
			}
		}
	}
	if refName == "" {
		for _, name := range p.OutputNames() {
			if _, ok := resolvedModes[name]; ok {
				refName = name
				break
			}
		}
	}
	return refName
}

func modeWidth(mode string) int {
	parts := strings.SplitN(mode, "x", 2)
	if len(parts) != 2 {
		return 0
	}
	w, _ := strconv.Atoi(parts[0])
	return w
}

func isInternal(name string) bool {
	return strings.HasPrefix(name, "eDP-") || strings.HasPrefix(name, "LVDS-")
}

// AutoArrange generates a temporary extend/single profile from the discovered
// connected outputs: preferred modes, internal output as primary at 0x0, other
// outputs chained to the right. Used for unknown hardware combinations.
func AutoArrange(disc []xrandr.Output) *profile.Profile {
	var active []xrandr.Output
	for _, o := range disc {
		if o.Connected {
			active = append(active, o)
		}
	}
	sort.Slice(active, func(i, j int) bool { return active[i].Name < active[j].Name })

	tiers := true
	p := &profile.Profile{
		Outputs: map[string]*profile.OutputConfig{},
		DPI:     profile.DPIConfig{Tiers: &tiers},
	}
	if len(active) == 0 {
		p.Layout = "single"
		return p
	}
	if len(active) == 1 {
		p.Layout = "single"
	} else {
		p.Layout = "extend"
	}

	primaryIdx := 0
	for i, o := range active {
		if isInternal(o.Name) {
			primaryIdx = i
			break
		}
	}
	primary := active[primaryIdx]

	p.Outputs[primary.Name] = &profile.OutputConfig{
		Mode:    primary.PreferredMode(),
		Pos:     "0x0",
		Primary: true,
	}
	p.DPI.Reference = primary.Name

	cursor := modeWidth(primary.PreferredMode())
	for i, o := range active {
		if i == primaryIdx {
			continue
		}
		pm := o.PreferredMode()
		p.Outputs[o.Name] = &profile.OutputConfig{
			Mode: pm,
			Pos:  fmt.Sprintf("%dx0", cursor),
		}
		cursor += modeWidth(pm)
	}
	return p
}

// Auto-selection reasons.
const (
	ReasonVirtualDefault   = "virtual-default"   // edid-less output → use default profile
	ReasonFingerprintMatch = "fingerprint-match" // known hardware combination
	ReasonAutoArranged     = "auto-arranged"     // unknown combination → generated layout
)

// Decision is the outcome of ResolveAuto.
type Decision struct {
	Profile   *profile.Profile
	Name      string // profile name; "default" or "auto" for fallbacks
	Generated bool   // true when the profile was auto-arranged (temporary)
	Reason    string
}

// ResolveAuto decides which profile to apply for the current hardware:
// virtual session → default profile; known fingerprint → matching profile;
// unknown combination → auto-arranged temporary profile.
func ResolveAuto(disc []xrandr.Output, profiles map[string]*profile.Profile, defaultProfile *profile.Profile) Decision {
	refs := fingerprint.FromOutputs(disc)
	if fingerprint.HasVirtual(refs) && defaultProfile != nil {
		return Decision{Profile: defaultProfile, Name: "default", Reason: ReasonVirtualDefault}
	}

	id := fingerprint.Compute(refs)
	edidID := fingerprint.ComputeEDIDs(refs)
	names := make([]string, 0, len(profiles))
	for n := range profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if profiles[n].Matches(id, edidID) {
			return Decision{Profile: profiles[n], Name: n, Reason: ReasonFingerprintMatch}
		}
	}

	return Decision{Profile: AutoArrange(disc), Name: "auto", Generated: true, Reason: ReasonAutoArranged}
}

// PinDPI fixes a profile's global DPI when it does not pin one itself. It is
// used for generated profiles (auto-arrange, quick layouts, temporary modes):
// X11 has a single global DPI, so deriving one from the reference width makes
// the same panel render at a different size whenever the connected outputs
// change. Profiles that already carry [dpi] value are left untouched; a zero
// fallback keeps the historical tier behaviour (virtual sessions).
func PinDPI(p *profile.Profile, fixed int) {
	if p == nil || fixed <= 0 || p.DPI.Value != nil {
		return
	}
	v := fixed
	p.DPI.Value = &v
}
