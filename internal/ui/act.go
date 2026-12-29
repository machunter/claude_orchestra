package ui

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"orchestra/internal/proto"
	"orchestra/internal/state"
)

// askReply is the footer prompt for a reply typed from the list.
const askReply = "reply"

// askRename is the footer prompt for a session's new name.
const askRename = "rename"

// editorDoneMsg reports the end of a reply written in $EDITOR.
type editorDoneMsg struct {
	session, name, file string
	err                 error
}

// question is the selected session's question shown in Claude's picker or
// trust dialog, if any.
func (m model) question() (proto.SessionView, proto.PendingView, bool) {
	s, ok := m.selected()
	if !ok {
		return s, proto.PendingView{}, false
	}
	for _, p := range s.Pending {
		if p.IsQuestion() {
			return s, p, true
		}
	}
	return s, proto.PendingView{}, false
}

// pickable is how many options digits can choose for the selected session:
// a single one-answer question, else a numbered list ending its last message.
func (m model) pickable() int {
	s, ok := m.selected()
	if !ok || s.Window == "" {
		return 0
	}
	if _, q, ok := m.question(); ok {
		if len(q.Questions) == 1 && !q.Questions[0].Multi {
			return min(len(q.Questions[0].Options), 9)
		}
		return 0
	}
	if len(s.Pending) > 0 {
		return 0
	}
	if s.State == "asking" || s.State == "done" || s.State == "idle" {
		return min(state.NumberedOptions(s.LastMessage), 9)
	}
	return 0
}

// actionKey handles r, 1–9, x, K and e; handled is false for any other key.
func (m model) actionKey(key string) (model, tea.Cmd, bool) {
	s, ok := m.selected()
	isDigit := len(key) == 1 && key[0] >= '1' && key[0] <= '9'
	if key != "r" && key != "x" && key != "K" && key != "e" && !isDigit {
		return m, nil, false
	}
	if !ok {
		return m, nil, true
	}
	if key == "e" {
		t := textinput.New()
		t.Prompt = ""
		t.CharLimit = 60
		t.SetValue(s.Name)
		t.Focus()
		m.ask = &ask{kind: askRename, session: s.ID, summary: s.Name, input: t}
		m.setStatus("", false)
		return m, textinput.Blink, true
	}
	if s.Window == "" && key != "K" {
		m.setStatus("not started from orchestra: answer it in its own terminal", true)
		return m, nil, true
	}
	switch {
	case key == "r":
		if _, _, ok := m.actionable(); ok {
			m.setStatus("a permission request is waiting: answer it first (a/d), or ⏎ to attach", true)
			return m, nil, true
		}
		if _, q, ok := m.question(); ok {
			m.setStatus(questionHint(q, m.pickable()), true)
			return m, nil, true
		}
		switch s.State {
		case "ended":
			m.setStatus("session has ended", true)
			return m, nil, true
		case "starting":
			m.setStatus("still starting", true)
			return m, nil, true
		}
		if m.releasedOnly() {
			m.setStatus("it is waiting in the session now: ⏎ to answer it there", true)
			return m, nil, true
		}
		t := textinput.New()
		t.Prompt = ""
		t.Placeholder = "message for Claude"
		t.CharLimit = 4000
		t.Focus()
		m.ask = &ask{kind: askReply, session: s.ID, summary: s.Name, input: t}
		return m, textinput.Blink, true
	case isDigit:
		n := int(key[0] - '0')
		limit := m.pickable()
		if limit == 0 {
			if _, q, ok := m.question(); ok {
				m.setStatus(questionHint(q, 0), true)
			}
			return m, nil, true // digits do nothing elsewhere; never a permission answer
		}
		if n > limit {
			m.setStatus(fmt.Sprintf("no option %d (1–%d)", n, limit), true)
			return m, nil, true
		}
		m.pendingLabel = "picked " + optionLabel(s, n) + " in " + s.Name
		return m, m.request("pick", proto.Msg{Type: proto.TypePick, ID: s.ID, Option: n}), true
	case key == "x":
		m.pendingLabel = "interrupted " + s.Name
		return m, m.request("interrupt", proto.Msg{Type: proto.TypeInterrupt, ID: s.ID}), true
	case key == "K":
		if s.State == "ended" {
			m.pendingLabel = "removed " + s.Name
			return m, m.request("kill", proto.Msg{Type: proto.TypeKill, ID: s.ID}), true
		}
		if s.Window == "" {
			m.setStatus("not started from orchestra: close it in its own terminal", true)
			return m, nil, true
		}
		m.confirm = &confirm{typed: s.Busy(), kill: s.ID, name: s.Name}
		return m, nil, true
	}
	return m, nil, true
}

