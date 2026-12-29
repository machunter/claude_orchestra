// Package ui is orchestra's TUI: an attention inbox of sessions, most urgent
// first, with a detail pane for the selected one.
package ui

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"orchestra/internal/proto"
)

// Options configure the TUI.
type Options struct {
	Socket     string // daemon socket
	TmuxSocket string // orchestra's tmux server (tmux -L)
	InTmux     bool   // running inside orchestra's tmux, in window 0
	Cwd        string // default folder for new sessions
}

// Run shows the TUI until the user quits.
func Run(o Options) error {
	p := tea.NewProgram(newModel(o), tea.WithAltScreen(), tea.WithReportFocus())
	go subscribe(o.Socket, p)
	_, err := p.Run()
	return err
}

type (
	snapMsg   proto.Snapshot
	downMsg   struct{ err error }
	tickMsg   time.Time
	resultMsg struct {
		action, id string
		res        proto.Result
		err        error
	}
	execDoneMsg struct {
		id  string
		err error
	}
)

// subscribe streams snapshots into the program, reconnecting while the daemon is away.
func subscribe(sock string, p *tea.Program) {
	for {
		err := func() error {
			c, err := net.DialTimeout("unix", sock, time.Second)
			if err != nil {
				return err
			}
			defer c.Close()
			if err := json.NewEncoder(c).Encode(proto.Msg{Type: proto.TypeSubscribe}); err != nil {
				return err
			}
			r := bufio.NewReader(c)
			for {
				line, err := r.ReadBytes('\n')
				if err != nil {
					return err
				}
				var snap proto.Snapshot
				if json.Unmarshal(line, &snap) == nil {
					p.Send(snapMsg(snap))
				}
			}
		}()
		p.Send(downMsg{err})
		time.Sleep(time.Second)
	}
}

// call sends one request to the daemon and reads its Result.
func call(sock string, msg proto.Msg) (proto.Result, error) {
	c, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		return proto.Result{}, errors.New("daemon not running")
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	if err := json.NewEncoder(c).Encode(msg); err != nil {
		return proto.Result{}, err
	}
	var res proto.Result
	if err := json.NewDecoder(c).Decode(&res); err != nil {
		return proto.Result{}, err
	}
	return res, nil
}

func (m model) request(action string, msg proto.Msg) tea.Cmd {
	sock := m.o.Socket
	return func() tea.Msg {
		res, err := call(sock, msg)
		if err == nil && !res.OK {
			err = errors.New(res.Error)
		}
		return resultMsg{action: action, id: msg.ID, res: res, err: err}
	}
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

type model struct {
	o         Options
	snap      proto.Snapshot
	connected bool
	everConn  bool
	sel       string // selected session id
	w, h      int
	now       time.Time
	status    string
	statusErr bool
	form      *form
	attached  string   // session shown with select-window; acked on return if Done (D6)
	confirm   *confirm // asking "shut down?"
	ask       *ask     // deny reason or override confirmation
	// pendingLabel is the status shown once the in-flight decision succeeds.
	pendingLabel string
	messaging    bool // showing the messaging screen (M)
}

// confirm is the shutdown question. With busy sessions a stray y must not
// close them, so it takes typing "yes" (like the risky override).
type confirm struct {
	typed  bool   // needs "yes" + enter, not y
	answer string // typed so far
	kill   string // set: kill this session (K), not shut down (Q)
	name   string // the session's name, for the question
}

func newModel(o Options) model { return model{o: o, now: time.Now(), w: 100, h: 30} }

func (m model) Init() tea.Cmd { return tick() }

func (m model) sessions() []proto.SessionView { return m.snap.Sessions }

func (m model) index() int {
	for i, e := range m.entries() {
		if e.id == m.sel {
			return i
		}
	}
	return -1
}

func (m model) selected() (proto.SessionView, bool) {
	for _, s := range m.sessions() {
		if s.ID == m.sel {
			return s, true
		}
	}
	return proto.SessionView{}, false
}

func (m *model) setStatus(s string, isErr bool) { m.status, m.statusErr = s, isErr }

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		return m, nil
	case tickMsg:
		m.now = time.Time(msg)
		return m, tick()
	case snapMsg:
		m.snap = proto.Snapshot(msg)
		if !m.connected && m.everConn {
			m.setStatus("reconnected to daemon", false)
		}
		m.connected, m.everConn = true, true
		if list := m.entries(); m.index() < 0 && len(list) > 0 {
			m.sel = list[0].id
		}
		return m, nil
	case downMsg:
		m.connected = false
		return m, nil
	case tea.FocusMsg:
		// Back from a session window (F12). D6: looking at a Done session acks it.
		if id := m.attached; id != "" {
			m.attached = ""
			return m, m.ackIfDone(id)
		}
		return m, nil
	case editorDoneMsg:
		return m.editorDone(msg)
	case execDoneMsg:
		if msg.err != nil {
			m.setStatus("attach: "+msg.err.Error(), true)
		}
		return m, m.ackIfDone(msg.id)
	case resultMsg:
		return m.handleResult(msg)
	case tea.KeyMsg:
		if m.form != nil {
			return m.updateForm(msg)
		}
		if m.confirm != nil {
			return m.updateConfirm(msg)
		}
		if m.ask != nil {
			return m.updateAsk(msg)
		}
		if m.messaging {
			return m.updateMessaging(msg)
		}
		return m.handleKey(msg)
	}
	return m, nil
}

