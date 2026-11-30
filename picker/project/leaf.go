package project

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Leaf states a leaf script reports.
const (
	LeafAbsent  = "absent"
	LeafForeign = "foreign"
	LeafPresent = "present"
	LeafCreated = "created"
)

// LeafWindow is one window of a leaf session: its first pane, the window-scoped @git_root and
// that pane's current path.
type LeafWindow struct {
	ID, FirstPane, GitRoot, Cwd string
}

// LeafState is what a leaf script found or created on a host.
type LeafState struct {
	Kind        string
	Window      string // the window of a created leaf or new window
	Pane        string // its first pane
	StampFailed bool   // the @git_root stamp failed; routing falls back to the pane cwd
	Windows     []LeafWindow
}

// WindowFor picks the leaf window showing path: by @git_root, else a window with no @git_root whose
// first pane is in path. A window whose @git_root names another path never matches by cwd.
func (s LeafState) WindowFor(path string) (LeafWindow, bool) {
	for _, w := range s.Windows {
		if w.GitRoot == path {
			return w, true
		}
	}
	for _, w := range s.Windows {
		if w.GitRoot == "" && w.Cwd == path {
			return w, true
		}
	}
	return LeafWindow{}, false
}

// shQuote single-quotes s for POSIX sh.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isPaneID(s string) bool {
	return len(s) > 1 && s[0] == '%' && allBytes(s[1:], isDigit)
}

func isSessionNameByte(c byte) bool { return isAlnum(c) || c == '_' || c == '-' }

func validLeaf(s string) bool { return s != "" && allBytes(s, isSessionNameByte) }

func validKey(s string) bool { return s != "" && allBytes(s, isKeyByte) }

// remotePreamble resolves tmux and the socket dir on the remote and defines t. A non-empty tmpdir
// is the caller's OG_REMOTE_TMPDIR literal. tmux gets /dev/null as stdin so it cannot read the
// script that sh -s is still consuming.
func remotePreamble(tmpdir string) (string, error) {
	if tmpdir != "" && !SafePath(tmpdir) {
		return "", fmt.Errorf("unsafe remote tmpdir %q", tmpdir)
	}
	dir := `case "$(uname -s)" in Darwin) tmpdir=/tmp ;; *) tmpdir=/run/user/$(id -u) ;; esac`
	if tmpdir != "" {
		dir = "tmpdir=" + shQuote(tmpdir)
	}
	return `tmux_bin=$(command -v tmux 2>/dev/null || echo /etc/profiles/per-user/$(id -un)/bin/tmux)
` + dir + `
t() { env TMUX_TMPDIR="$tmpdir" "$tmux_bin" "$@" </dev/null; }
`, nil
}

const stampRoot = `t set-option -w -t "$w" @git_root "$path" || echo stampfail
echo "created|$out"
`

const leafProbe = `sid=$(t display-message -p -t "=$leaf:" '#{session_id}' 2>/dev/null)
case "$sid" in
	'$'[0-9]*) ;;
	*)
`

const leafReport = `esac
stamp=$(t show-options -qv -t "$sid" @og_project_leaf)
[ "$stamp" = "$key" ] || { echo foreign; exit 0; }
echo present
t list-panes -s -t "$sid" -F 'W|#{window_id}|#{pane_id}|#{pane_index}|#{@git_root}|#{pane_current_path}'
`

const listWindowPanes = `t list-panes -t "$win" -F 'P|#{pane_id}' 2>/dev/null || :
`

// leafInspectScript reports whether the leaf session exists on a host, is stamped with key, and
// lists its windows. It never creates anything.
func leafInspectScript(tmpdir, leaf, key string) (string, error) {
	if !validLeaf(leaf) || !validKey(key) {
		return "", errors.New("unsafe leaf script argument")
	}
	return leafScript(tmpdir, leaf, key, "", "\t\techo absent\n\t\texit 0\n")
}

// leafCreateScript inspects the leaf session and, when it is absent, creates it with path as its
// first window. The `\;` is an unquoted escaped semicolon: sh hands tmux a lone `;` argument,
// which tmux reads as a command separator, so the stamp lands in the same invocation.
func leafCreateScript(tmpdir, leaf, key, path string) (string, error) {
	if !validLeaf(leaf) || !validKey(key) || !SafePath(path) {
		return "", errors.New("unsafe leaf script argument")
	}
	absent := "\t\t" +
		`out=$(t new-session -d -P -F '#{window_id}|#{pane_id}' -s "$leaf" -c "$path" \; set-option -t "$leaf:" @og_project_leaf "$key") || exit 3` +
		"\n\t\t\tw=${out%%|*}\n\t\t\t" + stampRoot + "\t\texit 0\n"
	return leafScript(tmpdir, leaf, key, "path="+shQuote(path)+"\n", absent)
}

