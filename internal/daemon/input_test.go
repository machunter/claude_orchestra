package daemon

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"orchestra/internal/proto"
)

// ownedAt spawns an owned session and drives it with hooks into a settled
// state: "done" (Stop with msg) or "working".
func ownedAt(t *testing.T, srv *Server, sock string, st, msg string) (string, string) {
	t.Helper()
	id, err := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Name: "api"})
	if err != nil {
		t.Fatal(err)
	}
	send(t, sock, "SessionStart", map[string]any{"session_id": id})
	send(t, sock, "UserPromptSubmit", map[string]any{"session_id": id})
	if st == "done" {
		send(t, sock, "Stop", map[string]any{"session_id": id, "last_assistant_message": msg})
	}
	return id, session(t, srv, id).Window
}

const idleScreen = "⏺ Done.\n\n────\n❯ \n────\n  ? for shortcuts\n"

func TestReplySingleAndMultiLine(t *testing.T) {
	srv, sock, ft, _ := startOwned(t)
	id, win := ownedAt(t, srv, sock, "done", "All tests pass.")
	ft.set(win, idleScreen, true)

	if res := request(t, sock, proto.Msg{Type: proto.TypeReply, ID: id, Text: "now commit it\n"}); !res.OK {
		t.Fatalf("reply: %+v", res)
	}
	if res := request(t, sock, proto.Msg{Type: proto.TypeReply, ID: id, Text: "two\nlines"}); !res.OK {
		t.Fatalf("multi-line reply: %+v", res)
	}
	want := []string{win + " text:now commit it", win + " Enter", win + " paste:two\nlines", win + " Enter"}
	if got := ft.sent(); !slices.Equal(got, want) {
		t.Fatalf("keys = %q", got)
	}
	if res := request(t, sock, proto.Msg{Type: proto.TypeReply, ID: id, Text: "  \n"}); res.OK {
		t.Fatal("empty reply sent")
	}
}

func TestReplyRefusedWhileADialogIsUp(t *testing.T) {
	srv, sock, ft, _ := startOwned(t)
	id, win := ownedAt(t, srv, sock, "working", "")

	// A held permission request: typed text would answer the dialog.
	done := holdAsync(sock, map[string]any{"session_id": id, "tool_name": "Bash", "tool_input": map[string]any{"command": "npm test"}})
	waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "blocked" })
	if res := request(t, sock, proto.Msg{Type: proto.TypeReply, ID: id, Text: "1"}); res.OK || !strings.Contains(res.Error, "permission request") {
		t.Fatalf("reply over a held request: %+v", res)
	}
	send(t, sock, "Stop", map[string]any{"session_id": id, "last_assistant_message": "ok"})
	<-done

	// State says done, but the screen shows a prompt (say, after an upgrade).
	ft.set(win, "Bash command\n  rm x\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n", true)
	if res := request(t, sock, proto.Msg{Type: proto.TypeReply, ID: id, Text: "go on"}); res.OK || !strings.Contains(res.Error, "permission prompt") {
		t.Fatalf("reply over an on-screen prompt: %+v", res)
	}
	if len(ft.sent()) != 0 {
		t.Fatalf("keys sent: %q", ft.sent())
	}
}

func TestDialogOnScreenOnlyLooksAtTheBottom(t *testing.T) {
	quoted := "⏺ The picker says ↑/↓ to navigate · enter to select · esc to cancel\n" + strings.Repeat("text\n", 30) + idleScreen
	if d := dialogOnScreen(quoted); d != "" {
		t.Fatalf("quoted dialog words counted: %q", d)
	}
	picker := "  Which color?\n  ❯ 1. Red\n    2. Green\n\n  ↑/↓ to navigate · enter to select · esc to cancel\n\n\n"
	if d := dialogOnScreen(picker); d != "a question" {
		t.Fatalf("picker = %q", d)
	}
}

