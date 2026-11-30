package main

import (
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/tmux-og/picker/probekit"
	"github.com/noamsto/tmux-og/picker/project"
)

// readProjectCaches is the only source of project data on the picker's
// first-paint path: files only, never ssh or tailscale.
var readProjectCaches = project.ReadAllCaches

// projectStripBudget caps the chip part of a Hosts cell, in cells.
const projectStripBudget = 40

type hostChip struct {
	host  string
	dim   bool   // stale, unreachable or Tailscale-offline: the rows are not current
	drift string // Snapshot.DriftChip of this host's checkout, "" when up to date
}

type projectView struct {
	chips []hostChip
	state string // "unreachable", "live" or "idle"
}

// loadProjectViews reads the caches once and builds a view for each key. A key
// no cache holds gets an empty view in state idle.
func loadProjectViews(keys []string) map[string]projectView {
	caches := readProjectCaches()
	now := time.Now()
	views := make(map[string]projectView, len(keys))
	for _, key := range keys {
		v := projectView{state: "idle"}
		live, reachable := false, false
		for _, hc := range caches {
			i := indexSnapshot(hc.Snapshots, key)
			if i < 0 {
				continue
			}
			s := hc.Snapshots[i]
			unreachable := hc.State != project.CacheOK
			reachable = reachable || !unreachable
			chip := hostChip{host: probekit.SanitizeStatusText(hc.Host), dim: project.Stale(hc, now) || unreachable || hc.Offline}
			if s.Err == nil {
				chip.drift = probekit.SanitizeStatusText(s.DriftChip())
			}
			for _, w := range s.Worktrees {
				live = live || len(w.Windows) > 0
			}
			v.chips = append(v.chips, chip)
		}
		switch {
		case len(v.chips) > 0 && !reachable:
			v.state = "unreachable"
		case live:
			v.state = "live"
		}
		views[key] = v
	}
	return views
}

func indexSnapshot(snaps []project.Snapshot, key string) int {
	for i, s := range snaps {
		if s.Key == key {
			return i
		}
	}
	return -1
}

// stripStyle carries the colours a strip renders with; every field may be "".
type stripStyle struct {
	local, drift, dim, quiet, live, reset string
	host                                  func(string) string
}

// render returns the colored and plain strip: chips folded to the budget, then
// the state word. The folded count rides as "+N" inside the budget.
func (v projectView) render(st stripStyle) (display, plain string) {
	type piece struct{ display, plain string }
	chipPiece := func(c hostChip) piece {
		color := st.host(c.host)
		if c.host == project.LocalHost {
			color = st.local
		}
		pre := ""
		if c.dim {
			pre = st.dim
		}
		d, p := pre+color+c.host+st.reset, c.host
		if c.drift != "" {
			d += " " + pre + st.drift + c.drift + st.reset
			p += " " + c.drift
		}
		return piece{d, p}
	}
	const sep, foldTail = "  ", "+99"
	sepW := visibleWidth(sep)
	var d, p []string
	used := 0
	for i, c := range v.chips {
		cp := chipPiece(c)
		w := visibleWidth(cp.plain)
		rest := len(v.chips) - i - 1
		tail := 0
		if rest > 0 {
			tail = sepW + visibleWidth(foldTail)
		}
		if len(p) > 0 && used+sepW+w+tail > projectStripBudget {
			more := "+" + strconv.Itoa(len(v.chips)-i)
			d = append(d, st.quiet+more+st.reset)
			p = append(p, more)
			break
		}
		if len(p) > 0 {
			used += sepW
		}
		used += w
		d, p = append(d, cp.display), append(p, cp.plain)
	}
	stateColor := st.quiet
	switch v.state {
	case "live":
		stateColor = st.live
	case "unreachable":
		stateColor = st.dim + st.quiet
	}
	d = append(d, stateColor+v.state+st.reset)
	p = append(p, v.state)
	return strings.Join(d, sep), strings.Join(p, sep)
}