// leafScript assembles the shared script around absent, the case body for a missing session; its
// arguments are already validated.
func leafScript(tmpdir, leaf, key, pathLine, absent string) (string, error) {
	pre, err := remotePreamble(tmpdir)
	if err != nil {
		return "", err
	}
	return "leaf=" + shQuote(leaf) + "\nkey=" + shQuote(key) + "\n" + pathLine + pre +
		leafProbe + absent + leafReport, nil
}

// newWindowScript adds a window running in path to an existing leaf and stamps its @git_root.
func newWindowScript(tmpdir, leaf, path string) (string, error) {
	if !validLeaf(leaf) || !SafePath(path) {
		return "", errors.New("unsafe leaf script argument")
	}
	pre, err := remotePreamble(tmpdir)
	if err != nil {
		return "", err
	}
	return "leaf=" + shQuote(leaf) + "\npath=" + shQuote(path) + "\n" + pre +
		`out=$(t new-window -d -P -F '#{window_id}|#{pane_id}' -t "=$leaf:" -c "$path") || exit 3
w=${out%%|*}
` + stampRoot, nil
}

// windowPanesScript lists the pane ids of one remote window. A missing window or server exits 0
// with no rows, so the caller reports the window as gone; ssh's own failure stays a runner error.
func windowPanesScript(tmpdir, win string) (string, error) {
	if !isWindowID(win) {
		return "", errors.New("unsafe window id")
	}
	pre, err := remotePreamble(tmpdir)
	if err != nil {
		return "", err
	}
	return "win=" + shQuote(win) + "\n" + pre + listWindowPanes, nil
}

func createdIDs(line string) (win, pane string, err error) {
	win, pane, ok := strings.Cut(strings.TrimPrefix(line, "created|"), "|")
	if !ok || !isWindowID(win) || !isPaneID(pane) {
		return "", "", fmt.Errorf("malformed created line %q", line)
	}
	return win, pane, nil
}

// parseCreated reads the output of newWindowScript.
func parseCreated(out string) (LeafState, error) {
	st, err := parseLeaf(out)
	if err != nil {
		return LeafState{}, err
	}
	if st.Kind != LeafCreated {
		return LeafState{}, errors.New("no created line in script output")
	}
	return st, nil
}

// parseLeaf reads the output of leafInspectScript and leafCreateScript. Unknown lines are ignored; a window row keeps its
// lowest-index pane.
func parseLeaf(out string) (LeafState, error) {
	var st LeafState
	pos := map[string]int{}   // window id -> position in st.Windows
	first := map[string]int{} // window id -> lowest pane_index seen
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case line == LeafAbsent, line == LeafForeign, line == LeafPresent:
			st.Kind = line
		case line == "stampfail":
			st.StampFailed = true
		case strings.HasPrefix(line, "created|"):
			w, p, err := createdIDs(line)
			if err != nil {
				return LeafState{}, err
			}
			st.Kind, st.Window, st.Pane = LeafCreated, w, p
		case strings.HasPrefix(line, "W|"):
			f := strings.SplitN(line, "|", 6)
			if len(f) != 6 || !isWindowID(f[1]) || !isPaneID(f[2]) {
				continue
			}
			n, err := strconv.Atoi(f[3])
			if err != nil {
				continue
			}
			w := LeafWindow{ID: f[1], FirstPane: f[2], GitRoot: f[4], Cwd: f[5]}
			i, seen := pos[w.ID]
			switch {
			case !seen:
				pos[w.ID], first[w.ID] = len(st.Windows), n
				st.Windows = append(st.Windows, w)
			case n < first[w.ID]:
				first[w.ID] = n
				st.Windows[i] = w
			}
		}
	}
	if st.Kind == "" {
		return LeafState{}, errors.New("no leaf state in script output")
	}
	return st, nil
}

// parsePanes reads the output of windowPanesScript; an empty result means the window is gone.
func parsePanes(out string) []string {
	var panes []string
	for line := range strings.SplitSeq(out, "\n") {
		if p, ok := strings.CutPrefix(line, "P|"); ok && isPaneID(p) {
			panes = append(panes, p)
		}
	}
	return panes
}
