# displayctl

> A unified display-mode, DPI and **multi-monitor layout** manager for Linux X11 sessions.
>
> 统一的 Linux X11 显示模式、DPI 与**多屏布局**管理工具。

It combines two things that are usually separate:

1. **Multi-monitor layout management** — auto-discover monitors, remember a
   setup per hardware combination (like `autorandr`), mirror/extend/single
   modes, per-output position/resolution, persisted profiles.
2. **Virtual-session DPI management** — the original use case: a shared
   `Virtual-1` output used by XRDP / Sunshine / a local monitor, where EDID
   never changes so `autorandr` is useless, and XRDP dynamically resizes the
   screen requiring automatic DPI refresh.

`displayctl` handles both through **fingerprint-driven profile selection**, an
**event-driven design**, and a **RandR daemon**.

---

## Quick start

```sh
displayctl apply auto          # auto-select the right profile for current hardware
displayctl layout extend       # quick: extend all monitors (preferred modes, auto position)
displayctl layout mirror       # quick: mirror all monitors on a common mode
displayctl layout single DP-1  # quick: only DP-1, everything else off
displayctl save dock-extend    # persist the CURRENT state as a named profile
displayctl list                # show profiles (★ = matches current hardware)
displayctl current             # show live layout + DPI
displayctl daemon              # watch hotplug → re-apply auto; refresh DPI on resize
```

All commands accept `--json` where useful (`list --json`, `current --json`) for
scripting / rofi integration.

---

## How `apply auto` selects a profile

```
discover connected outputs (xrandr --verbose, incl. EDID)
├─ any output has no EDID?  (Virtual-1 / XRDP / Sunshine)
│     → apply the default=true profile          (legacy virtual behavior)
└─ all outputs have EDID    (physical monitors)
      ├─ fingerprint matches a saved profile?  → apply it (full state)
      └─ no match (unknown combination)?       → auto-arrange extend layout
                                                 + hint: `displayctl save <name>`
```

- **Fingerprint** = sha256 over the sorted set of connected outputs'
  `name:edidhash` labels. Order-independent; different monitor on the same port
  → different fingerprint.
- **Full state** (`manage = "full"`, the default): applying a profile turns
  **off** any connected output the profile does not list. Use `manage =
  "partial"` for virtual profiles that must not disable anything.
- **Auto-arrange** (unknown combo): internal output (`eDP-`/`LVDS-`) becomes
  primary at `0x0`, other outputs chained to the right at preferred modes. The
  generated layout is temporary — run `save` to persist it.

The **daemon** recomputes the fingerprint on every (debounced) RandR event:
if it changed (plug/unplug) it re-runs `apply auto`; if unchanged (an XRDP
resize) it only refreshes the global DPI. Because applying a layout never
changes the connected set, this gate prevents re-apply loops.

---

## Configuration

### Paths

| Path | Default | Override |
|------|---------|----------|
| Config dir | `~/.config/display` | `DISPLAYCTL_DIR` env var |
| Settings | `<dir>/config.toml` (optional) | — |
| Profiles | `<dir>/profiles/*.toml` | — |
| Post-switch hooks | `<dir>/post-switch.d/` | — |

### Machine settings (`config.toml`)

```toml
[defaults]
dpi = 168           # mm-less fallback for GENERATED physical profiles
policy = "min"      # PPI aggregation when a profile does not pin a value
spread_limit = 1.5  # warn when max(ppi)/min(ppi) exceeds this (0 = off)
# max_scale = 2.25 # ceiling on the SCALE (dpi/96), not on the dpi; unset = off
```

X11 exposes exactly one global DPI (`Xft.dpi`), so a width-tier fallback makes
the same panel render at different sizes depending on what is plugged in.
`defaults.dpi` is pinned onto every *generated* profile: auto-arranged unknown
combinations, `layout extend|mirror|single`, and `apply <WxH>`. Explicit
profiles keep their own `[dpi]` (`value` / `policy` / `tiers`); leave `dpi`
unset (0) to keep the current DPI untouched. Virtual sessions (XRDP/Sunshine)
should keep `tiers = true` — their resolution is genuinely unknown until a
client connects, and they run on the same `:0` screen.

### v2 profile format (multi-output)

```toml
# profiles/dock-extend.toml
default = false
layout = "extend"            # informational: extend|mirror|single|custom
manage = "full"              # full = turn off unlisted connected outputs

[match]                      # binds this profile to a hardware combination
id = "9f2a7c1bdeadbeef"      # name+EDID fingerprint (written by `save`)
ids = ["480275d49ee8085a"]   # alternative name-independent EDID-set ids
outputs = ["DP-1:ab12cd34", "eDP-1:ef56ab78"]   # human-readable, for debugging

[outputs.eDP-1]              # one table per output, keyed by xrandr name
mode = "2560x1600"           # "WxH" | "current" | "preferred" | "off"
rate = 120                   # optional refresh rate
pos = "0x0"                  # geometry (mouse crosses screens via this)
primary = true               # primary output = DPI reference + i3 main screen
# rotate = "normal"          # optional: normal|left|right|inverted
# scale = 1.0                # optional xrandr --scale (bitmap transform; can blur)

[outputs.DP-1]
mode = "3840x2160"
pos = "2560x0"

[dpi]                        # X11 has ONE global DPI per screen
value = 168                  # explicit pin: always wins
tiers = true                 # width fallback for mm-less outputs
reference = "eDP-1"          # that single output decides
policy = "min"               # else: min | geomean | max over every output's PPI
spread_limit = 1.5           # warn-only when max(ppi)/min(ppi) exceeds this
# max_scale = 2.25           # ceiling on the SCALE (dpi/96), not on the dpi
```

