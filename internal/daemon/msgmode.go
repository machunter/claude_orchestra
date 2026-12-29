package daemon

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"orchestra/internal/proto"
)

// Limits on what Free sends without the user (D14). Past either, messages are
// held as in Hold.
const (
	maxPairRun  = 6  // between the same two sessions since the user last stepped in
	maxPerHour  = 10 // new messages, not replies, from one session
	recentCount = 10 // delivered messages kept to show in the list
)

// msgMode is the state of the message controls. It is saved with the messages,
// so a restart neither loosens it nor forgets what the limits counted.
type msgMode struct {
	Free   bool                   `json:"free,omitempty"`
	Paused bool                   `json:"paused,omitempty"`
	Runs   map[string]int         `json:"runs,omitempty"`   // pairKey → sent freely since the user stepped in
	Starts map[string][]time.Time `json:"starts,omitempty"` // sender → its free non-replies in the last hour
}

func pairKey(a, b string) string {
	if b < a {
		a, b = b, a
	}
	return a + " " + b
}

// admit decides what happens to a new message between two orchestra sessions:
// Free queues it and counts it, Hold or a limit holds it. Needs s.mu.
func (s *Server) admit(m *proto.Message) {
	m.Status = proto.MsgHeld
	if !s.mode.Free {
		return
	}
	pair, now := pairKey(m.FromID, m.To), s.cfg.Now()
	recent := slices.DeleteFunc(slices.Clone(s.mode.Starts[m.FromID]), func(t time.Time) bool { return now.Sub(t) >= time.Hour })
	switch {
	case s.mode.Runs[pair] >= maxPairRun:
		m.HeldWhy = fmt.Sprintf("%d messages between these two without you", maxPairRun)
		return
	case m.Kind != "reply" && len(recent) >= maxPerHour:
		m.HeldWhy = fmt.Sprintf("%s sent %d messages within an hour", m.From, maxPerHour)
		return
	}
	if s.mode.Runs == nil {
		s.mode.Runs = map[string]int{}
	}
	s.mode.Runs[pair]++
	if m.Kind != "reply" {
		if s.mode.Starts == nil {
			s.mode.Starts = map[string][]time.Time{}
		}
		s.mode.Starts[m.FromID] = append(recent, now)
	}
	m.Status, m.Free = proto.MsgQueued, true
}

// SetMessaging changes the message controls: hold, free, pause or resume.
//
// Free applies to new messages only. Hold also takes back free ones that are
// not delivered yet. Holding sendMu means that once this returns, nothing is
// still being typed under the old setting.
func (s *Server) SetMessaging(what string) error {
	s.sendMu.Lock()
	s.mu.Lock()
	old, oldMessages := s.mode, slices.Clone(s.messages)
	switch what {
	case proto.ModeHold:
		s.mode.Free = false
		for i, m := range s.messages {
			if m.Free && m.Status == proto.MsgQueued {
				s.messages[i].Status, s.messages[i].Free = proto.MsgHeld, false
			}
		}
	case proto.ModeFree:
		s.mode.Free, s.mode.Runs = true, nil // choosing it is stepping in
	case proto.ModePause:
		s.mode.Paused = true
	case proto.ModeResume:
		s.mode.Paused = false
	default:
		s.mu.Unlock()
		s.sendMu.Unlock()
		return fmt.Errorf("unknown messaging mode %q", what)
	}
	err := s.saveMessages()
	if err != nil && (what == proto.ModeFree || what == proto.ModeResume) {
		s.mode, s.messages = old, oldMessages // never looser than what is on disk
	}
	s.mu.Unlock()
	s.sendMu.Unlock()
	if err == nil {
		s.logMessage("messaging: "+what, proto.Message{At: s.cfg.Now()})
	}
	s.deliver()
	s.broadcast()
	return err
}

// messaging is the controls as the list shows them. Needs s.mu.
func (s *Server) messaging() proto.Messaging {
	v := proto.Messaging{Mode: proto.ModeHold, Paused: s.mode.Paused, Recent: slices.Clone(s.recent)}
	if s.mode.Free {
		v.Mode = proto.ModeFree
	}
	return v
}

// remember keeps delivered messages, shortened, for the list. Needs s.mu.
func (s *Server) remember(ids map[string]bool) {
	for _, m := range s.messages {
		if !ids[m.ID] || m.Kind == proto.KindDropped {
			continue
		}
		m.Text = oneLine(m.Text)
		if r := []rune(m.Text); len(r) > 200 {
			m.Text = string(r[:200]) + "…"
		}
		s.recent = append(s.recent, m)
	}
	if n := len(s.recent) - recentCount; n > 0 {
		s.recent = slices.Clone(s.recent[n:])
	}
}

// fate tells the sender what became of its new message.
func (s *Server) fate(m proto.Message) string {
	s.mu.Lock()
	paused := s.mode.Paused
	s.mu.Unlock()
	switch {
	case m.Status == proto.MsgHeld && m.HeldWhy != "":
		return "held (" + strings.ReplaceAll(m.HeldWhy, "without you", "without the user") + "): the user sees it first, and may send or drop it."
	case m.Status == proto.MsgHeld:
		return "held: the user sees it first, and may send or drop it."
	case paused:
		return "queued: the user paused messaging, so it goes out when they resume."
	}
	return "queued: " + m.ToName + " is told once it is between turns. The user can see it, and may still drop it."
}