func askQuestion(t *testing.T, srv *Server, sock, id string, qs []map[string]any) chan string {
	t.Helper()
	done := holdAsync(sock, map[string]any{"session_id": id, "tool_name": "AskUserQuestion", "tool_input": map[string]any{"questions": qs}})
	waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "asking" && len(s.Pending) == 1 })
	return done
}

var colorQ = map[string]any{"question": "Which color?", "options": []map[string]any{{"label": "Red"}, {"label": "Green"}}}

const pickerScreen = "  Which color?\n  ❯ 1. Red\n    2. Green\n    3. Type something else\n\n  ↑/↓ to navigate · enter to select · esc to cancel\n"

func TestPickAnswersAQuestionWithItsDigit(t *testing.T) {
	srv, sock, ft, _ := startOwned(t)
	id, win := ownedAt(t, srv, sock, "working", "")
	done := askQuestion(t, srv, sock, id, []map[string]any{colorQ})
	defer func() { send(t, sock, "Stop", map[string]any{"session_id": id}); <-done }()

	if res := request(t, sock, proto.Msg{Type: proto.TypePick, ID: id, Option: 2}); res.OK {
		t.Fatal("picked with no picker on screen")
	}
	ft.set(win, pickerScreen, true)
	if res := request(t, sock, proto.Msg{Type: proto.TypePick, ID: id, Option: 3}); res.OK {
		t.Fatal("picked 'Type something else', which needs typing")
	}
	if res := request(t, sock, proto.Msg{Type: proto.TypePick, ID: id, Option: 2}); !res.OK {
		t.Fatalf("pick: %+v", res)
	}
	if got := ft.sent(); !slices.Equal(got, []string{win + " 2"}) {
		t.Fatalf("keys = %q", got)
	}
}

func TestPickRefusesMultiStepQuestions(t *testing.T) {
	srv, sock, ft, _ := startOwned(t)
	id, win := ownedAt(t, srv, sock, "working", "")
	multi := map[string]any{"question": "Toppings?", "multiSelect": true, "options": []map[string]any{{"label": "Nuts"}, {"label": "Honey"}}}
	done := askQuestion(t, srv, sock, id, []map[string]any{multi})
	ft.set(win, pickerScreen, true)
	if res := request(t, sock, proto.Msg{Type: proto.TypePick, ID: id, Option: 1}); res.OK || !strings.Contains(res.Error, "several") {
		t.Fatalf("multi-select: %+v", res)
	}
	send(t, sock, "Stop", map[string]any{"session_id": id})
	<-done

	send(t, sock, "UserPromptSubmit", map[string]any{"session_id": id})
	done = askQuestion(t, srv, sock, id, []map[string]any{colorQ, colorQ})
	if res := request(t, sock, proto.Msg{Type: proto.TypePick, ID: id, Option: 1}); res.OK || !strings.Contains(res.Error, "2 questions") {
		t.Fatalf("two questions: %+v", res)
	}
	send(t, sock, "Stop", map[string]any{"session_id": id})
	<-done
	if len(ft.sent()) != 0 {
		t.Fatalf("keys sent: %q", ft.sent())
	}
}

func TestPickNumberedOptionRepliesWithTheNumber(t *testing.T) {
	srv, sock, ft, _ := startOwned(t)
	id, win := ownedAt(t, srv, sock, "done", "Two ways:\n1. Patch it\n2. Rewrite it\n\nWhich do you prefer?")
	ft.set(win, idleScreen, true)
	if res := request(t, sock, proto.Msg{Type: proto.TypePick, ID: id, Option: 3}); res.OK {
		t.Fatal("picked an option the message doesn't have")
	}
	if res := request(t, sock, proto.Msg{Type: proto.TypePick, ID: id, Option: 2}); !res.OK {
		t.Fatalf("pick: %+v", res)
	}
	if got := ft.sent(); !slices.Equal(got, []string{win + " text:2", win + " Enter"}) {
		t.Fatalf("keys = %q", got)
	}
}

