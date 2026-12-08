package cmd

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/zgs225/displayctl/config"
	"github.com/zgs225/displayctl/internal/dpi"
	"github.com/zgs225/displayctl/internal/layout"
	"github.com/zgs225/displayctl/internal/profile"
	"github.com/zgs225/displayctl/internal/xrandr"
)

func newCurrentCmd() *cobra.Command {
	var jsonOut bool
	c := &cobra.Command{
		Use:   "current",
		Short: "Show current display mode and DPI",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCurrent(cmd, jsonOut)
		},
	}
	c.Flags().BoolVar(&jsonOut, "json", false, "output JSON for scripting")
	return c
}

type currentOutputJSON struct {
	Name    string `json:"name"`
	Mode    string `json:"mode"`
	Pos     string `json:"pos"`
	Primary bool   `json:"primary"`
}

type currentJSON struct {
	Layout      string              `json:"layout"`
	DPI         int                 `json:"dpi"`
	Policy      string              `json:"policy"`
	SpreadLimit float64             `json:"spread_limit,omitempty"`
	MaxScale    *float64            `json:"max_scale,omitempty"`
	Outputs     []currentOutputJSON `json:"outputs"`
}

func runCurrent(cmd *cobra.Command, jsonOut bool) error {
	disc, err := xrandr.Discover()
	if err != nil {
		return err
	}

	dpiVal, derr := dpi.GetCurrentDPI()
	if derr != nil {
		dpiVal = 0
	}
	policy, spreadLimit, maxScale := effectivePolicy(disc)

	if jsonOut {
		out := currentJSON{
			Layout:      layout.Capture(disc).Layout,
			DPI:         dpiVal,
			Policy:      policy,
			SpreadLimit: spreadLimit,
			MaxScale:    maxScale,
			Outputs:     []currentOutputJSON{},
		}
		for _, o := range disc {
			if o.Connected && o.Active() {
				out.Outputs = append(out.Outputs, currentOutputJSON{
					Name:    o.Name,
					Mode:    o.Mode,
					Pos:     fmt.Sprintf("%dx%d", o.PosX, o.PosY),
					Primary: o.Primary,
				})
			}
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
	}

	// Human-readable text output.
	cap := layout.Capture(disc)
	ceiling := ""
	if maxScale != nil {
		ceiling = fmt.Sprintf(" max_scale=%g", *maxScale)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "layout=%s dpi=%d policy=%s%s\n", cap.Layout, dpiVal, policy, ceiling)
	for _, name := range cap.OutputNames() {
		cfg := cap.Outputs[name]
		prim := ""
		if cfg.Primary {
			prim = " primary"
		}
		fmt.Fprintf(cmd.OutOrStdout(), "output=%s mode=%s pos=%s%s\n", name, cfg.Mode, cfg.Pos, prim)
	}
	return nil
}

// effectivePolicy reports the DPI policy actually in effect for the current
// hardware: the matching profile's [dpi] knobs, else the machine defaults in
// config.toml [defaults], else the dpi package default (min, no ceiling). It
// makes `current --json` self-describing about how the single global DPI was
// chosen.
func effectivePolicy(disc []xrandr.Output) (string, float64, *float64) {
	settings := config.LoadSettings()
	policy, limit, maxScale := settings.Policy(), settings.SpreadLimit(), settings.MaxScale()
	if decision := layout.ResolveAuto(disc, profile.LoadAll(config.ConfigDir()), defaultProfile()); decision.Profile != nil {
		if decision.Profile.DPI.Policy != "" {
			policy = decision.Profile.DPI.Policy
		}
		if decision.Profile.DPI.SpreadLimit > 0 {
			limit = decision.Profile.DPI.SpreadLimit
		}
		if decision.Profile.DPI.MaxScale != nil {
			maxScale = decision.Profile.DPI.MaxScale
		}
	}
	return dpi.NormalizePolicy(policy), limit, maxScale
}

// defaultProfile returns the profile marked default=true, or nil.
func defaultProfile() *profile.Profile {
	_, p, err := profile.LoadDefaultName(config.ConfigDir())
	if err != nil {
		return nil
	}
	return p
}
