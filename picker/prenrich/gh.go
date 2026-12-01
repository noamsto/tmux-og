package main

import (
	"encoding/json"
	"regexp"
)

var prURLRe = regexp.MustCompile(`^https://github\.com/[^/]+/[^/]+/pull/[0-9]+$`)

func prURLWellformed(u string) bool { return prURLRe.MatchString(u) }

// forgedCLI reports whether the forged binary is installed; when it is, the
// pending clock is replaced by the event watcher.
func (e *enricher) forgedCLI() (string, bool) {
	if e.r.lookPath("forged") {
		return "forged", true
	}
	return "", false
}

// prCLI names the binary that reads PR state: forged when installed (it takes
// gh's argv and serves it from the daemon cache), else gh.
func (e *enricher) prCLI() (string, bool) {
	if e.r.lookPath("forged") {
		return "forged", true
	}
	if e.r.lookPath("gh") {
		return "gh", true
	}
	return "", false
}

// sameRepoPR keeps the first PR that is not from a fork, as a one-element
// array without the isCrossRepository flag, or "[]".
func sameRepoPR(raw []byte) []byte {
	var prs []map[string]json.RawMessage
	if json.Unmarshal(raw, &prs) != nil {
		return []byte("[]")
	}
	for _, pr := range prs {
		if cross, ok := pr["isCrossRepository"]; ok && string(cross) != "null" && string(cross) != "false" {
			continue
		}
		delete(pr, "isCrossRepository")
		out, err := json.Marshal([]map[string]json.RawMessage{pr})
		if err != nil {
			return []byte("[]")
		}
		return out
	}
	return []byte("[]")
}
