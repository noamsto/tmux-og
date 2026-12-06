package main

import (
	"context"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/noamsto/tmux-og/picker/palette"
	"github.com/noamsto/tmux-og/picker/probekit"
)

// remoteWindow is one window of a remote tmux session. Session is the raw name
// the launcher's argv needs; ID and SessionID are tmux's @N and $N, which the
// kill targets instead of any name. SessionCreated is the owning session's
// #{session_created}, the value a kill compares before it acts.
type remoteWindow struct {
	Session        string `json:"session"`
	SessionID      string `json:"session_id"`
	ID             string `json:"id"`
	Index          int    `json:"index"`
	Name           string `json:"name"`
	SessionCreated string `json:"session_created,omitempty"`
	// Pane is the window's active pane id (%N), the key a placed mirror's
	// @bridge_pane carries. Not cached: a restarted remote renumbers it.
	Pane string `json:"-"`
}

// remoteWindowRowsFormat emits one `W|$N|@N|idx|%N|name` row per listed tmux
// window, except a mirror window (@bridge_win), which emits an `M|` marker
// instead of a blank line, so a remote's own mirror windows (a mirror of a
// mirror) never reach the window picker (#1060) while the probe still knows
// the server answered. A window of a project leaf or hub session
// (@og_project_leaf, @og_project) emits `M|` too, hidden like a host's own
// mirrors, though only the launcher guard refuses a direct open. The name
// stays last so it may hold `|`.
const remoteWindowRowsFormat = "#{?#{@og_project_leaf},M|,#{?#{@og_project},M|,#{?#{@bridge_win},M|,W|#{session_id}|#{window_id}|#{window_index}|#{pane_id}|#{window_name}}}}"

// remoteListWindowsBody lists sessions and every window in one chained tmux
// command. Each free-text field sits last on its own line kind (S or W), so a
// name may hold `|`; the window line joins its session by session_id, and the S
// line carries #{session_created} for the same kill guard the session probe
// uses. `\;` is a literal `;` argument under both fish and bash.
var remoteListWindowsBody = probekit.RemoteTmuxCmd(`list-sessions -F '` + remoteSessionRowsFormat + `' \; list-windows -a -F '` + remoteWindowRowsFormat + `'`)

var remoteListWindowsCmd = remoteIdentityPreamble + `; ` + remoteListWindowsBody

// isDigits reports whether s is a non-empty run of ASCII digits.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// isTmuxID reports whether s is prefix followed by digits ($N session id,
// @N window id).
func isTmuxID(s string, prefix byte) bool {
	return s != "" && s[0] == prefix && isDigits(s[1:])
}

// parseRemoteWindowsOutput splits window-probe stdout into identity, session
// names and windows. Only well-formed S/W lines are kept (a login greeting
// can't pass as one) and a W line whose session id has no S line is dropped.
// Names are kept raw apart from the ssh pipe's trailing \r.
func parseRemoteWindowsOutput(stdout string) remoteProbeResult {
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	var res remoteProbeResult
	if len(lines) >= 1 {
		res.Identity.MachineID = strings.TrimSpace(lines[0])
	}
	if len(lines) >= 2 {
		res.Identity.User = strings.TrimSpace(lines[1])
	}
	if len(lines) <= 2 {
		return res
	}
	names := make(map[string]string)
	created := make(map[string]string)
	for _, line := range lines[2:] {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case strings.HasPrefix(line, "M|"):
			res.ServerAlive = true
		case strings.HasPrefix(line, "S|"):
			f := strings.SplitN(line, "|", 4)
			if len(f) != 4 || !isTmuxID(f[1], '$') || f[3] == "" {
				continue
			}
			res.ServerAlive = true
			// f[2] (session_created) is kept even when it is not digits — an
			// old remote tmux must still list its sessions; the kill validation
			// refuses a non-digits value instead of losing the row.
			names[f[1]] = f[3]
			created[f[1]] = f[2]
			res.Sessions = append(res.Sessions, f[3])
			if res.SessionIDs == nil {
				res.SessionIDs = make(map[string]string)
			}
			res.SessionIDs[f[3]] = f[1]
			if res.SessionCreated == nil {
				res.SessionCreated = make(map[string]string)
			}
			res.SessionCreated[f[3]] = f[2]
		case strings.HasPrefix(line, "W|"):
			f := strings.SplitN(line, "|", 6)
			if len(f) < 5 || !isTmuxID(f[1], '$') || !isTmuxID(f[2], '@') || !isDigits(f[3]) {
				continue
			}
			// A row without a valid pane id (an older remote's five-field
			// row) keeps the row and its whole tail as the name.
			pane, name := "", strings.Join(f[4:], "|")
			if len(f) == 6 && isTmuxID(f[4], '%') {
				pane, name = f[4], f[5]
			}
			res.ServerAlive = true
			sess, ok := names[f[1]]
			if !ok {
				continue
			}
			idx, err := strconv.Atoi(f[3])
			if err != nil {
				continue
			}
			res.Windows = append(res.Windows, remoteWindow{Session: sess, SessionID: f[1], ID: f[2], Index: idx, Name: name, Pane: pane, SessionCreated: created[f[1]]})
		}
	}
	return res
}