func (m model) ackIfDone(id string) tea.Cmd {
	for _, s := range m.sessions() {
		if s.ID == id && s.State == "done" {
			return m.request("ack", proto.Msg{Type: proto.TypeAck, ID: id})
		}
	}
	return nil
}

func (m model) handleResult(r resultMsg) (tea.Model, tea.Cmd) {
	if r.err != nil {
		m.pendingLabel = ""
		m.setStatus(r.action+": "+r.err.Error(), true)
		return m, nil
	}
	switch r.action {
	case "spawn":
		m.sel = r.res.ID
		m.setStatus("started session", false)
	case "attach":
		if m.o.InTmux {
			m.attached = r.id
			m.setStatus("", false)
			return m, nil
		}
		// Not inside orchestra's tmux: attach a client here; detaching returns.
		c := exec.Command("tmux", "-L", m.o.TmuxSocket, "attach-session", "-t", "=orchestra")
		c.Env = withoutTMUX(os.Environ())
		id := r.id
		return m, tea.ExecProcess(c, func(err error) tea.Msg { return execDoneMsg{id, err} })
	case "ack":
		m.setStatus("", false)
	case "shutdown":
		return m, tea.Quit
	case "decide":
		return m.afterDecide(r.id), nil
	case "reply", "pick", "interrupt", "kill", "send", "drop", "messaging":
		m.setStatus(m.pendingLabel, false)
		m.pendingLabel = ""
	case "rename":
		m.setStatus("renamed to "+r.res.Text, false)
	case "restore":
		m.setStatus(fmt.Sprintf("restored %d session(s)", r.res.Count), false)
	case "forget":
		m.setStatus("forgot the closed sessions", false)
	}
	return m, nil
}

func (m model) updateConfirm(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	c := *m.confirm
	yes := false
	switch key := k.String(); {
	case key == "esc" || key == "ctrl+c":
	case !c.typed:
		yes = key == "y" || key == "Y"
	case key == "enter":
		yes = strings.EqualFold(strings.TrimSpace(c.answer), "yes")
	case key == "backspace":
		if c.answer != "" {
			c.answer = c.answer[:len(c.answer)-1]
		}
		m.confirm = &c
		return m, nil
	default:
		if k.Type == tea.KeyRunes && len(c.answer) < 8 {
			c.answer += string(k.Runes)
		}
		m.confirm = &c
		return m, nil
	}
	m.confirm = nil
	if !yes {
		m.setStatus("", false)
		return m, nil
	}
	if c.kill != "" {
		m.pendingLabel = "killed " + c.name + " · claude --resume " + c.kill + " brings it back"
		return m, m.request("kill", proto.Msg{Type: proto.TypeKill, ID: c.kill})
	}
	m.setStatus("shutting down…", false)
	return m, m.request("shutdown", proto.Msg{Type: proto.TypeShutdown})
}

