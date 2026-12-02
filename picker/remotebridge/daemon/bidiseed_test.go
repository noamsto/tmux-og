package daemon

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/tmux-og/controlmode"
	"github.com/noamsto/tmux-og/picker/remotebridge/wire"
)

const bidiTestPane = "%7"

// bidiRig is a Router plus the renderer end of a pane's conn. Its seeds go
// through the production sink, so the tracker lookup is the one the daemon runs.
type bidiRig struct {
	t      *testing.T
	router *Router
	peers  []net.Conn
}

func newBidiRig(t *testing.T) *bidiRig {
	t.Helper()
	return &bidiRig{t: t, router: NewRouter()}
}

// wire attaches a fresh renderer the way seedRenderer does and returns its
// sink and the seed the renderer received.
func (r *bidiRig) wire(seed string) (*outputSink, string) {
	r.t.Helper()
	conn, peer := net.Pipe()
	r.t.Cleanup(func() { _ = conn.Close(); _ = peer.Close() })
	r.peers = append(r.peers, peer)
	if !wireRenderer(r.router, conn, bidiTestPane, []byte(seed), nil, controlmode.PaneCell{W: 80, H: 24}, nil) {
		r.t.Fatal("wireRenderer failed")
	}
	sink, _ := r.router.sinks[bidiTestPane].(*outputSink)
	if sink == nil {
		r.t.Fatal("registered sink is not an *outputSink")
	}
	return sink, readSeedUntilResize(r.t, peer)
}

// reseed enqueues a seed on s the way a reseed pass does and returns what the
// renderer received.
func (r *bidiRig) reseed(s *outputSink, peer net.Conn, seed string) string {
	r.t.Helper()
	enqueueSeedWithReplay(s, []byte(seed))
	s.enqueue(wire.FrameResize, wire.EncodeResize(80, 24))
	return readSeedUntilResize(r.t, peer)
}

// readSeedUntilResize joins every FrameSeed chunk up to the next resize; other
// frames (flushed pre-registration output) are skipped.
func readSeedUntilResize(t *testing.T, peer net.Conn) string {
	t.Helper()
	_ = peer.SetDeadline(time.Now().Add(5 * time.Second))
	var seed strings.Builder
	for {
		f, err := wire.ReadFrame(peer)
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		switch f.Type {
		case wire.FrameSeed:
			seed.Write(f.Payload)
		case wire.FrameResize:
			return seed.String()
		default:
			// Hello, output and the rest are not part of the seed.
		}
	}
}

func TestSeedReplaysBidiSeenBeforeSinkRegistration(t *testing.T) {
	r := newBidiRig(t)
	r.router.Route(bidiTestPane, []byte("prompt \x1b[8h> "))
	_, seed := r.wire("SCREEN")
	if want := "SCREEN\x1b[8h"; seed != want {
		t.Errorf("attach seed = %q, want %q", seed, want)
	}
}

func TestSeedReplaysBidiOnReseedOfTheSameSink(t *testing.T) {
	r := newBidiRig(t)
	s, first := r.wire("A")
	if first != "A" {
		t.Fatalf("seed of an unseen pane = %q, want no bidi byte", first)
	}
	r.router.Route(bidiTestPane, []byte("\x1b[8h\x1b[?2501h"))
	if got, want := r.reseed(s, r.peers[0], "B"), "B\x1b[8h\x1b[?2501h"; got != want {
		t.Errorf("reseed = %q, want %q", got, want)
	}
}

func TestSeedReplaysBidiToReregisteredSink(t *testing.T) {
	r := newBidiRig(t)
	r.wire("A")
	r.router.Route(bidiTestPane, []byte("\x1b[8h"))

	// resetWindow's path: Unregister, output while unrouted, a fresh sink.
	r.router.Unregister(bidiTestPane)
	r.router.Route(bidiTestPane, []byte("\x1b[?2501h"))

	conn, peer := net.Pipe()
	t.Cleanup(func() { _ = conn.Close(); _ = peer.Close() })
	s := newPredictingSink(conn, nil, r.router.predict, nil)
	r.router.Register(bidiTestPane, s)
	if got, want := r.reseed(s, peer, "C"), "C\x1b[8h\x1b[?2501h"; got != want {
		t.Errorf("re-registered seed = %q, want %q", got, want)
	}
}

func TestSeedBidiTracksExcludedPane(t *testing.T) {
	r := newBidiRig(t)
	r.router.SetExcluded(map[string]struct{}{bidiTestPane: {}})
	r.router.Route(bidiTestPane, []byte("\x1b[8h"))
	_, seed := r.wire("S")
	if want := "S\x1b[8h"; seed != want {
		t.Errorf("seed = %q, want %q", seed, want)
	}
}

func TestSeedBidiOffReplaysAsOff(t *testing.T) {
	r := newBidiRig(t)
	r.router.Route(bidiTestPane, []byte("\x1b[8h"))
	r.router.Route(bidiTestPane, []byte("\x1b[8l"))
	_, seed := r.wire("S")
	if want := "S\x1b[8l"; seed != want {
		t.Errorf("seed = %q, want %q", seed, want)
	}
}

func TestSeedBidiFollowsToggles(t *testing.T) {
	r := newBidiRig(t)
	s, _ := r.wire("S")
	for _, step := range []struct{ out, want string }{
		{"\x1b[8h", "S\x1b[8h"},
		{"\x1b[8l", "S\x1b[8l"},
		{"\x1b[8h", "S\x1b[8h"},
	} {
		r.router.Route(bidiTestPane, []byte(step.out))
		if got := r.reseed(s, r.peers[0], "S"); got != step.want {
			t.Errorf("after %q: seed = %q, want %q", step.out, got, step.want)
		}
	}
}

func TestSeedBidiSeedsEffectiveAlternateScreenValue(t *testing.T) {
	r := newBidiRig(t)
	s, _ := r.wire("S")
	r.router.Route(bidiTestPane, []byte("\x1b[?1049l\x1b[8h\x1b[?1049h"))
	if got, want := r.reseed(s, r.peers[0], "S"), "S\x1b[8l\x1b[?2501l"; got != want {
		t.Errorf("in alt: seed = %q, want %q", got, want)
	}
	r.router.Route(bidiTestPane, []byte("\x1b[?1049l"))
	if got, want := r.reseed(s, r.peers[0], "S"), "S\x1b[8h"; got != want {
		t.Errorf("after leaving alt: seed = %q, want %q", got, want)
	}
}

func TestSeedBidiTrackerOverridesTokenWhenKnown(t *testing.T) {
	r := newBidiRig(t)
	r.router.Route(bidiTestPane, []byte("\x1b[8l"))
	_, seed := r.wire("S\x1b[8h")
	if !strings.HasSuffix(seed, "\x1b[8l") {
		t.Errorf("seed = %q, want the tracker's last bidi byte to be CSI 8 l", seed)
	}
}

func TestSeedBidiTokenStandsWhenTrackerUnknown(t *testing.T) {
	r := newBidiRig(t)
	_, seed := r.wire("S\x1b[8h")
	if want := "S\x1b[8h"; seed != want {
		t.Errorf("seed = %q, want %q", seed, want)
	}
}

func TestSeedBidiBytesSurvivePredictor(t *testing.T) {
	r := newBidiRig(t)
	r.router.predict = newPredictShared(PredictOn)
	r.router.Route(bidiTestPane, []byte("\x1b[8h\x1b[?2501h"))
	_, seed := r.wire("S")
	if want := "S\x1b[8h\x1b[?2501h"; seed != want {
		t.Errorf("seed = %q, want %q", seed, want)
	}
}
