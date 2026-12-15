package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"orchestra/internal/proto"
)

// serveUntil runs a server whose stop function waits for Serve to return.
func serveUntil(t *testing.T, cfg Config) (*Server, string, func()) {
	t.Helper()
	sock := filepath.Join(sockDir(t), "o.sock")
	cfg.Socket = sock
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { srv.Serve(ctx, ln); close(done) }()
	request(t, sock, proto.Msg{Type: proto.TypeList}) // answered only once recovery is done
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			cancel()
			<-done
		}
	}
	t.Cleanup(stop)
	return srv, sock, stop
}

func recoverCfg(ft *fakeTmux, stateFile string) Config {
	return Config{Tmux: ft, ClaudeBin: "/bin/claude", SettingsFile: "/x/settings.json", TickEvery: time.Hour,
		StateFile: stateFile, TranscriptPoll: 10 * time.Millisecond}
}

// A daemon from before this feature saved nothing: sessions come back from tmux alone.
func TestRecoverFromTmuxAlone(t *testing.T) {
	ft := newFakeTmux()
	ft.windows["@1"], ft.names["@1"], ft.cwds["@1"] = true, "api", "/w/api"
	ft.argv["@1"] = []string{"/home/u/.local/bin/claude", "--session-id", "id-1", "--settings", "/s.json", "--model", "haiku", "--", "Fix login\nthen tests"}
	ft.windows["@2"], ft.names["@2"], ft.cwds["@2"] = true, "busy", "/w/web"
	ft.argv["@2"] = []string{"/bin/claude", "--resume", "id-2", "--settings", "/s.json"}
	ft.screens["@2"] = "✻ Thinking… (esc to interrupt)"
	ft.windows["@3"], ft.names["@3"], ft.argv["@3"] = true, "shell", []string{"/bin/zsh"}
	ft.windows["@4"], ft.names["@4"], ft.argv["@4"] = true, "held", []string{"/bin/claude", "--session-id", "id-4"}
	ft.screens["@4"] = " touch x\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n"

	srv, _, _ := serveUntil(t, recoverCfg(ft, ""))
	if n := len(srv.Snapshot().Sessions); n != 3 {
		t.Fatalf("recovered %d sessions: %+v", n, srv.Snapshot().Sessions)
	}
	a := session(t, srv, "id-1")
	if a.Name != "api" || a.Cwd != "/w/api" || a.Model != "haiku" || a.Goal != "Fix login" || a.State != "idle" || !a.Owned || a.Window != "@1" {
		t.Fatalf("api = %+v", a)
	}
	if b := session(t, srv, "id-2"); b.State != "working" {
		t.Fatalf("busy pane should come back working: %+v", b)
	}
	if h := session(t, srv, "id-4"); h.State != "blocked" || len(h.Pending) != 1 || !h.Pending[0].Released {
		t.Fatalf("prompt on screen should come back blocked, waiting in session: %+v", h)
	}
	if ft.tags["@1"] != "id-1" || ft.tags["@2"] != "id-2" || ft.tags["@3"] != "" {
		t.Fatalf("tags = %v", ft.tags)
	}
}

func TestRestartKeepsSessionState(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sessions.json")
	ft := newFakeTmux()
	srv, sock, stop := serveUntil(t, recoverCfg(ft, file))
	id, err := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Name: "auth", Prompt: "Add OAuth"})
	if err != nil {
		t.Fatal(err)
	}
	if ft.tags[session(t, srv, id).Window] != id {
		t.Fatal("spawn did not tag its window")
	}
	t.Setenv("ORCHESTRA_SESSION", id)
	send(t, sock, "UserPromptSubmit", map[string]any{"prompt": "Add OAuth"})
	send(t, sock, "PostToolUse", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "npm test"}})
	done := holdAsync(sock, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "git push"}})
	waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "blocked" })
	before := session(t, srv, id)

	stop() // the upgrade's SIGTERM
	if out := output(t, done); out != "" {
		t.Fatalf("held hook got %q; it must fall back to Claude's prompt", out)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("no state file: %v", err)
	}

	srv2, sock2, _ := serveUntil(t, recoverCfg(ft, file))
	v := session(t, srv2, id)
	if v.Name != "auth" || v.Goal != "Add OAuth" || v.State != "blocked" || !v.Since.Equal(before.Since) ||
		len(v.Recent) != 1 || len(v.Pending) != 1 || !v.Pending[0].Released || !v.Pending[0].Risky {
		t.Fatalf("after restart: %+v", v)
	}
	// A new request gets a fresh id, and the old one can't be answered from the list.
	done2 := holdAsync(sock2, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "npm test"}})
	v = waitFor(t, srv2, func(s proto.SessionView) bool { return len(s.Pending) == 2 })
	if v.Pending[0].ID == v.Pending[1].ID {
		t.Fatalf("request id reused: %+v", v.Pending)
	}
	if res := decide2(t, sock2, id, v.Pending[0].ID); res.OK || !strings.Contains(res.Error, "waiting in the session") {
		t.Fatalf("old request: %+v", res)
	}
	if res := decide2(t, sock2, id, v.Pending[1].ID); !res.OK {
		t.Fatalf("new request: %+v", res)
	}
	output(t, done2)
}

func decide2(t *testing.T, sock, session, req string) proto.Result {
	return request(t, sock, proto.Msg{Type: proto.TypeDecide, Decide: &proto.Decision{Session: session, Request: req, Behavior: proto.Allow}})
}

func TestClosedWindowIsNotRecovered(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sessions.json")
	ft := newFakeTmux()
	srv, _, stop := serveUntil(t, recoverCfg(ft, file))
	id, _ := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Name: "gone"})
	stop()
	ft.set(session(t, srv, id).Window, "", false) // closed while the daemon was down
	srv2, _, _ := serveUntil(t, recoverCfg(ft, file))
	if n := len(srv2.Snapshot().Sessions); n != 0 {
		t.Fatalf("recovered %d sessions", n)
	}
}

func TestShutdownLeavesNoState(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sessions.json")
	ft := newFakeTmux()
	srv, sock, stop := serveUntil(t, recoverCfg(ft, file))
	srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Name: "a"})
	request(t, sock, proto.Msg{Type: proto.TypeShutdown})
	stop()
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("state file after shutdown: %v", err)
	}
}
