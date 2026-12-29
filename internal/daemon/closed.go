package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"orchestra/internal/proto"
	"orchestra/internal/state"
)

// loadClosed reads the sessions a shutdown or crash closed.
func loadClosed(path string) []proto.Closed {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var list []proto.Closed
	if json.Unmarshal(b, &list) != nil {
		return nil
	}
	return list
}

// writeClosed persists s.closed; s.mu must be held.
func (s *Server) writeClosed() error {
	if s.cfg.ClosedFile == "" {
		return nil
	}
	if len(s.closed) == 0 {
		if err := os.Remove(s.cfg.ClosedFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.MarshalIndent(s.closed, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.cfg.ClosedFile, b, 0o600)
}

// saveClosed adds every open owned session to the closed list, ahead of a shutdown.
// Sessions an earlier shutdown closed and nobody restored stay on the list.
func (s *Server) saveClosed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.cfg.Now()
	for _, sess := range s.sessions {
		if !sess.Owned || sess.State == state.Ended {
			continue
		}
		s.closed = append(removeClosed(s.closed, sess.ID), closedFrom(sess, now))
	}
	_ = s.writeClosed()
}

// closedFrom is what restore needs to bring sess back.
func closedFrom(sess state.Session, at time.Time) proto.Closed {
	cwd := sess.StartCwd
	if cwd == "" {
		cwd = sess.Cwd
	}
	return proto.Closed{ID: sess.ID, Name: sess.Name, Goal: sess.Goal, Cwd: cwd,
		Model: sess.Model, PermissionMode: sess.PermissionMode, Transcript: sess.TranscriptPath, ClosedAt: at}
}

func removeClosed(list []proto.Closed, id string) []proto.Closed {
	out := list[:0:0]
	for _, c := range list {
		if c.ID != id {
			out = append(out, c)
		}
	}
	return out
}

// Restore resumes every session on the closed list, each in a new window, and
// returns how many came back. A session that fails stays on the list. One with
// no transcript never got a prompt, and `claude --resume` would exit with
// "no conversation found", so it starts fresh with the same name and settings.
func (s *Server) Restore() (int, error) {
	s.mu.Lock()
	list := slices.Clone(s.closed)
	s.mu.Unlock()
	if len(list) == 0 {
		return 0, errors.New("restore: nothing to restore")
	}
	n := 0
	var errs []error
	for _, c := range list {
		req := proto.SpawnReq{Cwd: c.Cwd, Name: c.Name, Goal: c.Goal, Model: c.Model, PermissionMode: c.PermissionMode}
		if hasTranscript(c.Transcript) {
			req.Resume = c.ID
		}
		_, err := s.Spawn(req)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
			continue
		}
		n++
		s.mu.Lock()
		s.closed = removeClosed(s.closed, c.ID)
		_ = s.writeClosed()
		s.mu.Unlock()
	}
	s.broadcast()
	return n, errors.Join(errs...)
}

// Forget drops the closed list. The transcripts stay; `claude --resume` still works.
func (s *Server) Forget() error {
	s.mu.Lock()
	s.closed = nil
	err := s.writeClosed()
	s.mu.Unlock()
	s.broadcast()
	return err
}

func hasTranscript(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.Size() > 0
}
