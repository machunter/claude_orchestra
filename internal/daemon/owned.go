package daemon

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"orchestra/internal/hook"

	"orchestra/internal/proto"
	"orchestra/internal/state"
)

// Spawn starts an owned Claude session in a new tmux window and returns its id,
// which is both orchestra's id and Claude's --session-id.
func (s *Server) Spawn(req proto.SpawnReq) (string, error) {
	if s.cfg.Tmux == nil {
		return "", errors.New("spawn: no tmux driver")
	}
	if !filepath.IsAbs(req.Cwd) {
		return "", fmt.Errorf("spawn: folder must be an absolute path: %q", req.Cwd)
	}
	if fi, err := os.Stat(req.Cwd); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("spawn: not a folder: %s", req.Cwd)
	}
	if s.cfg.SettingsFile == "" {
		return "", errors.New("spawn: no hook settings file")
	}
	if err := s.cfg.Tmux.EnsureUI(s.cfg.UIArgv, s.cfg.Env); err != nil {
		return "", err
	}

	id := newUUID()
	argv := []string{s.cfg.ClaudeBin, "--session-id", id, "--settings", s.cfg.SettingsFile}
	if req.Resume != "" {
		id = req.Resume
		argv = []string{s.cfg.ClaudeBin, "--resume", id, "--settings", s.cfg.SettingsFile}
	}
	if req.Model != "" {
		argv = append(argv, "--model", req.Model)
	}
	if req.PermissionMode != "" {
		argv = append(argv, "--permission-mode", req.PermissionMode)
	}
	if p := strings.TrimSpace(req.Prompt); p != "" {
		argv = append(argv, "--", p)
	}
	env := map[string]string{}
	for k, v := range s.cfg.Env {
		env[k] = v
	}
	env["ORCHESTRA_SESSION"] = id

	goal := req.Goal
	if goal == "" {
		goal = firstLine(req.Prompt)
	}

	s.spawnMu.Lock()
	defer s.spawnMu.Unlock()
	s.mu.Lock()
	if old, ok := s.sessions[id]; ok && old.State != state.Ended {
		s.mu.Unlock()
		return "", fmt.Errorf("spawn: session %s is already open", old.Name)
	}
	name := s.uniqueName(sessionName(req))
	now := s.cfg.Now()
	delete(s.removed, id) // resuming a session killed earlier
	s.sessions[id] = state.Session{
		ID: id, Name: name, Goal: goal, Cwd: req.Cwd, StartCwd: req.Cwd, Owned: true,
		Model: req.Model, PermissionMode: req.PermissionMode, State: state.Starting, Since: now,
	}
	s.mu.Unlock()

	win, err := s.cfg.Tmux.NewWindow(name, req.Cwd, env, argv)
	server := ""
	if err == nil {
		server, _ = s.cfg.Tmux.ServerID()
	}
	s.mu.Lock()
	if err != nil {
		delete(s.sessions, id)
	} else {
		sess := s.sessions[id]
		sess.Window, sess.Server = win, server
		s.sessions[id] = sess
	}
	if err == nil {
		_ = s.cfg.Tmux.Tag(win, id) // lets a restarted daemon find this session (recover)
	}
	s.mu.Unlock()
	s.broadcast()
	if err != nil {
		return "", err
	}
	s.saveState()
	return id, nil
}

// Attach shows the session's window in orchestra's tmux.
func (s *Server) Attach(id string) error {
	if s.cfg.Tmux == nil {
		return errors.New("attach: no tmux driver")
	}
	s.mu.Lock()
	sess, ok := s.sessions[id]
	s.mu.Unlock()
	switch {
	case !ok:
		return fmt.Errorf("no session %s", id)
	case sess.Window == "":
		return errors.New("not an orchestra session: it has no window to attach to")
	case sess.State == state.Ended:
		return errors.New("session has ended")
	}
	return s.cfg.Tmux.SelectWindow(sess.Window)
}

// Ack marks a session seen: Done (or a heuristic Asking) becomes Idle.
func (s *Server) Ack(id string) error {
	s.mu.Lock()
	_, ok := s.sessions[id]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("no session %s", id)
	}
	s.apply(id, state.Event{Kind: state.Ack, At: s.cfg.Now()})
	return nil
}

