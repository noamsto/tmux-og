package project

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// RefreshOptions selects what Refresh probes and how loudly.
type RefreshOptions struct {
	Tick bool   // the periodic hook: known hosts only, no heads call, never prints
	Host string // probe only this host; "" probes the set Tick or a manual refresh implies
	Now  func() time.Time
}

// Refresh probes hosts and rewrites their snapshot cache files. It returns the exit code.
func Refresh(ctx context.Context, stdout, stderr io.Writer, c Config, r Runner, opt RefreshOptions) int {
	_ = stdout // refresh reports through the cache; the parameter keeps Status's shape
	if opt.Host != "" && !validHostAlias(opt.Host) {
		if !opt.Tick {
			_, _ = fmt.Fprintf(stderr, "og project: %s %q\n", ErrInvalidHost, clean(opt.Host))
		}
		return 1
	}
	now := time.Now
	if opt.Now != nil {
		now = opt.Now
	}
	stamp := now()

	var bridged bool
	if len(c.Projects) == 0 {
		var hubs []string
		hubs, bridged = serverState(ctx, r)
		if len(hubs) == 0 {
			if opt.Tick && opt.Host == "" && bridged {
				hp, raw := probeHostRaw(ctx, r, LocalHost, nil)
				if hp.Err == nil {
					publishShipped(ctx, r, raw, stamp)
				}
			}
			return 0
		}
	} else if opt.Tick && opt.Host == "" {
		bridged = controlClientAttached(ctx, r)
	}

	hosts := refreshHosts(c, opt)
	shipped := map[string]HostProbe{}
	for _, h := range hosts {
		if h == LocalHost {
			continue
		}
		if hp, ok := ReadShipped(h, stamp); ok {
			shipped[h] = hp
		}
	}
	remotes := slices.DeleteFunc(slices.Clone(hosts), func(h string) bool {
		if h == LocalHost {
			return true
		}
		_, ok := shipped[h]
		return ok
	})
	var offline []string
	if len(remotes) > 0 {
		if peers := TailscalePeers(ctx, c.Tailscale, r); len(peers) > 0 {
			offline, _ = MatchPeers(peers, remotes, func(a string) string { return SSHHostname(ctx, r, a) })
		}
	}
	code := 0
	for _, h := range offline {
		prev, had := ReadCache(h)
		if had {
			prev.Offline = true
			WriteCache(h, prev)
		}
		if opt.Tick {
			continue
		}
		code = 1
		_, _ = fmt.Fprintf(stderr, "og project: %s: offline (Tailscale), not probed\n", clean(h))
		if !had {
			continue
		}
		if got, ok := ReadCache(h); !ok || !got.Offline {
			_, _ = fmt.Fprintf(stderr, "og project: %s: cache not written\n", clean(h))
		}
	}
	hosts = slices.DeleteFunc(hosts, func(h string) bool { return slices.Contains(offline, h) })

	probes := make([]HostProbe, len(hosts))
	var localProbe HostProbe
	var localRaw string
	var wg sync.WaitGroup
	for i, h := range hosts {
		wg.Go(func() {
			if h == LocalHost {
				hp, raw := probeHostRaw(ctx, r, h, c.PathsFor(h))
				probes[i] = hp
				localProbe = hp
				localRaw = raw
				return
			}
			if hp, ok := shipped[h]; ok {
				probes[i] = hp
				return
			}
			probes[i] = ProbeHost(ctx, r, h, c.PathsFor(h))
		})
	}
	wg.Wait()
	if opt.Tick && opt.Host == "" && bridged && localProbe.Err == nil {
		publishShipped(ctx, r, localRaw, stamp)
	}

	merged := probes
	if opt.Host == "" {
		_, merged = hostStates(probes, nil)
	}
	projects, errs := Merge(c, merged)
	if !opt.Tick {
		for _, err := range errs {
			_, _ = fmt.Fprintf(stderr, "og project: %s\n", clean(err.Error()))
		}
		applyHeads(ctx, r, projects)
	}

	rows := map[string][]Snapshot{}
	for _, p := range projects {
		for _, s := range p.Hosts {
			rows[s.Host] = append(rows[s.Host], s)
		}
	}
	for _, p := range probes {
		var hc HostCache
		if p.Err != nil {
			prev, _ := ReadCache(p.Host)
			prev.Offline = false
			hc = MarkUnreachable(p.Host, prev, probeState(p), stamp)
		} else {
			ms := stamp.UnixMilli()
			hc = HostCache{Host: p.Host, SavedAt: ms, CheckedAt: ms, State: CacheOK, Snapshots: rows[p.Host]}
		}
		WriteCache(p.Host, hc)
		if opt.Tick {
			continue
		}
		if p.Err != nil {
			code = 1
			_, _ = fmt.Fprintf(stderr, "og project: %s: %s\n", clean(p.Host), clean(probeState(p)))
		}
		// WriteCache drops a write silently; a stale file would pass a SavedAt check but not CheckedAt.
		if got, ok := ReadCache(p.Host); !ok || got.CheckedAt != hc.CheckedAt {
			code = 1
			_, _ = fmt.Fprintf(stderr, "og project: %s: cache not written\n", clean(p.Host))
		}
	}
	return code
}

