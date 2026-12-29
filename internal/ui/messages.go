package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"orchestra/internal/proto"
)

// entry is one row of the list: a session, or a message between two sessions
// that waits for you.
type entry struct {
	id      string // session id, or "msg:" + message id
	session *proto.SessionView
	msg     *proto.Message
}

func (e entry) needy() bool {
	if e.msg != nil {
		return e.msg.Status == proto.MsgHeld
	}
	return needy(e.session.State)
}

// entries lists the rows: blocked and asking sessions, then messages, then
// the other sessions.
func (m model) entries() []entry {
	list := m.sessions()
	out := make([]entry, 0, len(list)+len(m.snap.Messages))
	i := 0
	for ; i < len(list) && (list[i].State == "blocked" || list[i].State == "asking"); i++ {
		out = append(out, entry{id: list[i].ID, session: &list[i]})
	}
	for j := range m.snap.Messages {
		out = append(out, entry{id: "msg:" + m.snap.Messages[j].ID, msg: &m.snap.Messages[j]})
	}
	for ; i < len(list); i++ {
		out = append(out, entry{id: list[i].ID, session: &list[i]})
	}
	return out
}

func (m model) selectedMessage() (proto.Message, bool) {
	for _, msg := range m.snap.Messages {
		if "msg:"+msg.ID == m.sel {
			return msg, true
		}
	}
	return proto.Message{}, false
}

// messageKey handles the keys that act on a selected message. Session keys do
// nothing there.
func (m model) messageKey(key string) (model, tea.Cmd, bool) {
	msg, ok := m.selectedMessage()
	if !ok {
		return m, nil, false
	}
	switch key {
	case "a":
		if msg.Status == proto.MsgQueued {
			if !msg.CanForce {
				m.setStatus("already sent, "+waitText(msg), false)
				return m, nil, true
			}
			m.pendingLabel = "delivering to " + msg.ToName + " now; its question to you stays open"
			return m, m.request("send", proto.Msg{Type: proto.TypeMsgSend, ID: msg.ID}), true
		}
		m.pendingLabel = "sent to " + msg.ToName
		return m, m.request("send", proto.Msg{Type: proto.TypeMsgSend, ID: msg.ID}), true
	case "d":
		if msg.FromID == "" || msg.Kind == proto.KindDropped {
			m.pendingLabel = "dropped the message from " + msg.From
			if msg.Kind != proto.KindDropped {
				m.pendingLabel += " (it can't be told: it isn't an orchestra session)"
			}
			return m, m.request("drop", proto.Msg{Type: proto.TypeMsgDrop, ID: msg.ID}), true
		}
		m.ask = newAsk(askDrop, "", proto.PendingView{ID: msg.ID, Summary: msg.From}, "reason for "+msg.From+" (optional)")
		return m, textinput.Blink, true
	case "enter":
		return m, m.request("attach", proto.Msg{Type: proto.TypeAttach, ID: msg.To}), true
	case "A", "R", "!", "r", "x", "K", "m", "1", "2", "3", "4", "5", "6", "7", "8", "9":
		return m, nil, true
	}
	return m, nil, false
}

func messageHints(msg proto.Message) []string {
	keys := []string{"a send", "d drop", "⏎ open receiver", "M mode", "tab next", "j/k move"}
	if msg.Status == proto.MsgQueued {
		keys = keys[1:]
		if msg.CanForce {
			keys = append([]string{"a deliver anyway"}, keys...)
		}
	}
	return keys
}

// waitText is what a sent message waits for.
func waitText(msg proto.Message) string {
	if msg.Wait == "" {
		return "waiting"
	}
	return msg.Wait
}

func messageStatus(msg proto.Message) string {
	if msg.Status == proto.MsgQueued {
		return "sent, " + waitText(msg)
	}
	if msg.HeldWhy != "" {
		return "held: " + msg.HeldWhy
	}
	return "held for you"
}

func (m model) messageRow(msg proto.Message, w int) string {
	cursor := "  "
	if "msg:"+msg.ID == m.sel {
		cursor = "▸ "
	}
	age := ago(m.now.Sub(msg.At))
	head := cursor + pad("✉", 2) + " " + ansi.Truncate(msg.From+" → "+msg.ToName, max(w/3, 10), "…") + "  "
	text := "“" + oneLine(msg.Text) + "”"
	if msg.Kind != "" {
		text = stDim.Render(pad(msg.Kind, 9)) + text
	}
	if msg.Status == proto.MsgQueued {
		text = stDim.Render("sent, "+waitText(msg)+"  ") + text
	}
	line := head + pad(text, max(w-lipgloss.Width(head)-lipgloss.Width(age)-2, 0)) + " " + age + " "
	if "msg:"+msg.ID == m.sel {
		return stSel.Render(line)
	}
	return line
}

func (m model) messageDetail(msg proto.Message, w int) string {
	var b strings.Builder
	line := func(str string) { b.WriteString(ansi.Truncate(str, w, "…") + "\n") }
	line(" ▸ ✉ " + stTitle.Render(msg.From) + " → " + stTitle.Render(msg.ToName))
	status := messageStatus(msg) + " · " + ago(m.now.Sub(msg.At))
	if msg.Kind != "" {
		status = msg.Kind + " · " + status
	}
	line("   " + stDim.Render(status))
	wrapped := strings.Split(lipgloss.NewStyle().Width(max(w-6, 20)).Render(msg.Text), "\n")
	if room := max(m.h/2-4, 3); len(wrapped) > room {
		more := len(wrapped) - room + 1
		wrapped = append(wrapped[:room-1], stDim.Render(fmt.Sprintf("… %d more lines (all of it is in messages.json)", more)))
	}
	for _, l := range wrapped {
		line("     " + strings.TrimRight(l, " "))
	}
	return b.String()
}
