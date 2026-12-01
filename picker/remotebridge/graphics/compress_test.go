package graphics

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"os"
	"path"
	"strings"
	"testing"
)

// zlibOf compresses raw. zlib.NoCompression emits stored blocks, so raw (with
// its \n and NUL bytes) appears verbatim inside the stream.
func zlibOf(t *testing.T, raw []byte, level int) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := zlib.NewWriterLevel(&buf, level)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// binaryRaw is pixel-like data holding every byte value, so the compressed
// stream carries \n, \r, NUL and high bytes.
func binaryRaw(seed byte) []byte {
	var raw []byte
	for i := range 4096 {
		raw = append(raw, byte(i)+seed, byte(i>>3), 0, '\n', 0xff)
	}
	return raw
}

func zlibPayloads(t *testing.T, seed byte) (compressed []byte, b64 string) {
	t.Helper()
	compressed = zlibOf(t, binaryRaw(seed), zlib.NoCompression)
	if !bytes.Contains(compressed, []byte{0}) || !bytes.Contains(compressed, []byte{'\n'}) {
		t.Fatal("fixture lacks NUL or newline")
	}
	return compressed, base64.StdEncoding.EncodeToString(compressed)
}

// uploadChunks splits a chunked direct upload into APCs. The base64 chunk size
// is a multiple of 4, as kitty requires for every chunk but the last.
func uploadChunks(headKeys, payload string, size int) []string {
	out := make([]string, 0, len(payload)/size+1)
	for i := 0; i < len(payload); i += size {
		end := min(i+size, len(payload))
		m := "1"
		if end == len(payload) {
			m = "0"
		}
		keys := "m=" + m
		if i == 0 {
			keys = headKeys + "," + keys
		}
		out = append(out, "\x1b_G"+keys+";"+payload[i:end]+"\x1b\\")
	}
	return out
}

func wrapPass(s string) string {
	return "\x1bPtmux;" + strings.ReplaceAll(s, "\x1b", "\x1b\x1b") + "\x1b\\"
}

// upload is one logical transmission as the terminal assembles it.
type upload struct {
	head    *Seq
	payload string // concatenated base64 across chunks
	chunks  []*Seq
}

// parseUploads assembles out the way a terminal would, failing on a
// continuation with no open head and on a head that interrupts an open chain.
func parseUploads(t *testing.T, out []byte) []upload {
	t.Helper()
	ups := []upload{}
	open := false
	for _, c := range NewScanner().Feed(out) {
		if c.Seq == nil {
			if len(c.Literal) > 0 {
				t.Fatalf("unexpected literal in output: %q", c.Literal)
			}
			continue
		}
		q := c.Seq
		if q.Get("a") != "" {
			if open {
				t.Fatalf("head %q interrupts an unfinished chunk chain", q.Keys)
			}
			ups = append(ups, upload{head: q})
		} else {
			if !open {
				t.Fatalf("orphan continuation chunk %q", q.Keys)
			}
			if strings.Contains(string(q.Keys), "o=") {
				t.Fatalf("continuation carries o=: %q", q.Keys)
			}
		}
		u := &ups[len(ups)-1]
		u.payload += string(q.Payload)
		u.chunks = append(u.chunks, q)
		open = q.Get("m") == "1"
	}
	if open {
		t.Fatal("output ends inside an unfinished chunk chain")
	}
	return ups
}

func decodeUpload(t *testing.T, u upload) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(u.payload)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func feedAll(p *Proxy, pieces ...string) []byte {
	var out []byte
	for _, s := range pieces {
		out = append(out, p.Filter([]byte(s))...)
	}
	return out
}

func unusedLocalizer() *stubLocalizer {
	return &stubLocalizer{fn: func() (string, error) { return "", os.ErrInvalid }}
}

