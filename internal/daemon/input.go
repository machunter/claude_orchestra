package daemon

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"orchestra/internal/state"
)

// Typing into a session goes through tmux keys, so the daemon checks what is
// on screen first: a dialog would take the keys as answers. Escape twice
// opens Claude's rewind menu, so interrupts are spaced out.
const interruptGap = 2 * time.Second

// pasteSettle is the pause between a paste and its Enter, so Claude has
// finished taking in the paste when the Enter arrives.
const pasteSettle = 150 * time.Millisecond

// live returns an owned session that still has its window.
func (s *Server) live(id string) (state.Session, error) {
	if s.cfg.Tmux == nil {
		return state.Session{}, errors.New("no tmux driver")
	}
	s.mu.Lock()
	sess, ok := s.sessions[id]
	s.mu.Unlock()
	switch {
	case !ok:
		return sess, fmt.Errorf("no session %s", id)
	case sess.Window == "":
		return sess, errors.New("not started from orchestra: it has no window to type into")
	case sess.State == state.Ended:
		return sess, errors.New("session has ended")
	}
	return sess, nil
}

// Reply types text into the session's prompt and presses Enter. While Claude
// works, Claude Code queues it for its next step.
func (s *Server) Reply(id, text string) error {
	text = strings.TrimRight(text, " \t\r\n")
	if strings.TrimSpace(text) == "" {
		return errors.New("empty reply")
	}
	sess, err := s.live(id)
	if err != nil {
		return err
	}
	if sess.State == state.Starting {
		return errors.New("the session is still starting")
	}
	for _, p := range sess.Pending {
		if p.Tool == state.TrustTool {
			return errors.New("Claude asks whether to trust this folder first: 2 trusts it, 1 exits")
		}
		if p.IsQuestion() {
			return errors.New("Claude is showing a question: pick with its number, or ⏎ to answer in the session")
		}
		return errors.New("a permission request is waiting: answer it first")
	}
	screen, err := s.cfg.Tmux.Capture(sess.Window)
	if err != nil {
		return err
	}
	if d := dialogOnScreen(screen); d != "" {
		return fmt.Errorf("Claude is showing %s: ⏎ to answer it in the session", d)
	}
	if strings.Contains(text, "\n") {
		err = s.cfg.Tmux.Paste(sess.Window, text)
		time.Sleep(pasteSettle)
	} else {
		err = s.cfg.Tmux.SendText(sess.Window, text)
	}
	if err != nil {
		return err
	}
	return s.cfg.Tmux.SendKeys(sess.Window, "Enter")
}

// Pick chooses option n (1-based) of what the session asks: Claude's question
// picker, the folder trust dialog, or a numbered list at the end of its last
// message (answered by replying with the number).
func (s *Server) Pick(id string, n int) error {
	sess, err := s.live(id)
	if err != nil {
		return err
	}
	var q *state.Pending
	for i := range sess.Pending {
		if sess.Pending[i].IsQuestion() {
			q = &sess.Pending[i]
			break
		}
		return errors.New("a permission request is waiting: digits don't answer those (a/d, or ⏎)")
	}
	if q == nil {
		if sess.State != state.Asking && sess.State != state.Done && sess.State != state.Idle {
			return errors.New("nothing to pick")
		}
		if opts := state.NumberedOptions(sess.LastMessage); n >= 1 && n <= opts {
			return s.Reply(id, strconv.Itoa(n))
		}
		return errors.New("its last message has no numbered option " + strconv.Itoa(n))
	}
	if len(q.Questions) != 1 {
		return fmt.Errorf("%d questions at once: ⏎ to answer them in the session", len(q.Questions))
	}
	qq := q.Questions[0]
	if qq.Multi {
		return errors.New("several answers allowed: ⏎ to pick them in the session")
	}
	if n < 1 || n > len(qq.Options) {
		return fmt.Errorf("no option %d (1–%d)", n, len(qq.Options))
	}
	screen, err := s.cfg.Tmux.Capture(sess.Window)
	if err != nil {
		return err
	}
	if q.Tool == state.TrustTool {
		keys, err := trustKeys(screen, qq.Options[n-1])
		if err != nil {
			return err
		}
		return s.cfg.Tmux.SendKeys(sess.Window, keys...)
	}
	if dialogOnScreen(screen) != "a question" {
		return errors.New("the question is not on screen: ⏎ to answer it in the session")
	}
	// A digit selects that option and submits a single question (2.1.348).
	return s.cfg.Tmux.SendKeys(sess.Window, strconv.Itoa(n))
}

