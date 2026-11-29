# Sidebar slot: the crew dash and the image carousel share one pane (#1305)

## Problem

`prefix + H` opens the crew dash (a float; `prefix + h` opens it as a tiled
`crew-dash-side` split) and `prefix + I` opens the aeye carousel (a tiled split
beside the pressed pane, via aeye's `tmux-claude-images`). Each owns its own
panel, so a window can end up with two side panels competing for width, and
nothing on screen says the other view exists or how to reach it.

## Goal

One sidebar slot per window that holds one view at a time (`dash` or
`images`). Its pane border is a tab strip naming both views, the active one
highlighted, with the keys as a hint. Same keys and same behaviour on a bridge
mirror window, where both views run on the remote host.

## Non-goals

- No change to aeye (`noamsto/aeye`). It has no start-position flag and no
  seen/unseen state (verified in the locked source, `main.go` kong CLI:
  `open [key]` only; no seen file or command). So:
  - the carousel reopens at its default image after a switch (follow-up in aeye);
  - the tab strip shows **no unseen-image count** (the task's "aeye's seen
    state, driven by mark-seen" does not exist: `mark-seen` is the
    claude-status unseen-agent flag, unrelated to images). Follow-up in aeye.
- No stash window for the hidden view (task rationale: a hidden kitty-graphics
  pane loses its image stores, #1304; a remote stash window would be mirrored).
- No change to the dispatcher-facing `tmux-crew-dash` CLI (`--side`,
  `--detached`, `--toggle`); dispatchers keep calling it.
- No change to the float dash (`tmux-crew-dash` plain) or to aeye's own
  placement rules outside the slot.

## Terms

- **Slot pane**: the one tiled pane in a window that shows the sidebar.
- **Owner**: the pane the slot sits beside (the pane the user pressed the key
  in when it opened). The images view shows the owner's images.
- **View**: `dash` (`crew dash [--narrow]`) or `images` (the aeye viewer for
  the owner).

## State (tmux options)

| Option | Scope | Values | Writer | Readers |
|---|---|---|---|---|
| `@og_sidebar` | pane (slot) | `dash` \| `images` | `tmux-sidebar` | `tmux-sidebar`, border format, daemon subscription (remote side) |
| `@og_sidebar_owner` | pane (slot) | `%N` | `tmux-sidebar` | `tmux-sidebar` |
| `@og_sidebar_view` | window | `dash` \| `images` (last shown view) | `tmux-sidebar` | `tmux-sidebar` (`B` reopen) |
| `@bridge_sidebar_view` | pane (local mirror pane) | `dash` \| `images` | bridge daemon only | border format |
| `@sidebar_bin` | global | store path of `tmux-sidebar` | generated config | daemon's remote snippet |

`@og_sidebar` and `@og_sidebar_view` deliberately differ in name: a pane format
reading `#{@og_sidebar_view}` would inherit the window value and paint every
pane in the window as a slot.

**Adoption** (no keypress ever makes a second side pane): when no pane carries
`@og_sidebar`, an existing tiled side pane is adopted as the slot — a pane
labelled `crew-dash-side` (view `dash`, from `prefix + h` or a dispatcher's
`tmux-crew-dash --side`) or a tiled aeye viewer (`@claude_img_src` set,
`@claude_img_axis` not `bottom`; view `images`, owner = `%<suffix of
@claude_img_src>`). If several candidates exist, prefer one showing the
requested view, else the first in `list-panes` order.

## Keys

| Key | Action |
|---|---|
| `prefix + H` | `tmux-sidebar dash #{q:pane_id}` |
| `prefix + I` | `tmux-sidebar images #{q:pane_id}` (still emitted only when the carousel toggle package is wired in, as today) |
| `prefix + B` | `tmux-sidebar toggle #{q:pane_id}` (new; currently unbound — verify with `list-keys` in the generated conf) |
| `prefix + h` | rebound to the float dash toggle, `tmux-crew-dash #{q:pane_id}` (the old `H` behaviour). Its side-panel job moved to `H`; keeping it on `--side --toggle` would let a keypress add a second side pane next to a carousel slot. Unchanged `tmux-crew-dash` semantics apply: with no float up, a plain press dismisses a visible `crew-dash-side` tile, so `h` with a dash slot showing closes the slot (without writing `@og_sidebar_view`; the recorded view is still `dash`). |

### `tmux-sidebar <dash|images|toggle> [pane-id]` (local window)

1. Resolve the window, and the slot (marked or adopted, above).
2. Pick the target view:
   - `dash`/`images`: slot shows that view → **hide**; slot shows the other
     view → **switch**; no slot → **open**.
   - `toggle`: slot exists → **hide**. Else open `@og_sidebar_view`; unset →
     `dash` when the window belongs to a crew (`@crew_name` non-empty), else
     `images`. A view that is unavailable is skipped for the other one; both
     unavailable → the first one's message.
3. Availability (checked before anything is killed):
   - `dash`: `crew` on PATH. Else message `crew is not on PATH`.
   - `images`: the toggle binary is installed (build substitution) and the
     owner's manifest is non-empty (`TMUX_PANE=<owner> tmux-claude-images
     --resolve`, manifest = field 3, `-s`). Else `image carousel is not
     installed` / `no images yet for this pane` (aeye's wording).
   An explicit key for an unavailable view shows the message and leaves the
   slot as it is.
   - `images` with `MODE` (field 1 of `--resolve`'s `MODE<TAB>KEY<TAB>MANIFEST`)
     other than `tmux` (the `AEYE_HOST=kitty` opt-in, threaded through
     `update-environment`): the viewer is a kitty window, never a tmux pane,
     so it cannot sit in the slot. `I` runs the plain launcher exactly as the
     old bind did and leaves any slot as it is; `B` treats `images` as
     unavailable.
4. Owner: the slot's `@og_sidebar_owner` (or adopted owner); for an open, the
   pressed pane — unless the pressed pane is itself the slot, then the owner
   recorded on it, else the first other tiled pane of the window.
5. **Hide**: record the slot's view in `@og_sidebar_view`, `kill-pane` the slot.
6. **Open** (slot conditions: window not `@crew_grid`, not zoomed, owner not
   floating, and the width fits — see below). When they fail, fall back to
   today's behaviour for that view: `dash` → `tmux-crew-dash <pane>` (float
   toggle), `images` → `tmux-claude-images` as the old bind ran it (aeye picks
   its axis/float). The fallback pane is not a slot and is not marked.
   - `dash`: `split-window -h -l W -t <owner> [-c <owner cwd>]
     "exec <abs crew> dash[ --narrow]"`, W = 32% of window width clamped to
     50..80, the owner keeping ≥ 80 columns (the existing `--side` rule and
     `@pane_pref_width 32,50,80,80`). Label `crew-dash-side`,
     `@remux_relaunch` as `tmux-crew-dash --side` stamps it, plus
     `@og_sidebar dash`.
   - `images`: aeye's launcher is a session-wide toggle (`launch_tmux` kills
     any pane in the session whose `@claude_img_src` equals the key and
     returns without opening one). So, in order: (a) kill every pane in the
     session with `@claude_img_src == <key>` that is not the slot (a bottom or
     float viewer for the same owner is being replaced by the slot); (b) run
     `AEYE_SPLIT=side AEYE_FLOAT=never TMUX_PANE=<owner> tmux-claude-images`
     (aeye's own launcher, so its env, owner pid and remux wrapper stay
     aeye's); (c) find the new viewer in the window by
     `@claude_img_src == <key>`; none found → message `could not open the
     image carousel` and stop; (d) stamp `@og_sidebar images`,
     `@og_sidebar_owner`, `@pane_pref_width 40,20,0,40` (the existing carousel
     default in `tmux-pane-pref-width`). Width is aeye's (50% of the owner), as
     today. Fits when the owner is ≥ 81 columns wide.
   - Record `@og_sidebar_view <view>`.
7. **Switch**: availability is checked first (3), so nothing is killed for a
   view that cannot open. Read the slot's width W, `@pane_pref_width` P (or the old
   view's default when unset), owner O. Kill the slot, open the new view beside
   O as in 6 (no fits check: the space is already there), then
   `resize-pane -x W` and stamp P on the new pane, so the guard keeps the
   carried width instead of pulling it into the new view's band. Record
   `@og_sidebar_view`. The new pane opens right of O, which is where the killed
   slot was: a slot is always created by splitting O, and tmux returns a closed
   pane's cells to its left sibling.

Focus follows today's keys: an open or switch focuses the new pane (aeye's
toggle and `split-window` both select it); a hide leaves tmux's choice.

### Mirror window (`@bridge_win` with `@bridge_pane` and `@bridge_sock`)

The local script sends `og-remote-bridge-ctl --sock S sidebar <bridge_pane>
<view>` (stderr captured, no `--display-error`, like `tmux-crew-dash`).

- Ack OK → done (outcome messages come back through the daemon probe).
- Error containing `unknown verb` (a daemon that predates the verb) → today's
  behaviour: `dash` → `tmux-crew-dash <pane>` (bridged float toggle), `images`
  → `og-remote-bridge-ctl carousel <bridge_pane>`, `toggle` → message
  `this bridge predates the sidebar — reopen it`.
- Any other error → message with the text.

**No `CtlProtocolVersion` bump.** The protocol comment asks for one on every
verb-table change so a new key never looks silently broken. Here the caller
falls back on `unknown verb`, which a bump would make impossible: a bumped
client is refused for *every* verb by an old daemon, carousel and tool
included, breaking the acceptance item "against a daemon without `sidebar`, H
and I behave as they do today". This is a new exception, not an existing
pattern (`tool crew-dash-side` added a tool name, not a verb): it holds only
because every caller of `sidebar` falls back on `unknown verb`, so the gesture
degrades instead of looking broken. The protocol comment gains the exception
with that condition.

### Daemon verb `sidebar <pane> <dash|images|toggle>`

- Table entry: `args: 1`, `layout`, `moves`, `needsView`, `probe`,
  `publishesEnv` (the images view needs the relay/cell env exactly as
  `carousel`). Argument outside the closed set → `sidebar: unknown view %q`.
- Build: one control line,
  `if-shell -F '#{@sidebar_bin}' { <run-shell -b -t pane "exec /bin/sh -c <script>"> } { <legacy> }`.
  - `<script>`: restore PATH from `show-environment -g PATH` (as
    `toolResolveScript`), then `exec "$bin" --bridged <view> <pane>` where
    `bin = show-options -gqv @sidebar_bin`; not executable → stamp verdict
    `nosidebar`.
  - `<legacy>` (remote tmux-og too old to ship `tmux-sidebar`, so no
    `@sidebar_bin`): `images` → the `carousel` verb's build line; `dash` → the
    `tool crew-dash toggle` build line (today's `H`); `toggle` → stamp
    verdict `nosidebar`.
  - Script constraints as for the existing snippets: no single quote, `#`
    only where format expansion is accounted for, `;`-separated commands each
    with its own `-t`.
- Verdicts (on `@og_carousel`, read by the existing probe): reuse `ok`,
  `noimages`, `nobin`; add `nocrew` → `crew is not on PATH on <host>` and
  `nosidebar` → `tmux-sidebar is not installed on <host> — update tmux-og
  there`.

### Remote side: `tmux-sidebar --bridged <view> <pane>`

Same slot logic against the remote pane, with two differences: outcomes are
stamped as `@og_carousel <verdict>` on `<pane>` instead of `display-message`
(no remote client sees a message; `ok` on success so the probe stops early),
and the toggle runs with `AEYE_BRIDGED=1` (as `carouselResolveScript` does).
The mirror reconciles the split/kill like any layout change.

### Shipped state: `@bridge_sidebar_view`

Append `#{@og_sidebar}` to `agentStatusFormat` before the free-form
`@claude_task` field (`agentStatusFields` 11 → 12). `parseAgentStatus` keeps it
only when it is exactly `dash` or `images` (closed set; anything else → empty),
and `bridgePaneOptions` maps it to `@bridge_sidebar_view`, set/unset through
the existing changed-value and tombstone path. An old remote leaves the field
empty. Never written under the real name.

## Tab strip (`scripts/tmux-apply-theme-colors.sh`)

A sidebar branch placed right after the float branch (before the `@pane_label`
branch, which a dash slot also matches):

`VIEW = #{?@bridge_sidebar_view,#{@bridge_sidebar_view},#{?@og_sidebar,#{@og_sidebar},#{?#{&&:#{@claude_img_src},#{!=:#{@claude_img_axis},bottom}},images,#{?#{==:#{@pane_label},crew-dash-side},dash,}}}}}`

so a mirrored slot, a marked slot, and an adoptable unmarked side carousel or
side dash all draw the strip — exactly the panes adoption would take; a
bottom-axis viewer keeps the plain aeye branch. The images clause reads the
local `@claude_img_src` only: a mirrored carousel ships no axis, so a mirror
pane draws the strip only from `@bridge_sidebar_view`.

Rendering: `━━ ● dash │ images ━━ B hide · H/I switch ━━`

- the active view: `●` + name, bold, accent (`@thm_mauve`); the inactive one
  dim (`@og_c_dim`), with no `●`. An unavailable view is also dim (no extra
  state);
- frame dashes follow focus like the other branches (mauve when the pane is
  active, dim on `@thm_bg` when not);
- the hint ` B hide · H/I switch ━━` is drawn only when `pane_width > 40`, so
  it drops before the tab names; it reads ` B hide · H dash ━━` when the
  carousel package is not wired in (`@carousel_bin` unset, the same condition
  that emits the `I` bind);
- each `#[...]` carries one attribute (#648).

Border colour: the slot never takes a crew colour, like the aeye branch today
(`pane-active-border-style`/`pane-border-style` treat `VIEW != ""` like
`AEYE`).

## Build wiring

- `scripts/tmux-sidebar.sh` → `tmux-sidebar` store binary with substitutions
  `@crew_dash@` (sibling `tmux-crew-dash`), `@bridge_ctl@`
  (`og-remote-bridge-ctl`), `@carousel_toggle@` (aeye toggle, left as the
  placeholder when the package is not wired in → images unavailable). Test
  seams `OG_CREW_DASH_BIN`, `OG_BRIDGE_CTL_BIN`, `OG_CAROUSEL_TOGGLE_BIN`.
- `config/tmux.conf.tmpl` and `config/tmux.conf.reference.nix` change together
  (binds for H/I/B/h, `set -g @sidebar_bin`); `generator/render/keys.go`
  `carouselBind` emits the new I bind.
- New bats check in `flake.nix`, copying only the files it reads.

## Shared-contract map (EVIDENCE_REVIEW)

| Edge | Producer → consumer | Disposition |
|---|---|---|
| ctl wire argv `sidebar <pane> <view>` | `tmux-sidebar` → `og-remote-bridge-ctl` → daemon `parseCtl` | new verb; ctl client is generic (argv passthrough), unchanged |
| old daemon `unknown verb "sidebar"` | daemon → `tmux-sidebar` stderr match | fallback path, bats-tested with a stub ctl |
| `CtlProtocolVersion` | wire | unchanged (11); comment gains the unknown-verb-fallback exception |
| remote `@sidebar_bin` | generated conf → daemon `if-shell -F` gate | new; absent on old remotes → legacy branch |
| aeye `--resolve` output `MODE\tKEY\tMANIFEST` | aeye toggle → `tmux-sidebar` | compatible: same fields `carouselResolveScript` reads; MODE newly read |
| `@og_carousel` verdicts | remote `tmux-sidebar --bridged` / snippet → `carouselProbe` | two new verdicts; unknown verdicts already ignored |
| `agentStatusFormat` field 12 | remote tmux → `parseAgentStatus` | appended before task field; fixtures use `agentStatusFields` |
| `@bridge_sidebar_view` | `bridgePaneOptions` → border format | new; closed-set sanitised; tombstone path covers removal |
| `@og_sidebar`, `@og_sidebar_owner`, `@og_sidebar_view` | `tmux-sidebar` → border, `tmux-sidebar` | new |
| `crew-dash-side` label | `tmux-crew-dash --side`, daemon `sideTiledLookup`, `tmux-pane-pref-width`, `@remux_relaunch` | compatible: slot dash keeps the label, so these keep matching |
| `@claude_img_src` | aeye → slot detection, border, pref-width guard, `tmux-update-icons`, carousel restore | compatible: read only |
| `@pane_pref_width` | `tmux-sidebar` → `tmux-pane-pref-width` | compatible: stamped values within the existing format |
| H/I binds | generated conf → which-key / `list-keys` consumers | check which-key tables for H/I/h/B notes |

## Acceptance (from the task)

- H / I open, switch, or hide the one slot; B hides and restores the last view;
  no keypress produces a second side pane; the width survives a switch.
- Same on a mirror window with panes on the remote; against a daemon without
  `sidebar`, H and I behave as today.
- Border shows both names, active highlighted, hint above the threshold, in
  light and dark themes, locally and in a mirror.
- Docs: `docs/agents/scripts.md`, `bridge-graphics-paste.md`,
  `bridge-shipped-state.md`, `bridge-daemon.md`.
- `nix build .#default`, `nix flake check`, `nix build .#lint` pass.

## Risks

- tmux returning a closed pane's cells to a different neighbour than the owner
  (owner was re-split after the slot opened): the switched view then opens
  right of the owner inside the owner's cell. Accepted; still one side pane.
- Remote verdict lost when the pressed (remote) pane is the slot being killed:
  only a hide does that, and a hide has no message.
- Open/images step (a) kills a stray bottom or float viewer for the owner before launching; if the launch then yields no viewer, that viewer (and on a switch, the slot) is gone and only the error message remains. Rare; accepted.
- Grid windows (`@crew_grid`) never get a slot; H/I keep today's float paths there.
