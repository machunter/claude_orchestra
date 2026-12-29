package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"orchestra/internal/proto"
)

// ask is a one-line prompt in the footer for a decision: a deny reason, or
// the typed "yes" a risky override needs.
type ask struct {
	kind    string // askDeny | askOverride | askDrop | askReply | askRename
	session string
	request string
	summary string
	input   textinput.Model
}

const (
	askDeny     = "deny"
	askOverride = "override"
	askDrop     = "drop" // request is the message id, summary its sender
)

// actionable is the selected session's oldest request the list can answer:
// a permission request still held (not a question, not timed out).
func (m model) actionable() (proto.SessionView, proto.PendingView, bool) {
	s, ok := m.selected()
	if !ok {
		return s, proto.PendingView{}, false
	}
	for _, p := range s.Pending {
		if !p.IsQuestion() && !p.Released {
			return s, p, true
		}
	}
	return s, proto.PendingView{}, false
}

// releasedOnly reports a selected session whose requests all timed out (D5).
func (m model) releasedOnly() bool {
	s, ok := m.selected()
	if !ok || len(s.Pending) == 0 {
		return false
	}
	for _, p := range s.Pending {
		if !p.Released && !p.IsQuestion() {
			return false
		}
	}
	for _, p := range s.Pending {
		if p.Released {
			return true
		}
	}
	return false
}

// approvalKey handles a/A/R/d/!; handled is false for any other key.
func (m model) approvalKey(key string) (model, tea.Cmd, bool) {
	switch key {
	case "a", "A", "R", "d", "!":
	default:
		return m, nil, false
	}
	s, p, ok := m.actionable()
	if !ok {
		if m.releasedOnly() {
			m.setStatus("it is waiting in the session now: ⏎ to answer it there", true)
		}
		return m, nil, true
	}
	switch key {
	case "a", "A", "R":
		if p.Risky {
			m.setStatus("risky ("+p.Why+"): ⏎ attach to approve, or ! to override", true)
			return m, nil, true
		}
		scope := map[string]string{"a": proto.ScopeOnce, "A": proto.ScopeSession, "R": proto.ScopeRepo}[key]
		if scope != proto.ScopeOnce && !p.CanAlways {
			m.setStatus("Claude offered no rule to remember for this; approve once with a", true)
			return m, nil, true
		}
		label := map[string]string{"a": "approved", "A": "approved for this session", "R": "approved for this repo"}[key]
		m.pendingLabel = label + ": " + p.Summary
		return m, m.decide(proto.Decision{Session: s.ID, Request: p.ID, Behavior: proto.Allow, Scope: scope}), true
	case "d":
		m.ask = newAsk(askDeny, s.ID, p, "reason for Claude (optional)")
		return m, textinput.Blink, true
	case "!":
		if !p.Risky {
			m.setStatus("not risky: approve with a", false)
			return m, nil, true
		}
		m.ask = newAsk(askOverride, s.ID, p, "")
		return m, textinput.Blink, true
	}
	return m, nil, true
}

func newAsk(kind, session string, p proto.PendingView, placeholder string) *ask {
	t := textinput.New()
	t.Prompt = ""
	t.Placeholder = placeholder
	t.CharLimit = 500
	t.Focus()
	return &ask{kind: kind, session: session, request: p.ID, summary: p.Summary, input: t}
}

func (m model) updateAsk(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.ask.kind == askReply {
		return m.updateReply(k)
	}
	if m.ask.kind == askRename {
		return m.updateRename(k)
	}
	a := m.ask
	switch k.String() {
	case "esc", "ctrl+c":
		m.ask = nil
		m.setStatus("", false)
		return m, nil
	case "enter":
		m.ask = nil
		text := strings.TrimSpace(a.input.Value())
		if a.kind == askDrop {
			m.pendingLabel = "dropped the message from " + a.summary + "; it is told"
			if text != "" {
				m.pendingLabel += ", with your reason"
			}
			return m, m.request("drop", proto.Msg{Type: proto.TypeMsgDrop, ID: a.request, Text: text})
		}
		d := proto.Decision{Session: a.session, Request: a.request}
		switch a.kind {
		case askDeny:
			d.Behavior, d.Message = proto.Deny, text
			m.pendingLabel = "denied: " + a.summary
		case askOverride:
			if !strings.EqualFold(text, "yes") {
				m.setStatus("override cancelled", false)
				return m, nil
			}
			d.Behavior, d.Override = proto.Allow, true
			m.pendingLabel = "approved by override: " + a.summary
		}
		return m, m.decide(d)
	}
	var cmd tea.Cmd
	a.input, cmd = a.input.Update(k)
	return m, cmd
}

