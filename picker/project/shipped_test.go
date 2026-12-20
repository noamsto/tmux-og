package project

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/tmux-og/picker/probekit"
)

func gzipB64(t *testing.T, raw []byte) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return base64.RawStdEncoding.EncodeToString(buf.Bytes())
}

func TestShippedEncodeDecodeRoundTrip(t *testing.T) {
	now := time.Unix(1_700_000_100, 0)
	raw := readFixture(t, "probe-wellformed.txt")

	wire, ok := EncodeShipped(raw, now)
	if !ok {
		t.Fatal("EncodeShipped: not ok")
	}
	if len(wire) > ShippedMaxWireLen {
		t.Fatalf("len(wire) = %d > %d", len(wire), ShippedMaxWireLen)
	}

	got, payload, ok := DecodeShipped("lab", wire, now.Add(10*time.Second), 0)
	if !ok {
		t.Fatal("DecodeShipped: not ok")
	}
	if payload == "" || !strings.HasSuffix(wire, " "+payload) {
		t.Errorf("payload = %q, wire = %q", payload, wire)
	}

	want := ParseProbe("lab", raw)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round-trip mismatch:\n got %+v\nwant %+v", got, want)
	}
	for i, s := range got.Snapshots {
		if !s.Drift.Stale {
			t.Errorf("snapshot[%d].Drift.Stale = false, want true", i)
		}
	}
}

func TestShippedRejectsOversizedWithoutTruncation(t *testing.T) {
	now := time.Unix(1_700_000_100, 0)

	t.Run("wire exceeds ShippedMaxWireLen", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("I|0123456789abcdef|noams\n")
		for i := range 180 {
			h1 := sha256.Sum256(fmt.Appendf(nil, "wt-%d", i))
			h2 := sha256.Sum256(fmt.Appendf(nil, "dr-%d", i))
			seg := fmt.Sprintf("r%03d-%x", i, h1[:8])
			fmt.Fprintf(&b, "R|/srv/work/%s/.git|main|https://github.com/org-%x/%s\n", seg, h2[:6], seg)
			fmt.Fprintf(&b, "W|/srv/work/%s/.git|%x|/srv/work/%s|main\n", seg, h1[:20], seg)
			fmt.Fprintf(&b, "D|/srv/work/%s/.git|%d|%d|%x\n", seg, i%5, i%7, h2[:20])
		}
		raw := b.String()
		if len(raw) > ShippedMaxRawBytes {
			t.Fatalf("test setup: len(raw) = %d > %d", len(raw), ShippedMaxRawBytes)
		}
		fullB64 := gzipB64(t, []byte(raw))
		if len(fmt.Sprintf("v1 %d %s", now.Unix(), fullB64)) <= ShippedMaxWireLen {
			t.Fatalf("test setup: full wire fits in %d bytes; make fixture larger", ShippedMaxWireLen)
		}

		if wire, ok := EncodeShipped(raw, now); ok || wire != "" {
			t.Errorf("EncodeShipped = (%q, %v), want (\"\", false) when wire exceeds %d", wire, ok, ShippedMaxWireLen)
		}
	})

	t.Run("raw exceeds ShippedMaxRawBytes even when compressible", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("I|0123456789abcdef|noams\n")
		line := "R|/srv/work/alpha/.git|main|https://github.com/org/alpha\n"
		for b.Len() <= ShippedMaxRawBytes {
			b.WriteString(line)
		}
		raw := b.String()
		fullB64 := gzipB64(t, []byte(raw))
		if len(fmt.Sprintf("v1 %d %s", now.Unix(), fullB64)) > ShippedMaxWireLen {
			t.Fatalf("test setup: compressed wire exceeds %d; want compressible payload", ShippedMaxWireLen)
		}

		if wire, ok := EncodeShipped(raw, now); ok || wire != "" {
			t.Errorf("EncodeShipped = (%q, %v), want (\"\", false) when raw exceeds %d", wire, ok, ShippedMaxRawBytes)
		}
	})
}

func TestShippedHeaderTooLargeOrMissing(t *testing.T) {
	now := time.Unix(1_700_000_100, 0)

	// No I| header at all.
	if wire, ok := EncodeShipped("R|/srv/a/.git|main|https://github.com/o/a\n", now); ok || wire != "" {
		t.Errorf("EncodeShipped without I| = (%q, %v), want (\"\", false)", wire, ok)
	}

	// I| header alone exceeds limits (exceeds maxLineLen / ShippedMaxWireLen).
	hugeID := "I|" + strings.Repeat("a", ShippedMaxWireLen+100) + "|user\n"
	if wire, ok := EncodeShipped(hugeID, now); ok || wire != "" {
		t.Errorf("EncodeShipped with huge I| = (%q, %v), want (\"\", false)", wire, ok)
	}
}

