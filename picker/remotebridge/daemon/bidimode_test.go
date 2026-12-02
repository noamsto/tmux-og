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
		{"OSC body ignored", []string{"\x1b]0;[8h\x07"}, ""},
		{"OSC ended by ESC starts a new escape", []string{"\x1b]0;\x1b[8h\x07"}, directOn},
		{"OSC body ended by ST", []string{"\x1b]0;x\x1b\\\x1b[8h"}, directOn},
		{"APC body ignored", []string{"\x1b_Gf=100;[?2501h\x1b\\"}, ""},
		{"APC ended by ESC starts a new escape", []string{"\x1b_Gf=100;\x1b[?2501h"}, autoOn},
		{"DCS body ignored", []string{"\x1bPq\x1b[8h\x1b\\"}, ""},
		{"title body ignored", []string{"\x1bkname[8h\x1b\\"}, ""},
		{"title ended by ESC starts a new escape", []string{"\x1bkname\x1b[8h"}, directOn},
		{"BEL does not end APC", []string{"\x1b_a\x07[8h\x1b\\"}, ""},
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
	const in = "ab\x1b[4;8hcd\x1b[?2501h\x1b]0;x\x07"
	const want = "\x1b[8h\x1b[?2501h"
	for cut := 0; cut <= len(in); cut++ {
		var tr bidiTracker
		tr.feed([]byte(in[:cut]))
		tr.feed([]byte(in[cut:]))
		if got := string(tr.seedBytes()); got != want {
			t.Errorf("cut %d: seedBytes() = %q, want %q", cut, got, want)
		}
	}
}

func TestBidiTrackerNilSeedsNothing(t *testing.T) {
	var tr *bidiTracker
	if got := tr.seedBytes(); len(got) != 0 {
		t.Errorf("nil seedBytes() = %q, want empty", got)
	}
}