func (m model) decide(d proto.Decision) tea.Cmd {
	return m.request("decide", proto.Msg{Type: proto.TypeDecide, ID: d.Session, Decide: &d})
}

// afterDecide reports the decision and, when this session has nothing else
// held, moves on to the next session that needs you (inbox triage).
func (m model) afterDecide(id string) model {
	m.setStatus(m.pendingLabel, false)
	m.pendingLabel = ""
	if m.sel != id {
		return m
	}
	s, _ := m.selected()
	held := 0
	for _, p := range s.Pending {
		if !p.IsQuestion() && !p.Released {
			held++
		}
	}
	if held > 1 {
		return m
	}
	list := m.entries()
	if next, ok := nextNeedy(list, m.index(), 1); ok && next != id {
		m.sel = next
	}
	return m
}

func (m model) askView(w int) string {
	a := m.ask
	switch a.kind {
	case askReply:
		return m.replyView(w)
	case askRename:
		return ansi.Truncate(" "+stKey.Render("Rename "+a.summary), w, "…") + "\n " + stDim.Render("name: ") + a.input.View() + stDim.Render("   ⏎ rename · esc cancel")
	case askDrop:
		head := " " + stUrgent.Render("Drop") + " the message from " + a.summary + "; it is told you dropped it"
		return ansi.Truncate(head, w, "…") + "\n " + stDim.Render("reason: ") + a.input.View() + stDim.Render("   ⏎ drop · esc cancel")
	case askDeny:
		head := " " + stUrgent.Render("Deny") + " " + a.summary
		return ansi.Truncate(head, w, "…") + "\n " + stDim.Render("reason: ") + a.input.View() + stDim.Render("   ⏎ send · esc cancel")
	default:
		head := " " + stUrgent.Render("⚠ Approve without attaching?") + " " + a.summary
		return ansi.Truncate(head, w, "…") + "\n " + stDim.Render("type yes: ") + a.input.View() + stDim.Render("   ⏎ confirm · esc cancel")
	}
}

// keyHints are the footer's keys for what is selected.
func (m model) keyHints() []string {
	if msg, ok := m.selectedMessage(); ok {
		return messageHints(msg)
	}
	if _, p, ok := m.actionable(); ok {
		if p.Risky {
			return []string{"⏎ attach to approve", "d deny", "! override", "x stop", "tab next", "j/k move"}
		}
		keys := []string{"a approve"}
		if p.CanAlways {
			keys = append(keys, "A always (session)", "R always (repo)")
		}
		return append(keys, "d deny", "⏎ attach", "x stop", "tab next", "j/k move")
	}
	s, ok := m.selected()
	if !ok {
		return []string{"n new", "q detach", "Q shut down"}
	}
	n := m.pickable()
	if _, q, ok := m.question(); ok {
		if q.Tool == "TrustFolder" {
			return []string{"2 trust folder", "1 no, exit", "⏎ look first", "K kill", "tab next", "j/k move"}
		}
		keys := []string{"⏎ answer in session"}
		if n > 0 {
			keys = []string{fmt.Sprintf("1-%d pick", n), "⏎ attach"}
		}
		return append(keys, "x cancel", "tab next", "j/k move")
	}
	var keys []string
	switch s.State {
	case "ended":
		return []string{"K remove", "tab next", "j/k move", "n new", "q detach", "Q shut down"}
	case "working", "stalled":
		keys = []string{"⏎ attach", "r reply", "x stop"}
	case "starting":
		keys = []string{"⏎ attach", "K kill"}
	case "background":
		keys = []string{"⏎ attach", "r reply"}
	default:
		if n > 0 {
			keys = append(keys, fmt.Sprintf("1-%d pick", n))
		}
		keys = append(keys, "r reply", "⏎ attach", "m seen")
	}
	if m.releasedOnly() {
		keys = []string{"⏎ answer in session", "x stop"}
	}
	return append(keys, "tab next", "j/k move", "K kill", "e rename", "n new", "q detach", "Q shut down")
}
