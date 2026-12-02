package daemon

import (
	"bytes"
	"strconv"
	"sync/atomic"
)

// bidiCarryMax bounds the trailing partial escape sequence feed holds for the
// next frame, like mouseModeCarryMax.
const bidiCarryMax = 32

// bidiState bits. One word, so the sink pump reading it lock-free never sees a
// half-updated pair. A mode is "known" once the pane's stream set or reset it.
const (
	bidiKnownDirect uint32 = 1 << iota
	bidiDirect
	bidiKnownAuto
	bidiAuto

	bidiKnownOff = bidiKnownDirect | bidiKnownAuto
)

type bidiScreen uint8

const (
	bidiScreenUnknown bidiScreen = iota
	bidiScreenMain
	bidiScreenAlt
)

// bidiTracker reconstructs one remote pane's bidi modes (BDSM `CSI 8 h`,
// auto `CSI ? 2501 h`) from its %output. No tmux build lists them in
// #{pane_private_modes}, so render.Seed cannot replay them (#1374).
//
// The fork keeps bidi per screen: entering the alternate screen saves and
// clears it, leaving restores it. The published state is the effective value
// for the screen the pane is on. A mode set before the daemon first saw the
// pane stays unknown.
//
// feed runs under Router.mu; seedBytes is read from the sink pump, so state is
// atomic and the parser fields are not.
type bidiTracker struct {
	state atomic.Uint32

	cur     uint32
	saved   uint32
	screen  bidiScreen
	strKind byte // introducer of the string body being skipped, 0 outside one
	carry   []byte
}

// seedBytes returns the replay for every known mode, empty when none is known.
func (t *bidiTracker) seedBytes() []byte {
	if t == nil {
		return nil
	}
	s := t.state.Load()
	var out []byte
	if s&bidiKnownDirect != 0 {
		out = append(out, "\x1b[8"...)
		out = append(out, bidiFinal(s&bidiDirect != 0))
	}
	if s&bidiKnownAuto != 0 {
		out = append(out, "\x1b[?2501"...)
		out = append(out, bidiFinal(s&bidiAuto != 0))
	}
	return out
}

func bidiFinal(on bool) byte {
	if on {
		return 'h'
	}
	return 'l'
}

// feed consumes p. A partial sequence at the end is carried into the next feed.
func (t *bidiTracker) feed(p []byte) {
	if len(t.carry) == 0 && t.strKind == 0 && bytes.IndexByte(p, 0x1b) < 0 {
		return
	}
	b := p
	if len(t.carry) > 0 {
		b = append(append([]byte(nil), t.carry...), p...)
		t.carry = nil
	}
	for i := 0; i < len(b); {
		if t.strKind != 0 {
			i = t.skipString(b, i)
			continue
		}
		if b[i] != 0x1b {
			i++
			continue
		}
		if i+1 >= len(b) {
			t.carryTail(b, i)
			break
		}
		switch b[i+1] {
		case ']', 'P', '_', '^', 'X', 'k':
			t.strKind = b[i+1]
			i += 2
		case 'c':
			t.cur = bidiKnownOff
			t.saved = bidiKnownOff
			i += 2
		case '[':
			next, ok := t.csi(b, i)
			if !ok {
				t.carryTail(b, i)
				t.publish()
				return
			}
			i = next
		default:
			i++
		}
	}
	t.publish()
}

// skipString advances past a string body. Only DCS keeps ESC inside its body
// and ends at ESC \; a trailing ESC is carried so an ST split across frames
// lands. In every other string the fork's parser treats any ESC as the start of
// a new escape, so the string ends there and the ESC is left for the main loop;
// CAN and SUB end it too, and BEL ends an OSC.
func (t *bidiTracker) skipString(b []byte, i int) int {
	kind := t.strKind
	for ; i < len(b); i++ {
		c := b[i]
		if kind == 'P' {
			if c != 0x1b {
				continue
			}
			if i+1 >= len(b) {
				t.carryTail(b, i)
				return len(b)
			}
			if b[i+1] == '\\' {
				t.strKind = 0
				return i + 2
			}
			continue
		}
		switch c {
		case 0x1b:
			t.strKind = 0
			return i
		case 0x18, 0x1a:
			t.strKind = 0
			return i + 1
		case 0x07:
			if kind == ']' {
				t.strKind = 0
				return i + 1
			}
		}
	}
	return len(b)
}

// csi parses the CSI at b[i:] and returns the index after it. ok is false when
// the sequence is incomplete.
func (t *bidiTracker) csi(b []byte, i int) (next int, ok bool) {
	j := i + 2
	for j < len(b) && b[j] >= 0x20 && b[j] <= 0x3f {
		j++
	}
	if j >= len(b) {
		return 0, false
	}
	final := b[j]
	if final < 0x40 || final > 0x7e {
		return i + 1, true
	}
	params := b[i+2 : j]
	switch {
	case final == 'h' || final == 'l':
		t.modes(params, final == 'h')
	}
	return j + 1, true
}

func (t *bidiTracker) modes(params []byte, on bool) {
	private := len(params) > 0 && params[0] == '?'
	if private {
		params = params[1:]
	}
	for f := range bytes.SplitSeq(params, []byte{';'}) {
		n, err := strconv.Atoi(string(f))
		if err != nil {
			continue
		}
		switch {
		case !private && n == 8:
			t.setMode(bidiKnownDirect, bidiDirect, on)
		case private && n == 2501:
			t.setMode(bidiKnownAuto, bidiAuto, on)
		case private && (n == 47 || n == 1047 || n == 1049):
			t.alternate(on)
		}
	}
}

func (t *bidiTracker) setMode(known, val uint32, on bool) {
	t.cur |= known
	if on {
		t.cur |= val
		return
	}
	t.cur &^= val
}

// alternate models screen_alternate_on/off. Seen from an unknown screen the
// pane may already have been on the other one, so only a mode known off
// survives an enter and nothing survives a leave.
func (t *bidiTracker) alternate(on bool) {
	switch {
	case on && t.screen == bidiScreenMain:
		t.saved = t.cur
		t.cur = bidiKnownOff
	case on && t.screen == bidiScreenUnknown:
		t.cur = offOnly(t.cur)
	case !on && t.screen == bidiScreenAlt:
		t.cur = t.saved
	case !on && t.screen == bidiScreenUnknown:
		t.cur = 0
	default:
		return
	}
	if on {
		t.screen = bidiScreenAlt
		return
	}
	t.screen = bidiScreenMain
}

// offOnly keeps the modes s knows to be off and forgets the rest.
func offOnly(s uint32) uint32 {
	var o uint32
	if s&bidiKnownDirect != 0 && s&bidiDirect == 0 {
		o |= bidiKnownDirect
	}
	if s&bidiKnownAuto != 0 && s&bidiAuto == 0 {
		o |= bidiKnownAuto
	}
	return o
}

func (t *bidiTracker) publish() {
	t.state.Store(t.cur)
}

func (t *bidiTracker) carryTail(b []byte, i int) {
	tail := append([]byte(nil), b[i:]...)
	if len(tail) > bidiCarryMax {
		t.carry = nil
		return
	}
	t.carry = tail
}
