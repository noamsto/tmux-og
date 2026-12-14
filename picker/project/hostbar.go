package project

import (
	"context"
	"fmt"
	"io"
	"strings"
)

const (
	// hostBarOpt is the hub option the status line's #{E:@og_hostbar} expands.
	hostBarOpt = "@og_hostbar"
	// hubListFormat is one row per session; a session without @og_project is no hub.
	hubListFormat = "#{session_id}|#{@og_project}|#{@og_view_hosts}|#{@og_active_host}"
)

// barChip is one host's chip.
type barChip struct {
	host        string
	hidden      bool
	unreachable bool
	active      bool
}

// HostBar renders the chip string stamped into @og_hostbar. Every host name has
// passed validHostAlias, which keeps '#', ',' and '}' out, so the value is safe
// for #{E:} to expand. A hub with one host has nothing to switch between and
// gets no bar. The chip key is ChipKey(i), never the host name: user range
// names are cut at 15 bytes.
func HostBar(hosts []string, marked map[string]bool, active string, unreachable func(string) bool) string {
	if len(hosts) < 2 {
		return ""
	}
	var b strings.Builder
	for i, h := range hosts {
		if !validHostAlias(h) {
			continue
		}
		c := barChip{
			host:        h,
			hidden:      h != LocalHost && !marked[h],
			unreachable: h != LocalHost && unreachable(h),
			active:      h == active,
		}
		b.WriteString(c.render(i))
	}
	if b.Len() == 0 {
		return ""
	}
	b.WriteString("#[default] ")
	return b.String()
}

func (c barChip) render(i int) string {
	fg, label := "#{@thm_subtext_0}", " "+c.host+" "
	switch {
	case c.unreachable:
		fg = "#{@thm_red}"
	case c.hidden:
		fg = "#{@og_c_dim}"
	case c.active:
		fg = "#{@thm_mauve}"
	}
	weight := "nobold"
	if c.active {
		weight, label = "bold", " ["+c.host+"] "
	}
	return "#[range=user|" + ChipKey(i) + "]#[fg=" + fg + "," + weight + "]" + label + "#[norange]"
}

// hostUnreachable reads the snapshot cache: only a host the cache says did not
// answer is unreachable, a host with no cache file yet is not.
func hostUnreachable(host string) bool {
	hc, ok := ReadCache(host)
	return ok && (hc.Offline || hc.State != CacheOK)
}

// stampBar writes the hub's chip string from the state the operation left.
func (s *viewState) stampBar() error {
	return s.setOption(hostBarOpt, HostBar(s.hosts, s.marked, s.active, hostUnreachable))
}

// StampBars stamps @og_hostbar on every project hub from the live view options
// and the snapshot cache: the snapshot tick and a config reload call it, so a
// changed host list or reachability shows without a view operation.
func StampBars(ctx context.Context, r ScriptRunner, cfg Config) error {
	stdout, stderr, err := r.Run(ctx, []string{"tmux", "list-sessions", "-F", hubListFormat})
	if err != nil {
		if strings.Contains(stderr, "no server") || strings.Contains(stderr, "no sessions") {
			return nil
		}
		return runErr(stderr, err)
	}
	type hub struct{ id, marked, active string }
	var hubs []hub
	for line := range strings.Lines(stdout) {
		f := strings.SplitN(strings.TrimRight(line, "\r\n"), "|", 4)
		if len(f) < 4 || f[1] == "" || !isSessionID(f[0]) {
			continue
		}
		hubs = append(hubs, hub{f[0], f[2], f[3]})
	}
	if len(hubs) == 0 {
		return nil
	}
	st := &viewState{ctx: ctx, r: r}
	rows, err := st.listRows()
	if err != nil {
		return err
	}
	hosts := HostOrder(cfg.RemoteHosts(), rows)
	for _, h := range hubs {
		st.hub = h.id
		st.hosts = hosts
		st.marked = markedSet(h.marked, hosts)
		st.active = h.active
		if err := st.stampBar(); err != nil {
			return err
		}
	}
	return nil
}

// barVerb is `og project view bar`.
func barVerb(ctx context.Context, stderr io.Writer, r ScriptRunner) int {
	cfg, err := LoadConfig()
	if err != nil {
		return viewFail(stderr, err)
	}
	if err := StampBars(ctx, r, cfg); err != nil {
		return viewFail(stderr, fmt.Errorf("host bar: %w", err))
	}
	return 0
}