// Rename gives a session a new name and returns it as stored (see slug). Names
// address messages, so one that another open session has is refused, and
// messages from or to this session follow the change.
func (s *Server) Rename(id, name string) (string, error) {
	name = slug(name, 24)
	if name == "" {
		return "", errors.New("a name needs a letter or a digit")
	}
	s.spawnMu.Lock() // a session being spawned gets its window with the name it has now
	defer s.spawnMu.Unlock()
	s.mu.Lock()
	sess, ok := s.sessions[id]
	taken := false
	for other, o := range s.sessions {
		taken = taken || other != id && o.State != state.Ended && o.Name == name
	}
	s.mu.Unlock()
	switch {
	case !ok:
		return "", fmt.Errorf("no session %s", id)
	case taken:
		return "", fmt.Errorf("another session is called %s", name)
	case sess.Name == name:
		return name, nil
	}
	if sess.Window != "" && sess.State != state.Ended {
		if err := s.cfg.Tmux.RenameWindow(sess.Window, name); err != nil {
			return "", err
		}
	}
	s.mu.Lock()
	sess, ok = s.sessions[id] // it may have changed or gone meanwhile
	if !ok {
		s.mu.Unlock()
		return "", fmt.Errorf("no session %s", id)
	}
	sess.Name = name
	s.sessions[id] = sess
	changed := false
	for i := range s.messages {
		m := &s.messages[i]
		if m.FromID == id {
			m.From, changed = name, true
		}
		if m.To == id {
			m.ToName, changed = name, true
		}
	}
	if changed {
		if err := s.saveMessages(); err != nil {
			s.logf("rename: save messages: %v", err)
		}
	}
	s.mu.Unlock()
	s.broadcast()
	s.saveState()
	return name, nil
}

// sessionName is the requested name, else a slug of the prompt, else the folder.
func sessionName(req proto.SpawnReq) string {
	if n := slug(req.Name, 24); n != "" {
		return n
	}
	words := strings.Fields(req.Prompt)
	if len(words) > 3 {
		words = words[:3]
	}
	if n := slug(strings.Join(words, " "), 24); n != "" {
		return n
	}
	if n := slug(filepath.Base(req.Cwd), 24); n != "" {
		return n
	}
	return "session"
}

func (s *Server) uniqueName(base string) string {
	taken := map[string]bool{}
	for _, sess := range s.sessions {
		if sess.State != state.Ended {
			taken[sess.Name] = true
		}
	}
	name := base
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

// slug keeps letters, digits, '.', '_' and '-', turning other runs into '-'.
func slug(s string, max int) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '_' {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= max {
			break
		}
	}
	return strings.Trim(b.String(), "-.")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// HookEvents are the Claude Code events orchestra listens to.
var HookEvents = []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure",
	"PermissionRequest", "Notification", "Stop", "StopFailure", "SessionEnd"}

// HookSettings is the --settings JSON that sends every hook event to exe.
// PermissionRequest may be held for the approval timeout, plus a margin.
func HookSettings(exe string, approvalTimeout time.Duration) []byte {
	hooks := map[string]any{}
	for _, ev := range HookEvents {
		h := map[string]any{"type": "command", "command": fmt.Sprintf("%q hook %s", exe, ev), "timeout": 5}
		if ev == "PermissionRequest" {
			h["timeout"] = int((approvalTimeout + time.Minute).Seconds())
		}
		hooks[ev] = []any{map[string]any{"hooks": []any{h}}}
	}
	// Reading messages the user already let through needs no second approval.
	// Nor does writing one: the user can see it, and Hold and the limits apply.
	self := hook.Command(exe)
	allow := map[string]any{"allow": []string{"Bash(" + self + " msg read)", "Bash(" + self + " peers)", "Bash(" + self + " msg send:*)"}}
	out, _ := json.MarshalIndent(map[string]any{"hooks": hooks, "permissions": allow}, "", "  ")
	return append(out, '\n')
}
