package controlmode

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/streams/*.golden.json from the current parser")

// goldenLine is one Reader.Next result as recorded in a golden file.
type goldenLine struct {
	Kind  string   `json:"kind"`
	Pane  string   `json:"pane"`
	Args  []string `json:"args"`
	Data  string   `json:"data"`
	Flags int      `json:"flags"`
	Err   string   `json:"err"`
}

var kindNames = map[Kind]string{
	Other:                "Other",
	Output:               "Output",
	Begin:                "Begin",
	End:                  "End",
	Error:                "Error",
	WindowClose:          "WindowClose",
	Exit:                 "Exit",
	LayoutChange:         "LayoutChange",
	WindowAdd:            "WindowAdd",
	WindowRenamed:        "WindowRenamed",
	SessionWindowChanged: "SessionWindowChanged",
	SessionChanged:       "SessionChanged",
	WindowPaneChanged:    "WindowPaneChanged",
	Pause:                "Pause",
	Continue:             "Continue",
	SubscriptionChanged:  "SubscriptionChanged",
	ClientDetached:       "ClientDetached",
	ClientSessionChanged: "ClientSessionChanged",
}

// TestCorpusKindNamesComplete fails when a Kind is inserted before
// ClientSessionChanged without a name here. A Kind appended after it is only
// caught by replay, when a stream produces it, so add a stream with it.
func TestCorpusKindNamesComplete(t *testing.T) {
	if got, want := len(kindNames), int(ClientSessionChanged)+1; got != want {
		t.Fatalf("kindNames has %d entries, want %d: add the new Kind", got, want)
	}
}

// replay feeds a stream to a Reader and records every Line. A sibling
// <name>.lift file switches SetLiftInBlock on.
func replay(t *testing.T, streamPath string) []goldenLine {
	t.Helper()
	raw, err := os.ReadFile(streamPath)
	if err != nil {
		t.Fatal(err)
	}
	rd := NewReader(bytes.NewReader(raw))
	liftPath := strings.TrimSuffix(streamPath, ".stream") + ".lift"
	if _, err := os.Stat(liftPath); err == nil {
		rd.SetLiftInBlock(true)
	}
	got := []goldenLine{}
	for {
		l, ok := rd.Next()
		if !ok {
			return got
		}
		name, known := kindNames[l.Kind]
		if !known {
			t.Fatalf("Kind %d has no name in kindNames", l.Kind)
		}
		g := goldenLine{Kind: name, Pane: l.Pane, Args: l.Args, Data: string(l.Data), Flags: l.Flags}
		if g.Args == nil {
			g.Args = []string{}
		}
		if l.Err != nil {
			g.Err = l.Err.Error()
		}
		got = append(got, g)
	}
}

func marshalGolden(t *testing.T, lines []goldenLine) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(lines); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCorpus(t *testing.T) {
	streams, err := filepath.Glob(filepath.Join("testdata", "streams", "*.stream"))
	if err != nil {
		t.Fatal(err)
	}
	if len(streams) == 0 {
		t.Fatal("no streams in testdata/streams")
	}
	for _, path := range streams {
		name := strings.TrimSuffix(filepath.Base(path), ".stream")
		t.Run(name, func(t *testing.T) {
			got := marshalGolden(t, replay(t, path))
			goldenPath := strings.TrimSuffix(path, ".stream") + ".golden.json"
			if *update {
				if err := os.WriteFile(goldenPath, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(goldenPath)
			if err != nil {
				t.Fatalf("missing golden (record with -update): %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("golden mismatch for %s\n got: %s\nwant: %s", name, got, want)
			}
		})
	}
}
