package ui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"orchestra/internal/proto"
)

// messagingLabel is the header's word on the message controls. A daemon from
// before they existed only ever holds.
func messagingLabel(v proto.Messaging) string {
	switch {
	case v.Paused:
		return stUrgent.Render("✉ paused")
	case v.Mode == proto.ModeFree:
		return stKey.Render("✉ free")
	}
	return "✉ hold"
}

func (m model) setMessaging(what, label string) (model, tea.Cmd) {
	m.pendingLabel = label
	return m, m.request("messaging", proto.Msg{Type: proto.TypeMsgMode, Text: what})
}

func (m model) togglePause() (model, tea.Cmd) {
	if m.snap.Messaging.Paused {
		return m.setMessaging(proto.ModeResume, "messaging resumed")
	}
	return m.setMessaging(proto.ModePause, "messaging paused: nothing goes in until you press P again")
}

// updateMessaging handles keys on the messaging screen (M).
func (m model) updateMessaging(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "esc", "M", "q", "ctrl+c":
		m.messaging = false
		m.setStatus("", false)
	case "h":
		return m.setMessaging(proto.ModeHold, "hold: every message waits for you")
	case "f":
		return m.setMessaging(proto.ModeFree, "free: new messages go out by themselves; those already held still wait")
	case "P":
		return m.togglePause()
	}
	return m, nil
}

func (m model) messagingView(w int) string {
	var b strings.Builder
	line := func(s string) { b.WriteString(ansi.Truncate(s, w, "…") + "\n") }
	v := m.snap.Messaging
	mark := func(on bool) string {
		if on {
			return "● "
		}
		return "○ "
	}
	free := v.Mode == proto.ModeFree
	line(" " + stTitle.Render("Messages between sessions"))
	line("")
	line("  " + mark(!free) + stKey.Render("h") + " hold   every message waits for you to send or drop it")
	line("  " + mark(free) + stKey.Render("f") + " free   new messages go out by themselves")
	line("           " + stDim.Render("held after 6 between two sessions without you, or 10 an hour from one"))
	pause := " pause  stop all messages, in both modes"
	if v.Paused {
		pause = " resume  " + stUrgent.Render("paused: nothing goes in")
	}
	line("  " + mark(v.Paused) + stKey.Render("P") + pause)
	line("")
	line(" " + stTitle.Render("Delivered lately"))
	if len(v.Recent) == 0 {
		line("  " + stDim.Render("none since the daemon started"))
	}
	room := max(m.h-14, 1)
	for i := len(v.Recent) - 1; i >= 0 && room > 0; i, room = i-1, room-1 {
		msg := v.Recent[i]
		how := "you sent it"
		if msg.Free {
			how = "free"
		}
		line("  " + pad(ago(m.now.Sub(msg.At)), 7) + " " + pad(msg.From+" → "+msg.ToName, max(w/3, 10)) + "  " +
			stDim.Render(pad(how, 12)) + "“" + oneLine(msg.Text) + "”")
	}
	line("")
	line(" " + stDim.Render("esc back to the list · full text of every message: orchestra msg log"))
	if m.status != "" {
		st := m.status
		if m.statusErr {
			st = stErr.Render(st)
		}
		line(" " + st)
	}
	return b.String()
}
