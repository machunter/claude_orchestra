package daemon

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"orchestra/internal/proto"
)

// Glyphs per state, as in the list.
var glyphs = map[string]string{
	"blocked": "🔴", "asking": "🟠", "done": "🟡", "stalled": "🟣",
	"working": "🟢", "starting": "🟢", "idle": "⚪", "ended": "⚫", "background": "🔵",
}

// alert is one session newly needing you.
type alert struct {
	session, name, window, text string
	blocked                     bool
	message                     bool // held, from one session to another
}

// presenter turns snapshots into what you see outside the list: the tmux
// status badge, a state dot on each window's tab, and desktop notifications.
// It runs in its own goroutine so tmux and osascript never hold up the daemon.
func (s *Server) presenter(ctx context.Context) {
	var (
		badge     string
		dots      = map[string]string{} // window → glyph last set
		seen      = map[string]string{} // session → what we last alerted on
		queue     []alert
		lastSent  time.Time
		flush     <-chan time.Time
		flushTime *time.Timer
		started   bool // the first snapshot is the baseline: no alerts for what already waited
	)
	send := func(now time.Time) {
		if len(queue) > 0 && s.cfg.Notify != nil {
			title, body := notification(queue)
			s.cfg.Notify(title, body)
			lastSent = now
		}
		queue = nil
	}
	for {
		select {
		case <-ctx.Done():
			if flushTime != nil {
				flushTime.Stop()
			}
			return
		case <-flush:
			flush = nil
			send(s.cfg.Now())
		case snap := <-s.present:
			if s.cfg.Tmux != nil {
				if b := badgeText(snap); b != badge {
					if s.cfg.Tmux.SetOption("", "@orchestra_badge", b) == nil {
						badge = b
					}
				}
				for _, v := range snap.Sessions {
					if v.Window == "" {
						continue
					}
					if g := glyphs[v.State] + " "; dots[v.Window] != g {
						if s.cfg.Tmux.SetOption(v.Window, "@orchestra_glyph", g) == nil {
							dots[v.Window] = g
						}
					}
				}
			}
			fresh := alerts(snap, seen)
			if !started {
				started = true
				continue // a restart or upgrade must not re-announce everything
			}
			if len(fresh) == 0 || s.cfg.Notify == nil {
				continue
			}
			if s.cfg.Tmux != nil {
				// Skip the session you are looking at: its own screen shows it.
				if win, attached := s.cfg.Tmux.ActiveWindow(); attached {
					fresh = dropWindow(fresh, win)
				}
			}
			if len(fresh) == 0 {
				continue
			}
			queue = mergeAlerts(queue, fresh)
			now := s.cfg.Now()
			if wait := s.cfg.NotifyEvery - now.Sub(lastSent); wait <= 0 {
				send(now) // nothing sent lately: tell you right away
			} else if flush == nil {
				// Sent one moments ago: gather the rest of the window into one.
				flushTime = time.NewTimer(wait)
				flush = flushTime.C
			}
		}
	}
}

// alerts finds sessions that have started needing you since the last
// snapshot: newly Blocked or Asking, or a new request while Blocked. It
// updates seen.
func alerts(snap proto.Snapshot, seen map[string]string) []alert {
	var out []alert
	live := map[string]bool{}
	for _, v := range snap.Sessions {
		live[v.ID] = true
		if v.State != "blocked" && v.State != "asking" {
			delete(seen, v.ID)
			continue
		}
		key := v.State
		for _, p := range v.Pending {
			key += " " + p.ID
		}
		if v.State == "asking" && len(v.Pending) == 0 {
			key += " " + v.Since.String()
		}
		if seen[v.ID] == key {
			continue
		}
		old := seen[v.ID]
		seen[v.ID] = key
		if old != "" && v.State == "blocked" && !newRequest(old, v) {
			continue // a request closed; nothing new to look at
		}
		out = append(out, alert{session: v.ID, name: v.Name, window: v.Window, text: alertText(v), blocked: v.State == "blocked"})
	}
	for _, m := range snap.Messages {
		id := "msg:" + m.ID
		live[id] = true
		if m.Status != proto.MsgHeld || seen[id] != "" {
			continue
		}
		seen[id] = m.Status
		out = append(out, alert{session: id, name: m.From + " → " + m.ToName, text: oneLine(m.Text), message: true})
	}
	for id := range seen {
		if !live[id] {
			delete(seen, id)
		}
	}
	return out
}

func newRequest(oldKey string, v proto.SessionView) bool {
	have := map[string]bool{}
	for _, f := range strings.Fields(oldKey) {
		have[f] = true
	}
	for _, p := range v.Pending {
		if !have[p.ID] {
			return true
		}
	}
	return false
}

func alertText(v proto.SessionView) string {
	for _, p := range v.Pending {
		if len(p.Questions) > 0 {
			return p.Questions[0].Question
		}
		t := p.Summary
		if p.Risky {
			t = "⚠ " + t
		}
		return t
	}
	if v.LastMessage != "" {
		lines := strings.Split(strings.TrimSpace(v.LastMessage), "\n")
		return strings.TrimSpace(lines[len(lines)-1])
	}
	return v.State
}

func dropWindow(as []alert, win string) []alert {
	out := as[:0]
	for _, a := range as {
		if a.window == "" || a.window != win {
			out = append(out, a)
		}
	}
	return out
}

// mergeAlerts adds fresh alerts, keeping one (the newest) per session.
func mergeAlerts(queue, fresh []alert) []alert {
	for _, f := range fresh {
		replaced := false
		for i := range queue {
			if queue[i].session == f.session {
				queue[i], replaced = f, true
			}
		}
		if !replaced {
			queue = append(queue, f)
		}
	}
	return queue
}

func (a alert) glyph() string {
	switch {
	case a.message:
		return "✉"
	case a.blocked:
		return glyphs["blocked"]
	}
	return glyphs["asking"]
}

// notification words a batch: one session in full, several by name.
func notification(q []alert) (title, body string) {
	if len(q) == 1 {
		a := q[0]
		return "orchestra · " + a.name, a.glyph() + " " + a.text
	}
	names := make([]string, len(q))
	what := "sessions"
	for i, a := range q {
		if a.message {
			what = "things"
		}
		names[i] = a.glyph() + " " + a.name
	}
	return fmt.Sprintf("orchestra · %d %s need you", len(q), what), strings.Join(names, "  ")
}

// badgeText counts what needs you, for the tmux status line: "🔴1 🟠2 🟡1 ".
func badgeText(snap proto.Snapshot) string {
	n := map[string]int{}
	for _, v := range snap.Sessions {
		n[v.State]++
	}
	var b strings.Builder
	for _, st := range []string{"blocked", "asking", "done"} {
		if n[st] > 0 {
			fmt.Fprintf(&b, "%s%d ", glyphs[st], n[st])
		}
	}
	held := 0
	for _, m := range snap.Messages {
		if m.Status == proto.MsgHeld {
			held++
		}
	}
	if held > 0 {
		fmt.Fprintf(&b, "✉ %d ", held)
	}
	return b.String()
}

// MacNotify shows a macOS notification with osascript. Title and body go in
// as arguments, never into the script, so no text can break out of it.
func MacNotify(title, body string) {
	cmd := exec.Command("osascript",
		"-e", "on run argv",
		"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
		"-e", "end run",
		"--", title, body)
	_ = cmd.Start()
	go func() { _ = cmd.Wait() }()
}
