package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"orchestra/internal/proto"
	"orchestra/internal/state"
	"orchestra/internal/transcript"
)

// A daemon restart (orchestra upgrade) must not lose sessions: Claude keeps
// running in tmux, only the daemon's memory goes. On exit the daemon saves its
// owned sessions to StateFile; on start, recover rebuilds them from the tmux
// windows that still exist, using the saved entries where they match. The file is
// also kept current while running, so sessions survive a crash (see crash.go).

// saved is one owned session in StateFile. State is stored by name, so a new
// build with reordered states still reads it.
type saved struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Goal           string          `json:"goal,omitempty"`
	Cwd            string          `json:"cwd"`
	StartCwd       string          `json:"start_cwd,omitempty"`
	Server         string          `json:"tmux_server,omitempty"`
	TranscriptPath string          `json:"transcript_path,omitempty"`
	PermissionMode string          `json:"permission_mode,omitempty"`
	Model          string          `json:"model,omitempty"`
	State          string          `json:"state"`
	SinceAt        json.RawMessage `json:"since"`
	Activity       string          `json:"activity,omitempty"`
	LastMessage    string          `json:"last_message,omitempty"`
	Asking         bool            `json:"asking_heuristic,omitempty"`
	Recent         []string        `json:"recent,omitempty"`
	Pending        []savedPending  `json:"pending,omitempty"`
}

type savedPending struct {
	ID        string           `json:"id"`
	Tool      string           `json:"tool"`
	Summary   string           `json:"summary"`
	Questions []proto.Question `json:"questions,omitempty"`
	Since     json.RawMessage  `json:"since"`
	Detail    string           `json:"detail,omitempty"`
	Risky     bool             `json:"risky,omitempty"`
	Why       string           `json:"why,omitempty"`
}