// refreshHosts is the ordered, deduped set of hosts to probe. A tick limits itself to hosts of known
// projects; a manual refresh probes every configured host and is what seeds discovery.
func refreshHosts(c Config, opt RefreshOptions) []string {
	if opt.Host != "" {
		return []string{opt.Host}
	}
	hosts := []string{LocalHost}
	add := func(h string) {
		if validHostAlias(h) && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	if !opt.Tick {
		for _, h := range c.RemoteHosts() {
			add(h)
		}
		return hosts
	}
	declared := map[string]bool{}
	for _, d := range c.Projects {
		for h := range d.Hosts {
			declared[h] = true
		}
	}
	for _, h := range slices.Sorted(maps.Keys(declared)) {
		add(h)
	}
	configured := c.RemoteHosts()
	for _, hc := range ReadAllCaches() {
		if slices.Contains(configured, hc.Host) && slices.ContainsFunc(hc.Snapshots, func(s Snapshot) bool { return s.Err == nil }) {
			add(hc.Host)
		}
	}
	return hosts
}

// serverState lists the project keys of tmux project hubs and whether any control-mode client is
// attached. No server or any failure returns nil, false; invalid hub keys are ignored.
func serverState(ctx context.Context, r Runner) ([]string, bool) {
	out, _, err := r.Run(ctx, []string{
		"tmux", "list-sessions", "-F", "#{session_id}|#{@og_project}",
		";", "list-clients", "-F", "C|#{client_control_mode}",
	})
	if err != nil {
		return nil, false
	}
	var keys []string
	bridged := false
	for line := range strings.Lines(out) {
		trimmed := strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(trimmed, "C|") {
			if trimmed == "C|1" {
				bridged = true
			}
			continue
		}
		_, v, _ := strings.Cut(trimmed, "|")
		if key, ok := NormalizeKey(v); ok && key == v {
			keys = append(keys, v)
		}
	}
	return keys, bridged
}

func controlClientAttached(ctx context.Context, r Runner) bool {
	out, _, err := r.Run(ctx, []string{"tmux", "list-clients", "-F", "C|#{client_control_mode}"})
	if err != nil {
		return false
	}
	for line := range strings.Lines(out) {
		if strings.TrimRight(line, "\r\n") == "C|1" {
			return true
		}
	}
	return false
}

func publishShipped(ctx context.Context, r Runner, raw string, now time.Time) {
	wire, ok := EncodeShipped(raw, now)
	if !ok {
		_, _, _ = r.Run(ctx, []string{"tmux", "set-option", "-gu", ShippedOption})
		return
	}
	_, _, _ = r.Run(ctx, []string{"tmux", "set-option", "-g", ShippedOption, wire})
}
