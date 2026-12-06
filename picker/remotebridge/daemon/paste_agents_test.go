package daemon

import (
	"testing"

	"github.com/noamsto/tmux-og/picker/agentdetect/manifest"
)

// Every agent whose manifest names an image_paste mode is intercepted, and the
// path insert is the exact bytes send-keys'd (path plus a trailing space).
func TestHandleSwallowsOnEveryImagePasteAgent(t *testing.T) {
	for _, proc := range []string{"claude", "pi", "agy", "cursor-agent", "grok", "agent-host", ".claude-wrapped"} {
		t.Run(proc, func(t *testing.T) {
			f := newPasteFixture()
			f.h.procFor = func(string) (string, error) { return proc, nil }
			if got := f.h.handle("%1", []byte("\x16")); len(got) != 0 {
				t.Fatalf("handle forwarded the byte instead of pasting: %q", got)
			}
			sent, notified := f.awaitOutcome(t)
			if notified != "" {
				t.Fatalf("unexpected notify: %q", notified)
			}
			if want := sendKeysCmd(f0path + " "); sent != want {
				t.Errorf("sent %q, want %q", sent, want)
			}
		})
	}
}

func TestPasteInsertPathMode(t *testing.T) {
	if got := string(pasteInsert(pasteModePath, "/tmp/og-paste-ab/img.png")); got != "/tmp/og-paste-ab/img.png " {
		t.Errorf("pasteInsert = %q", got)
	}
}

// codex is a detected agent with no image_paste: an image on the clipboard is
// forwarded with a notify naming it, a text clipboard stays silent.
func TestHandleForwardsOnAgentWithoutImagePaste(t *testing.T) {
	f := newPasteFixture()
	f.h.procFor = func(string) (string, error) { return "codex", nil }
	in := []byte("\x16")
	if got := f.h.handle("%1", in); string(got) != string(in) {
		t.Fatalf("codex pane: handle dropped the byte: %q", got)
	}
	msg := f.awaitNotify(t)
	if want := pasteForwardedMsg + "codex has no image paste"; msg != want {
		t.Errorf("notify = %q, want %q", msg, want)
	}
}

func TestHandleSilentOnAgentWithoutImagePasteAndTextClipboard(t *testing.T) {
	f := newPasteFixture()
	f.h.procFor = func(string) (string, error) { return "codex", nil }
	f.h.probeClipboard = func() (clipboardProbe, bool, error) { return clipboardProbe{}, false, nil }
	in := []byte("\x16")
	if got := f.h.handle("%1", in); string(got) != string(in) {
		t.Fatalf("handle dropped the byte: %q", got)
	}
	f.assertNoNotify(t)
}

// The manifest field and the daemon must agree: an agent naming a mode the
// daemon does not implement would silently never paste.
func TestManifestPasteModesImplemented(t *testing.T) {
	ms, err := manifest.Load()
	if err != nil {
		t.Fatal(err)
	}
	var withMode int
	for _, m := range ms {
		if m.ImagePaste == "" {
			continue
		}
		withMode++
		if !pasteModes[m.ImagePaste] {
			t.Errorf("manifest %s: image_paste = %q, not implemented by the daemon", m.ID, m.ImagePaste)
		}
		for _, c := range m.MatchCommands {
			if agent, mode := pasteGate(c); agent != m.ID || mode != m.ImagePaste {
				t.Errorf("pasteGate(%q) = %q, %q; want %q, %q", c, agent, mode, m.ID, m.ImagePaste)
			}
		}
	}
	if withMode == 0 {
		t.Fatal("no manifest names an image_paste mode")
	}
}

func TestPasteGateNonAgent(t *testing.T) {
	for _, proc := range []string{"fish", "bash", "nvim", ""} {
		if agent, mode := pasteGate(proc); agent != "" || mode != "" {
			t.Errorf("pasteGate(%q) = %q, %q; want non-agent", proc, agent, mode)
		}
	}
}

// A wrapped codex reports the manifest id, not the raw wrapped name.
func TestHandleNotifyNamesManifestAgent(t *testing.T) {
	f := newPasteFixture()
	f.h.procFor = func(string) (string, error) { return ".codex-wrapped", nil }
	f.h.handle("%1", []byte("\x16"))
	if msg, want := f.awaitNotify(t), pasteForwardedMsg+"codex has no image paste"; msg != want {
		t.Errorf("notify = %q, want %q", msg, want)
	}
}
