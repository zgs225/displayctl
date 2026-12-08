package dpi

import (
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/zgs225/displayctl/internal/xrandr"
)

// CalculateFromTiers is the mm-less fallback: it maps a pixel width to a DPI
// tier. It is only correct for outputs that cannot report a physical size
// (Virtual-1, RDP/XRDP, Sunshine, EDID-less panels); everything else goes
// through CalculateFromOutputs, which keys off PPI instead of pixel count.
func CalculateFromTiers(width int) int {
	switch {
	case width >= 3000:
		return 192
	case width >= 2700:
		return 168
	case width >= 2000:
		return 144
	default:
		return 96
	}
}

// Ladder is the global-DPI ladder: 25% steps from 96 to 216. Every DPI this
// package derives is clamped into that range (216 = 2.25x at 96 DPI).
var Ladder = []int{96, 120, 144, 168, 192, 216}

// Aggregation policies for combining several outputs' densities into the one
// global Xft.dpi X11 supports.
const (
	// PolicyMin lets the LEAST dense output decide (strict minimax: the
	// smallest worst-case UI size error). This is the default.
	PolicyMin = "min"
	// PolicyGeomean is the geometric mean of the PPIs (smallest mean error).
	PolicyGeomean = "geomean"
	// PolicyMax lets the DENSEST output decide. Only sane together with
	// per-output --scale, which is not enabled (see spread_limit).
	PolicyMax = "max"
)

// NormalizePolicy maps "" and unknown policy names onto PolicyMin.
func NormalizePolicy(policy string) string {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case PolicyGeomean:
		return PolicyGeomean
	case PolicyMax:
		return PolicyMax
	default:
		return PolicyMin
	}
}

// PPI returns the diagonal pixels-per-inch of a mode of width×height pixels on
// a widthMM×heightMM panel. It returns 0 when the physical size is unknown
// (any mm value <= 0), which is the Virtual-1 / RDP / EDID-less case.
func PPI(width, height, widthMM, heightMM int) float64 {
	if width <= 0 || height <= 0 || widthMM <= 0 || heightMM <= 0 {
		return 0
	}
	mmDiag := math.Hypot(float64(widthMM), float64(heightMM))
	if mmDiag == 0 {
		return 0
	}
	return math.Hypot(float64(width), float64(height)) / mmDiag * 25.4
}

// SnapLadder clamps x into [96,216] and snaps it to the nearest ladder step.
// Ties round DOWN (towards the sparser step), so a panel sitting exactly on a
// midpoint never gains a step by rounding.
//
// SnapLadder is a pure ladder function: it knows nothing about the optional
// max_scale ceiling. That ceiling is applied to the RAW value before snapping
// (see clampScale and Config.MaxScale), so a non-ladder-aligned ceiling can
// never produce an off-ladder DPI.
func SnapLadder(x float64) int {
	last := len(Ladder) - 1
	switch {
	case x <= float64(Ladder[0]):
		return Ladder[0]
	case x >= float64(Ladder[last]):
		return Ladder[last]
	}
	for i := 1; i <= last; i++ {
		if x <= float64(Ladder[i]) {
			if x <= float64(Ladder[i-1]+Ladder[i])/2 {
				return Ladder[i-1]
			}
			return Ladder[i]
		}
	}
	return Ladder[last]
}

// ModeDims parses a "WxH" mode name; (0,0) for anything unparsable.
func ModeDims(mode string) (int, int) {
	parts := strings.SplitN(mode, "x", 2)
	if len(parts) != 2 {
		return 0, 0
	}
	w, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0
	}
	h, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0
	}
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	return w, h
}

// OutputPPI returns one output's active-mode PPI, 0 when unknown.
func OutputPPI(o xrandr.Output) float64 {
	w, h := ModeDims(o.Mode)
	return PPI(w, h, o.WidthMM, o.HeightMM)
}

// ActiveOutputs returns the connected outputs that drive a mode, sorted by
// name so every aggregation is deterministic.
func ActiveOutputs(outs []xrandr.Output) []xrandr.Output {
	var act []xrandr.Output
	for _, o := range outs {
		if o.Connected && o.Mode != "" {
			act = append(act, o)
		}
	}
	sort.Slice(act, func(i, j int) bool { return act[i].Name < act[j].Name })
	return act
}

