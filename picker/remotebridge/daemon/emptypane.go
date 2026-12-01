package daemon

import (
	"strconv"
	"strings"
)

// emptyPaneSupported reports whether the local server's `new-window` takes
// `-E` (a pane running no program, so no process idles in it). It asks the
// live server on every call: the resident server may predate the rebuilt
// binary (#407), and LocalTmuxOut's error carries no stderr to match an
// "unknown flag" on. Any failure or unparsable reply means false, so the
// caller falls back to a `sleep` placeholder.
func emptyPaneSupported(cfg Config) bool {
	out, err := cfg.LocalTmuxOut("display-message", "-p", "-F", "#{version}")
	return err == nil && newWindowTakesE(strings.TrimSpace(out))
}

// newWindowTakesE parses a tmux `#{version}`: `-E` shipped in release 3.8, and
// a `next-X.Y` development build has it from 3.9 on (`next-3.8` predates it, as
// do 3.8 release candidates).
func newWindowTakesE(v string) bool {
	rest, next := strings.CutPrefix(v, "next-")
	major, rest, ok := leadingInt(rest)
	if !ok {
		return false
	}
	rest, ok = strings.CutPrefix(rest, ".")
	if !ok {
		return false
	}
	minor, rest, ok := leadingInt(rest)
	if !ok {
		return false
	}
	if next {
		return major > 3 || major == 3 && minor >= 9
	}
	// Release suffix: empty or one letter ("3.8a"); "-rc1" and the like are not.
	if len(rest) > 1 || len(rest) == 1 && (rest[0] < 'a' || rest[0] > 'z') {
		return false
	}
	return major > 3 || major == 3 && minor >= 8
}

// leadingInt splits a leading run of digits off s.
func leadingInt(s string) (n int, rest string, ok bool) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	n, err := strconv.Atoi(s[:i])
	return n, s[i:], err == nil
}

// placeholderArgs is the `new-window` argv for a placeholder window, from the
// subcommand through its target: an empty pane where the server allows one,
// else one that sleeps. setupWindow respawns it into the first renderer
// either way.
func placeholderArgs(cfg Config, target string) []string {
	if emptyPaneSupported(cfg) {
		return []string{"new-window", "-E", "-d", "-P", "-F", "#{window_id}", "-a", "-t", target}
	}
	return []string{"new-window", "-d", "-P", "-F", "#{window_id}", "-a", "-t", target, "--", "sleep", "2147483647"}
}
