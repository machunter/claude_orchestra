package daemon

import (
	"maps"
	"slices"
	"time"

	"orchestra/internal/state"
)

// When orchestra's tmux server dies (a reboot, a crash, a kill), every session
// in it dies too, with no Shutdown to list them. Each session remembers which
// server its window is in, so a server that is gone or replaced means a crash,
// and its sessions join the closed list for restore. A window missing from a
// server that is still running was closed on its own, and stays closed.

// deathGrace is how long before noticing the crash a session may have ended
// and still count as part of it: a dying Claude can report SessionEnd first.
const deathGrace = 30 * time.Second

// noteDeath records a session ending, unless the user asked for it in Claude.
func (s *Server) noteDeath(id, reason string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch reason {
	case "prompt_input_exit", "logout", "clear", "resume":
		delete(s.died, id)
	default:
		s.died[id] = now
	}
}

// diedRecently reports an end that may turn out to be a crash; s.mu must be held.
func (s *Server) diedRecently(id string, now time.Time) bool {
	at, ok := s.died[id]
	return ok && now.Sub(at) <= deathGrace
}

// collectCrashed moves sessions whose tmux server is no longer the running one
// to the closed list, and reports whether there were any.
func (s *Server) collectCrashed(server string, now time.Time) bool {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return false
	}
	var lost []state.Session
	for _, sess := range s.sessions {
		if !sess.Owned || sess.Server == "" || sess.Server == server ||
			sess.State == state.Ended && !s.diedRecently(sess.ID, now) {
			continue
		}
		lost = append(lost, sess)
	}
	for _, sess := range lost {
		delete(s.sessions, sess.ID)
		delete(s.quiet, sess.ID)
		delete(s.escAt, sess.ID)
		delete(s.died, sess.ID)
		s.removed[sess.ID] = now // its late hooks must not bring the row back
		if cancel, ok := s.tailers[sess.ID]; ok {
			cancel()
			delete(s.tailers, sess.ID)
		}
	}
	s.addCrashed(lost, now)
	s.mu.Unlock()
	for _, sess := range lost {
		s.release(sess.ID, "", "", true)
	}
	return len(lost) > 0
}

// offerCrashed lists the saved sessions that died with their tmux server while
// no daemon was watching. Files from before servers were recorded only count
// as a crash if no session window survived.
func (s *Server) offerCrashed(old map[string]saved, server string, survivors bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lost []state.Session
	for _, id := range slices.Sorted(maps.Keys(old)) {
		v := old[id]
		if _, open := s.sessions[id]; open || v.Server == server && server != "" || v.Server == "" && survivors {
			continue
		}
		lost = append(lost, fromSaved(v))
	}
	s.addCrashed(lost, s.cfg.Now())
}

// addCrashed puts sessions on the closed list; s.mu must be held.
func (s *Server) addCrashed(lost []state.Session, now time.Time) {
	if len(lost) == 0 {
		return
	}
	slices.SortFunc(lost, func(a, b state.Session) int { return a.Since.Compare(b.Since) })
	for _, sess := range lost {
		c := closedFrom(sess, now)
		c.Crashed = true
		s.closed = append(removeClosed(s.closed, c.ID), c)
	}
	if err := s.writeClosed(); err != nil {
		s.logf("save closed sessions: %v", err)
	}
	s.logf("tmux server gone: %d session(s) can be restored", len(lost))
}