#### mode vocabulary

| value | xrandr action |
|-------|---------------|
| `"WxH"` | `--mode WxH` |
| `"preferred"` / `"auto"` | `--auto` (display's native mode) |
| `"current"` | keep current mode (only adjust DPI/position) |
| `"off"` | `--off` (disable this output) |

#### DPI resolution: PPI + policy

X11 has one global `Xft.dpi`, so several panels of different density must be
collapsed into one number. Since sizes are multiplicative, the error is measured
in log space and the aggregation happens on **PPI** (diagonal pixels per inch,
from the mode + the panel's `WidthMM`/`HeightMM`), then snapped to a 25% ladder:

```
96  120  144  168  192  216        (clamp; ties round DOWN)
```

Decision order (locked):

1. `value` — explicit pin, always wins.
2. `reference` — that one output's PPI decides.
3. `policy` — aggregate every connected output's PPI:
   `min` (default; least dense wins = strict minimax), `geomean` (smallest mean
   error), `max` (densest; only sane with per-output `--scale`).
4. `tiers` — width fallback when **any** output reports `WidthMM == 0`
   (Virtual-1 / RDP / Sunshine / EDID-less); warns once, never panics.
5. `0` — leave the current DPI alone.

`spread_limit` is **warn-only**: when `max(ppi)/min(ppi)` exceeds it, the DPI is
still whatever the policy says — auto-enabling per-output `xrandr --scale`
would cost a downsample blur plus a `--fb`/screenshot-coordinate rewrite, so it
is not done.

`max_scale` is a ceiling on the **scale** (`dpi/96`), not on the dpi: `1.5` means
"never above 144", `2.25` means 216. It is applied to the raw PPI *before* the
ladder snap (so a non-ladder-aligned ceiling such as `1.8` still lands on 168),
it only ever lowers a value, and an explicit `value` pin ignores it. It can be set
per profile or machine-wide in `[defaults]`; the profile-level value wins. Unset
(`nil`) = no ceiling, i.e. only the ladder's own 216 clamp.

Width tiers (mm-less fallback only):

| reference width | DPI |
|-----------------|-----|
| ≥ 3000 | 192 |
| ≥ 2700 | 168 |
| ≥ 2000 | 144 |
| < 2000 | 96 |

> **Mixed-DPI note:** X11 cannot do true per-monitor DPI. `min` deliberately
> favours the sparsest panel (a 55" TV must not be rendered at laptop density).
> Per-output `scale` is an optional bitmap-transform escape hatch but introduces
> blur, so it is off by default.
>
> **Prefer a fixed `value` on physical profiles you have opinions about.** On
> this laptop (189.0 ppi panel, 157.6 ppi dock external) every sane policy snaps
> to 168, yet single-screen use pins 168 instead of the policy's 192 — that is a
> comfort preference, so it stays an explicit `value`. `save` also writes the
> captured DPI as a fixed `value`.

#### Fingerprints

`id` hashes each connected output's **name + EDID**. Output names are volatile
on docks (the same monitor is `DP-1` in SST mode but `DP-1-1` through an MST
branch), so `save` also records the name-independent **EDID-set fingerprint**
in `ids`. A profile matches when any of its ids equals either current
fingerprint, which keeps saved dock profiles matching across re-enumerations.

Matching alone is not enough: a profile is *keyed* by the output names that
were live when it was saved, so `apply` resolves every key onto the output that
is connected now, in this order (each live output is claimed at most once):

1. **same name** — nothing moved;
2. **same EDID hash**, taken from the `match.outputs` labels (`DP-1-1:df140b96`);
3. **same role** — leftover keys pair with leftover outputs
   (internal `eDP-`/`LVDS-` ↔ internal, external ↔ external) only when the
   counts line up *and* the target advertises the configured mode. This is what
   rescues a monitor whose EDID readout differs between SST and MST.

If a key resolves to nothing it is skipped as before (`manage = "full"` then
turns the leftover output off), so a genuinely unplugged monitor is never
invented. The same mapping applies to the `[dpi] reference` and to the names
exported to post-switch hooks (`DISPLAYCTL_OUTPUT`).

### Legacy v1 format (still supported, read-only)

The original single-output `[output]` profiles (xrdp / sunshine / monitor) keep
working. A profile is legacy when it has `[output]` and no `[outputs]`.

```toml
default = true
[output]
name = "Virtual-1"
mode = "current"     # "current" = skip mode change, only set DPI
[dpi]
tiers = true
```

---

## CLI

```
displayctl apply <profile|WxH|auto>      # apply profile / temp WxH / auto-select
displayctl layout <extend|mirror|single <output>>   # quick layout, not saved
displayctl save <name>                   # persist state; pins captured DPI + EDID ids
displayctl list [--json]                 # list profiles (★ = current match)
displayctl current [--json]              # show live layout + DPI
displayctl daemon                        # hotplug re-apply + DPI refresh
```

### `apply` argument modes

| Argument | Behavior |
|----------|----------|
| `auto` | fingerprint-match → default (virtual) → auto-arrange (unknown) |
| `<profile-name>` | load `profiles/<name>.toml` and apply |
| `<WxH>` | apply mode to the active output with the pinned DPI (`defaults.dpi`), tiers only when unset |

---

## Event-driven design

`displayctl` does **not** sniff environment variables or processes to guess the
context. The event source explicitly calls the right thing:

| Scenario | Trigger | Command |
|----------|---------|---------|
| i3 startup | i3 `exec_always` | `displayctl apply auto` |
| Monitor plug/unplug | `displayctl daemon` (RandR) | auto re-apply (fingerprint gate) |
| XRDP login | XRDP `startwm.sh` | `displayctl apply xrdp` |
| XRDP client resize | `displayctl daemon` (RandR) | DPI refresh |
| Sunshine connect | Sunshine `on_connect` | `displayctl apply sunshine` |
| Manual switch | terminal / rofi | `displayctl apply <name>` / `layout …` |

## Post-switch hooks

Executable files in `~/.config/display/post-switch.d/` (sorted by name) run
after every apply, receiving:

- `DISPLAYCTL_OUTPUT` — reference output name
- `DISPLAYCTL_MODE` — resolved mode
- `DISPLAYCTL_DPI` — new DPI value
- `DISPLAYCTL_XCURSOR_SIZE` — computed Xcursor size

---

## Installation

### Via mise (recommended)

```toml
# ~/.config/mise/conf.d/displayctl.toml
[tools]
"go:github.com/zgs225/displayctl" = "v2.0.0"
```

> For non-registry Go tools the `go:` prefix must be the **key**, not the value.
> Pin a specific tag (not `latest`) to avoid Go proxy pseudo-version mismatches.

### Build from source

```sh
git clone https://github.com/zgs225/displayctl.git
cd displayctl
go build -o displayctl .
```

### Runtime dependencies

Shells out to `xrandr` and `xrdb` (present on any X11 system).

---

## Architecture

```
displayctl/
├── main.go
├── cmd/
│   ├── root.go            # Cobra root
│   ├── apply.go           # apply + apply-auto (resolveAuto shared with daemon)
│   ├── apply_v2.go        # v2 multi-output apply (Discover+Build+Apply+DPI+hooks)
│   ├── layout.go          # extend/mirror/single quick layouts
│   ├── save.go            # persist current state
│   ├── list.go            # list [--json]
│   ├── current.go         # current [--json]
│   └── daemon.go          # RandR watch, fingerprint-gated re-apply, DPI refresh
├── config/defaults.go     # paths
├── config/settings.go     # optional config.toml ([defaults] dpi)
└── internal/
    ├── xrandr/            # xrandr CLI wrapper + pure Parse/ScreenSize/Output
    ├── fingerprint/       # hardware-combination id (sha256 over output labels)
    ├── profile/           # v2 TOML schema, legacy compat, Save/Load/Find
    ├── layout/            # pure planning: Build, AutoArrange, Mirror, Single,
    │                      #   Capture, ResolveAuto
    ├── dpi/               # DPI calculation + xrdb/xrandr
    ├── hook/              # post-switch.d execution
    └── randr/             # xgb RandR event listener
```

Core logic (parsing, fingerprinting, profile schema, layout planning,
auto-selection) is **pure and unit-tested**; the effectful layer (xrandr/xrdb
execution, xgb events) is kept thin.

### Dependencies

| Library | Purpose |
|---------|---------|
| [`github.com/spf13/cobra`](https://github.com/spf13/cobra) | CLI framework |
| [`github.com/BurntSushi/xgb`](https://github.com/BurntSushi/xgb) | X11/RandR protocol |
| [`github.com/pelletier/go-toml/v2`](https://github.com/pelletier/go-toml) | TOML parsing |

---

## Testing

```sh
go test ./...
```

Parser tests use real `xrandr` fixtures captured from a hybrid-GPU laptop
(internal BOE panel + Dell U2720QM 4K).

---

## License

MIT

## See also

- [`autorandr`](https://github.com/phillipberndt/autorandr) — EDID-based
  profile switching. Works for physically distinct monitors but fails when EDID
  is fixed (the `Virtual-1` case). `displayctl`'s fingerprint matching covers
  the physical case while its explicit-call model covers the virtual case.