func withoutTMUX(env []string) []string {
	out := env[:0:0]
	for _, e := range env {
		if !strings.HasPrefix(e, "TMUX=") {
			out = append(out, e)
		}
	}
	return out
}

func (m model) handleKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if next, cmd, ok := m.messageKey(k.String()); ok {
		return next, cmd
	}
	if next, cmd, ok := m.approvalKey(k.String()); ok {
		return next, cmd
	}
	if next, cmd, ok := m.actionKey(k.String()); ok {
		return next, cmd
	}
	list := m.entries()
	i := m.index()
	switch k.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "q":
		if m.o.InTmux {
			// Leave everything running; `orchestra` brings the list back.
			return m, func() tea.Msg { _ = exec.Command("tmux", "detach-client").Run(); return nil }
		}
		return m, tea.Quit
	case "Q":
		_, busy := m.openBusy()
		m.confirm = &confirm{typed: busy > 0}
		return m, nil
	case "ctrl+r":
		if len(m.snap.Closed) > 0 {
			m.setStatus("restoring…", false)
			return m, m.request("restore", proto.Msg{Type: proto.TypeRestore})
		}
	case "ctrl+x":
		if len(m.snap.Closed) > 0 {
			return m, m.request("forget", proto.Msg{Type: proto.TypeForget})
		}
	case "j", "down":
		if i+1 < len(list) {
			m.sel = list[i+1].id
		}
	case "k", "up":
		if i > 0 {
			m.sel = list[i-1].id
		}
	case "g", "home":
		if len(list) > 0 {
			m.sel = list[0].id
		}
	case "G", "end":
		if len(list) > 0 {
			m.sel = list[len(list)-1].id
		}
	case "tab", "shift+tab":
		step := 1
		if k.String() == "shift+tab" {
			step = -1
		}
		if id, ok := nextNeedy(list, i, step); ok {
			m.sel = id
		} else {
			m.setStatus("nothing needs you", false)
		}
	case "enter":
		s, ok := m.selected()
		if !ok {
			return m, nil
		}
		if s.Window == "" {
			m.setStatus("not started from orchestra: no window to attach to", true)
			return m, nil
		}
		return m, m.request("attach", proto.Msg{Type: proto.TypeAttach, ID: s.ID})
	case "M":
		m.messaging = true
		m.setStatus("", false)
	case "P":
		return m.togglePause()
	case "m":
		if s, ok := m.selected(); ok {
			return m, m.request("ack", proto.Msg{Type: proto.TypeAck, ID: s.ID})
		}
	case "n":
		dir := m.o.Cwd
		if s, ok := m.selected(); ok && s.Cwd != "" {
			dir = s.Cwd
		}
		m.form = newForm(dir)
		m.setStatus("", false)
		return m, textinput.Blink
	}
	return m, nil
}

// nextNeedy finds the next row (wrapping) that needs the user: a Blocked, Asking
// or Done session, or a held message.
func nextNeedy(list []entry, from, step int) (string, bool) {
	n := len(list)
	for k := 1; k <= n; k++ {
		j := ((from+step*k)%n + n) % n
		if list[j].needy() {
			return list[j].id, true
		}
	}
	return "", false
}

func needy(state string) bool { return state == "blocked" || state == "asking" || state == "done" }

// ---- new-session form ----

type form struct {
	inputs []textinput.Model
	focus  int
	browse *browser // set: picking the folder from the filesystem
}

const (
	fFolder = iota
	fPrompt
	fName
	fModel
	fMode
)

// modes are Claude's --permission-mode values.
var modes = []string{"default", "acceptEdits", "plan", "auto", "dontAsk", "bypassPermissions"}

func newForm(dir string) *form {
	labels := []string{"Folder", "Prompt", "Name  ", "Model ", "Mode  "}
	hints := []string{"", "what should Claude do? (optional)", "optional; from the prompt otherwise", "optional, e.g. sonnet, haiku",
		"optional: default (asks first), acceptEdits, plan, auto"}
	f := &form{}
	for i, l := range labels {
		t := textinput.New()
		t.Prompt = l + "  "
		t.Placeholder = hints[i]
		t.CharLimit = 4000
		f.inputs = append(f.inputs, t)
	}
	f.inputs[fFolder].SetValue(dir)
	f.inputs[fFolder].Focus()
	return f
}