func TestShippedDecodeRejectsMalformedAndHostile(t *testing.T) {
	now := time.Unix(1_700_000_100, 0)
	validB64 := gzipB64(t, []byte("I|id|u\n"))
	noIB64 := gzipB64(t, []byte("R|/srv/a/.git|main|https://github.com/o/a\n"))

	// Make non-canonical base64 by setting an unused trailing bit on a valid 1-byte/2-byte remainder,
	// or padding with '='.
	rawGzip := func() []byte {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		_, _ = gz.Write([]byte("I|id|u\n"))
		_ = gz.Close()
		return buf.Bytes()
	}()
	paddedB64 := base64.StdEncoding.EncodeToString(rawGzip)
	if !strings.Contains(paddedB64, "=") {
		// Ensure we also test explicit trailing '=' and non-zero unused bits.
		paddedB64 = validB64 + "="
	}
	nonCanonical := func() string {
		// Find a payload whose last base64 char has unused low bits in RawStdEncoding.
		// Any byte count % 3 == 1 leaves 4 unused bits in the 2nd char; % 3 == 2 leaves 2 unused bits in the 3rd char.
		b := append([]byte(nil), rawGzip...)
		enc := base64.RawStdEncoding.EncodeToString(b)
		if len(b)%3 == 0 {
			// Append one comment line to change length % 3 != 0.
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			_, _ = gz.Write([]byte("I|id|u\nT||@1|/srv/a|s\n"))
			_ = gz.Close()
			b = buf.Bytes()
			enc = base64.RawStdEncoding.EncodeToString(b)
		}
		if len(b)%3 == 0 {
			return enc + "="
		}
		// Flip LSB of last base64 digit (unused padding bit).
		const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
		last := enc[len(enc)-1]
		idx := strings.IndexByte(alpha, last)
		return enc[:len(enc)-1] + string(alpha[idx^1])
	}()

	// Gzip bomb: > ShippedMaxRawBytes (512 KiB) of zeros compresses to < 1 KiB.
	bombB64 := gzipB64(t, bytes.Repeat([]byte("A"), ShippedMaxRawBytes+1))

	cases := []struct {
		name string
		host string
		wire string
		skew int64
	}{
		{name: "empty wire", host: "lab", wire: ""},
		{name: "oversized sentinel", host: "lab", wire: "!oversized"},
		{name: "wire exceeds max len", host: "lab", wire: fmt.Sprintf("v1 %d %s", now.Unix(), strings.Repeat("A", ShippedMaxWireLen))},
		{name: "bad version", host: "lab", wire: fmt.Sprintf("v2 %d %s", now.Unix(), validB64)},
		{name: "non-digit tick", host: "lab", wire: "v1 12ab " + validB64},
		{name: "negative tick", host: "lab", wire: "v1 -10 " + validB64},
		{name: "extra fields", host: "lab", wire: fmt.Sprintf("v1 %d %s extra", now.Unix(), validB64)},
		{name: "missing payload", host: "lab", wire: fmt.Sprintf("v1 %d ", now.Unix())},
		{name: "padded base64", host: "lab", wire: fmt.Sprintf("v1 %d %s", now.Unix(), paddedB64)},
		{name: "non-canonical base64", host: "lab", wire: fmt.Sprintf("v1 %d %s", now.Unix(), nonCanonical)},
		{name: "bad base64 chars", host: "lab", wire: fmt.Sprintf("v1 %d !!!", now.Unix())},
		{name: "invalid gzip", host: "lab", wire: fmt.Sprintf("v1 %d %s", now.Unix(), base64.RawStdEncoding.EncodeToString([]byte("not gzip data")))},
		{name: "gzip empty raw", host: "lab", wire: fmt.Sprintf("v1 %d %s", now.Unix(), gzipB64(t, nil))},
		{name: "gzip bomb", host: "lab", wire: fmt.Sprintf("v1 %d %s", now.Unix(), bombB64)},
		{name: "no I row", host: "lab", wire: fmt.Sprintf("v1 %d %s", now.Unix(), noIB64)},
		{name: "stale tick", host: "lab", wire: fmt.Sprintf("v1 %d %s", now.Unix()-int64(ShippedRemoteTickMaxAge/time.Second)-1, validB64)},
		{name: "stale tick after skew", host: "lab", wire: fmt.Sprintf("v1 %d %s", now.Unix()-170, validB64), skew: -20},
		{name: "future tick", host: "lab", wire: fmt.Sprintf("v1 %d %s", now.Unix()+int64(ShippedRemoteTickMaxFuture/time.Second)+1, validB64)},
		{name: "future tick after skew", host: "lab", wire: fmt.Sprintf("v1 %d %s", now.Unix()+20, validB64), skew: 20},
		{name: "invalid host dash", host: "-bad", wire: fmt.Sprintf("v1 %d %s", now.Unix(), validB64)},
		{name: "invalid host empty", host: "", wire: fmt.Sprintf("v1 %d %s", now.Unix(), validB64)},
		{name: "invalid host space", host: "bad host", wire: fmt.Sprintf("v1 %d %s", now.Unix(), validB64)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if hp, payload, ok := DecodeShipped(tc.host, tc.wire, now, tc.skew); ok || payload != "" || len(hp.Snapshots) != 0 {
				t.Errorf("DecodeShipped(%q, ...) = (%+v, %q, %v), want false", tc.host, hp, payload, ok)
			}
		})
	}

	// Boundary checks: exactly at max age and max future succeed.
	atMaxAge := fmt.Sprintf("v1 %d %s", now.Unix()-int64(ShippedRemoteTickMaxAge/time.Second), validB64)
	if _, _, ok := DecodeShipped("lab", atMaxAge, now, 0); !ok {
		t.Error("DecodeShipped rejected tick exactly at ShippedRemoteTickMaxAge")
	}
	atMaxFuture := fmt.Sprintf("v1 %d %s", now.Unix()+int64(ShippedRemoteTickMaxFuture/time.Second), validB64)
	if _, _, ok := DecodeShipped("lab", atMaxFuture, now, 0); !ok {
		t.Error("DecodeShipped rejected tick exactly at ShippedRemoteTickMaxFuture")
	}
}

