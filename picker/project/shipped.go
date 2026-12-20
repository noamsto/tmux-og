package project

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/tmux-og/picker/ownerdir"
	"github.com/noamsto/tmux-og/picker/probekit"
)

const (
	ShippedOption              = "@og_project_snap"
	ShippedMaxWireLen          = 12288
	ShippedMaxRawBytes         = 512 * 1024
	ShippedRemoteTickMaxAge    = 180 * time.Second
	ShippedRemoteTickMaxFuture = 30 * time.Second
	ShippedRefreshFloor        = 50 * time.Second
	ShippedLocalMaxAge         = 180 * time.Second
	ShippedLocalMaxFuture      = 2 * time.Second
)

type shippedFile struct {
	Host       string          `json:"host"`
	ReceivedAt int64           `json:"received_at"`
	Identity   string          `json:"identity"`
	Skipped    int             `json:"skipped,omitempty"`
	Snapshots  []cacheSnapshot `json:"snapshots"`
}

// EncodeShipped compresses rawProbeOut into a v1 wire string bounded by ShippedMaxWireLen.
// Oversized output is trimmed at newline boundaries while keeping the I| header; if the header
// itself is absent or cannot fit, EncodeShipped returns ("", false).
func EncodeShipped(rawProbeOut string, now time.Time) (string, bool) {
	if _, ok := parseProbeIdentified(LocalHost, rawProbeOut); !ok {
		return "", false
	}
	prefix := fmt.Sprintf("v1 %d ", now.Unix())
	maxB64 := ShippedMaxWireLen - len(prefix)
	if maxB64 <= 0 {
		return "", false
	}
	if b64, ok := encodeShippedPayload(rawProbeOut); ok && len(b64) <= maxB64 {
		return prefix + b64, true
	}

	ends := lineEndOffsets(rawProbeOut)
	if len(ends) == 0 {
		return "", false
	}
	lo, hi := 1, len(ends)
	bestEnd := 0
	bestB64 := ""
	for lo <= hi {
		mid := (lo + hi) / 2
		end := ends[mid-1]
		if b64, ok := encodeShippedPayload(rawProbeOut[:end]); ok && len(b64) <= maxB64 {
			bestEnd = end
			bestB64 = b64
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if bestB64 == "" {
		return "", false
	}
	if _, ok := parseProbeIdentified(LocalHost, rawProbeOut[:bestEnd]); !ok {
		return "", false
	}
	return prefix + bestB64, true
}

func encodeShippedPayload(raw string) (string, bool) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write([]byte(raw)); err != nil {
		return "", false
	}
	if err := gz.Close(); err != nil {
		return "", false
	}
	return base64.RawStdEncoding.EncodeToString(buf.Bytes()), true
}

func lineEndOffsets(s string) []int {
	ends := make([]int, 0)
	for i := range len(s) {
		if s[i] == '\n' {
			ends = append(ends, i)
		}
	}
	if len(s) > 0 && s[len(s)-1] != '\n' {
		ends = append(ends, len(s))
	}
	return ends
}

// DecodeShipped validates and parses a v1 shipped wire string from host, returning the parsed
// HostProbe (with Drift.Stale forced true), the raw base64 payload, and whether decoding succeeded.
func DecodeShipped(host, wire string, now time.Time, skew int64) (HostProbe, string, bool) {
	if !validHostAlias(host) || wire == "" || wire == "!oversized" || len(wire) > ShippedMaxWireLen {
		return HostProbe{}, "", false
	}
	parts := strings.Split(wire, " ")
	if len(parts) != 3 || parts[0] != "v1" || parts[1] == "" || !allBytes(parts[1], isDigit) || parts[2] == "" {
		return HostProbe{}, "", false
	}
	tick, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return HostProbe{}, "", false
	}
	if skew > 0 && tick > math.MaxInt64-skew {
		return HostProbe{}, "", false
	}
	age := now.Unix() - (tick + skew)
	if age > int64(ShippedRemoteTickMaxAge/time.Second) || age < -int64(ShippedRemoteTickMaxFuture/time.Second) {
		return HostProbe{}, "", false
	}
	compressed, err := base64.RawStdEncoding.Strict().DecodeString(parts[2])
	if err != nil {
		return HostProbe{}, "", false
	}
	gz, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return HostProbe{}, "", false
	}
	raw, rerr := io.ReadAll(io.LimitReader(gz, ShippedMaxRawBytes+1))
	cerr := gz.Close()
	if rerr != nil || cerr != nil || len(raw) == 0 || len(raw) > ShippedMaxRawBytes {
		return HostProbe{}, "", false
	}
	hp, identified := parseProbeIdentified(host, string(raw))
	if !identified {
		return HostProbe{}, "", false
	}
	return hp, parts[2], true
}

