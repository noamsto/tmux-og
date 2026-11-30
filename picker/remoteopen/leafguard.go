package remoteopen

import "regexp"

var sidRe = regexp.MustCompile(`^\$[0-9]+$`)

// leafGuard refuses an open that would mirror a project leaf or hub behind
// og project's back. An unresolved session id allows the open: it cannot tell
// a stamp read that failed from a session with no stamp.
func leafGuard(o Opts, pr probeResult) error {
	if !sidRe.MatchString(pr.SID) {
		return nil
	}
	where := o.Host + "/" + pr.Sess
	if pr.Leaf != "" && o.Project != pr.Leaf {
		return &UsageError{where + " is a project leaf — use og project open"}
	}
	// --expect-root marks a window og project placed: it is checked even in an
	// unstamped session, where a stale @N may now be another worktree or a mirror.
	if pr.Hub == "" && o.ExpectRoot == "" {
		return nil
	}
	if pr.Hub != "" && !selectIDRe.MatchString(o.Selector) {
		return &UsageError{where + " is a project hub — only --window @<id> may place one of its windows"}
	}
	if pr.WinBridge != "" {
		return &UsageError{"window " + o.Selector + " of " + where + " is a bridge mirror — refusing to mirror a mirror"}
	}
	if o.ExpectRoot != "" && pr.WinRoot != o.ExpectRoot {
		return &UsageError{"window " + o.Selector + " of " + where + " no longer shows " + o.ExpectRoot + " — reopen it from the picker"}
	}
	return nil
}