// sshListRemoteWindows is sshListRemoteSessions for the window probe.
func sshListRemoteWindows(host string) (remoteProbeResult, error) {
	return sshProbe(host, remoteListWindowsCmd, parseRemoteWindowsOutput)
}

// remoteWindowCache is one host's last answered window probe, before bridge
// suppression.
type remoteWindowCache struct {
	Host    string         `json:"host"`
	SavedAt int64          `json:"saved_at"` // unix millis, formatSnapshotAge's unit
	Windows []remoteWindow `json:"windows"`
}

// remoteWindowCacheDir is the remote-windows sibling of remoteSessionCacheDir,
// or "" when no absolute base resolves.
func remoteWindowCacheDir() string {
	dir := remoteSessionCacheDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(dir), "remote-windows")
}

func writeRemoteWindowCache(host string, windows []remoteWindow, now time.Time) {
	probekit.WriteOwnerOnlyJSON(remoteWindowCacheDir(), probekit.HostFileName(host)+".json",
		remoteWindowCache{Host: host, SavedAt: now.UnixMilli(), Windows: windows})
}

func readRemoteWindowCache(host string) (remoteWindowCache, bool) {
	var c remoteWindowCache
	if !probekit.ReadOwnerOnlyJSON(remoteWindowCacheDir(), probekit.HostFileName(host)+".json", &c) || c.Host != host {
		return remoteWindowCache{}, false
	}
	return c, true
}

// forgetRemoteWindowsWhere drops host's cached windows matching drop,
// preserving SavedAt so the remaining rows keep their (cached …) age. A
// missing or untrusted cache is a no-op.
func forgetRemoteWindowsWhere(host string, drop func(remoteWindow) bool) {
	c, ok := readRemoteWindowCache(host)
	if !ok {
		return
	}
	kept := make([]remoteWindow, 0, len(c.Windows))
	for _, w := range c.Windows {
		if !drop(w) {
			kept = append(kept, w)
		}
	}
	writeRemoteWindowCache(host, kept, time.UnixMilli(c.SavedAt))
}

// forgetRemoteWindowCache drops the window with tmux id from host's cache.
func forgetRemoteWindowCache(host, id string) {
	forgetRemoteWindowsWhere(host, func(w remoteWindow) bool { return w.ID == id })
}

// forgetRemoteSessionWindowsCache drops every cached window of sess on host.
func forgetRemoteSessionWindowsCache(host, sess string) {
	forgetRemoteWindowsWhere(host, func(w remoteWindow) bool { return w.Session == sess })
}

// remoteKillWindowBody builds the remote-side command that kills one window,
// only on the server the probe would list. Both ids are probe-validated ($N,
// @N), so no remote name reaches the login shell; `$sid:@id` resolves only when
// that window is linked into that session, so a moved or unknown window fails
// (exit 1, the gone class) instead of killing another one. created is the
// probe's #{session_created} for $sid, the session-scoped half a restart can
// renumber (@N is not reused within one server lifetime).
func remoteKillWindowBody(sessionID, id, created string) string {
	return remoteKillBody("kill-window", sessionID+":"+id, created)
}