// ShippedDir is $XDG_CACHE_HOME/tmux-og/projects/shipped, or "" when no absolute base resolves.
func ShippedDir() string {
	base := CacheDir()
	if base == "" {
		return ""
	}
	return filepath.Join(base, "shipped")
}

// WriteShipped persists a decoded HostProbe for host under ShippedDir().
func WriteShipped(host string, hp HostProbe, receivedAt time.Time) {
	dir := ShippedDir()
	if !validHostAlias(host) || dir == "" {
		return
	}
	probekit.WriteOwnerOnlyJSON(dir, cacheName(host), toShippedFile(host, hp, receivedAt))
}

// ReadShipped loads host's shipped snapshot if present, fresh, owner-only, and structurally valid.
// Invalid or tampered payloads fail closed (return false) so callers fall back to probing.
func ReadShipped(host string, now time.Time) (HostProbe, bool) {
	dir := ShippedDir()
	if !validHostAlias(host) || dir == "" {
		return HostProbe{}, false
	}
	var f shippedFile
	if !probekit.ReadOwnerOnlyJSON(dir, cacheName(host), &f) {
		return HostProbe{}, false
	}
	if f.Host != host || f.Skipped < 0 {
		return HostProbe{}, false
	}
	age := now.UnixMilli() - f.ReceivedAt
	if age > ShippedLocalMaxAge.Milliseconds() || age < -ShippedLocalMaxFuture.Milliseconds() {
		return HostProbe{}, false
	}
	if f.Identity != "" && (len(f.Identity) > maxIdentityLen || !allBytes(f.Identity, isPrintable)) {
		return HostProbe{}, false
	}
	if len(f.Snapshots) > maxRepos {
		return HostProbe{}, false
	}
	var snaps []Snapshot
	if len(f.Snapshots) > 0 {
		snaps = make([]Snapshot, 0, len(f.Snapshots))
	}
	totalWindows := 0
	for _, cs := range f.Snapshots {
		s, winCount, ok := validateShippedSnapshot(host, cs, maxWindows-totalWindows)
		if !ok {
			return HostProbe{}, false
		}
		totalWindows += winCount
		snaps = append(snaps, s)
	}
	return HostProbe{
		Host:      host,
		Identity:  f.Identity,
		Snapshots: snaps,
		Skipped:   f.Skipped,
	}, true
}

// ClearShipped removes host's shipped snapshot file when ShippedDir() is owner-only.
func ClearShipped(host string) {
	dir := ShippedDir()
	if !validHostAlias(host) || dir == "" || !ownerdir.OwnerOnly(dir) {
		return
	}
	err := os.Remove(filepath.Join(dir, cacheName(host)))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
}