// saveState writes the open owned sessions to StateFile. After a shutdown
// (tmux closed) there is nothing to keep, so the file is removed.
func (s *Server) saveState() {
	if s.cfg.StateFile == "" {
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	if s.keepFile && !s.closing {
		s.mu.Unlock()
		return
	}
	now := s.cfg.Now()
	var list []saved
	if !s.closing {
		for _, sess := range s.sessions {
			if !sess.Owned || sess.Window == "" || sess.State == state.Ended && !s.diedRecently(sess.ID, now) {
				continue
			}
			since, _ := json.Marshal(sess.Since)
			v := saved{
				ID: sess.ID, Name: sess.Name, Goal: sess.Goal, Cwd: sess.Cwd, StartCwd: sess.StartCwd, Server: sess.Server, TranscriptPath: sess.TranscriptPath,
				PermissionMode: sess.PermissionMode, Model: sess.Model, State: sess.State.String(), SinceAt: since,
				Activity: sess.Activity, LastMessage: sess.LastMessage, Asking: sess.AskingHeuristic, Recent: sess.Recent,
			}
			for _, p := range sess.Pending {
				ps, _ := json.Marshal(p.Since)
				v.Pending = append(v.Pending, savedPending{ID: p.ID, Tool: p.Tool, Summary: p.Summary, Questions: p.Questions,
					Since: ps, Detail: p.Detail, Risky: p.Risky, Why: p.Why})
			}
			list = append(list, v)
		}
	}
	s.mu.Unlock()
	slices.SortFunc(list, func(a, b saved) int { return strings.Compare(a.ID, b.ID) })
	if len(list) == 0 {
		s.saved = nil
		if err := os.Remove(s.cfg.StateFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.logf("save state: %v", err)
		}
		return
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err == nil && bytes.Equal(b, s.saved) {
		return
	}
	if err == nil {
		tmp := s.cfg.StateFile + ".tmp"
		if err = os.WriteFile(tmp, b, 0o600); err == nil {
			err = os.Rename(tmp, s.cfg.StateFile)
		}
	}
	if err != nil {
		s.logf("save state: %v", err)
		return
	}
	s.saved = b
}

func loadState(path string) map[string]saved {
	out := map[string]saved{}
	if path == "" {
		return out
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var list []saved
	if json.Unmarshal(b, &list) != nil {
		return out
	}
	for _, v := range list {
		out[v.ID] = v
	}
	return out
}

// recover rebuilds owned sessions from orchestra's tmux windows and returns
// how many it found. Held requests did not survive the restart (their hooks
// saw the socket close and handed the prompt back to Claude), so they come
// back as "waiting in session". Saved sessions whose tmux server is gone are
// offered for restore instead.
func (s *Server) recover() int {
	if s.cfg.Tmux == nil {
		return 0
	}
	wins, err := s.cfg.Tmux.SessionWindows()
	server := ""
	if err == nil {
		server, err = s.cfg.Tmux.ServerID()
	}
	if err != nil {
		s.logf("recover: %v", err)
		s.keepFile = true
		return 0
	}
	old := loadState(s.cfg.StateFile)
	now := s.cfg.Now()
	n := 0
	for _, w := range wins {
		a := parseClaudeArgs(w.Command)
		id := w.Tag
		if id == "" {
			id = a.id
		}
		if id == "" {
			continue // not a Claude window orchestra started
		}
		sess := state.Session{ID: id, Owned: true}
		if v, ok := old[id]; ok && v.State != state.Ended.String() {
			sess = fromSaved(v)
		} else {
			sess.State, sess.Since, sess.Activity = state.Idle, now, "reconnected after a restart"
			text, err := s.cfg.Tmux.Capture(w.ID)
			switch {
			case err != nil:
			case promptOnScreen(text):
				// Its hook died with the old daemon, which saved nothing.
				sess.State, sess.Activity = state.Blocked, "permission prompt"
				sess.Pending = []state.Pending{{ID: "screen", Tool: state.ScreenTool,
					Summary: "permission prompt in the session", Since: now, Released: true}}
			case strings.Contains(text, busyMarker):
				sess.State, sess.Activity = state.Working, "working (reconnected)"
			}
		}
		sess.Window, sess.Server, sess.LastEventAt = w.ID, server, now
		if sess.StartCwd == "" {
			sess.StartCwd = w.Cwd
		}
		if sess.Name == "" {
			sess.Name = w.Name
		}
		if sess.Cwd == "" {
			sess.Cwd = w.Cwd
		}
		if sess.Model == "" {
			sess.Model = a.model
		}
		if sess.PermissionMode == "" {
			sess.PermissionMode = a.mode
		}
		if sess.Goal == "" {
			sess.Goal = firstLine(a.prompt)
		}
		s.mu.Lock()
		s.sessions[id] = sess
		for _, p := range sess.Pending {
			if k, err := strconv.Atoi(strings.TrimPrefix(p.ID, "r")); err == nil && k > s.nextReq {
				s.nextReq = k // new request ids must not reuse a recovered one
			}
		}
		s.mu.Unlock()
		if w.Tag == "" {
			_ = s.cfg.Tmux.Tag(w.ID, id)
		}
		n++
	}
	s.offerCrashed(old, server, n > 0)
	return n
}

func fromSaved(v saved) state.Session {
	sess := state.Session{
		ID: v.ID, Name: v.Name, Goal: v.Goal, Cwd: v.Cwd, StartCwd: v.StartCwd, Server: v.Server, TranscriptPath: v.TranscriptPath, Owned: true,
		PermissionMode: v.PermissionMode, Model: v.Model, State: state.Parse(v.State), Activity: v.Activity,
		LastMessage: v.LastMessage, AskingHeuristic: v.Asking, Recent: v.Recent,
	}
	_ = json.Unmarshal(v.SinceAt, &sess.Since)
	for _, p := range v.Pending {
		q := state.Pending{ID: p.ID, Tool: p.Tool, Summary: p.Summary, Questions: p.Questions, Detail: p.Detail,
			Risky: p.Risky, Why: p.Why, Released: p.Tool != state.TrustTool}
		_ = json.Unmarshal(p.Since, &q.Since)
		sess.Pending = append(sess.Pending, q)
	}
	return sess
}

type claudeArgs struct{ id, model, mode, prompt string }

// parseClaudeArgs reads the argv orchestra starts Claude with.
func parseClaudeArgs(argv []string) claudeArgs {
	var a claudeArgs
	if len(argv) == 0 || !strings.Contains(filepath.Base(argv[0]), "claude") {
		return a
	}
	for i := 1; i < len(argv); i++ {
		val := func() string {
			if i+1 < len(argv) {
				i++
				return argv[i]
			}
			return ""
		}
		switch argv[i] {
		case "--session-id", "--resume":
			a.id = val()
		case "--model":
			a.model = val()
		case "--permission-mode":
			a.mode = val()
		case "--settings":
			val()
		case "--":
			a.prompt = strings.Join(argv[i+1:], " ")
			return a
		}
	}
	return a
}

// startTail follows a recovered session's transcript, as touch does for new ones.
func (s *Server) startTail(id, path string) {
	if path == "" || s.ctx == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel, ok := s.tailers[id]; ok {
		cancel()
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.tailers[id] = cancel
	go transcript.Follow(ctx, path, s.cfg.TranscriptPoll, s.onTranscript(id))
}

// onTranscript applies what a session's transcript shows: interrupts, and
// background shells and agents starting and finishing.
func (s *Server) onTranscript(id string) func(transcript.Event) {
	return func(ev transcript.Event) {
		now := s.cfg.Now()
		switch ev.Kind {
		case transcript.Interrupted:
			s.apply(id, state.Event{Kind: state.Interrupted, At: now})
			s.release(id, "", "", true)
		case transcript.BackgroundStarted, transcript.BackgroundDone:
			since := ev.At
			if since.IsZero() {
				since = now
			}
			kind := state.BackgroundStarted
			if ev.Kind == transcript.BackgroundDone {
				kind = state.BackgroundDone
			}
			s.apply(id, state.Event{Kind: kind, At: now, Task: &state.Task{ID: ev.Task, What: ev.What, Label: ev.Label, Since: since}})
		}
	}
}

// promptOnScreen spots Claude's own permission prompt ("Do you want to proceed?",
// "Do you want to make this edit to …?") with its numbered options.
func promptOnScreen(text string) bool {
	return strings.Contains(text, "Do you want to") && strings.Contains(text, "1. Yes")
}