// sshKillRemoteWindowCtx kills window id of session sessionID on host over ssh.
// created is the probe's #{session_created} for sessionID, checked by the kill
// script before it acts.
func sshKillRemoteWindowCtx(ctx context.Context, host, sessionID, id, created string) error {
	if !isTmuxID(sessionID, '$') || !isTmuxID(id, '@') || !isDigits(created) {
		return errRemoteKillNoID
	}
	return sshKillCtx(ctx, host, remoteKillWindowBody(sessionID, id, created))
}

// remoteWindowRowItem renders one remote window as a tree child of its host:
// the dimmed session name, then "<index>: <name>". note is a dim suffix; dim
// greys the whole label, for a row no probe just confirmed. Names are made
// render-safe here; remoteSess and target keep the raw session for actions.
func remoteWindowRowItem(host string, w remoteWindow, note, cHost, cDim string, dim bool) listItem {
	reset := "\033[0m"
	sess := probekit.DisplayName(w.Session)
	name := probekit.DisplayName(w.Name)
	fullSess, fullName := probekit.SanitizeStatusText(w.Session), probekit.SanitizeStatusText(w.Name)
	idx := strconv.Itoa(w.Index)
	body := sess + " " + idx + ": " + name
	plain := body
	if note != "" {
		plain += "  " + note
	}
	label := cDim + sess + reset + " " + idx + ": " + name
	switch {
	case dim:
		label = cDim + plain + reset
	case note != "":
		label += cDim + "  " + note + reset
	}
	return listItem{
		isRemoteRow:          true,
		target:               "remote:" + host + ":" + w.Session + ":" + w.ID,
		remoteHost:           host,
		remoteSess:           w.Session,
		remoteWindowID:       w.ID,
		remoteWindowIndex:    w.Index,
		remoteSessionID:      w.SessionID,
		remoteSessionCreated: w.SessionCreated,
		remoteWindowName:     name,
		remoteWindowPane:     w.Pane,
		display:              cHost + remoteTreeMid + reset + " " + label,
		displayEnd:           cHost + remoteTreeEnd + reset + " " + label,
		plain:                remoteTreeMid + " " + plain,
		plainEnd:             remoteTreeEnd + " " + plain,
		searchText:           host + "/" + fullSess + ":" + idx + " " + host + " " + fullSess + " " + fullName,
	}
}

// cachedRemoteWindowRows is cachedRemoteSessionRows for the window cache: the
// unbridged windows, dimmed with the cache's age when stale. A cached row is
// never live.
func cachedRemoteWindowRows(c remoteWindowCache, bridges map[string]bool, stale, unreachable bool, now time.Time, cHost, cDim string) []listItem {
	if probekit.SavedAtExpired(c.SavedAt, now) {
		return nil
	}
	note := ""
	if stale {
		note = "(cached " + formatSnapshotAge(c.SavedAt, now) + ")"
	}
	var rows []listItem
	for _, w := range c.Windows {
		if w.Session == "" || bridgeSessionPresent(bridges, c.Host, w.Session) {
			continue
		}
		row := remoteWindowRowItem(c.Host, w, note, cHost, cDim, stale)
		row.remoteUnreachable = unreachable
		rows = append(rows, row)
	}
	return rows
}

// pendingRemoteWindowItems is pendingRemoteItems for window mode: the first
// paint's Remote section from @remote_bridge_hosts and the window cache alone.
func pendingRemoteWindowItems(tmuxOpts map[string]string, bridges map[string]bool) []listItem {
	hosts := configuredHosts(tmuxOpts)
	if len(hosts) == 0 {
		return nil
	}
	cDim := ansiFg(roleHex(tmuxOpts, palette.Primary))
	hostColor := hostColorFunc(tmuxOpts)
	now := time.Now()
	items := make([]listItem, 0, len(hosts)+1)
	items = append(items, remoteHeaderItem(tmuxOpts))
	for _, h := range hosts {
		items = append(items, remoteHostRowItem(tmuxOpts, h, remotePendingNote))
		if c, ok := readRemoteWindowCache(h); ok {
			items = append(items, cachedRemoteWindowRows(c, bridges, probekit.SavedAtStale(c.SavedAt, now), false, now, hostColor(h), cDim)...)
		}
	}
	return items
}