func TestShippedHostileRowsSanitizedByParseProbe(t *testing.T) {
	now := time.Unix(1_700_000_100, 0)
	raw := readFixture(t, "probe-hostile.txt")
	wire, ok := EncodeShipped(raw, now)
	if !ok {
		t.Fatal("EncodeShipped failed on probe-hostile.txt")
	}
	got, _, ok := DecodeShipped("lab", wire, now, 0)
	if !ok {
		t.Fatal("DecodeShipped failed on probe-hostile.txt")
	}
	want := ParseProbe("lab", raw)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("hostile rows mismatch:\n got %+v\nwant %+v", got, want)
	}
	if len(got.Snapshots) != 2 || got.Snapshots[0].Key != "github.com/o/ok" || got.Snapshots[1].DefaultBranch != "" {
		t.Errorf("unexpected snapshots: %+v", got.Snapshots)
	}
	if got.Skipped == 0 {
		t.Error("expected Skipped > 0 for hostile rows")
	}
}

func TestShippedWriteReadClearRoundTrip(t *testing.T) {
	dir := useCache(t)
	now := time.Unix(1_700_000_100, 0)

	hp := ParseProbe("lab", readFixture(t, "probe-wellformed.txt"))
	hp.Snapshots[0].Drift.Stale = false // Verify ReadShipped forces Stale = true.
	if !WriteShipped("lab", hp, now) {
		t.Fatal("WriteShipped: returned false")
	}

	shippedDir := ShippedDir()
	if shippedDir != filepath.Join(dir, "shipped") {
		t.Fatalf("ShippedDir = %q, want %q", shippedDir, filepath.Join(dir, "shipped"))
	}
	info, err := os.Stat(shippedDir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("shipped dir mode = %v, want 0700", info.Mode().Perm())
	}

	got, ok := ReadShipped("lab", now.Add(30*time.Second))
	if !ok {
		t.Fatal("ReadShipped: not ok")
	}
	hp.Snapshots[0].Drift.Stale = true
	if !reflect.DeepEqual(got, hp) {
		t.Errorf("ReadShipped mismatch:\n got %+v\nwant %+v", got, hp)
	}

	// Exactly at ShippedLocalMaxAge (180s) succeeds; 1ms past fails.
	if _, ok := ReadShipped("lab", now.Add(ShippedLocalMaxAge)); !ok {
		t.Error("ReadShipped rejected file exactly at ShippedLocalMaxAge")
	}
	if _, ok := ReadShipped("lab", now.Add(ShippedLocalMaxAge+time.Millisecond)); ok {
		t.Error("ReadShipped accepted stale file past ShippedLocalMaxAge")
	}

	// Exactly at ShippedLocalMaxFuture (-2s) succeeds; 1ms further in future fails.
	if _, ok := ReadShipped("lab", now.Add(-ShippedLocalMaxFuture)); !ok {
		t.Error("ReadShipped rejected file exactly at ShippedLocalMaxFuture")
	}
	if _, ok := ReadShipped("lab", now.Add(-ShippedLocalMaxFuture-time.Millisecond)); ok {
		t.Error("ReadShipped accepted future file past ShippedLocalMaxFuture")
	}

	ClearShipped("lab")
	if _, ok := ReadShipped("lab", now); ok {
		t.Error("ReadShipped succeeded after ClearShipped")
	}
	// ClearShipped on missing file does not panic or fail.
	ClearShipped("lab")
}

