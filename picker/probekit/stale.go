package probekit

import "time"

// RemoteCacheStaleAfter is how old a cached session list may get before its
// rows render dimmed with their age.
const RemoteCacheStaleAfter = 5 * time.Minute

// RemoteCacheDropAfter is how old a cached session list may get before its
// rows are no longer offered at all.
const RemoteCacheDropAfter = time.Hour

func SavedAtExpired(savedAt int64, now time.Time) bool {
	return now.Sub(time.UnixMilli(savedAt)) > RemoteCacheDropAfter
}

func SavedAtStale(savedAt int64, now time.Time) bool {
	return now.Sub(time.UnixMilli(savedAt)) > RemoteCacheStaleAfter
}
