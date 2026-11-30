package project

import (
	"errors"
	"fmt"
	"strings"
)

// Route is where a branch's worktree lives and the window already showing it outside the leaf.
type Route struct {
	Host, Path string
	Native     *Window // first window outside the leaf session; nil when none
}

var (
	ErrAmbiguous = errors.New("ambiguous branch")
	ErrNoBranch  = errors.New("no such branch")
)

// ResolveHost picks the host holding branch: the only one, else currentHost when it is among them.
func ResolveHost(snaps []Snapshot, branch, currentHost, leaf string, unreachable []string) (Route, error) {
	var hosts []string
	found := map[string]Route{}
	for _, s := range snaps {
		if s.Err != nil {
			continue
		}
		for _, w := range s.Worktrees {
			if w.Branch != branch {
				continue
			}
			r := Route{Host: s.Host, Path: w.Path}
			for i := range w.Windows {
				if w.Windows[i].Session != leaf {
					r.Native = &w.Windows[i]
					break
				}
			}
			hosts = append(hosts, s.Host)
			found[s.Host] = r
			break
		}
	}
	switch {
	case len(hosts) == 0:
		note := ""
		if len(unreachable) > 0 {
			note = " (unreachable: " + strings.Join(unreachable, ", ") + ")"
		}
		return Route{}, fmt.Errorf("%w: no worktree of %s on any reachable host%s", ErrNoBranch, branch, note)
	case len(hosts) == 1:
		return found[hosts[0]], nil
	}
	if r, ok := found[currentHost]; ok {
		return r, nil
	}
	return Route{}, fmt.Errorf("%w: %s is checked out on %s — pass --host", ErrAmbiguous, branch, joinNames(hosts))
}