func TestCompressedDirectSingleChunk(t *testing.T) {
	z, zb := zlibPayloads(t, 1)
	bare := "\x1b_Ga=T,i=5,f=100,t=d,o=z;" + zb + "\x1b\\"
	for _, tc := range []struct{ name, in string }{
		{"bare", bare},
		{"tmux-wrapped", wrapPass(bare)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := New(unusedLocalizer(), nil)
			ups := parseUploads(t, p.Filter([]byte(tc.in)))
			if len(ups) != 1 {
				t.Fatalf("uploads = %d, want 1", len(ups))
			}
			for k, want := range map[string]string{"o": "z", "t": "d", "f": "100", "i": "5"} {
				if got := ups[0].head.Get(k); got != want {
					t.Errorf("key %s = %q, want %q", k, got, want)
				}
			}
			if got := decodeUpload(t, ups[0]); !bytes.Equal(got, z) {
				t.Fatal("zlib payload changed in transit")
			}
		})
	}
}

func TestCompressedDirectMultiChunk(t *testing.T) {
	z, zb := zlibPayloads(t, 2)
	chunks := uploadChunks("a=T,i=6,f=100,t=d,o=z", zb, 1024)
	if len(chunks) < 3 {
		t.Fatalf("fixture yields %d chunks, want >= 3", len(chunks))
	}
	whole := strings.Join(chunks, "")
	mid := len(chunks[0]) + len(chunks[1])/2

	for _, tc := range []struct {
		name   string
		pieces []string
	}{
		{"one call", []string{whole}},
		{"one chunk per call", chunks},
		{"split mid-payload", []string{whole[:mid], whole[mid:]}},
		{"split mid-introducer", []string{whole[:len(chunks[0])+2], whole[len(chunks[0])+2:]}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := New(unusedLocalizer(), nil)
			ups := parseUploads(t, feedAll(p, tc.pieces...))
			if len(ups) != 1 {
				t.Fatalf("uploads = %d, want 1", len(ups))
			}
			u := ups[0]
			if len(u.chunks) != len(chunks) {
				t.Fatalf("chunks = %d, want %d", len(u.chunks), len(chunks))
			}
			if u.head.Get("o") != "z" {
				t.Fatalf("head lost o=z: %q", u.head.Keys)
			}
			if last := u.chunks[len(u.chunks)-1]; last.Get("m") != "0" {
				t.Fatalf("last chunk m = %q, want 0", last.Get("m"))
			}
			if got := decodeUpload(t, u); !bytes.Equal(got, z) {
				t.Fatal("concatenated zlib payload changed in transit")
			}
		})
	}
}

func TestCompressedFileUploadsKeepOAndS(t *testing.T) {
	z, _ := zlibPayloads(t, 3)
	for _, tc := range []struct {
		name, t, wantT string
	}{
		{"t=f", "f", "f"},
		{"t=t becomes t=f", "t", "f"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := path.Join(t.TempDir(), "img.z")
			if err := os.WriteFile(local, z, 0o600); err != nil {
				t.Fatal(err)
			}
			loc := &stubLocalizer{fn: func() (string, error) { return local, nil }}
			p := New(loc, nil)
			in := "\x1b_Ga=T,i=8,f=100,t=" + tc.t + ",o=z,S=1234;" + b64("/remote/img.z") + "\x1b\\"
			ups := parseUploads(t, p.Filter([]byte(in)))
			if len(ups) != 1 {
				t.Fatalf("uploads = %d, want 1", len(ups))
			}
			h := ups[0].head
			for k, want := range map[string]string{"o": "z", "S": "1234", "t": tc.wantT} {
				if got := h.Get(k); got != want {
					t.Errorf("key %s = %q, want %q", k, got, want)
				}
			}
			if ups[0].payload != b64(local) {
				t.Fatalf("payload = %q, want base64 of %s", ups[0].payload, local)
			}
		})
	}
}

