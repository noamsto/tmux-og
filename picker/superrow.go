package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/noamsto/tmux-og/picker/palette"
	"github.com/noamsto/tmux-og/picker/probekit"
)

const (
	superHostOpt    = "@og_super_host"
	superSessionOpt = "@og_super_session"

	dispatchConfigTimeout = 2 * time.Second
)

// superConfig is the dispatcher's superAgent block; a zero value is "not
// configured".
type superConfig struct {
	host, session string
}

// superTarget is the resolved super-agent session and the host it lives on.
// An empty host means this machine.
type superTarget struct {
	host, sess string
}

// superLive is the row's liveness: unknown is the zero value, so a row with no
// cache to judge by still opens and lets the launcher decide.
type superLive int8

const (
	superUnknown superLive = iota
	superLiveYes
	superAbsent
)

// superMsg delivers the async dispatch-config read.
type superMsg struct {
	cfg superConfig
}

// Test seams.
var (
	dispatchConfigFn = readDispatchConfig
	localHostnameFn  = os.Hostname
)

// readDispatchConfig is `dispatch-config | jq .superAgent`. A missing binary, a
// non-zero exit, bad JSON or a null superAgent all read as not configured.
func readDispatchConfig() superConfig {
	bin, err := exec.LookPath("dispatch-config")
	if err != nil {
		return superConfig{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), dispatchConfigTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin) //nolint:gosec // G204: PATH-resolved fixed binary, no arguments
	cmd.WaitDelay = killWaitDelay
	out, err := cmd.Output()
	if err != nil {
		logEvent("picker", "event", "dispatch_config_failed", "err", err.Error())
		return superConfig{}
	}
	var doc struct {
		SuperAgent *struct {
			HomeHost    string `json:"homeHost"`
			SessionName string `json:"sessionName"`
		} `json:"superAgent"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		logEvent("picker", "event", "dispatch_config_failed", "err", err.Error())
		return superConfig{}
	}
	if doc.SuperAgent == nil {
		return superConfig{}
	}
	return superConfig{host: doc.SuperAgent.HomeHost, session: doc.SuperAgent.SessionName}
}

// superCmd reads dispatch-config off the Update goroutine.
func superCmd() tea.Cmd {
	return func() tea.Msg { return superMsg{cfg: dispatchConfigFn()} }
}

// superOptsComplete reports whether both options are set, so dispatch-config
// has nothing left to contribute.
func superOptsComplete(opts map[string]string) bool {
	return opts[superHostOpt] != "" && opts[superSessionOpt] != ""
}

// superHostRe mirrors remoteopen's hostRe: a host reaches ssh as an argument,
// so a leading "-" or a space must never pass.
var superHostRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]*$`)

// resolveSuper merges the tmux options over cfg, per field. No session name or
// an unusable host, no row.
func resolveSuper(opts map[string]string, cfg superConfig) (superTarget, bool) {
	t := superTarget{host: cfg.host, sess: cfg.session}
	if v := opts[superHostOpt]; v != "" {
		t.host = v
	}
	if v := opts[superSessionOpt]; v != "" {
		t.sess = v
	}
	if t.sess == "" {
		return superTarget{}, false
	}
	if t.host != "" && t.host != "local" && !superHostRe.MatchString(t.host) {
		return superTarget{}, false
	}
	return t, true
}

// local reports whether the session lives on this machine: no host, "local",
// or the short hostname.
func (t superTarget) local() bool {
	if t.host == "" || t.host == "local" {
		return true
	}
	name, err := localHostnameFn()
	if err != nil {
		return false
	}
	short := func(s string) string { return strings.ToLower(strings.SplitN(s, ".", 2)[0]) }
	return short(t.host) == short(name)
}

func (t superTarget) hostLabel() string {
	if t.local() {
		return "local"
	}
	return probekit.SanitizeStatusText(t.host)
}

// superLiveness reads the row's state without any ssh: a local session row, an
// open mirror, or a fresh host cache.
func superLiveness(t superTarget, sessionItems []listItem, mirrors []bridgeMirror, now time.Time) superLive {
	if t.local() {
		for _, it := range sessionItems {
			if !it.isHeader && !it.isColumnHeader && it.bridgeHost == "" && it.session == t.sess {
				return superLiveYes
			}
		}
		return superAbsent
	}
	for _, bm := range mirrors {
		if bm.host == t.host && bm.sess == t.sess {
			return superLiveYes
		}
	}
	c, ok := readRemoteSessionCache(t.host)
	if !ok || remoteCacheStale(c, now) {
		return superUnknown
	}
	if slices.Contains(c.Sessions, t.sess) {
		return superLiveYes
	}
	return superAbsent
}

func (s superLive) word() string {
	switch s {
	case superLiveYes:
		return "live"
	case superAbsent:
		return "absent"
	case superUnknown:
	}
	return "…"
}

// superRowItem carries neither remoteHost/remoteSess/isRemoteRow nor session,
// so the remote tree, marking, kill and cursor-restore paths never see it.
func superRowItem(opts map[string]string, t superTarget, state superLive) listItem {
	label := t.hostLabel() + "/" + probekit.SanitizeStatusText(t.sess)
	mauve, dim, reset := ansiFg(roleHex(opts, palette.Mauve)), ansiFg(roleHex(opts, palette.Primary)), "\033[0m"
	return listItem{
		isSuper:    true,
		target:     "super:" + t.host + ":" + t.sess,
		searchText: "super " + t.host + " " + t.sess,
		plain:      "★ super  " + state.word() + "  " + label,
		display:    mauve + "★ super" + reset + "  " + dim + state.word() + reset + "  " + label,
	}
}

// insertSuperRow pins row after the leading column header, or first when the
// list has none.
func insertSuperRow(items []listItem, row listItem) []listItem {
	at := 0
	if len(items) > 0 && items[0].isColumnHeader {
		at = 1
	}
	out := make([]listItem, 0, len(items)+1)
	out = append(out, items[:at]...)
	out = append(out, row)
	return append(out, items[at:]...)
}

// superOfferPrompt is the create-offer line.
func superOfferPrompt(t superTarget) string {
	return "super session " + probekit.SanitizeStatusText(t.sess) + " is gone on " + t.hostLabel() + " — create it?"
}

// refreshSuperState recomputes the row's liveness. onlyLocal skips a remote
// target, whose cache file is read on the probe and config messages alone.
func (m tuiModel) refreshSuperState(onlyLocal bool) tuiModel {
	if m.super == nil || onlyLocal && !m.super.local() {
		return m
	}
	m.superState = superLiveness(*m.super, m.sessionItems, m.mirrors, time.Now())
	return m
}

// withSuperState sets the liveness and redraws the row when it changed.
func (m tuiModel) withSuperState(s superLive) tuiModel {
	if m.super == nil || m.superState == s {
		return m
	}
	keep := m.currentTarget()
	m.superState = s
	return m.recombine().withFilter().restoreCursor(keep)
}

// activateSuper is Enter on the pinned row. A remote session whose liveness is
// unknown is opened anyway: the launcher is the authority and reports "gone".
func (m tuiModel) activateSuper() (tea.Model, tea.Cmd) {
	if m.super == nil {
		return m, nil
	}
	t := *m.super
	if t.local() {
		if m.superState == superAbsent {
			m.superOffer = &t
			return m, nil
		}
		logEvent("picker", "event", "switch_super", "target", t.sess)
		if err := switchClient("=" + t.sess); err != nil {
			m.statusMsg = err.Error()
			return m, nil
		}
		return m, tea.Quit
	}
	for _, it := range m.remoteItems {
		if it.remoteHost != t.host || it.remoteSess != "" {
			continue
		}
		if next, cmd, handled := m.guardRemoteHost(it); handled {
			return next, cmd
		}
		break
	}
	if m.superState == superAbsent {
		m.superOffer = &t
		return m, nil
	}
	cmd := m.beginAttach(listItem{remoteHost: t.host, remoteSess: t.sess, target: "remote:" + t.host + ":" + t.sess}, nil)
	m.attach.super = true
	return m, cmd
}

// handleSuperOffer answers the create prompt. Only y/Y acts; every other key
// cancels, so the default is NO.
func (m tuiModel) handleSuperOffer(key string) (tea.Model, tea.Cmd) {
	t := *m.superOffer
	m.superOffer = nil
	if key == "ctrl+c" {
		return m, tea.Quit
	}
	if text, ok := printableKeyText(key); !ok || (text != "y" && text != "Y") {
		return m, nil
	}
	if t.local() {
		home, err := os.UserHomeDir()
		if err == nil {
			err = createSession(t.sess, home)
		}
		if err != nil {
			m.statusMsg = err.Error()
			return m, nil
		}
		return m, tea.Quit
	}
	// The launcher quotes the dir, so the remote does not expand "~"; tmux
	// falls back to $HOME for the unusable -c.
	cmd := m.beginAttach(listItem{remoteHost: t.host, remoteSess: t.sess, remoteDirPath: "~", target: "remote:" + t.host + ":" + t.sess}, nil)
	return m, cmd
}

// superPreviewCmd previews the pinned row: a live local session as its roster
// card, anything else as a short static card. It never captures the "super:"
// target, which is no tmux target.
func (m tuiModel) superPreviewCmd(target string, width, height int) tea.Cmd {
	if m.super == nil {
		return func() tea.Msg { return previewMsg{target: target, scrollTop: true} }
	}
	t, state := *m.super, m.superState
	opts, theme := m.tmuxOpts, m.theme
	static := "super agent\n\n" + t.hostLabel() + "/" + probekit.SanitizeStatusText(t.sess) + "\n" + state.word()
	if state == superAbsent {
		static += "\n\nenter offers to create it"
	}
	if !t.local() || state != superLiveYes || width <= 0 {
		return func() tea.Msg { return previewMsg{content: static, target: target, scrollTop: true} }
	}
	seq := previewGate.request()
	return func() tea.Msg {
		if !previewGate.admit(seq) {
			return nil
		}
		if card, ok := loadSessionCard(t.sess, opts, theme, width, height); ok {
			return previewMsg{content: card, target: target, scrollTop: true, rows: strings.Count(card, "\n") + 1}
		}
		return previewMsg{content: static, target: target, scrollTop: true}
	}
}

// renderSuperOffer is the create prompt line; the (y/N) answer is never the
// part that gets truncated.
func (m tuiModel) renderSuperOffer() string {
	if m.superOffer == nil {
		return ""
	}
	warn := lipgloss.NewStyle().Foreground(m.thmColor(palette.Warn))
	const answer = "  (y/N)"
	headWidth := max(m.width-visibleWidth(answer), 0)
	return fitVisibleWidth(warn.Render("  "+superOfferPrompt(*m.superOffer)), headWidth) + warn.Render(answer)
}
