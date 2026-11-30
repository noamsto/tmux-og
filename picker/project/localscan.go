package project

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// localScanFormat is pipe-delimited. @bridge_dir comes last: a path is the only free-form field
// besides the sock, and SplitN keeps any `|` inside it.
const localScanFormat = "#{session_id}|#{window_id}|#{pane_id}|#{@bridge_host}|#{@bridge_session}|#{@bridge_placed}|#{@bridge_pane}|#{@bridge_sock}|#{@bridge_dir}"

const localScanFields = 9

// ScanRow is one local pane with its bridge stamps. Host is empty for a pane that is not a mirror.
type ScanRow struct {
	SessionID, WindowID, PaneID string
	Host, Session, Pane, Sock   string
	Dir                         string
	Placed                      bool
}

// ParseScan parses localScanFormat output, skipping malformed rows.
func ParseScan(out string) []ScanRow {
	var rows []ScanRow
	for line := range strings.Lines(out) {
		f := strings.SplitN(strings.TrimSuffix(line, "\n"), "|", localScanFields)
		if len(f) != localScanFields {
			continue
		}
		rows = append(rows, ScanRow{
			SessionID: f[0],
			WindowID:  f[1],
			PaneID:    f[2],
			Host:      f[3],
			Session:   f[4],
			Placed:    f[5] == "1",
			Pane:      f[6],
			Sock:      f[7],
			Dir:       f[8],
		})
	}
	return rows
}

// ScanLocal lists every local pane's bridge stamps across all sessions.
func ScanLocal(ctx context.Context, r Runner) ([]ScanRow, error) {
	stdout, stderr, err := r.Run(ctx, []string{"tmux", "list-panes", "-a", "-F", localScanFormat})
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