const trustScreen = ` Quick safety check: Is this a project you created or one you trust?

 ❯ No, exit
   Yes, I trust this folder

 enter to confirm · esc to cancel
`

func TestPickTrustsAFolder(t *testing.T) {
	srv, sock, ft, clk := startOwned(t)
	srv.cfg.TrustAfter = time.Second
	id, err := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Name: "new"})
	if err != nil {
		t.Fatal(err)
	}
	win := session(t, srv, id).Window
	ft.set(win, trustScreen, true)
	clk.add(2 * time.Second)
	srv.checkPanes(clk.Now())
	if v := session(t, srv, id); v.State != "asking" || len(v.Pending) != 1 {
		t.Fatalf("trust not detected: %+v", v)
	}
	if res := request(t, sock, proto.Msg{Type: proto.TypePick, ID: id, Option: 2}); !res.OK {
		t.Fatalf("trust: %+v", res)
	}
	if got := ft.sent(); !slices.Equal(got, []string{win + " Down Enter"}) {
		t.Fatalf("keys = %q", got)
	}
}

func TestTrustKeys(t *testing.T) {
	keys, err := trustKeys(trustScreen, "No, exit")
	if err != nil || !slices.Equal(keys, []string{"Enter"}) {
		t.Fatalf("%q %v", keys, err)
	}
	flipped := strings.Replace(strings.Replace(trustScreen, "❯ No, exit", "  No, exit", 1), "   Yes, I", " ❯ Yes, I", 1)
	keys, _ = trustKeys(flipped, "No, exit")
	if !slices.Equal(keys, []string{"Up", "Enter"}) {
		t.Fatalf("cursor on Yes: %q", keys)
	}
	if _, err := trustKeys(idleScreen, "No, exit"); err == nil {
		t.Fatal("answered a trust dialog that is gone")
	}
}

func TestInterruptOnlyWhenBusyAndOnce(t *testing.T) {
	srv, sock, ft, clk := startOwned(t)
	id, win := ownedAt(t, srv, sock, "working", "")
	if res := request(t, sock, proto.Msg{Type: proto.TypeInterrupt, ID: id}); !res.OK {
		t.Fatalf("interrupt: %+v", res)
	}
	if res := request(t, sock, proto.Msg{Type: proto.TypeInterrupt, ID: id}); res.OK {
		t.Fatal("second Escape at once would open Claude's rewind menu")
	}
	clk.add(3 * time.Second)
	send(t, sock, "Stop", map[string]any{"session_id": id, "last_assistant_message": "ok"})
	if res := request(t, sock, proto.Msg{Type: proto.TypeInterrupt, ID: id}); res.OK {
		t.Fatal("interrupted a finished session")
	}
	if got := ft.sent(); !slices.Equal(got, []string{win + " Escape"}) {
		t.Fatalf("keys = %q", got)
	}
}

func TestKillClosesWindowAndIgnoresLateHooks(t *testing.T) {
	srv, sock, ft, _ := startOwned(t)
	id, win := ownedAt(t, srv, sock, "working", "")
	done := holdAsync(sock, map[string]any{"session_id": id, "tool_name": "Bash", "tool_input": map[string]any{"command": "npm test"}})
	waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "blocked" })

	if res := request(t, sock, proto.Msg{Type: proto.TypeKill, ID: id}); !res.OK {
		t.Fatalf("kill: %+v", res)
	}
	if out := output(t, done); out != "" {
		t.Fatalf("held hook answered %q; want no decision", out)
	}
	if w, _ := ft.Windows(); w[win] {
		t.Fatal("window still open")
	}
	send(t, sock, "SessionEnd", map[string]any{"session_id": id}) // Claude's dying hook
	for _, s := range srv.Snapshot().Sessions {
		if s.ID == id {
			t.Fatalf("killed session came back: %+v", s)
		}
	}
}

