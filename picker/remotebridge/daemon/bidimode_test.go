package daemon

import (
	"bytes"
	"testing"
)

func TestBidiTracker(t *testing.T) {
	const (
		directOn  = "\x1b[8h"
		directOff = "\x1b[8l"
		autoOn    = "\x1b[?2501h"
		autoOff   = "\x1b[?2501l"
		altOn     = "\x1b[?1049h"
		altOff    = "\x1b[?1049l"
	)
	tests := []struct {
		name  string
		feeds []string
		want  string
	}{
		{"never seen", []string{"hello"}, ""},
		{"direct set", []string{directOn}, directOn},
		{"direct reset", []string{directOn, directOff}, directOff},
		{"auto set", []string{autoOn}, autoOn},
		{"auto reset", []string{autoOn, autoOff}, autoOff},
		{"both", []string{"\x1b[8h\x1b[?2501h"}, directOn + autoOn},
		{"combined params", []string{"\x1b[4;8h"}, directOn},
		{"combined private params", []string{"\x1b[?25;2501l"}, autoOff},
		{"DECARM is not BDSM", []string{"\x1b[?8h"}, ""},
		{"private 2501 is not direct", []string{autoOn}, autoOn},
		{"query ignored", []string{"\x1b[?2501$p"}, ""},
		{"RIS clears", []string{directOn + autoOn + "\x1bc"}, directOff + autoOff},
		{"DECSTR is dropped by the fork", []string{directOn + autoOn + "\x1b[!p"}, directOn + autoOn},
		{"alt enter hides main value", []string{altOff + directOn + altOn}, directOff + autoOff},
		{"alt leave restores", []string{altOff + directOn + altOn + altOff}, directOn},
		{"alt toggle while in alt", []string{altOff + altOn + directOn}, directOn + autoOff},
		{"alt toggle dropped on leave", []string{altOff + autoOn + altOn + directOn + altOff}, autoOn},
		{"47 and 1047 count", []string{altOff + directOn + "\x1b[?47h"}, directOff + autoOff},
		{"enter from unknown keeps known off", []string{directOff + altOn}, directOff},
		{"enter from unknown forgets known on", []string{directOn + altOn}, ""},
		{"leave from unknown forgets", []string{directOn + altOff}, ""},
		{"alt enter twice is idempotent", []string{altOff + directOn + altOn + altOn + altOff}, directOn},
		{"OSC ended by ESC starts a new escape", []string{"\x1b]0;\x1b[8h\x07"}, directOn},
		{"OSC body ended by ST", []string{"\x1b]0;x\x1b\\\x1b[8h"}, directOn},
		{"APC ended by ESC starts a new escape", []string{"\x1b_Gf=100;\x1b[?2501h"}, autoOn},
		{"DCS body ignored", []string{"\x1bPq\x1b[8h\x1b\\"}, ""},
		{"doubled ST does not end DCS", []string{"\x1bPq\x1b\x1b\\\x1b[8h\x1b\\"}, ""},
		{"doubled ST split across feeds", []string{"\x1bPq\x1b", "\x1b\\\x1b[8h\x1b\\"}, ""},
		{"ESC ends DCS header", []string{"\x1bP\x1b[8h"}, directOn},
		{"ESC ends DCS ignore state", []string{"\x1bP1:\x1b[8h"}, directOn},
		{"CAN ends DCS header", []string{"\x1bP\x18\x1b[8h"}, directOn},
		{"C0 in CSI runs and continues", []string{"\x1b[8\rh"}, directOn},
		{"C1 byte in CSI is ignored", []string{"\x1b[8\x9bh"}, directOn},
		{"CAN aborts CSI", []string{"\x1b[8\x18h"}, ""},
		{"ESC aborts CSI", []string{"\x1b[8\x1b[?2501h"}, autoOn},
		{"sign is not a digit", []string{"\x1b[+8h"}, ""},
		{"late private marker ignores CSI", []string{"\x1b[8;?2501h"}, ""},
		{"non-? marker ignores CSI", []string{"\x1b[>8h"}, ""},
		{"intermediate ignores CSI", []string{"\x1b[8 h"}, ""},
		{"invalid field rejects whole CSI", []string{"\x1b[8;4:1h"}, ""},
		{"long DECSET list", []string{"\x1b[?1000;1002;1006;2004;1004;2501h"}, autoOn},
		{"title ended by ESC starts a new escape", []string{"\x1bkname\x1b[8h"}, directOn},
		{"CAN ends OSC", []string{"\x1b]0;a\x18\x1b[8h"}, directOn},
		{"SUB ends title", []string{"\x1bka\x1a\x1b[8h"}, directOn},
		{"CAN does not end DCS", []string{"\x1bPq\x18\x1b[8h\x1b\\"}, ""},
		{"text after string body counts", []string{"\x1b]0;t\x07\x1b[8h"}, directOn},
		{"string split across feeds", []string{"\x1b]0;a", "[8h\x07"}, ""},
		{"string ended by ESC across feeds", []string{"\x1b]0;a", "\x1b[8h"}, directOn},
		{"ST split across feeds", []string{"\x1b]0;a\x1b", "\\\x1b[8h"}, directOn},
		{"DCS ST split across feeds", []string{"\x1bPq\x1b", "\\\x1b[8h"}, directOn},
		{"ESC then other byte", []string{"\x1b7\x1b[8h"}, directOn},
		{"malformed long tail dropped", []string{"\x1b[" + string(bytes.Repeat([]byte("1"), 64)), "h\x1b[8h"}, directOn},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var tr bidiTracker
			for _, f := range tt.feeds {
				tr.feed([]byte(f))
			}
			if got := string(tr.seedBytes()); got != tt.want {
				t.Errorf("seedBytes() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBidiTrackerSplitAtEveryOffset(t *testing.T) {
	tests := []struct{ in, want string }{
		{"ab\x1b[4;8hcd\x1b[?2501h\x1b]0;x\x07\x1bPq\x1b\x1b\\\x1b[8l\x1b\\", "\x1b[8h\x1b[?2501h"},
		{"\x1b[?1000;1002;1006;2004;1004;2501h", "\x1b[?2501h"},
		{"\x1bP1:\x1b[8h", "\x1b[8h"},
	}
	for _, tt := range tests {
		for cut := 0; cut <= len(tt.in); cut++ {
			var tr bidiTracker
			tr.feed([]byte(tt.in[:cut]))
			tr.feed([]byte(tt.in[cut:]))
			if got := string(tr.seedBytes()); got != tt.want {
				t.Errorf("%q cut %d: seedBytes() = %q, want %q", tt.in, cut, got, tt.want)
			}
		}
	}
}

func TestBidiTrackerNilSeedsNothing(t *testing.T) {
	var tr *bidiTracker
	if got := tr.seedBytes(); len(got) != 0 {
		t.Errorf("nil seedBytes() = %q, want empty", got)
	}
}