func (m model) updateForm(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	f := m.form
	if f.browse != nil {
		return m.updateBrowse(k)
	}
	switch k.String() {
	case "ctrl+o":
		if f.focus != fFolder {
			return m, nil
		}
		b, err := newBrowser(f.inputs[fFolder].Value(), m.o.Cwd)
		if err != nil {
			m.setStatus(err.Error(), true)
			return m, nil
		}
		f.browse = b
		m.setStatus("", false)
		return m, nil
	case "esc", "ctrl+c":
		m.form = nil
		return m, nil
	case "tab", "down", "shift+tab", "up":
		step := 1
		if s := k.String(); s == "shift+tab" || s == "up" {
			step = -1
		}
		f.inputs[f.focus].Blur()
		f.focus = (f.focus + step + len(f.inputs)) % len(f.inputs)
		return m, f.inputs[f.focus].Focus()
	case "enter":
		if f.focus < len(f.inputs)-1 {
			f.inputs[f.focus].Blur()
			f.focus++
			return m, f.inputs[f.focus].Focus()
		}
		fallthrough
	case "ctrl+s":
		dir, err := expandDir(f.inputs[fFolder].Value(), m.o.Cwd)
		if err != nil {
			m.setStatus(err.Error(), true)
			return m, nil
		}
		mode, err := parseMode(f.inputs[fMode].Value())
		if err != nil {
			m.setStatus(err.Error(), true)
			return m, nil
		}
		req := proto.SpawnReq{
			Cwd: dir, Prompt: strings.TrimSpace(f.inputs[fPrompt].Value()),
			Name: strings.TrimSpace(f.inputs[fName].Value()), Model: strings.TrimSpace(f.inputs[fModel].Value()),
			PermissionMode: mode,
		}
		m.form = nil
		m.setStatus("starting…", false)
		return m, m.request("spawn", proto.Msg{Type: proto.TypeSpawn, Spawn: &req})
	}
	var cmd tea.Cmd
	f.inputs[f.focus], cmd = f.inputs[f.focus].Update(k)
	return m, cmd
}

// parseMode accepts a permission mode in any case; empty means Claude's own default.
func parseMode(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	for _, m := range modes {
		if strings.EqualFold(s, m) {
			return m, nil
		}
	}
	return "", fmt.Errorf("unknown mode %q: use one of %s", s, strings.Join(modes, ", "))
}

// expandDir turns ~ and relative paths into an absolute folder that exists.
func expandDir(p, base string) (string, error) {
	p, err := absDir(p, base)
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("not a folder: %s", p)
	}
	return p, nil
}

// absDir turns ~ and relative paths into an absolute one, which may not exist.
func absDir(p, base string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("folder is required")
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	return filepath.Clean(p), nil
}

// ---- view ----

var (
	stTitle  = lipgloss.NewStyle().Bold(true)
	stDim    = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	stSel    = lipgloss.NewStyle().Background(lipgloss.Color("237"))
	stErr    = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	stUrgent = lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Bold(true)
	stKey    = lipgloss.NewStyle().Foreground(lipgloss.Color("81"))
)

var glyph = map[string]string{
	"blocked": "🔴", "asking": "🟠", "done": "🟡", "stalled": "🟣",
	"working": "🟢", "starting": "🟢", "idle": "⚪", "ended": "⚫", "background": "🔵",
}