func TestCompressedReplay(t *testing.T) {
	z, zb := zlibPayloads(t, 4)

	t.Run("t=d replays byte-identical", func(t *testing.T) {
		p := New(unusedLocalizer(), nil)
		out := p.Filter([]byte("\x1b_Ga=T,i=9,f=100,t=d,o=z;" + zb + "\x1b\\"))
		if got := p.Replay(); !bytes.Equal(got, out) {
			t.Fatalf("Replay differs from the forwarded store")
		}
		ups := parseUploads(t, p.Replay())
		if len(ups) != 1 || !bytes.Equal(decodeUpload(t, ups[0]), z) || ups[0].head.Get("o") != "z" {
			t.Fatal("replayed upload lost o=z or its payload")
		}
	})

	t.Run("t=f after relocalisation keeps o and S", func(t *testing.T) {
		dir := t.TempDir()
		a1, a2 := touch(t, path.Join(dir, "a1")), path.Join(dir, "a2")
		loc := &stubLocalizer{fn: func() (string, error) { return a1, nil }}
		p := New(loc, nil)
		p.Filter([]byte("\x1b_Ga=T,i=9,f=100,t=f,o=z,S=77;" + b64("/remote/x") + "\x1b\\"))
		if err := os.Remove(a1); err != nil {
			t.Fatal(err)
		}
		loc.fn = func() (string, error) { return touch(t, a2), nil }
		ups := parseUploads(t, p.Replay())
		if len(ups) != 1 {
			t.Fatalf("replayed uploads = %d, want 1", len(ups))
		}
		h := ups[0].head
		if h.Get("o") != "z" || h.Get("S") != "77" || ups[0].payload != b64(a2) {
			t.Fatalf("replay = keys %q payload %q, want o=z,S=77 naming %s", h.Keys, ups[0].payload, a2)
		}
	})
}

// A file-backed animation frame (t=f,o=z,S=) is retained like a store and
// re-localised on replay when its local copy was pruned, keeping o=z and S.
func TestCompressedFrameReplayRelocalisesVanishedFile(t *testing.T) {
	dir := t.TempDir()
	a1 := touch(t, path.Join(dir, "root"))
	a2 := path.Join(dir, "blob")
	touch(t, a2)
	a2b := path.Join(dir, "blob2")

	loc := &stubLocalizer{}
	loc.fn = func() (string, error) {
		if loc.calls == 1 {
			return a1, nil
		}
		return a2, nil
	}
	p := New(loc, nil)
	p.Filter([]byte("\x1b_Ga=T,i=9,f=100,t=f,o=z,S=77;" + b64("/remote/root.z") + "\x1b\\"))
	p.Filter([]byte("\x1b_Ga=f,i=9,f=100,t=f,o=z,S=31;" + b64("/remote/blob.z") + "\x1b\\"))
	if err := os.Remove(a2); err != nil {
		t.Fatal(err)
	}
	loc.fn = func() (string, error) { return touch(t, a2b), nil }

	ups := parseUploads(t, p.Replay())
	if len(ups) != 2 {
		t.Fatalf("replayed uploads = %d, want 2", len(ups))
	}
	if got := ups[0].head.Get("a"); got != "T" {
		t.Errorf("upload 0 a = %q, want %q", got, "T")
	}
	if got := ups[0].payload; got != b64(a1) {
		t.Errorf("upload 0 payload = %q, want %q", got, b64(a1))
	}
	h := ups[1].head
	for k, want := range map[string]string{"a": "f", "o": "z", "S": "31"} {
		if got := h.Get(k); got != want {
			t.Errorf("upload 1 key %s = %q, want %q", k, got, want)
		}
	}
	if got := ups[1].payload; got != b64(a2b) {
		t.Errorf("upload 1 payload = %q, want %q (the re-localised frame file)", got, b64(a2b))
	}
}

// A chunked frame head (m=1) is never retained: replay would re-emit it without
// its continuations, and the head must also drop the id's earlier frames.
func TestCompressedChunkedFrameHeadDropsRetainedFrames(t *testing.T) {
	p := New(unusedLocalizer(), nil)
	p.Filter([]byte("\x1b_Ga=T,i=9,f=100,t=d;QUJD\x1b\\"))
	p.Filter([]byte("\x1b_Ga=f,i=9,f=100,t=d;REVG\x1b\\"))
	chunked := strings.Join(uploadChunks("a=f,i=9,f=100,t=d", "QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo=", 8), "")
	p.Filter([]byte(chunked))

	ups := parseUploads(t, p.Replay())
	if len(ups) != 1 {
		t.Fatalf("replayed uploads = %d, want 1", len(ups))
	}
	if got := ups[0].head.Get("a"); got != "T" {
		t.Fatalf("replayed head a = %q, want %q: no a=f may survive Replay", got, "T")
	}
}