func toShippedFile(host string, hp HostProbe, receivedAt time.Time) shippedFile {
	clean := probekit.SanitizeStatusText
	f := shippedFile{
		Host:       host,
		ReceivedAt: receivedAt.UnixMilli(),
		Identity:   probekit.SanitizeText(hp.Identity, maxIdentityLen),
		Skipped:    hp.Skipped,
		Snapshots:  make([]cacheSnapshot, 0, len(hp.Snapshots)),
	}
	for _, s := range hp.Snapshots {
		cs := cacheSnapshot{
			Host:          clean(s.Host),
			Key:           clean(s.Key),
			RepoPath:      clean(s.RepoPath),
			DefaultBranch: clean(s.DefaultBranch),
			Worktrees:     make([]cacheWorktree, 0, len(s.Worktrees)),
			Drift: cacheDrift{
				Known:      s.Drift.Known,
				Ahead:      s.Drift.Ahead,
				Behind:     s.Drift.Behind,
				Tracked:    clean(s.Drift.Tracked),
				RemoteHead: clean(s.Drift.RemoteHead),
				Stale:      true,
			},
		}
		if s.Err != nil {
			cs.ErrText = clean(s.Err.Error())
		}
		for _, w := range s.Worktrees {
			cs.Worktrees = append(cs.Worktrees, cacheWorktree{
				Path:    clean(w.Path),
				Branch:  clean(w.Branch),
				Head:    clean(w.Head),
				Windows: slices.Clone(w.Windows),
			})
		}
		f.Snapshots = append(f.Snapshots, cs)
	}
	return f
}

func validateShippedSnapshot(host string, cs cacheSnapshot, remainingWindows int) (Snapshot, int, bool) {
	if cs.Host != host || cs.ErrText != "" {
		return Snapshot{}, 0, false
	}
	key, ok := NormalizeKey(cs.Key)
	if !ok || key != cs.Key {
		return Snapshot{}, 0, false
	}
	if !SafePath(cs.RepoPath) || (cs.DefaultBranch != "" && !SafeBranch(cs.DefaultBranch)) {
		return Snapshot{}, 0, false
	}
	if cs.Drift.Ahead < 0 || cs.Drift.Behind < 0 {
		return Snapshot{}, 0, false
	}
	if (cs.Drift.Tracked != "" && !isSHA(cs.Drift.Tracked)) || (cs.Drift.RemoteHead != "" && !isSHA(cs.Drift.RemoteHead)) {
		return Snapshot{}, 0, false
	}
	if len(cs.Worktrees) > maxWorktreesPerRepo {
		return Snapshot{}, 0, false
	}
	var wts []Worktree
	if len(cs.Worktrees) > 0 {
		wts = make([]Worktree, 0, len(cs.Worktrees))
	}
	winCount := 0
	for _, cw := range cs.Worktrees {
		if !SafePath(cw.Path) || (cw.Branch != "" && !SafeBranch(cw.Branch)) || !isSHA(cw.Head) {
			return Snapshot{}, 0, false
		}
		if len(cw.Windows) > remainingWindows-winCount {
			return Snapshot{}, 0, false
		}
		var wins []Window
		if len(cw.Windows) > 0 {
			wins = make([]Window, 0, len(cw.Windows))
			for _, win := range cw.Windows {
				if !isWindowID(win.WindowID) || win.Session == "" {
					return Snapshot{}, 0, false
				}
				wins = append(wins, win)
			}
			winCount += len(wins)
		}
		wts = append(wts, Worktree{
			Path:    cw.Path,
			Branch:  cw.Branch,
			Head:    cw.Head,
			Windows: wins,
		})
	}
	return Snapshot{
		Host:          cs.Host,
		Key:           cs.Key,
		RepoPath:      cs.RepoPath,
		DefaultBranch: cs.DefaultBranch,
		Worktrees:     wts,
		Drift: Drift{
			Known:      cs.Drift.Known,
			Ahead:      cs.Drift.Ahead,
			Behind:     cs.Drift.Behind,
			Tracked:    cs.Drift.Tracked,
			RemoteHead: cs.Drift.RemoteHead,
			Stale:      true,
		},
	}, winCount, true
}