func (m model) View() string {
	w := max(m.w, 40)
	var b strings.Builder

	need := 0
	for _, s := range m.sessions() {
		if needy(s.State) {
			need++
		}
	}
	for _, msg := range m.snap.Messages {
		if msg.Status == proto.MsgHeld {
			need++
		}
	}
	right := messagingLabel(m.snap.Messaging) + fmt.Sprintf(" · %d sessions · %d need you", len(m.sessions()), need)
	if !m.connected {
		right = stErr.Render("daemon not running — retrying")
	}
	b.WriteString(spread(" "+stTitle.Render("claude-orchestra"), right+" ", w) + "\n")
	b.WriteString(stDim.Render(strings.Repeat("─", w)) + "\n")

	if m.form != nil {
		b.WriteString(m.formView(w))
		return b.String()
	}
	if m.messaging {
		b.WriteString(m.messagingView(w))
		return b.String()
	}

	detail := m.detailView(w)
	detailH := strings.Count(detail, "\n")
	footer := m.footer(w)
	listH := max(m.h-2-detailH-3-strings.Count(footer, "\n"), 3) // a second footer line must not push the header off
	if banner := m.closedBanner(w); banner != "" {
		b.WriteString(banner + "\n")
		listH = max(listH-1, 3)
	}
	list := m.entries()
	if len(list) == 0 {
		msg := "  No sessions yet. Press n to start one."
		if !m.connected && !m.everConn {
			msg = "  Waiting for the daemon (orchestra daemon)…"
		}
		b.WriteString(stDim.Render(msg) + "\n")
		listH--
	}
	first := 0
	if i := m.index(); i >= listH {
		first = i - listH + 1
	}
	for i := first; i < len(list) && i < first+listH; i++ {
		if list[i].msg != nil {
			b.WriteString(m.messageRow(*list[i].msg, w) + "\n")
		} else {
			b.WriteString(m.row(*list[i].session, w) + "\n")
		}
	}
	for n := min(len(list)-first, listH); n < listH && len(list) > 0; n++ {
		b.WriteString("\n")
	}
	b.WriteString(stDim.Render(strings.Repeat("─", w)) + "\n")
	b.WriteString(detail)
	b.WriteString(stDim.Render(strings.Repeat("─", w)) + "\n")
	b.WriteString(footer)
	return b.String()
}

func (m model) row(s proto.SessionView, w int) string {
	age := ago(m.now.Sub(s.Since))
	ageS := age
	if (s.State == "blocked" || s.State == "asking") && m.now.Sub(s.Since) > 2*time.Minute {
		ageS = stUrgent.Render(age)
	}
	// Narrow windows drop the folder column, then shrink the name.
	nameW, folderW := 18, 22
	if w < 90 {
		folderW = 0
	}
	if w < 60 {
		nameW = max(w/4, 6)
	}
	cursor := "  "
	if s.ID == m.sel {
		cursor = "▸ "
	}
	head := cursor + glyph[s.State] + " " + pad(s.Name, nameW) + " "
	if folderW > 0 {
		head += stDim.Render(pad(shortPath(s.Cwd), folderW)) + " "
	}
	actW := w - lipgloss.Width(head) - lipgloss.Width(age) - 2
	act := rowActivity(s)
	if s.State == "background" {
		act = spinner(m.now) + " " + act
	}
	if l := linkLabel(s.Links); l != "" && w >= 90 {
		act = stKey.Render(ansi.Truncate(l, actW/2, "…")) + "  " + act
	}
	line := head + pad(act, max(actW, 0)) + " " + ageS + " "
	if s.ID == m.sel {
		return stSel.Render(line)
	}
	return line
}

// linkLabel is the row's short word on the work other tools run for a session.
func linkLabel(links []proto.Link) string {
	if len(links) == 0 {
		return ""
	}
	l := "⟳ " + links[0].String()
	if n := len(links) - 1; n > 0 {
		l += fmt.Sprintf(" +%d", n)
	}
	return l
}

func rowActivity(s proto.SessionView) string {
	switch s.State {
	case "blocked", "asking":
		for _, p := range s.Pending {
			label := p.Summary
			if len(p.Questions) > 0 {
				label = p.Questions[0].Question
			}
			if p.Released {
				label += " (answer in session)"
			}
			if s.State == "blocked" && !p.IsQuestion() || s.State == "asking" {
				return label
			}
		}
		if s.LastMessage != "" {
			return "“" + oneLine(lastLine(s.LastMessage)) + "”"
		}
	case "done", "idle":
		if s.Activity == "interrupted" {
			return "interrupted"
		}
		if s.LastMessage != "" {
			return "“" + oneLine(lastLine(s.LastMessage)) + "”"
		}
		if s.State == "idle" {
			return "idle"
		}
	case "ended":
		return "ended"
	case "background":
		return "waiting on " + s.BackgroundLabel()
	case "starting":
		return "starting…"
	}
	return s.Activity
}

