package main

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/tmux-og/picker/probekit"
	"github.com/noamsto/tmux-og/picker/project"
)

// readProjectCaches is the only source of project data on the picker's
// first-paint path: files only, never ssh or tailscale.
var readProjectCaches = project.ReadAllCaches

var loadProjectConfig = project.LoadConfig

// projectStripBudget caps the chip part of a Hosts cell, in cells.
const projectStripBudget = 40

// hostChipCells caps a host name inside a chip, leaving the drift note room.
const hostChipCells = 16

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
	// A cache of a host no longer configured is a ghost. A broken config disables the filter: treating it
	// as empty would blank every remote chip.
	cfg, cfgErr := loadProjectConfig()
	remotes := cfg.RemoteHosts()
	now := time.Now()
	views := make(map[string]projectView, len(keys))
	for _, key := range keys {
		v := projectView{state: "idle"}
		live, reachable := false, false
		for _, hc := range caches {
			if cfgErr == nil && hc.Host != project.LocalHost && !slices.Contains(remotes, hc.Host) {
				continue
			}
			i := indexSnapshot(hc.Snapshots, key)
			if i < 0 {
				continue
			}
			s := hc.Snapshots[i]
			down := hc.State != project.CacheOK || hc.Offline
			reachable = reachable || !down
			chip := hostChip{host: probekit.SanitizeStatusText(hc.Host), dim: down || project.Stale(hc, now)}
			if s.Err == nil {
				chip.drift = probekit.SanitizeStatusText(s.DriftChip())
			}
			if !chip.dim {
				for _, w := range s.Worktrees {
					live = live || len(w.Windows) > 0
				}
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
	// chipPiece caps the chip at maxW cells. The colour is looked up on the full
	// name so a truncated host keeps the colour it has everywhere else.
	chipPiece := func(c hostChip, maxW int) piece {
		color := st.host(c.host)
		if c.host == project.LocalHost {
			color = st.local
		}
		pre := ""
		if c.dim {
			pre = st.dim
		}
		host := probekit.TruncateCells(c.host, min(hostChipCells, maxW))
		d, p := pre+color+host+st.reset, host
		if room := maxW - visibleWidth(host) - 1; c.drift != "" && room > 1 {
			drift := probekit.TruncateCells(c.drift, room)
			d += " " + pre + st.drift + drift + st.reset
			p += " " + drift
		}
		return piece{d, p}
	}
	const sep, foldTail = "  ", "+99"
	sepW := visibleWidth(sep)
	var d, p []string
	used := 0
	for i, c := range v.chips {
		rest := len(v.chips) - i - 1
		tail := 0
		if rest > 0 {
			tail = sepW + visibleWidth(foldTail)
		}
		maxW := projectStripBudget - tail
		if len(p) > 0 {
			maxW = projectStripBudget
		}
		cp := chipPiece(c, maxW)
		w := visibleWidth(cp.plain)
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
