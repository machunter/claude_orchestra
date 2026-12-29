package daemon

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"orchestra/internal/proto"
)

func setMode(t *testing.T, srv *Server, what string) {
	t.Helper()
	if err := srv.SetMessaging(what); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, srv *Server, from, to, kind, text string) proto.Message {
	t.Helper()
	m, err := srv.newMessage(from, to, kind, text)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestFreeSendsNewMessagesOnly(t *testing.T) {
	ft := newFakeTmux()
	srv, sock, _ := serveUntil(t, msgCfg(ft, t.TempDir()))
	api, lib := two(t, srv, sock, ft)
	if mode := srv.Snapshot().Messaging.Mode; mode != proto.ModeHold {
		t.Fatalf("starts in %q", mode)
	}
	old := write(t, srv, lib, "api", "question", "before")
	setMode(t, srv, proto.ModeFree)
	srv.tick()
	if len(ft.sent()) != 0 {
		t.Fatalf("switching released the backlog: %v", ft.sent())
	}
	if m := write(t, srv, lib, "api", "question", "after"); !m.Free || !strings.Contains(srv.fate(m), "queued") {
		t.Fatalf("message = %+v", m)
	}
	if text, _ := srv.ReadMessages(api); !strings.Contains(text, "after") || strings.Contains(text, "before") || !strings.Contains(text, "not from the user") {
		t.Fatalf("read %q", text)
	}
	snap := srv.Snapshot()
	if len(snap.Messages) != 1 || snap.Messages[0].ID != old.ID || snap.Messages[0].Status != proto.MsgHeld {
		t.Fatalf("left = %+v", snap.Messages)
	}
	if r := snap.Messaging.Recent; len(r) != 1 || r[0].Text != "after" || !r[0].Free {
		t.Fatalf("recent = %+v", r)
	}
}

// Free waits for the same good moment as a message the user sent, and Hold
// takes back what is still waiting for it.
func TestHoldTakesBackFreeMessages(t *testing.T) {
	ft := newFakeTmux()
	srv, sock, _ := serveUntil(t, msgCfg(ft, t.TempDir()))
	_, lib := two(t, srv, sock, ft)
	send(t, sock, "UserPromptSubmit", map[string]any{"prompt": "work"})
	yours := write(t, srv, lib, "api", "question", "yours")
	if err := srv.SendHeld(yours.ID); err != nil {
		t.Fatal(err)
	}
	setMode(t, srv, proto.ModeFree)
	free := write(t, srv, lib, "api", "question", "free")
	if len(ft.sent()) != 0 {
		t.Fatalf("went in mid-turn: %v", ft.sent())
	}
	setMode(t, srv, proto.ModeHold)
	for _, m := range srv.Snapshot().Messages {
		if want := map[string]string{yours.ID: proto.MsgQueued, free.ID: proto.MsgHeld}[m.ID]; m.Status != want {
			t.Fatalf("%s is %s, want %s", m.Text, m.Status, want)
		}
	}
}

func TestPauseStopsEverythingUntilResumed(t *testing.T) {
	ft := newFakeTmux()
	srv, sock, _ := serveUntil(t, msgCfg(ft, t.TempDir()))
	_, lib := two(t, srv, sock, ft)
	held := write(t, srv, lib, "api", "question", "one")
	setMode(t, srv, proto.ModeFree)
	setMode(t, srv, proto.ModePause)
	if m := write(t, srv, lib, "api", "question", "two"); !strings.Contains(srv.fate(m), "paused") {
		t.Fatalf("sender told %q", srv.fate(m))
	}
	if err := srv.SendHeld(held.ID); err != nil {
		t.Fatal(err)
	}
	srv.tick()
	if len(ft.sent()) != 0 {
		t.Fatalf("typed while paused: %v", ft.sent())
	}
	if m := srv.Snapshot().Messages[0]; m.Wait != "waiting: messaging is paused" || m.CanForce {
		t.Fatalf("message = %+v", m)
	}
	setMode(t, srv, proto.ModeResume)
	if typed := strings.Join(ft.sent(), "|"); !strings.Contains(typed, "2 messages from another session") {
		t.Fatalf("typed %q", typed)
	}
}

func TestPairLimitHoldsUntilYouSendOne(t *testing.T) {
	ft := newFakeTmux()
	srv, sock, _ := serveUntil(t, msgCfg(ft, t.TempDir()))
	api, lib := two(t, srv, sock, ft)
	setMode(t, srv, proto.ModeFree)
	for i := range maxPairRun { // both directions count together, replies too
		from, to := lib, "api"
		if i%2 == 1 {
			from, to = api, "lib"
		}
		if m := write(t, srv, from, to, "reply", "x"); m.Status != proto.MsgQueued {
			t.Fatalf("message %d: %+v", i+1, m)
		}
	}
	over := write(t, srv, lib, "api", "reply", "one too many")
	if over.Status != proto.MsgHeld || over.HeldWhy == "" || !strings.Contains(srv.fate(over), "without the user") {
		t.Fatalf("over the limit: %+v", over)
	}
	if err := srv.SendHeld(over.ID); err != nil {
		t.Fatal(err)
	}
	if m := write(t, srv, lib, "api", "reply", "again"); m.Status != proto.MsgQueued {
		t.Fatalf("after you sent one: %+v", m)
	}
}

func TestHourlyLimitCountsNewMessagesFromOneSession(t *testing.T) {
	srv := New(Config{})
	now := time.Now()
	srv.cfg.Now = func() time.Time { return now }
	srv.mode.Free = true
	admit := func(to, kind string) proto.Message {
		m := proto.Message{FromID: "a", From: "a", To: to, Kind: kind}
		srv.admit(&m)
		return m
	}
	for i := range maxPerHour {
		if m := admit(fmt.Sprint("to", i), "question"); m.Status != proto.MsgQueued {
			t.Fatalf("message %d: %+v", i+1, m)
		}
	}
	if m := admit("new", "question"); m.Status != proto.MsgHeld || !strings.Contains(m.HeldWhy, "within an hour") {
		t.Fatalf("over the limit: %+v", m)
	}
	if m := admit("new", "reply"); m.Status != proto.MsgQueued {
		t.Fatalf("a reply counted as a new message: %+v", m)
	}
	now = now.Add(time.Hour)
	if m := admit("later", "question"); m.Status != proto.MsgQueued {
		t.Fatalf("an hour later: %+v", m)
	}
}

// A caught SendMessage names its own sender, so Free doesn't trust it.
func TestFreeStillHoldsCaughtMessages(t *testing.T) {
	ft := newFakeTmux()
	srv, sock, _ := serveUntil(t, msgCfg(ft, t.TempDir()))
	two(t, srv, sock, ft)
	setMode(t, srv, proto.ModeFree)
	send(t, sock, "UserPromptSubmit", map[string]any{"prompt": cross("uds:/a/1002.sock", "lib", "hi")})
	srv.tick()
	if m := srv.Snapshot().Messages; len(m) != 1 || m[0].Status != proto.MsgHeld || len(ft.sent()) != 0 {
		t.Fatalf("messages = %+v, typed %v", m, ft.sent())
	}
}

func TestMessagingSurvivesARestart(t *testing.T) {
	cfg := msgCfg(newFakeTmux(), t.TempDir())
	srv, _, stop := serveUntil(t, cfg)
	setMode(t, srv, proto.ModeFree)
	setMode(t, srv, proto.ModePause)
	srv.mu.Lock()
	srv.mode.Runs = map[string]int{"a b": 6}
	err := srv.saveMessages()
	srv.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	stop()
	srv, _, _ = serveUntil(t, cfg)
	if v := srv.Snapshot().Messaging; v.Mode != proto.ModeFree || !v.Paused || srv.mode.Runs["a b"] != 6 {
		t.Fatalf("after a restart: %+v, runs %v", v, srv.mode.Runs)
	}
	if err := srv.SetMessaging("wild"); err == nil {
		t.Fatal("took an unknown mode")
	}
}