func (m model) detailView(w int) string {
	if msg, ok := m.selectedMessage(); ok {
		return m.messageDetail(msg, w)
	}
	s, ok := m.selected()
	if !ok {
		return "\n"
	}
	var b strings.Builder
	line := func(str string) { b.WriteString(ansi.Truncate(str, w, "…") + "\n") }
	head := " ▸ " + stTitle.Render(s.Name)
	if s.Goal != "" {
		head += stDim.Render(" · goal: ") + "“" + oneLine(s.Goal) + "”"
	}
	line(head)
	meta := []string{shortPath(s.Cwd)}
	for _, v := range []string{s.Model, s.PermissionMode} {
		if v != "" {
			meta = append(meta, v)
		}
	}
	meta = append(meta, shortID(s.ID))
	if !s.Owned {
		meta = append(meta, "not started here")
	}
	line("   " + stDim.Render(strings.Join(meta, " · ")))
	state := s.State
	if s.State == "asking" && s.AskingHeuristic {
		state = "asking (its last message ends with a question)"
	}
	line("   " + glyph[s.State] + " " + state + " for " + ago(m.now.Sub(s.Since)))
	for i, l := range s.Links {
		if i == 4 && len(s.Links) > 5 {
			line("   " + stDim.Render(fmt.Sprintf("⟳ … %d more", len(s.Links)-i)))
			break
		}
		line("   " + stKey.Render("⟳ "+l.String()))
	}
	for _, p := range s.Pending {
		where := "waiting for you"
		if p.Released {
			where = "now in the session's own prompt"
		}
		line("   ↳ " + p.Summary + stDim.Render("  ("+where+", "+ago(m.now.Sub(p.Since))+")"))
		if p.Risky && !p.Released {
			line("     " + stUrgent.Render("⚠ RISKY") + " " + p.Why)
		}
		if p.Detail != "" && p.Detail != strings.TrimPrefix(p.Summary, p.Tool+": ") {
			dl := strings.Split(strings.TrimRight(p.Detail, "\n"), "\n")
			if len(dl) > 3 {
				dl = append(dl[:3], fmt.Sprintf("… %d more lines (⏎ to see all)", len(dl)-3))
			}
			for i, l := range dl {
				pre := "     " + stDim.Render("$ ")
				if p.Tool != "Bash" {
					pre = "     " + stDim.Render("→ ")
				}
				if i > 0 {
					pre = "       "
				}
				line(pre + l)
			}
		}
		for _, q := range p.Questions {
			opts := make([]string, len(q.Options))
			for i, o := range q.Options {
				opts[i] = fmt.Sprintf("%d. %s", i+1, o)
			}
			line("     " + q.Question + "  " + stDim.Render(strings.Join(opts, "  ")))
		}
	}
	if s.LastMessage != "" && s.State != "working" {
		wrapped := strings.Split(lipgloss.NewStyle().Width(max(w-6, 20)).Render(oneLine(s.LastMessage)), "\n")
		if len(wrapped) > 3 {
			wrapped = append(wrapped[:2], "…"+strings.TrimSpace(wrapped[len(wrapped)-1]))
		}
		for i, l := range wrapped {
			prefix := "     "
			if i == 0 {
				prefix = "   " + stDim.Render("“ ")
			}
			line(prefix + strings.TrimRight(l, " "))
		}
	}
	for _, t := range s.Background {
		label := t.Label
		if label == "" {
			label = "(no description)"
		}
		line("   " + spinner(m.now) + " background " + t.What + ": " + label + stDim.Render("  running "+ago(m.now.Sub(t.Since))))
	}
	if len(s.Recent) > 0 {
		var parts []string
		for i := len(s.Recent) - 1; i >= 0 && len(parts) < 4; i-- {
			parts = append(parts, "✓ "+s.Recent[i])
		}
		line("   " + stDim.Render("recent: ") + strings.Join(parts, stDim.Render(" · ")))
	}
	return b.String()
}

