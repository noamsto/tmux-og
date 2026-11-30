package project

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// localScanFormat is pipe-delimited with exactly one free-form field, last: @bridge_session is the
// raw remote session name and may hold `|`, which SplitN keeps. A row starts with session_id's `$`.
const localScanFormat = "#{session_id}|#{window_id}|#{pane_id}|#{@bridge_placed}|#{@bridge_pane}|#{@bridge_sock}|#{@bridge_host}|#{@bridge_session}"

// localDirFormat carries @bridge_dir, a second free-form field (a remote path), on its own row
// keyed by pane id. A row starts with pane_id's `%`.
const localDirFormat = "#{pane_id}|#{@bridge_dir}"

const localScanFields = 8

// ScanRow is one local pane with its bridge stamps. Host is empty for a pane that is not a mirror.
type ScanRow struct {
	SessionID, WindowID, PaneID string
	Host, Session, Pane, Sock   string
	Dir                         string
	Placed                      bool
}

// ParseScan parses the localScanFormat rows then the localDirFormat rows ScanLocal prints, merging
// each dir into its pane's row and skipping malformed rows.
func ParseScan(out string) []ScanRow {
	var rows []ScanRow
	dirs := map[string]string{}
	for line := range strings.Lines(out) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "%") {
			if pane, dir, ok := strings.Cut(line, "|"); ok {
				dirs[pane] = dir
			}
			continue
		}
		f := strings.SplitN(line, "|", localScanFields)
		if len(f) != localScanFields || !strings.HasPrefix(f[0], "$") {
			continue
		}
		rows = append(rows, ScanRow{
			SessionID: f[0],
			WindowID:  f[1],
			PaneID:    f[2],
			Placed:    f[3] == "1",
			Pane:      f[4],
			Sock:      f[5],
			Host:      f[6],
			Session:   f[7],
		})
	}
	for i := range rows {
		rows[i].Dir = dirs[rows[i].PaneID]
	}
	return rows
}

// ScanLocal lists every local pane's bridge stamps across all sessions, in one tmux call.
func ScanLocal(ctx context.Context, r Runner) ([]ScanRow, error) {
	stdout, stderr, err := r.Run(ctx, []string{"tmux", "list-panes", "-a", "-F", localScanFormat, ";", "list-panes", "-a", "-F", localDirFormat})
	if err != nil {
		return nil, fmt.Errorf("list local panes: %w: %s", err, strings.TrimSpace(stderr))
	}
	return ParseScan(stdout), nil
}

func isMirrorOf(r ScanRow, host, sess string) bool {
	return r.Host != "" && r.Host == host && r.Session == sess
}

// MirrorsOf returns the mirror panes of sess on host, in any local session.
func MirrorsOf(rows []ScanRow, host, sess string) []ScanRow {
	var out []ScanRow
	for _, r := range rows {
		if isMirrorOf(r, host, sess) {
			out = append(out, r)
		}
	}
	return out
}

// PaneMirror returns the mirror of one of remotePanes (remote pane ids) in sess on host.
func PaneMirror(rows []ScanRow, host, sess string, remotePanes ...string) (ScanRow, bool) {
	for _, r := range rows {
		if isMirrorOf(r, host, sess) && slices.Contains(remotePanes, r.Pane) {
			return r, true
		}
	}
	return ScanRow{}, false
}

// DirMirror returns the mirror of the worktree dir in sess on host.
func DirMirror(rows []ScanRow, host, sess, dir string) (ScanRow, bool) {
	for _, r := range rows {
		if isMirrorOf(r, host, sess) && r.Dir == dir {
			return r, true
		}
	}
	return ScanRow{}, false
}

// HostMirrorsIn returns the placed mirrors of host in the session sessionID.
func HostMirrorsIn(rows []ScanRow, sessionID, host string) []ScanRow {
	var out []ScanRow
	for _, r := range rows {
		if r.Placed && r.SessionID == sessionID && r.Host != "" && r.Host == host {
			out = append(out, r)
		}
	}
	return out
}
