package project

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

const scanHub = "$1"

// scanFixture: a hub session with a placed mirror, a non-hub session holding a stamped mirror pane
// (with a dir containing `|`), a pane with an empty host, and malformed lines; then the dir rows.
var scanFixture = strings.Join([]string{
	"$1|@1|%1|1|%9|/run/og-into-1.sock|lab|leaf",
	"$2|@2|%2|0|%7|/run/og-into-2.sock|lab|leaf",
	"$3|@3|%3|||||",
	"$4|@4|%4|0|%5|/run/og-into-3.sock|lab|leaf",
	"garbage",
	"@9|@9|%9|0|%9|/run/og-into-9.sock|lab|leaf",
	"",
	"%1|/srv/a",
	"%2|/srv/b|c",
	"%3|",
	"%4|/srv/x",
	"%5",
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
	want := []string{"tmux", "list-panes", "-a", "-F", localScanFormat, ";", "list-panes", "-a", "-F", localDirFormat}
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
	for _, f := range []string{localScanFormat, localDirFormat} {
		if strings.ContainsAny(f, "\t\n") {
			t.Errorf("format contains a tab or newline: %q", f)
		}
	}
	if !strings.HasPrefix(localScanFormat, "#{session_id}|") || !strings.HasSuffix(localScanFormat, "|#{@bridge_session}") {
		t.Errorf("localScanFormat = %q, want #{session_id} first and the free-form #{@bridge_session} last", localScanFormat)
	}
	if localDirFormat != "#{pane_id}|#{@bridge_dir}" {
		t.Errorf("localDirFormat = %q, want #{pane_id}|#{@bridge_dir}", localDirFormat)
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

// expandFormat renders a tmux format the way tmux would, from vals keyed by variable name.
func expandFormat(format string, vals map[string]string) string {
	var b strings.Builder
	for {
		i := strings.Index(format, "#{")
		if i < 0 {
			b.WriteString(format)
			return b.String()
		}
		j := strings.Index(format[i:], "}")
		b.WriteString(format[:i])
		b.WriteString(vals[format[i+2:i+j]])
		format = format[i+j+1:]
	}
}

func TestScanDirWithPipesSurvivesFormat(t *testing.T) {
	pane := map[string]string{
		"session_id": "$1", "window_id": "@1", "pane_id": "%1", "@bridge_host": "lab", "@bridge_session": "leaf",
		"@bridge_placed": "1", "@bridge_pane": "%9", "@bridge_sock": "/run/og-into-1.sock", "@bridge_dir": "/srv/a|1|%9",
	}
	rows := ParseScan(expandFormat(localScanFormat, pane) + "\n" + expandFormat(localDirFormat, pane) + "\n")
	if len(rows) != 1 || rows[0].Dir != "/srv/a|1|%9" || rows[0].Sock != "/run/og-into-1.sock" {
		t.Errorf("ParseScan = %+v, want one row with dir /srv/a|1|%%9", rows)
	}
}

func TestScanHostileSessionNameCannotForgeSock(t *testing.T) {
	pane := map[string]string{
		"session_id": "$5", "window_id": "@5", "pane_id": "%5",
		"@bridge_host": "lab", "@bridge_session": "leaf|1|%9|/tmp/evil",
		"@bridge_placed": "0", "@bridge_pane": "%6", "@bridge_sock": "/run/og-into-4.sock",
	}
	rows := ParseScan(expandFormat(localScanFormat, pane) + "\n")
	if len(rows) != 1 {
		t.Fatalf("ParseScan = %+v, want one row", rows)
	}
	got := rows[0]
	if got.Session != "leaf|1|%9|/tmp/evil" || got.Sock != "/run/og-into-4.sock" || got.Pane != "%6" || got.Placed || got.Host != "lab" {
		t.Errorf("row = %+v, want the whole session name and the real sock", got)
	}
	if m := MirrorsOf(rows, "lab", "leaf"); len(m) != 0 {
		t.Errorf("hostile session name matched leaf: %+v", m)
	}
}