// closedBanner offers to bring back what the last shutdown or crash closed.
func (m model) closedBanner(w int) string {
	c := m.snap.Closed
	if len(c) == 0 {
		return ""
	}
	names := make([]string, len(c))
	crashed := 0
	for i, s := range c {
		names[i] = s.Name
		if s.Crashed {
			crashed++
		}
	}
	how := "closed at last shutdown"
	switch {
	case crashed == len(c):
		how = "cut off by a crash"
	case crashed > 0:
		how = "closed by a shutdown or crash"
	}
	keys := "  " + stKey.Render("ctrl+r") + " restore  " + stKey.Render("ctrl+x") + " forget"
	text := fmt.Sprintf(" ↺ %d %s: %s", len(c), how, strings.Join(names, ", "))
	return ansi.Truncate(text, max(w-lipgloss.Width(keys), 10), "…") + keys
}

func (m model) footer(w int) string {
	if m.confirm != nil {
		question := m.shutdownQuestion()
		if m.confirm.kill != "" {
			question = "Kill " + m.confirm.name + "? Claude stops; its conversation stays resumable."
			if m.confirm.typed {
				question = "Kill " + m.confirm.name + "? It is busy: the work in progress stops."
			}
		}
		q := " " + stUrgent.Render(question)
		if m.confirm.typed {
			return ansi.Truncate(q+" Type yes to confirm: "+m.confirm.answer+"█", w, "…") + "\n " + stDim.Render("esc cancels")
		}
		return ansi.Truncate(q+" y/n", w, "…")
	}
	if m.ask != nil {
		return m.askView(w)
	}
	keys := m.keyHints()
	for i, k := range keys {
		sp := strings.IndexByte(k, ' ')
		keys[i] = stKey.Render(k[:sp]) + k[sp:]
	}
	left := " " + strings.Join(keys, "  ")
	if m.status == "" {
		return ansi.Truncate(left, w, "…")
	}
	st := m.status
	if m.statusErr {
		st = stErr.Render(st)
	}
	return ansi.Truncate(left, w, "…") + "\n " + ansi.Truncate(st, w-2, "…")
}

func (m model) openBusy() (open, busy int) {
	for _, s := range m.sessions() {
		if s.State != "ended" {
			open++
		}
		if s.Busy() {
			busy++
		}
	}
	return open, busy
}

func (m model) shutdownQuestion() string {
	open, busy := m.openBusy()
	q := fmt.Sprintf("Shut down orchestra and close %d session(s)", open)
	if busy > 0 {
		q += fmt.Sprintf(", %d still busy", busy)
	}
	return q + "?"
}

func (m model) formView(w int) string {
	if m.form.browse != nil {
		return m.browseView(w)
	}
	var b strings.Builder
	b.WriteString(" " + stTitle.Render("New session") + "\n\n")
	for _, in := range m.form.inputs {
		in.Width = max(w-14, 10)
		b.WriteString("  " + in.View() + "\n")
	}
	b.WriteString("\n")
	if m.form.focus == fFolder {
		b.WriteString(" " + stKey.Render("ctrl-o") + stDim.Render(" browse folders") + "\n")
	}
	b.WriteString(" " + stDim.Render("tab/⏎ next field · ⏎ on the last field or ctrl-s starts it · esc cancels") + "\n")
	if m.status != "" {
		st := m.status
		if m.statusErr {
			st = stErr.Render(st)
		}
		b.WriteString(" " + st + "\n")
	}
	return b.String()
}

// ---- helpers ----

// spinner turns once every four seconds with the TUI's one-second tick.
func spinner(t time.Time) string {
	return string([]rune("◐◓◑◒")[t.Unix()%4])
}

func spread(left, right string, w int) string {
	gap := w - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		return ansi.Truncate(left+" "+right, w, "…")
	}
	return left + strings.Repeat(" ", gap) + right
}

// pad truncates or pads s to exactly n cells.
func pad(s string, n int) string {
	if n <= 0 {
		return ""
	}
	s = ansi.Truncate(s, n, "…")
	if d := n - lipgloss.Width(s); d > 0 {
		s += strings.Repeat(" ", d)
	}
	return s
}

func shortPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+"/") {
			p = "~" + p[len(home):]
		}
	}
	parts := strings.Split(p, "/")
	if len(parts) > 3 {
		p = "…/" + strings.Join(parts[len(parts)-2:], "/")
	}
	return p
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// lastLine is the last non-empty line: where a question usually sits.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return ""
}

func ago(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}