// Spread returns max(ppi)/min(ppi) across the outputs that report a physical
// size, or 0 when fewer than two do (nothing to compare).
func Spread(outs []xrandr.Output) float64 {
	lo, hi, n := 0.0, 0.0, 0
	for _, o := range ActiveOutputs(outs) {
		p := OutputPPI(o)
		if p <= 0 {
			continue
		}
		n++
		if n == 1 || p < lo {
			lo = p
		}
		if n == 1 || p > hi {
			hi = p
		}
	}
	if n < 2 || lo <= 0 {
		return 0
	}
	return hi / lo
}

// CalculateFromOutputs aggregates the active outputs' PPI into one ladder DPI.
// policy: min (default, least dense wins) | geomean | max. It returns 0 when no
// active output reports a physical size, in which case callers must fall back
// to CalculateFromTiers (mm-less VM / RDP / Virtual-1 sessions).
//
// It applies the ladder clamp only; use Resolve with Config.MaxScale when a
// scale ceiling must be honored.
func CalculateFromOutputs(outs []xrandr.Output, policy string) int {
	ppis := activePPIs(outs)
	if len(ppis) == 0 {
		return 0
	}
	return SnapLadder(aggregate(ppis, policy))
}

func activePPIs(outs []xrandr.Output) []float64 {
	var ppis []float64
	for _, o := range ActiveOutputs(outs) {
		if p := OutputPPI(o); p > 0 {
			ppis = append(ppis, p)
		}
	}
	return ppis
}

// aggregate combines the PPIs into one RAW (unsnapped) value.
func aggregate(ppis []float64, policy string) float64 {
	if len(ppis) == 0 {
		return 0
	}
	var raw float64
	switch NormalizePolicy(policy) {
	case PolicyMax:
		raw = ppis[0]
		for _, p := range ppis[1:] {
			raw = math.Max(raw, p)
		}
	case PolicyGeomean:
		sum := 0.0
		for _, p := range ppis {
			sum += math.Log(p)
		}
		raw = math.Exp(sum / float64(len(ppis)))
	default: // PolicyMin
		raw = ppis[0]
		for _, p := range ppis[1:] {
			raw = math.Min(raw, p)
		}
	}
	return raw
}

// clampScale applies the optional max_scale ceiling to a RAW dpi value. MaxScale
// is a SCALE (dpi/96), not a dpi: 1.5 means "never above 144 dpi", 2.25 means
// 216. It only ever lowers a value, never raises one.
func clampScale(raw float64, maxScale *float64) float64 {
	if maxScale == nil || *maxScale <= 0 {
		return raw
	}
	if ceiling := *maxScale * 96; raw > ceiling {
		return ceiling
	}
	return raw
}

// Config is the DPI decision input, i.e. a profile's [dpi] table in resolved
// form (see layout.DPIConfig).
type Config struct {
	Value       int      // explicit pin; >0 always wins
	Reference   string   // output name; when set that single output decides
	Policy      string   // min (default) | geomean | max
	Tiers       bool     // width-tier fallback for mm-less outputs
	SpreadLimit float64  // warn when max(ppi)/min(ppi) exceeds this; 0 = off
	MaxScale    *float64 // ceiling on the SCALE (dpi/96), not on dpi; nil = no ceiling
}

// WithDefaults fills the unset machine-wide knobs from d (config.toml
// [defaults]): policy, spread_limit and max_scale. Profile-level values always
// win over the defaults; value/reference/tiers are per-profile decisions and are
// never inherited.
func (c Config) WithDefaults(d Config) Config {
	if c.Policy == "" {
		c.Policy = d.Policy
	}
	if c.SpreadLimit == 0 {
		c.SpreadLimit = d.SpreadLimit
	}
	if c.MaxScale == nil {
		c.MaxScale = d.MaxScale
	}
	return c
}

// Source values of Decision.Source.
const (
	SourceNone      = "none"
	SourceValue     = "value"
	SourceReference = "reference"
	SourceTiers     = "tiers"
)

// Decision is the resolved global DPI plus where it came from. DPI 0 means
// "leave the current DPI alone". Warnings are non-fatal (warn-only style).
type Decision struct {
	DPI       int
	Source    string // value | reference | min | geomean | max | tiers | none
	Reference string
	Warnings  []string
}

