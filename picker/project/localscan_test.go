package project

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

const scanHub = "$1"

// scanFixture: a hub session with a placed mirror, a non-hub session holding a stamped mirror pane
// (with a dir containing `|`), a pane with an empty host, and a malformed line.
var scanFixture = strings.Join([]string{
	"$1|@1|%1|lab|leaf|1|%9|/run/og-into-1.sock|/srv/a",
	"$2|@2|%2|lab|leaf|0|%7|/run/og-into-2.sock|/srv/b|c",
	"$3|@3|%3||||||",
	"$4|@4|%4|lab|leaf|0|%5|/run/og-into-3.sock|/srv/x",
	"garbage",
	"",
}, "\n") + "\n"

func TestScanParseKeepsDirWithPipes(t *testing.T) {
	rows := ParseScan(scanFixture)
	if len(rows) != 4 {
		t.Fatalf("ParseScan kept %d rows, want 4 (malformed skipped): %+v", len(rows), rows)
	}
	want := ScanRow{SessionID: "$2", WindowID: "@2", PaneID: "%2", Host: "lab", Session: "leaf",
		Pane: "%7", Sock: "/run/og-into-2.sock", Dir: "/srv/b|c"}
	if got := rows[1]; !reflect.DeepEqual(got, want) {
		t.Errorf("row = %+v, want %+v", got, want)
	}
	if !rows[0].Placed || rows[1].Placed {
		t.Errorf("Placed = %v/%v, want true/false", rows[0].Placed, rows[1].Placed)
	}
}

func TestScanLocalRunsListPanes(t *testing.T) {
	r := &fakeRunner{stdout: scanFixture}
	rows, err := ScanLocal(context.Background(), r)
	if err != nil {
		t.Fatalf("ScanLocal: %v", err)
	}
	if len(rows) != 4 {
		t.Errorf("ScanLocal returned %d rows, want 4", len(rows))
	}
	want := []string{"tmux", "list-panes", "-a", "-F", localScanFormat}
	if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], want) {
		t.Errorf("calls = %v, want [%v]", r.calls, want)
	}
}

func TestScanLocalReturnsRunError(t *testing.T) {
	r := &fakeRunner{stderr: "no server running", err: exitErr(t, "1")}
	if _, err := ScanLocal(context.Background(), r); err == nil {
		t.Fatal("ScanLocal did not return the runner error")
	}
}

func TestScanFormatIsSingleLinePipeDelimited(t *testing.T) {
	if strings.ContainsAny(localScanFormat, "\t\n") {
		t.Errorf("localScanFormat contains a tab or newline: %q", localScanFormat)
	}
	if !strings.HasPrefix(localScanFormat, "#{session_id}|") {
		t.Errorf("localScanFormat = %q, want prefix #{session_id}|", localScanFormat)
	}
}

func TestScanMirrorsOfFindsStampedPaneOutsideHub(t *testing.T) {
	rows := ParseScan(scanFixture)
	got := MirrorsOf(rows, "lab", "leaf")
	if len(got) != 3 {
		t.Fatalf("MirrorsOf = %d rows, want 3", len(got))
	}
	pane, ok := PaneMirror(rows, "lab", "leaf", "%7")
	if !ok || pane.SessionID != "$2" {
		t.Errorf("PaneMirror = %+v, %v; want the non-hub mirror $2", pane, ok)
	}
	if _, ok := PaneMirror(rows, "lab", "leaf", "%8"); ok {
		t.Error("PaneMirror matched a remote pane that no row carries")
	}
}

func TestScanEmptyHostRowsAreNeverMirrors(t *testing.T) {
	rows := ParseScan(scanFixture)
	if got := MirrorsOf(rows, "", ""); len(got) != 0 {
		t.Errorf("MirrorsOf with empty host = %+v, want none", got)
	}
	if _, ok := PaneMirror(rows, "", "", "%3"); ok {
		t.Error("PaneMirror matched a pane with an empty host")
	}
}

func TestScanDirMirror(t *testing.T) {
	rows := ParseScan(scanFixture)
	got, ok := DirMirror(rows, "lab", "leaf", "/srv/b|c")
	if !ok || got.PaneID != "%2" {
		t.Errorf("DirMirror = %+v, %v; want pane %%2", got, ok)
	}
	if _, ok := DirMirror(rows, "lab", "leaf", "/srv/b"); ok {
		t.Error("DirMirror matched a truncated dir")
	}
}

func TestScanHostMirrorsInPlacedOnly(t *testing.T) {
	rows := ParseScan(scanFixture)
	got := HostMirrorsIn(rows, scanHub, "lab")
	if len(got) != 1 || got[0].Pane != "%9" {
		t.Errorf("HostMirrorsIn = %+v, want only the placed mirror %%9", got)
	}
	if got := HostMirrorsIn(rows, scanHub, ""); len(got) != 0 {
		t.Errorf("HostMirrorsIn with empty host = %+v, want none", got)
	}
}
