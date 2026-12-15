package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"orchestra/internal/proto"
	"orchestra/internal/state"
)

func ownedCfg(ft *fakeTmux, closed string) Config {
	return Config{Tmux: ft, ClaudeBin: "/bin/claude", SettingsFile: "/x/settings.json",
		TickEvery: time.Hour, ClosedFile: closed}
}

func TestShutdownSavesSessionsAndNextDaemonRestoresThem(t *testing.T) {
	file := filepath.Join(t.TempDir(), "closed.json")
	dir := t.TempDir()
	ft := newFakeTmux()
	srv := New(ownedCfg(ft, file))
	id, err := srv.Spawn(proto.SpawnReq{Cwd: dir, Name: "auth", Prompt: "Add OAuth\nmore", Model: "haiku", PermissionMode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(t.TempDir(), id+".jsonl")
	os.WriteFile(transcript, []byte("{}\n"), 0o600)
	srv.mu.Lock()
	sess := srv.sessions[id]
	sess.TranscriptPath = transcript
	srv.sessions[id] = sess
	srv.mu.Unlock()
	srv.Shutdown()

	ft2 := newFakeTmux()
	srv2 := New(ownedCfg(ft2, file))
	closed := srv2.Snapshot().Closed
	if len(closed) != 1 || closed[0].ID != id || closed[0].Name != "auth" || closed[0].Goal != "Add OAuth" || closed[0].Cwd != dir {
		t.Fatalf("closed = %+v", closed)
	}

	n, err := srv2.Restore()
	if err != nil || n != 1 {
		t.Fatalf("restore: %d, %v", n, err)
	}
	v := session(t, srv2, id)
	if v.Name != "auth" || v.Goal != "Add OAuth" || v.State != "starting" {
		t.Fatalf("restored view = %+v", v)
	}
	argv := ft2.argv[v.Window]
	if i := slices.Index(argv, "--resume"); i < 0 || argv[i+1] != id || slices.Contains(argv, "--session-id") {
		t.Fatalf("argv = %v", argv)
	}
	if !slices.Contains(argv, "plan") || !slices.Contains(argv, "haiku") || slices.Contains(argv, "--") {
		t.Fatalf("argv lost settings or re-sent the prompt: %v", argv)
	}
	if ft2.env[v.Window]["ORCHESTRA_SESSION"] != id {
		t.Fatalf("env = %v", ft2.env[v.Window])
	}
	if len(srv2.Snapshot().Closed) != 0 {
		t.Fatal("restored session still offered")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("closed file left behind: %v", err)
	}
	if _, err := srv2.Restore(); err == nil {
		t.Fatal("restore with nothing closed should say so")
	}
}

func TestResumeRefusesOpenSession(t *testing.T) {
	srv := New(ownedCfg(newFakeTmux(), ""))
	dir := t.TempDir()
	id, _ := srv.Spawn(proto.SpawnReq{Cwd: dir})
	if _, err := srv.Spawn(proto.SpawnReq{Cwd: dir, Resume: id}); err == nil {
		t.Fatal("resumed a session that is still open")
	}
}

func TestShutdownKeepsUnrestoredAndSkipsEnded(t *testing.T) {
	file := filepath.Join(t.TempDir(), "closed.json")
	dir := t.TempDir()
	srv := New(ownedCfg(newFakeTmux(), file))
	a, _ := srv.Spawn(proto.SpawnReq{Cwd: dir, Name: "a"})
	srv.Shutdown()

	srv2 := New(ownedCfg(newFakeTmux(), file)) // nobody restored a
	b, _ := srv2.Spawn(proto.SpawnReq{Cwd: dir, Name: "b"})
	ended, _ := srv2.Spawn(proto.SpawnReq{Cwd: dir, Name: "gone"})
	srv2.apply(ended, stateEnd(time.Now()))
	srv2.Shutdown()

	var ids []string
	for _, c := range New(ownedCfg(newFakeTmux(), file)).Snapshot().Closed {
		ids = append(ids, c.ID)
	}
	if len(ids) != 2 || !slices.Contains(ids, a) || !slices.Contains(ids, b) {
		t.Fatalf("closed ids = %v, want a and b", ids)
	}

	srv3 := New(ownedCfg(newFakeTmux(), file))
	if err := srv3.Forget(); err != nil || len(srv3.Snapshot().Closed) != 0 {
		t.Fatalf("forget: %v", err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("forget left the file")
	}
}

func TestRestoreFailureStaysOnList(t *testing.T) {
	file := filepath.Join(t.TempDir(), "closed.json")
	dir := t.TempDir()
	srv := New(ownedCfg(newFakeTmux(), file))
	srv.Spawn(proto.SpawnReq{Cwd: dir, Name: "a"})
	srv.Shutdown()
	os.Remove(dir) // its folder is gone

	srv2 := New(ownedCfg(newFakeTmux(), file))
	if n, err := srv2.Restore(); n != 0 || err == nil {
		t.Fatalf("restore = %d, %v", n, err)
	}
	if len(srv2.Snapshot().Closed) != 1 {
		t.Fatal("failed restore dropped the session")
	}
}

func stateEnd(at time.Time) state.Event { return state.Event{Kind: state.SessionEnd, At: at} }

func TestRestoreWithoutTranscriptStartsFresh(t *testing.T) {
	file := filepath.Join(t.TempDir(), "closed.json")
	dir := t.TempDir()
	srv := New(ownedCfg(newFakeTmux(), file))
	old, _ := srv.Spawn(proto.SpawnReq{Cwd: dir, Name: "empty", Model: "haiku"})
	srv.Shutdown() // never got a prompt: Claude wrote no transcript

	ft := newFakeTmux()
	srv2 := New(ownedCfg(ft, file))
	if n, err := srv2.Restore(); n != 1 || err != nil {
		t.Fatalf("restore = %d, %v", n, err)
	}
	v := srv2.Snapshot().Sessions[0]
	argv := ft.argv[v.Window]
	if v.ID == old || v.Name != "empty" || slices.Contains(argv, "--resume") || !slices.Contains(argv, "haiku") {
		t.Fatalf("view %+v, argv %v", v, argv)
	}
}
