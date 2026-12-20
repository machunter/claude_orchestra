package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"orchestra/internal/proto"
)

func crashCfg(ft *fakeTmux, dir string) Config {
	cfg := recoverCfg(ft, filepath.Join(dir, "sessions.json"))
	cfg.ClosedFile = filepath.Join(dir, "closed.json")
	return cfg
}

func closedNames(s *Server) map[string]proto.Closed {
	out := map[string]proto.Closed{}
	for _, c := range s.Snapshot().Closed {
		out[c.Name] = c
	}
	return out
}

// A reboot: the daemon is killed with no chance to save, and tmux goes too.
func TestNextDaemonOffersCrashedSessions(t *testing.T) {
	dir, cwd := t.TempDir(), t.TempDir()
	ft := newFakeTmux()
	srv, sock, _ := serveUntil(t, crashCfg(ft, dir))
	id, _ := srv.Spawn(proto.SpawnReq{Cwd: cwd, Name: "auth", Prompt: "Add OAuth", Model: "haiku"})
	t.Setenv("ORCHESTRA_SESSION", id)
	sub := filepath.Join(cwd, "sub")
	send(t, sock, "UserPromptSubmit", map[string]any{"prompt": "Add OAuth", "cwd": sub, "permission_mode": "auto"})
	srv.tick()
	ft.crash()

	// The first daemon never stops: it stands in for one that was SIGKILLed.
	srv2, _, _ := serveUntil(t, crashCfg(ft, dir))
	c := closedNames(srv2)["auth"]
	if c.ID != id || !c.Crashed || c.Model != "haiku" || c.PermissionMode != "auto" || c.Goal != "Add OAuth" {
		t.Fatalf("closed = %+v", c)
	}
	if c.Cwd != cwd {
		t.Fatalf("restores in %s, want the start folder %s", c.Cwd, cwd)
	}
	if n, err := srv2.Restore(); n != 1 || err != nil {
		t.Fatalf("restore = %d, %v", n, err)
	}
	srv2.tick()
	if snap := srv2.Snapshot(); len(snap.Closed) != 0 || len(snap.Sessions) != 1 {
		t.Fatalf("after restore: %+v", snap)
	}
}

// Only tmux dies. Claude may report SessionEnd on its way out, before or after.
func TestRunningDaemonOffersCrashedSessions(t *testing.T) {
	dir := t.TempDir()
	ft := newFakeTmux()
	srv, sock, _ := serveUntil(t, crashCfg(ft, dir))
	cwd := t.TempDir()
	a, _ := srv.Spawn(proto.SpawnReq{Cwd: cwd, Name: "a"})
	b, _ := srv.Spawn(proto.SpawnReq{Cwd: cwd, Name: "b"})
	quit, _ := srv.Spawn(proto.SpawnReq{Cwd: cwd, Name: "quit"})
	end := func(id, reason string) {
		t.Setenv("ORCHESTRA_SESSION", id)
		send(t, sock, "SessionEnd", map[string]any{"reason": reason})
	}
	end(quit, "prompt_input_exit")
	end(a, "other")
	ft.crash()
	srv.Spawn(proto.SpawnReq{Cwd: cwd, Name: "new"}) // new server, and it reuses window @1
	srv.tick()
	end(b, "other") // late

	got := closedNames(srv)
	if len(got) != 2 || got["a"].ID != a || got["b"].ID != b {
		t.Fatalf("closed = %+v", got)
	}
	var open []string
	for _, v := range srv.Snapshot().Sessions {
		if v.State != "ended" {
			open = append(open, v.Name)
		}
	}
	if len(open) != 1 || open[0] != "new" {
		t.Fatalf("open = %v", open)
	}
}

func TestClosedOnItsOwnIsNotOffered(t *testing.T) {
	dir := t.TempDir()
	ft := newFakeTmux()
	srv, _, stop := serveUntil(t, crashCfg(ft, dir))
	x, _ := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Name: "x"})
	y, _ := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Name: "y"})
	ft.set(session(t, srv, x).Window, "", false)
	srv.tick()
	stop()
	ft.set(session(t, srv, y).Window, "", false) // while no daemon runs
	srv2, _, _ := serveUntil(t, crashCfg(ft, dir))
	if got := closedNames(srv2); len(got) != 0 {
		t.Fatalf("closed = %+v", got)
	}
}

// Files written before tmux servers were recorded.
func TestOldStateFileIsOffered(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "sessions.json"), []byte(`[{"id":"i1","name":"old","cwd":"/w","state":"idle","since":"2026-12-19T10:00:00Z"}]`), 0o600)
	ft := newFakeTmux()
	ft.crash()
	srv, _, _ := serveUntil(t, crashCfg(ft, dir))
	if c := closedNames(srv)["old"]; c.ID != "i1" || c.Cwd != "/w" {
		t.Fatalf("closed = %+v", c)
	}
}

func TestStateFileFollowsChanges(t *testing.T) {
	dir := t.TempDir()
	srv, _, _ := serveUntil(t, crashCfg(newFakeTmux(), dir))
	file := filepath.Join(dir, "sessions.json")
	id, _ := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Name: "a"})
	if len(loadState(file)) != 1 {
		t.Fatal("spawn was not saved")
	}
	old := time.Now().Add(-time.Hour)
	os.Chtimes(file, old, old)
	srv.tick()
	if fi, _ := os.Stat(file); time.Since(fi.ModTime()) < time.Minute {
		t.Fatal("rewrote an unchanged file")
	}
	srv.Kill(id)
	srv.tick()
	if len(loadState(file)) != 0 {
		t.Fatal("killed session still saved")
	}
}
