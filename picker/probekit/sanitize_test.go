package probekit

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

var statusTextCases = []struct {
	name, in, want string
}{
	{"csi", "\x1b[31mred\x1b[0m", "red"},
	{"osc bel", "a\x1b]0;t\x07b", "ab"},
	{"osc st", "a\x1b]8;;u\x1b\\b", "ab"},
	{"two-byte esc", "a\x1bcb", "ab"},
	{"c1 csi", "a\u009b31mb", "a31mb"},
	{"bidi", "a\u202eb\u2066c", "abc"},
	{"bidi rlm", "a\u200fb", "ab"},
	{"bidi alm", "a\u061cb", "ab"},
	{"bidi lrm", "a\u200eb", "ab"},
	{"whitespace collapse", "a\n\t b", "a b"},
	{"trim", "  a  ", "a"},
	{"cap", strings.Repeat("x", 300), strings.Repeat("x", 200)},
	{"cap counts collapsed spaces", strings.Repeat("ab \n", 100), strings.Repeat("ab ", 66) + "ab"},
	{"plain unicode", "héllo ✓", "héllo ✓"},
}

func TestSanitizeStatusText(t *testing.T) {
	for _, tc := range statusTextCases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeStatusText(tc.in)
			if got != tc.want {
				t.Errorf("SanitizeStatusText(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if n := utf8.RuneCountInString(got); n > 200 {
				t.Errorf("len = %d runes, want <= 200", n)
			}
		})
	}
}

func TestSanitizeTextKeepsLongInputWhole(t *testing.T) {
	in := strings.Repeat("0123456789", 100)
	if got := SanitizeText(in, 4096); got != in {
		t.Errorf("SanitizeText kept %d runes, want all 1000", utf8.RuneCountInString(got))
	}
}

func TestSanitizeTextStripsTerminalControls(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"csi", "a\x1b[1;31mb\x1b[0mc", "abc"},
		{"osc bel", "a\x1b]0;title\x07b", "ab"},
		{"osc st", "a\x1b]8;;u\x1b\\b", "ab"},
		{"c0 bel and nul", "a\x07\x00b", "ab"},
		{"c1 csi", "a\u009b31mb", "a31mb"},
		{"c1 osc", "a\u009d0;t\u009cb", "a0;tb"},
		{"bidi override", "a\u202eb\u2066c\u2069d", "abcd"},
		{"bidi marks", "a\u200fb\u200ec\u061cd", "abcd"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeText(tc.in, 4096); got != tc.want {
				t.Errorf("SanitizeText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSanitizeTextCollapsesWhitespace(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"newlines", "a\n\nb", "a b"},
		{"mixed run", "a \r\n\t b", "a b"},
		{"leading and trailing", "\n\ta\n", "a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeText(tc.in, 4096); got != tc.want {
				t.Errorf("SanitizeText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSanitizeStatusTextMatchesSanitizeText(t *testing.T) {
	for _, tc := range statusTextCases {
		t.Run(tc.name, func(t *testing.T) {
			want := SanitizeText(tc.in, StatusTextMaxRunes)
			if got := SanitizeStatusText(tc.in); got != want {
				t.Errorf("SanitizeStatusText(%q) = %q, SanitizeText(_, %d) = %q", tc.in, got, StatusTextMaxRunes, want)
			}
		})
	}

	data, err := os.ReadFile("testdata/strip-escapes.tsv")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		fields := strings.Split(line, "\t")
		in := unquoteFixtureField(t, fields[1])
		t.Run("fixture "+fields[0], func(t *testing.T) {
			if got, want := SanitizeStatusText(in), SanitizeText(in, StatusTextMaxRunes); got != want {
				t.Errorf("SanitizeStatusText(%q) = %q, SanitizeText(_, %d) = %q", in, got, StatusTextMaxRunes, want)
			}
		})
	}
}

func TestDisplayName(t *testing.T) {
	raw := "a\x1b[31mb\x07c\u202ed" + strings.Repeat("x", 100)
	got := DisplayName(raw)
	if want := TruncateCells(SanitizeStatusText(raw), 40); got != want {
		t.Fatalf("DisplayName = %q, want %q", got, want)
	}
	if strings.ContainsAny(got, "\x1b\x07\u202e") {
		t.Fatalf("DisplayName left a control in %q", got)
	}
}
