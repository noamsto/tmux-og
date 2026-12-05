package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/noamsto/tmux-og/picker/probekit"
)

// approvalTemplateMax is the raw template size, in bytes, the approval list can show in full.
const approvalTemplateMax = 4096

// approvalUnreviewable replaces a template that approvalTemplateReviewable refuses.
const approvalUnreviewable = "(contains control, non-ASCII or trailing-whitespace characters — review on the host)"

// approvalDigestFunc defines dg, the digest both approval scripts take of the listed JSON. The tool
// is chosen once, so PendingApprovals and ApproveHooks on one host always agree. A host without
// SHA-256 refuses: a checksum such as cksum's CRC32 can be forged to match an edited list.
const approvalDigestFunc = `if command -v sha256sum >/dev/null 2>&1; then dg() { sha256sum | cut -d" " -f1; }
elif command -v shasum >/dev/null 2>&1; then dg() { shasum -a 256 | cut -d" " -f1; }
else echo "err|no-digest"; exit 0
fi
`

var approvalDigestRE = regexp.MustCompile(`^[0-9A-Za-z ]{1,80}$`)

// ErrApprovalsChanged is the sentinel of an ApproveHooks whose digest no longer matches the host's
// pending hooks.
var ErrApprovalsChanged = errors.New("pending hooks changed")

// ApprovalCommand is one pending worktrunk hook command. Phase and Name are sanitized for display;
// Template is the raw template with newlines kept, or approvalUnreviewable.
type ApprovalCommand struct{ Phase, Name, Template string }

// Approvals is the pending hook commands of one checkout and the digest that binds an approval to
// exactly that list. TooLong marks a template cut at approvalTemplateMax, and Unreviewable a field
// holding a byte the list cannot show; neither list may be approved, since the digest covers bytes
// the user never saw.
type Approvals struct {
	Host, RepoPath string
	Commands       []ApprovalCommand
	Digest         string
	TooLong        bool
	Unreviewable   bool
}

type approvalsList struct {
	Commands []struct {
		Phase    string `json:"phase"`
		Name     string `json:"name"`
		Template string `json:"template"`
		Approved bool   `json:"approved"`
	} `json:"commands"`
}

// PendingApprovals lists the unapproved worktrunk project hook commands of the checkout at repoPath
// on host.
func PendingApprovals(ctx context.Context, r ScriptRunner, host, repoPath string) (Approvals, error) {
	if !validHostAlias(host) || !SafePath(repoPath) {
		return Approvals{}, errors.New("unsafe approvals argument")
	}
	out, err := runApprovalScript(ctx, r, host, approvalsPrelude(repoPath)+`printf "json|%s\n" "$j"
printf "digest|%s\n" "$(printf "%s" "$j" | dg)"
`)
	if err != nil {
		return Approvals{}, err
	}
	return parseApprovals(out, host, repoPath)
}

// ApproveHooks approves the checkout's pending hook commands, but only while they still hash to
// digest, the value PendingApprovals returned for the list the user reviewed.
func ApproveHooks(ctx context.Context, r ScriptRunner, host, repoPath, digest string) error {
	if !validHostAlias(host) || !SafePath(repoPath) || !approvalDigestRE.MatchString(digest) {
		return errors.New("unsafe approvals argument")
	}
	out, err := runApprovalScript(ctx, r, host, approvalsPrelude(repoPath)+`[ "$(printf "%s" "$j" | dg)" = `+shQuote(digest)+` ] || { echo "err|approvals-changed"; exit 0; }
"$wt_bin" config approvals add --yes </dev/null >/dev/null 2>&1 || { echo "err|approve-failed"; exit 0; }
echo "ok|approved"
`)
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(out, "\n") {
		switch line {
		case "ok|approved":
			return nil
		case "err|approvals-changed":
			return fmt.Errorf("the pending hooks changed on %s — review them again: %w", host, ErrApprovalsChanged)
		}
		if msg, ok := strings.CutPrefix(line, "err|"); ok {
			if err := approvalsScriptError(msg, host); err != nil {
				return err
			}
		}
	}
	// err|approve-failed and a missing token alike.
	return fmt.Errorf("approving hooks failed on %s", host)
}

