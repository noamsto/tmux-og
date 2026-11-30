package project

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Hub is the local tmux session that holds a project's mirror windows.
type Hub struct {
	ID   string // tmux session id, `$N`
	Name string
}

func isSessionID(s string) bool {
	return len(s) > 1 && s[0] == '$' && allBytes(s[1:], isDigit)
}

// FindHub returns the local session whose session-scoped @og_project equals key.
func FindHub(ctx context.Context, r Runner, key string) (Hub, bool, error) {
	h, ok, _, err := findHub(ctx, r, key)
	return h, ok, err
}

// findHub also returns every session name seen, for Slug's collision check.
func findHub(ctx context.Context, r Runner, key string) (Hub, bool, []string, error) {
	stdout, stderr, err := r.Run(ctx, []string{"tmux", "list-sessions", "-F", "#{session_id}|#{session_name}"})
	if err != nil {
		if strings.Contains(stderr, "no server running") || strings.Contains(stderr, "error connecting to") {
			return Hub{}, false, nil, nil
		}
		return Hub{}, false, nil, fmt.Errorf("list local sessions: %w: %s", err, strings.TrimSpace(stderr))
	}
	var names []string
	var found Hub
	var ok bool
	for line := range strings.SplitSeq(stdout, "\n") {
		id, name, cut := strings.Cut(line, "|")
		if !cut || !isSessionID(id) {
			continue
		}
		names = append(names, name)
		if ok {
			continue
		}
		stamp, stderr, err := r.Run(ctx, []string{"tmux", "show-options", "-qv", "-t", id, "@og_project"})
		if err != nil {
			return Hub{}, false, nil, fmt.Errorf("read @og_project of %s: %w: %s", id, err, strings.TrimSpace(stderr))
		}
		if strings.TrimSpace(stamp) == key {
			found, ok = Hub{ID: id, Name: name}, true
		}
	}
	return found, ok, names, nil
}

// EnsureHub returns the hub of key, creating it in startDir when absent. The caller holds the
// project lock, which covers the instant between new-session and the stamp.
func EnsureHub(ctx context.Context, r Runner, key, startDir string) (Hub, error) {
	h, ok, names, err := findHub(ctx, r, key)
	if err != nil || ok {
		return h, err
	}
	name := Slug(key, func(n string) bool { return slices.Contains(names, n) })
	stdout, stderr, err := r.Run(ctx, []string{"tmux", "new-session", "-d", "-P", "-F", "#{session_id}", "-s", name, "-c", startDir})
	if err != nil {
		return Hub{}, fmt.Errorf("create hub %s: %w: %s", name, err, strings.TrimSpace(stderr))
	}
	id := strings.TrimSpace(stdout)
	if !isSessionID(id) {
		return Hub{}, fmt.Errorf("create hub %s: unexpected session id %q", name, id)
	}
	if _, stderr, err := r.Run(ctx, []string{"tmux", "set-option", "-t", id, "@og_project", key}); err != nil {
		_, _, _ = r.Run(ctx, []string{"tmux", "kill-session", "-t", id})
		return Hub{}, fmt.Errorf("stamp hub %s: %w: %s", name, err, strings.TrimSpace(stderr))
	}
	return Hub{ID: id, Name: name}, nil
}

// HubName reads the hub's current session name, which a user may have renamed.
func HubName(ctx context.Context, r Runner, id string) (string, error) {
	stdout, stderr, err := r.Run(ctx, []string{"tmux", "display-message", "-p", "-t", id, "#{session_name}"})
	if err != nil {
		return "", fmt.Errorf("read name of %s: %w: %s", id, err, strings.TrimSpace(stderr))
	}
	return strings.TrimSpace(stdout), nil
}
