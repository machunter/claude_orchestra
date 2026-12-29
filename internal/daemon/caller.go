package daemon

import (
	"errors"
	"net"
	"slices"

	"orchestra/internal/proto"
	"orchestra/internal/state"
)

// Sessions run as the user, so any of them can reach the daemon's socket. The
// kernel says which process is calling; its parents lead to a tmux pane, and
// so to a window (F26). Detaching from its parents is easy (double fork,
// `tmux run-shell`), so the rule is "only window 0", never "not a session":
// a caller that can't be placed is refused.

var errNotList = errors.New("refused: only the orchestra list can do this")

// listOnly are the commands that act for the user. Spawning, restoring,
// shutting down and listing stay open: they are run from terminals and grant
// nothing.
var listOnly = []string{
	proto.TypeAttach, proto.TypeAck, proto.TypeDecide, proto.TypeReply, proto.TypePick,
	proto.TypeInterrupt, proto.TypeKill, proto.TypeRename, proto.TypeMsgSend, proto.TypeMsgDrop,
	proto.TypeMsgMode,
}

// checksCallers reports whether the daemon places its callers. Tests that
// don't set PeerPID run without the checks.
func (s *Server) checksCallers() bool { return s.cfg.PeerPID != nil }

// callerWindow is the tmux window of the process that opened conn, or "" if
// it isn't in one of orchestra's windows.
func (s *Server) callerWindow(conn net.Conn) string {
	if s.cfg.Tmux == nil {
		return ""
	}
	pid, err := s.cfg.PeerPID(conn)
	if err != nil {
		s.logf("caller: %v", err)
		return ""
	}
	panes, err := s.cfg.Tmux.PaneWindows()
	if err != nil {
		return ""
	}
	parent := s.cfg.ParentPID
	if parent == nil {
		parent = ParentPID
	}
	for i := 0; pid > 1 && i < 64; i++ {
		if win, ok := panes[pid]; ok {
			return win
		}
		if pid, err = parent(pid); err != nil {
			return ""
		}
	}
	return ""
}

// fromList refuses a command that only the list may give.
func (s *Server) fromList(typ string, conn net.Conn) error {
	if !s.checksCallers() || !slices.Contains(listOnly, typ) {
		return nil
	}
	win := s.callerWindow(conn)
	if win == "" {
		return errNotList
	}
	if ui, err := s.cfg.Tmux.UIWindow(); err != nil || ui != win {
		return errNotList
	}
	return nil
}

// callerSession is the session whose window conn comes from. Without caller
// checks it is the id the caller gave.
func (s *Server) callerSession(conn net.Conn, claimed string) string {
	if !s.checksCallers() {
		return claimed
	}
	win := s.callerWindow(conn)
	if win == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.sessions {
		if sess.Window == win && sess.State != state.Ended {
			return id
		}
	}
	return ""
}
