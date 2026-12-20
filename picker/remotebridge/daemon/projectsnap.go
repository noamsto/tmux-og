package daemon

import (
	"time"

	"github.com/noamsto/tmux-og/picker/project"
)

// projectSnapFormat reads the remote's global @og_project_snap option only when
// it fits within project.ShippedMaxWireLen (12288 bytes), substituting
// "!oversized" otherwise so the control stream never transports oversized values.
const projectSnapFormat = "#{?#{e|<=:#{n:@og_project_snap},12288},#{@og_project_snap},!oversized}"

// projectSnapShipper persists validated remote project snapshots from
// %subscription-changed notifications to the host's shipped cache file.
// Unlike resShipper it is host-scoped, so it runs identically on placed mirrors.
type projectSnapShipper struct {
	host        string
	skew        int64
	pending     string
	havePending bool
	lastPayload string
	lastWrite   time.Time
	wrote       bool
	now         func() time.Time
}

func newProjectSnapShipper(host string, skew int64) *projectSnapShipper {
	return &projectSnapShipper{
		host: host,
		skew: skew,
		now:  time.Now,
	}
}

func (s *projectSnapShipper) reskew(skew int64) { s.skew = skew }

// queue records the latest notification payload without doing I/O, since
// dispatch may run inside a reply reader's drain.
func (s *projectSnapShipper) queue(v string) {
	s.pending, s.havePending = v, true
}

func (s *projectSnapShipper) flush() {
	if !s.havePending || s.host == "" {
		return
	}
	v := s.pending
	s.pending, s.havePending = "", false
	if v == "" {
		if s.wrote {
			project.ClearShipped(s.host)
		}
		s.wrote = false
		s.lastPayload = ""
		s.lastWrite = time.Time{}
		return
	}
	now := s.now()
	hp, payload, ok := project.DecodeShipped(s.host, v, now, s.skew)
	if !ok {
		return
	}
	if payload == s.lastPayload && now.Sub(s.lastWrite) < project.ShippedRefreshFloor {
		return
	}
	if !project.WriteShipped(s.host, hp, now) {
		return
	}
	s.lastPayload, s.lastWrite, s.wrote = payload, now, true
}

func (s *projectSnapShipper) reset() {
	s.lastPayload, s.lastWrite = "", time.Time{}
	s.pending, s.havePending = "", false
}

func (s *projectSnapShipper) clear() {
	if !s.wrote || s.host == "" {
		return
	}
	project.ClearShipped(s.host)
	s.wrote = false
	s.lastPayload = ""
	s.lastWrite = time.Time{}
}