// optionLabel names option n for the status line.
func optionLabel(s proto.SessionView, n int) string {
	for _, p := range s.Pending {
		if p.IsQuestion() && len(p.Questions) == 1 && n <= len(p.Questions[0].Options) {
			return "“" + p.Questions[0].Options[n-1] + "”"
		}
	}
	return strconv.Itoa(n)
}

func questionHint(q proto.PendingView, pickable int) string {
	switch {
	case q.Tool == "TrustFolder":
		return "trust this folder? 2 trusts it, 1 exits, ⏎ to look first"
	case pickable > 0:
		return fmt.Sprintf("pick an answer with 1–%d, or ⏎ to answer in the session", pickable)
	default:
		return "this question takes several answers: ⏎ to answer it in the session"
	}
}

// updateReply handles keys while a reply is being typed in the footer.
func (m model) updateReply(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	a := m.ask
	switch k.String() {
	case "esc", "ctrl+c":
		m.ask = nil
		m.setStatus("", false)
		return m, nil
	case "enter":
		m.ask = nil
		text := strings.TrimSpace(a.input.Value())
		if text == "" {
			m.setStatus("", false)
			return m, nil
		}
		return m, m.reply(a.session, a.summary, text)
	case "ctrl+e":
		m.ask = nil
		return m, editReply(a.session, a.summary, a.input.Value())
	}
	var cmd tea.Cmd
	a.input, cmd = a.input.Update(k)
	return m, cmd
}

// updateRename handles keys while a new name is being typed in the footer.
func (m model) updateRename(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	a := m.ask
	switch k.String() {
	case "esc", "ctrl+c":
		m.ask = nil
		return m, nil
	case "enter":
		m.ask = nil
		name := strings.TrimSpace(a.input.Value())
		if name == "" || name == a.summary {
			return m, nil
		}
		return m, m.request("rename", proto.Msg{Type: proto.TypeRename, ID: a.session, Text: name})
	}
	var cmd tea.Cmd
	a.input, cmd = a.input.Update(k)
	return m, cmd
}

func (m *model) reply(session, name, text string) tea.Cmd {
	m.pendingLabel = "sent to " + name
	return m.request("reply", proto.Msg{Type: proto.TypeReply, ID: session, Text: text})
}

// editReply opens $VISUAL or $EDITOR (vi otherwise) on a file holding the
// reply so far; saving a non-empty file sends it.
func editReply(session, name, draft string) tea.Cmd {
	f, err := os.CreateTemp("", "orchestra-reply-*.md")
	if err != nil {
		return func() tea.Msg { return editorDoneMsg{err: err} }
	}
	_, _ = f.WriteString(draft)
	f.Close()
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	argv := strings.Fields(editor) // allows "code -w"
	c := exec.Command(argv[0], append(argv[1:], f.Name())...)
	return tea.ExecProcess(c, func(err error) tea.Msg {
		return editorDoneMsg{session: session, name: name, file: f.Name(), err: err}
	})
}

func (m model) editorDone(msg editorDoneMsg) (tea.Model, tea.Cmd) {
	if msg.file != "" {
		defer os.Remove(msg.file)
	}
	if msg.err != nil {
		m.setStatus("editor: "+msg.err.Error(), true)
		return m, nil
	}
	b, err := os.ReadFile(msg.file)
	if err != nil {
		m.setStatus("editor: "+err.Error(), true)
		return m, nil
	}
	text := strings.TrimSpace(string(b))
	if text == "" {
		m.setStatus("empty reply: nothing sent", false)
		return m, nil
	}
	return m, m.reply(msg.session, msg.name, text)
}

func (m model) replyView(w int) string {
	a := m.ask
	head := " " + stKey.Render("Reply to "+a.summary)
	if s, ok := m.selected(); ok && s.ID == a.session && s.State == "working" {
		head += stDim.Render("  Claude is working: it reads this after its current step")
	}
	return ansi.Truncate(head, w, "…") + "\n " + a.input.View() + stDim.Render("   ⏎ send · ctrl+e editor · esc cancel")
}