func TestShippedDirNoCacheDir(t *testing.T) {
	// TestMain sets XDG_CACHE_HOME to a regular file; Write/Read/Clear must safely no-op.
	now := time.Unix(1_700_000_100, 0)
	if WriteShipped("lab", HostProbe{Host: "lab", Identity: "id|u"}, now) {
		t.Error("WriteShipped succeeded with uncreatable cache dir")
	}
	if _, ok := ReadShipped("lab", now); ok {
		t.Error("ReadShipped succeeded with uncreatable cache dir")
	}
	ClearShipped("lab")

	// When HOME is unset/invalid and XDG_CACHE_HOME is relative, CacheDir() == "" -> ShippedDir() == "".
	t.Setenv("XDG_CACHE_HOME", "relative/path")
	t.Setenv("HOME", "")
	if got := ShippedDir(); got != "" {
		t.Errorf("ShippedDir() = %q, want \"\"", got)
	}
}

func TestShippedReadGuardsAndHostileDiskJSON(t *testing.T) {
	useCache(t)
	now := time.Unix(1_700_000_100, 0)

	validSnap := func() cacheSnapshot {
		return cacheSnapshot{
			Host:          "lab",
			Key:           "github.com/o/r",
			RepoPath:      "/srv/r",
			DefaultBranch: "main",
			Worktrees: []cacheWorktree{{
				Path:    "/srv/r",
				Branch:  "main",
				Head:    shaA,
				Windows: []Window{{Session: "s", WindowID: "@1"}},
			}},
			Drift: cacheDrift{Known: true, Ahead: 1, Behind: 2, Tracked: shaB, RemoteHead: shaC, Stale: false},
		}
	}
	validFile := func() shippedFile {
		return shippedFile{
			Host:       "lab",
			ReceivedAt: now.UnixMilli(),
			Identity:   "0123456789abcdef|noams",
			Skipped:    0,
			Snapshots:  []cacheSnapshot{validSnap()},
		}
	}
	writeDisk := func(host string, f shippedFile) {
		t.Helper()
		probekit.WriteOwnerOnlyJSON(ShippedDir(), cacheName(host), f)
	}

	// Host collision guard: a@b vs a_b (both valid aliases mapping to a_b.json).
	fCollision := validFile()
	fCollision.Host = "a@b"
	fCollision.Snapshots[0].Host = "a@b"
	writeDisk("a@b", fCollision)
	if _, ok := ReadShipped("a_b", now); ok {
		t.Error("a_b read file written for a@b")
	}
	if _, ok := ReadShipped("a@b", now); !ok {
		t.Error("a@b failed to read its own file")
	}

	// Invalid host alias rejected.
	if _, ok := ReadShipped("-bad", now); ok {
		t.Error("ReadShipped accepted -bad host")
	}
	if _, ok := ReadShipped("", now); ok {
		t.Error("ReadShipped accepted empty host")
	}

	// Corrupt JSON.
	if err := os.WriteFile(filepath.Join(ShippedDir(), cacheName("corrupt")), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadShipped("corrupt", now); ok {
		t.Error("ReadShipped accepted corrupt JSON")
	}

	// Symlink entry rejected.
	writeDisk("sym", validFile())
	symPath := filepath.Join(ShippedDir(), cacheName("sym"))
	target := filepath.Join(t.TempDir(), "moved.json")
	if err := os.Rename(symPath, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, symPath); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadShipped("sym", now); ok {
		t.Error("ReadShipped followed a symlink")
	}

	// Hostile / invalid field cases on disk must all fail closed.
	mutate := func(name string, fn func(*shippedFile)) {
		t.Run(name, func(t *testing.T) {
			f := validFile()
			fn(&f)
			data, err := json.Marshal(f)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(ShippedDir(), cacheName("lab")), data, 0o600); err != nil {
				t.Fatal(err)
			}
			if got, ok := ReadShipped("lab", now); ok {
				t.Errorf("ReadShipped accepted %s: %+v", name, got)
			}
		})
	}

	mutate("wrong file host", func(f *shippedFile) { f.Host = "other" })
	mutate("negative skipped", func(f *shippedFile) { f.Skipped = -1 })
	mutate("non-printable identity", func(f *shippedFile) { f.Identity = "id\x1b[31m|u" })
	mutate("overlong identity", func(f *shippedFile) { f.Identity = strings.Repeat("a", maxIdentityLen+1) })
	mutate("too many snapshots", func(f *shippedFile) {
		f.Snapshots = make([]cacheSnapshot, maxRepos+1)
		for i := range f.Snapshots {
			f.Snapshots[i] = validSnap()
		}
	})
	mutate("wrong snapshot host", func(f *shippedFile) { f.Snapshots[0].Host = "other" })
	mutate("non-empty err_text", func(f *shippedFile) { f.Snapshots[0].ErrText = "err" })
	mutate("bad key command", func(f *shippedFile) { f.Snapshots[0].Key = "$(id)" })
	mutate("unnormalized key", func(f *shippedFile) { f.Snapshots[0].Key = "https://github.com/o/r" })
	mutate("bad repo_path traversal", func(f *shippedFile) { f.Snapshots[0].RepoPath = "/srv/../etc" })
	mutate("bad repo_path relative", func(f *shippedFile) { f.Snapshots[0].RepoPath = "srv/r" })
	mutate("bad default_branch", func(f *shippedFile) { f.Snapshots[0].DefaultBranch = "-rf" })
	mutate("negative ahead", func(f *shippedFile) { f.Snapshots[0].Drift.Ahead = -1 })
	mutate("negative behind", func(f *shippedFile) { f.Snapshots[0].Drift.Behind = -1 })
	mutate("bad drift tracked", func(f *shippedFile) { f.Snapshots[0].Drift.Tracked = "not-a-sha" })
	mutate("bad drift remote_head", func(f *shippedFile) { f.Snapshots[0].Drift.RemoteHead = "1234" })
	mutate("too many worktrees", func(f *shippedFile) {
		wts := make([]cacheWorktree, maxWorktreesPerRepo+1)
		for i := range wts {
			wts[i] = validSnap().Worktrees[0]
		}
		f.Snapshots[0].Worktrees = wts
	})
	mutate("bad worktree path", func(f *shippedFile) { f.Snapshots[0].Worktrees[0].Path = "/srv/r;rm" })
	mutate("bad worktree branch", func(f *shippedFile) { f.Snapshots[0].Worktrees[0].Branch = "a;b" })
	mutate("bad worktree head", func(f *shippedFile) { f.Snapshots[0].Worktrees[0].Head = "xyz" })
	mutate("empty worktree head", func(f *shippedFile) { f.Snapshots[0].Worktrees[0].Head = "" })
	mutate("bad window id", func(f *shippedFile) { f.Snapshots[0].Worktrees[0].Windows[0].WindowID = "@x" })
	mutate("empty window session", func(f *shippedFile) { f.Snapshots[0].Worktrees[0].Windows[0].Session = "" })
	mutate("too many windows", func(f *shippedFile) {
		wins := make([]Window, maxWindows+1)
		for i := range wins {
			wins[i] = Window{Session: "s", WindowID: "@1"}
		}
		f.Snapshots[0].Worktrees[0].Windows = wins
	})

	// Untrusted directory permissions reject ReadShipped, WriteShipped, ClearShipped.
	writeDisk("lab", validFile())
	if err := os.Chmod(ShippedDir(), 0o770); err != nil { //nolint:gosec // G302: test needs group-writable dir
		t.Fatal(err)
	}
	if _, ok := ReadShipped("lab", now); ok {
		t.Error("ReadShipped trusted group-writable dir")
	}
	ClearShipped("lab")
	if _, err := os.Lstat(filepath.Join(ShippedDir(), cacheName("lab"))); errors.Is(err, os.ErrNotExist) {
		t.Error("ClearShipped modified a group-writable dir")
	}
	if WriteShipped("other", HostProbe{Host: "other"}, now) {
		t.Error("WriteShipped returned true on a group-writable dir")
	}
	if _, err := os.Lstat(filepath.Join(ShippedDir(), cacheName("other"))); err == nil {
		t.Error("WriteShipped wrote into a group-writable dir")
	}
}