// approvalsPrelude enters the checkout, finds wt, defines dg and captures the listed JSON in j with
// its newlines dropped, so j is exactly the bytes both the digest and Go's parser see.
func approvalsPrelude(repo string) string {
	return `cd ` + shQuote(repo) + ` 2>/dev/null || { echo "err|repo-missing"; exit 0; }
wt_bin=$(command -v wt 2>/dev/null || echo /etc/profiles/per-user/$(id -un)/bin/wt)
[ -x "$wt_bin" ] || { echo "err|wt-not-found"; exit 0; }
` + approvalDigestFunc + `j=$("$wt_bin" config approvals list --format=json 2>/dev/null </dev/null | head -c 65536 | tr -d "\n")
`
}

// runApprovalScript runs script under sh on host (locally for LocalHost), for at most
// remoteScriptTimeout.
func runApprovalScript(ctx context.Context, r ScriptRunner, host, script string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, remoteScriptTimeout)
	defer cancel()
	argv := []string{"sh", "-s"}
	if host != LocalHost {
		argv = remoteScriptArgv(host)
	}
	out, stderr, err := r.RunScript(ctx, argv, script)
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", host, err, clean(stderr))
	}
	return out, nil
}

// approvalsScriptError maps the prelude's fixed error tokens; any other token is nil.
func approvalsScriptError(token, host string) error {
	switch token {
	case "repo-missing":
		return fmt.Errorf("the checkout is gone on %s", host)
	case "wt-not-found":
		return fmt.Errorf("wt not found on %s", host)
	case "no-digest":
		return fmt.Errorf("no sha256 tool on %s — approve there with wt config approvals add", host)
	}
	return nil
}

// parseApprovals maps PendingApprovals' output to the pending commands. No remote byte reaches an
// error; a kept template is shown verbatim only when reviewable, and the other fields pass the
// sanitizer.
func parseApprovals(out, host, repoPath string) (Approvals, error) {
	unreadable := fmt.Errorf("could not read pending hooks on %s", host)
	var doc, digest []string
	for line := range strings.SplitSeq(out, "\n") {
		if msg, ok := strings.CutPrefix(line, "err|"); ok {
			if err := approvalsScriptError(msg, host); err != nil {
				return Approvals{}, err
			}
			return Approvals{}, unreadable
		}
		if v, ok := strings.CutPrefix(line, "json|"); ok {
			doc = append(doc, v)
		}
		if v, ok := strings.CutPrefix(line, "digest|"); ok {
			digest = append(digest, v)
		}
	}
	if len(doc) != 1 || len(digest) != 1 || !approvalDigestRE.MatchString(digest[0]) {
		return Approvals{}, unreadable
	}
	var list approvalsList
	if err := json.Unmarshal([]byte(doc[0]), &list); err != nil {
		return Approvals{}, unreadable
	}
	a := Approvals{Host: host, RepoPath: repoPath, Digest: digest[0]}
	for _, c := range list.Commands {
		if c.Approved {
			continue
		}
		if len(c.Template) > approvalTemplateMax {
			a.TooLong = true
		}
		if !approvalReviewable(c.Phase) || !approvalReviewable(c.Name) {
			a.Unreviewable = true
		}
		tmpl := approvalUnreviewable
		if approvalTemplateReviewable(c.Template) {
			tmpl = truncateRunes(c.Template, approvalTemplateMax)
		} else {
			a.Unreviewable = true
		}
		a.Commands = append(a.Commands, ApprovalCommand{
			Phase:    probekit.SanitizeStatusText(c.Phase),
			Name:     probekit.SanitizeStatusText(c.Name),
			Template: tmpl,
		})
	}
	return a, nil
}

// approvalReviewable reports whether s is printable ASCII, tab and newline only. Any other rune can
// render invisibly (a combining mark, a variation selector, a blank-glyph letter) or as a lookalike
// (a Cyrillic і), so the list would read differently from what `add --yes` approves. Checking bytes
// also refuses invalid UTF-8, and the U+FFFD json.Unmarshal puts in its place.
func approvalReviewable(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < 0x20 || c > 0x7e) && c != '\t' && c != '\n' {
			return false
		}
	}
	return true
}

// approvalTemplateReviewable is approvalReviewable without a tab and without a space ending a line.
// The list pads rows with spaces and cannot show either, yet sh reads both: a tab ends a <<- heredoc,
// and a space after a trailing backslash turns a line continuation into an escaped space.
func approvalTemplateReviewable(s string) bool {
	return approvalReviewable(s) && !strings.ContainsRune(s, '\t') && !strings.Contains(s, " \n") && !strings.HasSuffix(s, " ")
}

func truncateRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}