// A chunked upload re-sent under one id in a single batch must never lose its
// head while keeping its continuations.
func TestCompressedChunkedSameIDInOneBatch(t *testing.T) {
	_, zb1 := zlibPayloads(t, 5)
	z2, zb2 := zlibPayloads(t, 6)
	first := strings.Join(uploadChunks("a=T,i=7,f=100,t=d,o=z", zb1, 1024), "")
	second := strings.Join(uploadChunks("a=T,i=7,f=100,t=d,o=z", zb2, 1024), "")

	p := New(unusedLocalizer(), nil)
	ups := parseUploads(t, p.Filter([]byte(first+second)))
	if len(ups) == 0 {
		t.Fatal("no upload survived")
	}
	last := ups[len(ups)-1]
	if got := decodeUpload(t, last); !bytes.Equal(got, z2) {
		t.Fatal("surviving upload's payload is not the newest, intact")
	}
}

// Replay re-emits retained heads verbatim; a head left open (m=1) would
// swallow the next store as its continuation.
func TestCompressedChunkedUploadIsNotReplayedAsADanglingHead(t *testing.T) {
	_, zb := zlibPayloads(t, 7)
	z2, zb2 := zlibPayloads(t, 8)
	chunked := strings.Join(uploadChunks("a=T,i=1,f=100,t=d,o=z", zb, 1024), "")
	single := "\x1b_Ga=T,i=2,f=100,t=d,o=z;" + zb2 + "\x1b\\"

	t.Run("then another store", func(t *testing.T) {
		p := New(unusedLocalizer(), nil)
		p.Filter([]byte(chunked))
		out2 := p.Filter([]byte(single))
		replay := p.Replay()
		for _, u := range parseUploads(t, replay) {
			if u.head.Get("m") == "1" {
				t.Fatalf("replay retains a head with m=1: %q", u.head.Keys)
			}
		}
		if !bytes.Contains(replay, out2) {
			t.Fatal("second store's bytes missing from replay")
		}
		ups := parseUploads(t, replay)
		if got := decodeUpload(t, ups[len(ups)-1]); !bytes.Equal(got, z2) {
			t.Fatal("second store's payload changed")
		}
	})

	t.Run("chunked alone is not retained", func(t *testing.T) {
		p := New(unusedLocalizer(), nil)
		p.Filter([]byte(chunked))
		if got := p.Replay(); len(got) != 0 {
			t.Fatalf("replay = %d bytes, want none", len(got))
		}
	})

	t.Run("chunked re-send evicts the earlier store of that id", func(t *testing.T) {
		p := New(unusedLocalizer(), nil)
		p.Filter([]byte("\x1b_Ga=T,i=1,f=100,t=d,o=z;" + zb2 + "\x1b\\"))
		p.Filter([]byte(chunked))
		if got := p.Replay(); len(got) != 0 {
			t.Fatalf("replay = %d bytes, want none: the earlier store is stale", len(got))
		}
	})
}

func TestCompressedRelayOnlyForwardsByteIdentically(t *testing.T) {
	_, zb := zlibPayloads(t, 9)
	chunks := uploadChunks("a=T,i=3,f=100,t=d,o=z", zb, 1024)
	single := "\x1b_Ga=T,i=4,f=100,t=d,o=z;" + zb + "\x1b\\"
	file := "\x1b_Ga=T,i=4,f=100,t=t,o=z,S=10;" + b64("/tmp/x") + "\x1b\\"
	if len(chunks) < 3 {
		t.Fatalf("fixture yields %d chunks, want at least 3", len(chunks))
	}
	chunked := strings.Join(chunks, "")

	for name, in := range map[string]string{
		"single":            single,
		"chunked":           chunked,
		"wrapped chunks":    wrapPass(chunks[0]) + wrapPass(chunks[1]) + wrapPass(chunks[2]),
		"t=t file":          file,
		"same id twice":     chunked + chunked,
		"interleaved bytes": "pre " + single + " mid " + chunked + " post",
	} {
		t.Run(name, func(t *testing.T) {
			p := NewRelay(nil, nil, nil, 0)
			if got := string(p.Filter([]byte(in))); got != in {
				t.Fatalf("relay-only altered the stream: got %d bytes, want %d", len(got), len(in))
			}
		})
	}
}
