package daemon

import (
	"bytes"
	"slices"
	"strconv"
	"sync/atomic"
)

// bidiCarryMax bounds the trailing partial escape sequence feed holds for the
// next frame, like mouseModeCarryMax.
const bidiCarryMax = 64

// strKind values for the DCS header states and body; every other string kind is
// its introducer byte, which is above these.
const (
	dcsEnter byte = iota + 1
	dcsParam
	dcsInter
	dcsIgnore
	dcsBody
)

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
// auto `CSI ? 2501 h`) from its %output. Stock tmux does not list them in
// #{pane_private_modes} (the fork does), so there render.Seed cannot replay
// them. On every remote a known tracker value overrides the list's token.
//
// The fork keeps bidi per screen: entering the alternate screen saves and
// clears it, leaving restores it. The published state is the effective value
// for the screen the pane is on. A mode set before the daemon first saw the
// pane stays unknown to the tracker; only the fork's token can supply it.
//
// feed runs under Router.mu; seedBytes is read from the sink pump, so state is
// atomic and the parser fields are not.
type bidiTracker struct {
	state atomic.Uint32

	cur     uint32
	saved   uint32
	screen  bidiScreen
	strKind byte // string being skipped: introducer byte or a dcs* state, 0 outside one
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
		case ']', '_', '^', 'X', 'k':
			t.strKind = b[i+1]
			i += 2
		case 'P':
			t.strKind = dcsEnter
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

// skipString advances past a string body. A DCS header (dcsEnter..dcsIgnore)
// ends on ESC, CAN or SUB like the other strings and moves to the body only
// after its final byte. Inside the DCS body ESC takes the next byte with it
// (the fork's dcs_escape) and only ESC \ ends it, so a doubled ESC \ from a
// tmux passthrough does not; a trailing ESC is carried so an ST split across
// frames lands. In every other string any ESC starts a new escape, so the
// string ends there and the ESC is left for the main loop; CAN and SUB end it
// too, and BEL ends an OSC.
func (t *bidiTracker) skipString(b []byte, i int) int {
	for ; i < len(b); i++ {
		c := b[i]
		if t.strKind == dcsBody {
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
			i++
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
			if t.strKind == ']' {
				t.strKind = 0
				return i + 1
			}
		}
		if t.strKind < dcsBody {
			t.strKind = dcsHeaderNext(t.strKind, c)
		}
	}
	return len(b)
}

// dcsHeaderNext is the fork's dcs_enter/dcs_parameter/dcs_intermediate/
// dcs_ignore tables for a byte that is not ESC, CAN or SUB.
func dcsHeaderNext(kind, c byte) byte {
	switch {
	case kind == dcsIgnore:
		return kind
	case c >= 0x40 && c <= 0x7e:
		return dcsBody
	case c >= 0x20 && c <= 0x2f:
		return dcsInter
	case c < 0x30 || c > 0x3f:
		return kind
	case kind == dcsInter:
		return dcsIgnore
	case kind == dcsEnter && c == ':', kind == dcsParam && (c == ':' || c >= 0x3c):
		return dcsIgnore
	}
	return dcsParam
}

// csi parses the CSI at b[i:] and returns the index after it, following the
// fork's csi_* tables: C0 bytes other than ESC/CAN/SUB run and the sequence
// continues, 0x7f-0xff are ignored, a private marker is valid only as the first
// byte, and an intermediate or a late marker sends the rest to csi_ignore. ok
// is false when the sequence is incomplete.
func (t *bidiTracker) csi(b []byte, i int) (next int, ok bool) {
	const (
		enter = iota
		param
		inter
		ignore
	)
	var params []byte
	private := false
	valid := true
	state := enter
	for j := i + 2; j < len(b); j++ {
		c := b[j]
		switch {
		case c == 0x1b:
			return j, true
		case c == 0x18 || c == 0x1a:
			return j + 1, true
		case c < 0x20 || c > 0x7e:
		case c >= 0x40:
			if valid && (c == 'h' || c == 'l') {
				t.modes(params, private, c == 'h')
			}
			return j + 1, true
		case c <= 0x2f:
			valid = false
			if state != ignore {
				state = inter
			}
		case c >= 0x3c:
			if state != enter {
				valid = false
				state = ignore
				continue
			}
			private = c == '?'
			valid = valid && private
			state = param
		default:
			if state == inter || state == ignore {
				valid = false
				state = ignore
				continue
			}
			state = param
			params = append(params, c)
		}
	}
	return 0, false
}

func (t *bidiTracker) modes(params []byte, private, on bool) {
	var ns []int
	for f := range bytes.SplitSeq(params, []byte{';'}) {
		if len(f) == 0 {
			continue
		}
		if slices.ContainsFunc(f, func(c byte) bool { return c < '0' || c > '9' }) {
			return
		}
		n, err := strconv.Atoi(string(f))
		if err != nil {
			return
		}
		ns = append(ns, n)
	}
	for _, n := range ns {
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