// Resolve picks the one global DPI for the given outputs. Precedence is locked:
// value > reference (single output) > policy aggregation > tiers > 0. Every
// auto-derived value passes through the optional max_scale ceiling before the
// ladder snap; an explicit value does not (a pin is absolute).
func Resolve(outs []xrandr.Output, cfg Config) Decision {
	act := ActiveOutputs(outs)
	d := Decision{Source: SourceNone, Reference: pickReference(act, cfg.Reference)}
	if cfg.Value > 0 {
		// An explicit pin is absolute: it applies even when nothing is active
		// and it is never clamped by max_scale.
		d.DPI, d.Source = cfg.Value, SourceValue
		return d
	}
	if len(act) == 0 {
		return d
	}
	// A profile that neither pins a value nor opts into automatic DPI leaves
	// the current DPI alone (historical behaviour of a bare [dpi] table).
	if !cfg.Tiers && cfg.Policy == "" && cfg.Reference == "" {
		return d
	}

	var noMM []string
	for _, o := range act {
		if OutputPPI(o) <= 0 {
			noMM = append(noMM, o.Name)
		}
	}
	if len(noMM) > 0 {
		// One EDID-less output makes the whole group mm-less: a single global
		// DPI cannot be PPI-derived, so fall back to the width tiers.
		d.Warnings = append(d.Warnings, fmt.Sprintf(
			"output %s reports no physical size (WidthMM=0); DPI falls back to width tiers",
			strings.Join(noMM, ",")))
		if ref := findOutput(act, d.Reference); ref != nil {
			if w, _ := ModeDims(ref.Mode); w > 0 {
				d.Source = SourceTiers
				d.DPI = SnapLadder(clampScale(float64(CalculateFromTiers(w)), cfg.MaxScale))
			}
		}
		return d
	}

	raw := 0.0
	if cfg.Reference != "" {
		if ref := findOutput(act, cfg.Reference); ref != nil {
			raw, d.Source = OutputPPI(*ref), SourceReference
		}
	}
	if raw <= 0 {
		raw, d.Source = aggregate(activePPIs(act), cfg.Policy), NormalizePolicy(cfg.Policy)
	}
	if raw > 0 {
		d.DPI = SnapLadder(clampScale(raw, cfg.MaxScale))
	}

	if cfg.SpreadLimit > 0 {
		if spread := Spread(act); spread > cfg.SpreadLimit {
			// Warn only: equalising would need per-output `xrandr --scale`,
			// which is not enabled (it costs a downsample blur and breaks
			// screenshot coordinates).
			d.Warnings = append(d.Warnings, fmt.Sprintf(
				"ppi spread %.2f exceeds spread_limit %.2f; per-output --scale not enabled (DPI unchanged)",
				spread, cfg.SpreadLimit))
		}
	}
	return d
}

// pickReference chooses the output name a warning/hook reports: the explicitly
// configured one, else the primary, else the first active output.
func pickReference(act []xrandr.Output, explicit string) string {
	if explicit != "" {
		return explicit
	}
	for _, o := range act {
		if o.Primary {
			return o.Name
		}
	}
	if len(act) > 0 {
		return act[0].Name
	}
	return ""
}

func findOutput(act []xrandr.Output, name string) *xrandr.Output {
	if name == "" {
		return nil
	}
	for i := range act {
		if act[i].Name == name {
			return &act[i]
		}
	}
	return nil
}

func SetXrandrDPI(dpi int) error {
	cmd := exec.Command("xrandr", "--dpi", strconv.Itoa(dpi))
	if _, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("xrandr --dpi %d: %w", dpi, err)
	}
	return nil
}

func SetXftDPI(dpi int) error {
	cmd := exec.Command("xrdb", "-merge")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("Xft.dpi: %d", dpi))
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("xrdb -merge: %w", err)
	}
	return nil
}

func CalculateXcursorSize(dpi int) int {
	return 24 * dpi / 96
}

func SetXcursorSize(size int) error {
	cmd := exec.Command("xrdb", "-merge")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("Xcursor.size: %d", size))
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("xrdb -merge: %w", err)
	}
	return nil
}

func GetCurrentDPI() (int, error) {
	out, err := exec.Command("xrdb", "-query").Output()
	if err != nil {
		return 0, fmt.Errorf("xrdb -query: %w", err)
	}
	re := regexp.MustCompile(`Xft\.dpi:\s+(\d+)`)
	m := re.FindSubmatch(out)
	if m == nil {
		return 0, fmt.Errorf("Xft.dpi not found in xrdb")
	}
	return strconv.Atoi(string(m[1]))
}