// Interrupt presses Escape once, as Claude's footer suggests: it stops the
// turn, cancels a question, or says no to a permission prompt.
func (s *Server) Interrupt(id string) error {
	sess, err := s.live(id)
	if err != nil {
		return err
	}
	busy := sess.State == state.Working || sess.State == state.Blocked || sess.State == state.Stalled ||
		sess.State == state.Asking && len(sess.Pending) > 0
	if !busy {
		return errors.New("nothing to interrupt")
	}
	now := s.cfg.Now()
	s.mu.Lock()
	if last, ok := s.escAt[id]; ok && now.Sub(last) < interruptGap {
		s.mu.Unlock()
		return errors.New("already interrupted") // a second Escape opens Claude's rewind menu
	}
	s.escAt[id] = now
	s.mu.Unlock()
	return s.cfg.Tmux.SendKeys(sess.Window, "Escape")
}

// Kill closes the session's window, ending Claude (its transcript stays, so
// `claude --resume <id>` still works), and drops it from the list. An ended
// session is just dropped.
func (s *Server) Kill(id string) error {
	s.mu.Lock()
	sess, ok := s.sessions[id]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("no session %s", id)
	}
	if sess.State != state.Ended {
		if sess.Window == "" {
			return errors.New("not started from orchestra: close it in its own terminal")
		}
		if s.cfg.Tmux == nil {
			return errors.New("no tmux driver")
		}
		if err := s.cfg.Tmux.KillWindow(sess.Window); err != nil {
			if wins, werr := s.cfg.Tmux.Windows(); werr != nil || wins[sess.Window] {
				return err
			}
		}
	}
	s.mu.Lock()
	delete(s.sessions, id)
	delete(s.quiet, id)
	delete(s.escAt, id)
	delete(s.died, id)
	s.removed[id] = s.cfg.Now()
	if cancel, ok := s.tailers[id]; ok {
		cancel()
		delete(s.tailers, id)
	}
	s.mu.Unlock()
	s.release(id, "", "", true)
	s.broadcast()
	return nil
}

// dialogOnScreen names the dialog at the bottom of a pane ("" if none), where
// typed text would be taken as an answer. Only the last lines count: a
// message can quote a dialog's words.
func dialogOnScreen(screen string) string {
	var tail []string
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0 && len(tail) < 25; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			tail = append(tail, lines[i])
		}
	}
	text := strings.ToLower(strings.Join(tail, "\n"))
	switch {
	case strings.Contains(text, "trust this folder"):
		return "the folder trust dialog"
	case promptOnScreen(strings.Join(tail, "\n")):
		return "a permission prompt"
	case strings.Contains(text, "enter to select") || strings.Contains(text, "space to toggle"):
		return "a question"
	case strings.Contains(text, "enter to confirm") || strings.Contains(text, "esc to cancel"):
		return "a dialog"
	}
	return ""
}

// trustKeys moves the trust dialog's cursor (❯) to the option labelled want
// and confirms. The options are listed one per line (F12).
func trustKeys(screen, want string) ([]string, error) {
	if dialogOnScreen(screen) != "the folder trust dialog" {
		return nil, errors.New("the trust dialog is not on screen any more")
	}
	cursor, target := -1, -1
	idx := 0
	for _, l := range strings.Split(screen, "\n") {
		t := strings.TrimSpace(l)
		isOpt := strings.Contains(t, "No, exit") || strings.Contains(t, "trust this folder") && !strings.Contains(t, "?")
		if !isOpt {
			continue
		}
		if strings.HasPrefix(t, "❯") || strings.HasPrefix(t, ">") {
			cursor = idx
		}
		if strings.Contains(t, want) {
			target = idx
		}
		idx++
	}
	if cursor < 0 || target < 0 {
		return nil, errors.New("could not read the trust dialog: ⏎ to answer it in the session")
	}
	var keys []string
	for ; cursor < target; cursor++ {
		keys = append(keys, "Down")
	}
	for ; cursor > target; cursor-- {
		keys = append(keys, "Up")
	}
	return append(keys, "Enter"), nil
}
