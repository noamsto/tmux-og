package render

import (
	"fmt"
	"maps"
	"strings"

	"github.com/noamsto/tmux-og/generator/config"
	"github.com/noamsto/tmux-og/generator/paths"
)

// pickerIcons are the status-line and session-picker column glyphs. The four
// column headers are verified present in the pinned Nerd Font: md-server,
// md-apps, md-chip, md-memory. The window-flag glyphs are not here — they are
// baked into pluginConfigs, which is their only consumer.
type pickerIcons struct {
	Session string
	Branch  string
	Dir     string
	Remote  string
	Host    string
	Procs   string
	CPU     string
	Mem     string
}

var icons = pickerIcons{
	Session: "",
	Branch:  "",
	Dir:     "",
	Remote:  "",
	Host:    "",
	Procs:   "󰀻",
	CPU:     "",
	Mem:     "",
}

// oneZero is the CC plugin's dialect for @ai_naming, which its hook tests as a
// string. The resume flags next to it are tmux on/off options, so they take
// onOff instead; the two are not interchangeable.
func oneZero(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// enrichIconsDoubled is the tmux-format dialect of the enrich glyphs: '#' is
// doubled on user-supplied keys ONLY. Doubling the merged set would give a
// default glyph carrying '#' a second one the moment one is added.
func enrichIconsDoubled(cfg *config.Config) map[string]string {
	m := make(map[string]string, len(enrichIconDefaults))
	maps.Copy(m, enrichIconDefaults)
	for k, v := range cfg.Enrich.Icons {
		m[k] = strings.ReplaceAll(v, "#", "##")
	}
	return m
}

// bridgeOptNames are the window options a mirror carries twice: its own, stamped
// against the launcher's repo, and the daemon-shipped @bridge_* copy that
// describes the remote window actually on screen.
var bridgeOptNames = []string{
	"crew_name",
	"crew_color",
	"pr_number",
	"pr_state",
	"pr_check_state",
	"pr_mergeable",
	"pr_review",
	"pr_auto_merge",
}

// bridgeOpts is built per option name, not per site: each appears more than once
// in the window format. The commas inside are deliberately not '#,'-escaped —
// format_expand resolves the conditional before format_draw parses '#[…]'.
func bridgeOpts() map[string]string {
	m := make(map[string]string, len(bridgeOptNames))
	for _, n := range bridgeOptNames {
		m[n] = fmt.Sprintf("#{?#{@bridge_win},#{@bridge_%s},#{@%s}}", n, n)
	}
	return m
}

// crewRepoName is the repo a window belongs to: @crew_repo (stamped by the
// dispatcher) on a local window, the short name of @bridge_repo (the daemon's
// validated owner/name) on a placed mirror. The inner guard matters: b: of an
// empty value is ".", which would read as a repo.
const crewRepoName = "#{?#{@bridge_placed},#{?#{@bridge_repo},#{b:@bridge_repo},},#{@crew_repo}}"

// crewRepoShown is the visibility predicate of crewRepoTag, on its own so the
// side-status width probe can reuse it.
const crewRepoShown = "#{&&:" + crewRepoName + ",#{!=:" + crewRepoName + ",#{b:session_path}}}"

// crewRepoTag is the repo badge on a window whose repo is not the session's:
// crewRepoName set and different from the session directory's basename. A
// placed mirror shows it too, beside its host badge. The colour is the per-repo
// hash tmux-reflow-windows stamps in @window_repo_color, peach when unstamped.
// The visibility predicate is repeated in that script's FMT field (it charges
// the tag's width) and inlined in config/tmux.conf.reference.nix: change all
// together. Unescaped commas, as in bridgeOpts: the style commas are
// '#,'-escaped, the conditional's are not.
const crewRepoColor = "#[fg=#{?#{@window_repo_color},#{E:@window_repo_color},#{@og_c_host_peach}}#,bg=#{@thm_bg}]"
const crewRepoTail = "#{?window_active,#[fg=#{@thm_mauve}#,bg=#{@thm_bg}#,bold],#[fg=#{@thm_subtext_0}#,bg=#{@thm_bg}]}"
const crewRepoTag = "#{?" + crewRepoShown + "," + crewRepoColor + crewRepoName + " " + crewRepoTail + ",}"

// hostBarFormat is the one expansion status-format[0] and the folded line (built in
// tmux-reflow-windows) carry for the project host bar. The chips live in the hub's
// @og_hostbar, stamped by `og project view`, so switching a host is an option write:
// reflow's session-level copies of the line never need re-copying. Unset, as in any
// session that is no project hub, it expands to nothing and costs no fork.
const hostBarFormat = "#{E:@og_hostbar}"

// tickHookNames is the CLEAR list, not the set list — the setters below carry
// their names inline, so the two lists are deliberately different lengths.
// "@og-usage-tick" has no setter any more: it stays so a reloaded resident
// server drops the old generation's monitor instead of firing a dead script.
//
// Emission order is load-bearing — every clear precedes the first setter,
// which tick-floor-conf-assertions measures.
var tickHookNames = []string{
	"@og-pr-tick",
	"@og-backfill-tick",
	"@og-usage-tick",
	"@og-sweep-tick",
	"@og-view-batch-tick",
	"@og-res-tick",
	"@og-project-tick",
}

// tickHookIfShell arms the monitor-hook floor for the status-tick side effects
// (#603). A -B monitor's timer belongs to the monitor, not to a client, so these
// fire on a server with zero clients — the state of a control-only bridge host,
// where the status-format[0] jobs never ran at all.
//
// The clears are unconditional and come first: hooks_monitor_add keys on the
// name, so a reload replaces a hook, but disabling a feature never re-sets one —
// without them a rebuild with enrich off leaves the previous generation's
// monitor firing at a store path GC will remove.
func tickHookIfShell(cfg *config.Config, p *paths.Paths) string {
	// The target field is deliberately EMPTY ('<name>::<format>'): upstream
	// 557967c3 turned an unrecognised non-empty target into a parse failure, and
	// '::' is the one spelling both the pinned tmux and a later bump accept.
	// @og_tick is epoch seconds, so the divisor is the period in seconds.
	// Divisor 5 matches arm_agent_detect's own every-5th-tick cadence.
	tick := func(name string, period int) string {
		return fmt.Sprintf("%s::#{e|/|:#{T:@og_tick},%d}", name, period)
	}
	setHook := func(name string, period int, cmd string) string {
		return fmt.Sprintf(`set-hook -g -B '%s' 'run-shell -b "%s"'`, tick(name, period), cmd)
	}

	var parts []string
	for _, n := range tickHookNames {
		parts = append(parts,
			fmt.Sprintf("set-hook -g -u -B '%s'", n),
			fmt.Sprintf("set -gu '%s'", n))
	}
	if cfg.Enrich.Enable {
		parts = append(parts,
			setHook("@og-pr-tick", 5, p.Scripts["tmux-pr-enrich"]+" --tick"),
			setHook("@og-backfill-tick", 5, p.Scripts["tmux-issue-stamp"]+" --backfill"))
	}
	// Unconditional, and arming only. OG_TICK_SWEEP=1 rather than a --sweep
	// argv flag: $1 is a session name at every other callsite, so a session
	// literally named "--sweep" would misroute itself forever.
	parts = append(parts, setHook("@og-sweep-tick", 5, "OG_TICK_SWEEP=1 "+p.Scripts["tmux-update-icons"]))
	// Unconditional too, and deliberately flagless: the session-resource
	// stamp is the REMOTE half of a feature whose local half (the picker's
	// CPU/Mem columns) is opted into on a different machine, so a host with
	// no remote.hosts of its own is exactly the host someone bridges to.
	parts = append(parts, setHook("@og-res-tick", 5, p.Bin["tmux-session-resources"]+" --tick"))
	// Unconditional: the command is a no-op without a registry, hub session or
	// cached host. A minute, not 5 s: it can ssh to remote hosts.
	parts = append(parts, setHook("@og-project-tick", 60, p.Scripts["og-project"]+" refresh --tick"))
	// Gated in the monitor format itself: the format is empty (monitor silent,
	// zero cost) unless some session carries @og_view_batch, then it ticks
	// every 5 s. The spec is not the plain tick() shape, so it has its own
	// literal.
	parts = append(parts, fmt.Sprintf(`set-hook -g -B '@og-view-batch-tick::#{?#{S:#{?@og_view_batch,x,}},#{e|/|:#{T:@og_tick},5},}' 'run-shell -b "OG_TICK_SWEEP=view-batch %s"'`, p.Scripts["tmux-update-icons"]))

	body := strings.ReplaceAll(strings.Join(parts, " \\; "), `"`, `\"`)
	return fmt.Sprintf(`if-shell "tmux list-commands set-hook | grep -q -- -B" "%s" "display-message 'tmux-og: tmux predates 3.8 -B session monitors -- PR/backfill polling and the agent sweep only run while a real client has this session attached, and remote session resources are not stamped at all, and project snapshots are not refreshed'"`, body)
}