func TestBadgeAndWindowDots(t *testing.T) {
	srv, sock, ft, _ := startOwned(t)
	id, win := ownedAt(t, srv, sock, "done", "ok")
	_ = id
	deadline := time.Now().Add(2 * time.Second)
	for ft.option("@orchestra_badge") != "🟡1 " || ft.option(win+" @orchestra_glyph") != "🟡 " {
		if time.Now().After(deadline) {
			t.Fatalf("badge %q, dot %q", ft.option("@orchestra_badge"), ft.option(win+" @orchestra_glyph"))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type notes struct {
	mu  sync.Mutex
	got []string
}

func (n *notes) add(title, body string) {
	n.mu.Lock()
	n.got = append(n.got, title+" | "+body)
	n.mu.Unlock()
}
func (n *notes) list() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.got...)
}

func TestNotificationsAreBatched(t *testing.T) {
	n := &notes{}
	srv, sock := start(t, Config{Notify: n.add, NotifyEvery: 300 * time.Millisecond})
	for _, id := range []string{"a", "b", "c"} {
		send(t, sock, "UserPromptSubmit", map[string]any{"session_id": id})
	}
	done := holdAsync(sock, map[string]any{"session_id": "a", "tool_name": "Bash", "tool_input": map[string]any{"command": "rm -rf build"}})
	waitFor(t, srv, func(s proto.SessionView) bool { return s.ID == "a" && s.State == "blocked" })
	send(t, sock, "Stop", map[string]any{"session_id": "b", "last_assistant_message": "Ship it?"})
	send(t, sock, "Stop", map[string]any{"session_id": "c", "last_assistant_message": "Rename it?"})
	send(t, sock, "Stop", map[string]any{"session_id": "a", "last_assistant_message": "done"})
	<-done

	deadline := time.Now().Add(2 * time.Second)
	for len(n.list()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(400 * time.Millisecond) // nothing more should come
	got := n.list()
	if len(got) != 2 {
		t.Fatalf("notifications = %q", got)
	}
	if !strings.Contains(got[0], "🔴 ⚠ Bash: rm -rf build") {
		t.Fatalf("first = %q", got[0])
	}
	if !strings.Contains(got[1], "2 sessions need you") {
		t.Fatalf("batch = %q", got[1])
	}
}

func TestNoNotificationForTheSessionOnScreen(t *testing.T) {
	n := &notes{}
	ft := newFakeTmux()
	srv, sock := start(t, Config{Tmux: ft, ClaudeBin: "/bin/claude", SettingsFile: "/x/s.json", TickEvery: time.Hour, Notify: n.add})
	id, win := ownedAt(t, srv, sock, "working", "")
	ft.mu.Lock()
	ft.active = win
	ft.mu.Unlock()
	send(t, sock, "Stop", map[string]any{"session_id": id, "last_assistant_message": "Ship it?"})
	time.Sleep(200 * time.Millisecond)
	if got := n.list(); len(got) != 0 {
		t.Fatalf("notified about the window on screen: %q", got)
	}
}

func TestNoNotificationsForWhatWaitedBeforeAStart(t *testing.T) {
	seen := map[string]string{}
	snap := proto.Snapshot{Sessions: []proto.SessionView{{ID: "a", Name: "api", State: "asking", LastMessage: "Ship it?"}}}
	if got := alerts(snap, seen); len(got) != 1 {
		t.Fatalf("alerts = %+v", got)
	}
	if got := alerts(snap, seen); len(got) != 0 {
		t.Fatalf("same snapshot alerted again: %+v", got)
	}
	n := &notes{}
	srv := New(Config{Notify: n.add})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.presenter(ctx)
	srv.present <- snap
	time.Sleep(100 * time.Millisecond)
	if got := n.list(); len(got) != 0 {
		t.Fatalf("baseline snapshot notified: %q", got)
	}
}
