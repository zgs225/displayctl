package cmd

import (
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/zgs225/displayctl/config"
	"github.com/zgs225/displayctl/internal/dpi"
	"github.com/zgs225/displayctl/internal/fingerprint"
	"github.com/zgs225/displayctl/internal/hook"
	"github.com/zgs225/displayctl/internal/layout"
	"github.com/zgs225/displayctl/internal/profile"
	"github.com/zgs225/displayctl/internal/randr"
	"github.com/zgs225/displayctl/internal/xrandr"
)

func newDaemonCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "daemon",
		Short: "Watch RandR events: re-apply auto on hotplug, refresh DPI on resize",
		RunE:  runDaemon,
	}
}

// lastFingerprint gates hotplug re-application: applying a layout does not
// change the connected-output set, so the fingerprint stays stable and we avoid
// re-applying in a loop. Only a genuine plug/unplug changes it.
var lastFingerprint string

// lastProfile is the profile the daemon currently has in effect: the one
// auto-selection resolved to at startup, or the last one successfully applied
// on a hotplug (v2 and legacy profiles alike). refreshDPI consults it so a
// profile's fixed [dpi] value survives a pure resize instead of being
// recomputed from width tiers.
var lastProfile *profile.Profile

// Side-effect leaves of the resize path, indirected so it can be unit-tested
// without a live X server.
var (
	setXrandrDPI   = dpi.SetXrandrDPI
	setXftDPI      = dpi.SetXftDPI
	setXcursorSize = dpi.SetXcursorSize
	runPostSwitch  = hook.RunPostSwitch
)

func runDaemon(cmd *cobra.Command, args []string) error {
	display := os.Getenv("DISPLAY")
	if display == "" {
		return fmt.Errorf("DISPLAY not set")
	}
	cfgDir := config.ConfigDir()

	// Seed the fingerprint so the first event after startup (i3 already ran
	// `apply auto`) does not spuriously re-apply, and seed the profile in
	// effect so a pure resize before the first hotplug keeps its fixed DPI.
	if disc, err := xrandr.Discover(); err == nil {
		lastFingerprint = fingerprint.Compute(fingerprint.FromOutputs(disc))
		if decision, err := resolveAuto(cfgDir); err == nil {
			lastProfile = decision.Profile
		}
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	debounce := make(chan struct{}, 1)

	go func() {
		for range debounce {
			time.Sleep(300 * time.Millisecond)
			handleScreenChange()
		}
	}()

	go func() {
		<-sigCh
		fmt.Fprintln(os.Stderr, "displayctl daemon: shutting down")
		os.Exit(0)
	}()

	fmt.Fprintln(os.Stderr, "displayctl daemon: watching RandR events on", display)
	return randr.Watch(display, func(width, height int) {
		select {
		case debounce <- struct{}{}:
		default:
		}
	})
}

func handleScreenChange() {
	cfgDir := config.ConfigDir()

	disc, err := xrandr.Discover()
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon: discover: %v\n", err)
		return
	}

	id := fingerprint.Compute(fingerprint.FromOutputs(disc))
	if id != lastFingerprint {
		// Hardware combination changed (plug/unplug) → re-run auto selection.
		lastFingerprint = id
		decision, err := resolveAuto(cfgDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "daemon: auto: %v\n", err)
			return
		}
		announceAuto(decision)
		if err := applyProfile(cfgDir, decision.Profile); err != nil {
			fmt.Fprintf(os.Stderr, "daemon: apply: %v\n", err)
			return
		}
		// Remember the applied profile (v2 or legacy) for later resizes.
		lastProfile = decision.Profile
		return
	}

	// Fingerprint unchanged → a pure resize (e.g. XRDP client resize) → just
	// refresh the global DPI off the primary active output.
	refreshDPI(cfgDir, disc)
}

func refreshDPI(cfgDir string, disc []xrandr.Output) {
	act := dpi.ActiveOutputs(disc)
	if len(act) == 0 {
		fmt.Fprintln(os.Stderr, "daemon: no active output to refresh DPI from")
		return
	}

	// One shared decision with the apply path: the whole active set is
	// aggregated (value > reference > policy > tiers > 0), not just the
	// primary output's mode width.
	decision := dpi.Resolve(resizeOutputs(lastProfile, act), resizeDPIConfig(lastProfile))
	for _, warn := range decision.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warn)
	}
	dpiValue, refName := decision.DPI, decision.Reference
	if dpiValue == 0 {
		fmt.Fprintf(os.Stderr, "daemon: resize output=%s dpi=unchanged (no dpi policy)\n", refName)
		return
	}

	if err := setXrandrDPI(dpiValue); err != nil {
		fmt.Fprintf(os.Stderr, "daemon: set xrandr dpi: %v\n", err)
	}
	if err := setXftDPI(dpiValue); err != nil {
		fmt.Fprintf(os.Stderr, "daemon: set xft dpi: %v\n", err)
		return
	}
	xcursorSize := dpi.CalculateXcursorSize(dpiValue)
	if err := setXcursorSize(xcursorSize); err != nil {
		fmt.Fprintf(os.Stderr, "daemon: set xcursor size: %v\n", err)
	}
	fmt.Fprintf(os.Stderr, "daemon: resize output=%s dpi=%d source=%s\n", refName, dpiValue, decision.Source)

	hookEnv := map[string]string{
		"DISPLAYCTL_OUTPUT":       refName,
		"DISPLAYCTL_MODE":         "",
		"DISPLAYCTL_DPI":          strconv.Itoa(dpiValue),
		"DISPLAYCTL_XCURSOR_SIZE": strconv.Itoa(xcursorSize),
	}
	if err := runPostSwitch(cfgDir, hookEnv); err != nil {
		fmt.Fprintf(os.Stderr, "daemon: post-switch hooks: %v\n", err)
	}
}

// resizeOutputs restricts the active outputs to the ones the profile in effect
// actually drives, so a resize does not aggregate an output the profile turned
// off. Falls back to every active output when the profile is unknown or lists
// nothing usable (legacy single-output profiles).
func resizeOutputs(p *profile.Profile, act []xrandr.Output) []xrandr.Output {
	if p == nil || len(p.Outputs) == 0 {
		return act
	}
	var sel []xrandr.Output
	for _, o := range act {
		cfg, ok := p.Outputs[o.Name]
		if !ok || cfg.Mode == "off" {
			continue
		}
		sel = append(sel, o)
	}
	if len(sel) == 0 {
		return act
	}
	return sel
}

// resizeDPIConfig is the [dpi] config of the profile in effect, with the
// machine defaults from config.toml [defaults] merged in (profile-level knobs
// win). With no remembered profile only the defaults apply and auto DPI stays
// enabled, matching the historical tier behaviour for virtual outputs.
func resizeDPIConfig(p *profile.Profile) dpi.Config {
	settings := machineDPIDefaults()
	if p != nil {
		return layout.DPIConfigWith(p, settings)
	}
	settings.Tiers = true
	return settings
}

// effectiveDPI resolves the global DPI for a pure resize (fingerprint
// unchanged) from the same aggregation the apply path uses.
func effectiveDPI(p *profile.Profile, outs []xrandr.Output) int {
	return dpi.Resolve(resizeOutputs(p, dpi.ActiveOutputs(outs)), resizeDPIConfig(p)).DPI
}