// remoteWindowsForHost is remoteSessionsForHost for a window probe result:
// the windows of sessions not already bridged locally, and the probe state.
// As with remoteSessionsForHost, an empty list with no error is "no server"
// only when NO row parsed at all; a server that answered with every row
// filtered stays remoteProbeOK (an empty list).
func remoteWindowsForHost(host string, bridges map[string]bool, result remoteProbeResult, err error) ([]remoteWindow, remoteProbeState) {
	if err != nil {
		return nil, probeStateOf(err)
	}
	if len(result.Sessions) == 0 && !result.ServerAlive {
		return nil, remoteProbeNoServer
	}
	out := make([]remoteWindow, 0, len(result.Windows))
	for _, w := range result.Windows {
		if bridgeSessionPresent(bridges, host, w.Session) {
			continue
		}
		out = append(out, w)
	}
	return out, remoteProbeOK
}

// collectRemoteWindowItems is collectRemoteItems for window mode: one probe per
// host, then the host row and one row per unbridged window. The cache policy
// is the session picker's; there is no restore probe.
func collectRemoteWindowItems(tmuxOpts map[string]string, bridges map[string]bool, probe func(string) (remoteProbeResult, error)) []listItem {
	hosts := parseRemoteHosts(envOrMap("REMOTE_BRIDGE_HOSTS", tmuxOpts, "@remote_bridge_hosts", ""))
	if len(hosts) == 0 {
		return nil
	}
	if probe == nil {
		probe = sshListRemoteWindows
	}
	localID := readLocalRemoteIdentity()
	cDim := ansiFg(roleHex(tmuxOpts, palette.Primary))
	hostColor := hostColorFunc(tmuxOpts)

	type hostResult struct {
		host         string
		windows      []remoteWindow
		state        remoteProbeState
		drop         bool
		tailscaleURL string
		cached       []listItem
	}
	now := time.Now()
	results := make([]hostResult, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		wg.Add(1)
		go func(i int, h string) {
			defer wg.Done()
			result, err := probe(h)
			if isRemoteSelf(localID, result.Identity) {
				markCachedRemoteSelfAlias(h)
				results[i] = hostResult{host: h, drop: true}
				return
			}
			if isCachedRemoteSelfAlias(h) && result.Identity.MachineID != "" && result.Identity.User != "" {
				clearCachedRemoteSelfAlias(h)
			}
			windows, state := remoteWindowsForHost(h, bridges, result, err)
			res := hostResult{host: h, windows: windows, state: state}
			switch state {
			case remoteProbeOK:
				writeRemoteWindowCache(h, result.Windows, now)
			case remoteProbeNoServer:
				writeRemoteWindowCache(h, nil, now)
			case remoteProbeUnreachable:
				if c, ok := readRemoteWindowCache(h); ok {
					res.cached = cachedRemoteWindowRows(c, bridges, true, true, now, hostColor(h), cDim)
				}
			case remoteProbeTailscaleCheck:
				res.tailscaleURL = probekit.TailscaleCheckURL(err)
			case remoteProbeNeedsAuth, remoteProbeHostKeyChanged:
			}
			results[i] = res
		}(i, h)
	}
	wg.Wait()
	// Same grouping as the session collector: usable hosts first, unreachable
	// hosts last, config order preserved within each group (#1399).
	sort.SliceStable(results, func(i, j int) bool {
		return remoteProbeGroup(results[i].state) < remoteProbeGroup(results[j].state)
	})

	items := make([]listItem, 0, len(hosts)+1)
	hasHosts := false
	for _, r := range results {
		if r.drop {
			continue
		}
		if !hasHosts {
			items = append(items, remoteHeaderItem(tmuxOpts))
			hasHosts = true
		}
		hostRow := remoteHostRowForState(tmuxOpts, r.host, r.state, r.tailscaleURL, len(r.windows) > 0)
		hostRow.remoteCachedCount = len(r.cached)
		items = append(items, hostRow)
		cH := hostColor(r.host)
		for _, w := range r.windows {
			row := remoteWindowRowItem(r.host, w, "", cH, cDim, false)
			row.remoteLive = true
			items = append(items, row)
		}
		items = append(items, r.cached...)
	}
	if !hasHosts {
		return nil
	}
	return items
}
