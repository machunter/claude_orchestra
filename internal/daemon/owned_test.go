package daemon

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"orchestra/internal/proto"
	"orchestra/internal/tmux"
)

type fakeTmux struct {
	mu       sync.Mutex
	windows  map[string]bool
	screens  map[string]string
	argv     map[string][]string
	env      map[string]map[string]string
	selected string
	uiCalls  int
	killed   bool
	server   string // ServerID; empty = not running
	servers  int
	next     int
	names    map[string]string
	cwds     map[string]string
	tags     map[string]string
	keys     []string          // "win key…", "win text:<t>", "win paste:<t>" in order
	options  map[string]string // "win name" (win empty = global) → value
	active   string            // ActiveWindow; empty = detached
}

func newFakeTmux() *fakeTmux {
	return &fakeTmux{server: "srv0", windows: map[string]bool{}, screens: map[string]string{}, argv: map[string][]string{}, env: map[string]map[string]string{},
		names: map[string]string{}, cwds: map[string]string{}, tags: map[string]string{}, options: map[string]string{}}
}

func (f *fakeTmux) EnsureUI([]string, map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uiCalls++
	if f.server == "" {
		f.servers++
		f.server = "srv" + string(rune('0'+f.servers))
	}
	return nil
}

func (f *fakeTmux) NewWindow(name, cwd string, env map[string]string, argv []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	id := "@" + string(rune('0'+f.next))
	f.windows[id] = true
	f.argv[id] = argv
	f.env[id] = env
	f.names[id] = name
	f.cwds[id] = cwd
	return id, nil
}

func (f *fakeTmux) SelectWindow(win string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.selected = win
	return nil
}

func (f *fakeTmux) Capture(win string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.screens[win], nil
}

func (f *fakeTmux) CaptureStyled(win string) (string, error) { return f.Capture(win) }

func (f *fakeTmux) PaneWindows() (map[int]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[int]string{}
	for win, alive := range f.windows {
		if alive {
			out[1000+int(win[1]-'0')] = win // window @N runs process 100N
		}
	}
	out[1000] = "@0" // the list
	return out, nil
}

func (f *fakeTmux) UIWindow() (string, error) { return "@0", nil }

func (f *fakeTmux) Windows() (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]bool{}
	for k, v := range f.windows {
		out[k] = v
	}
	return out, nil
}

func (f *fakeTmux) SessionWindows() ([]tmux.Window, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []tmux.Window
	for id, alive := range f.windows {
		if alive {
			out = append(out, tmux.Window{ID: id, Name: f.names[id], Cwd: f.cwds[id], Tag: f.tags[id], Command: f.argv[id]})
		}
	}
	return out, nil
}

func (f *fakeTmux) Tag(win, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tags[win] = id
	return nil
}

func (f *fakeTmux) KillServer() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killed = true
	f.die()
	return nil
}

// die is the tmux server going away; f.mu must be held. Window ids start over.
func (f *fakeTmux) die() {
	f.windows, f.tags = map[string]bool{}, map[string]string{}
	f.server, f.next = "", 0
}

func (f *fakeTmux) crash() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.die()
}

func (f *fakeTmux) ServerID() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.server, nil
}

func (f *fakeTmux) SendKeys(win string, keys ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, win+" "+strings.Join(keys, " "))
	return nil
}

func (f *fakeTmux) SendText(win, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, win+" text:"+text)
	return nil
}

func (f *fakeTmux) Paste(win, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, win+" paste:"+text)
	return nil
}

func (f *fakeTmux) KillWindow(win string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.windows[win] = false
	return nil
}

func (f *fakeTmux) RenameWindow(win, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.names[win] = name
	return nil
}

func (f *fakeTmux) SetOption(win, name, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.options[strings.TrimSpace(win+" "+name)] = value
	return nil
}

func (f *fakeTmux) ActiveWindow() (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active, f.active != ""
}

func (f *fakeTmux) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.keys...)
}

func (f *fakeTmux) option(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.options[key]
}

func (f *fakeTmux) set(win, screen string, alive bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.screens[win] = screen
	f.windows[win] = alive
}

// clock is a settable time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func startOwned(t *testing.T) (*Server, string, *fakeTmux, *clock) {
	t.Helper()
	ft := newFakeTmux()
	clk := &clock{t: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)}
	srv, sock := start(t, Config{
		Tmux: ft, ClaudeBin: "/bin/claude", SettingsFile: "/x/settings.json",
		Env: map[string]string{"ORCHESTRA_HOME": "/h"}, Now: clk.Now, TickEvery: time.Hour,
	})
	return srv, sock, ft, clk
}

func session(t *testing.T, srv *Server, id string) proto.SessionView {
	t.Helper()
	for _, s := range srv.Snapshot().Sessions {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("no session %s", id)
	return proto.SessionView{}
}

func TestSpawnStartsClaudeInWindow(t *testing.T) {
	srv, _, ft, _ := startOwned(t)
	dir := t.TempDir()
	id, err := srv.Spawn(proto.SpawnReq{Cwd: dir, Prompt: "Fix the flaky login test\nmore", Model: "haiku", PermissionMode: "default"})
	if err != nil {
		t.Fatal(err)
	}
	v := session(t, srv, id)
	if v.State != "starting" || !v.Owned || v.Window == "" || v.Name != "fix-the-flaky" || v.Goal != "Fix the flaky login test" {
		t.Fatalf("view = %+v", v)
	}
	argv := ft.argv[v.Window]
	want := []string{"/bin/claude", "--session-id", id, "--settings", "/x/settings.json", "--model", "haiku",
		"--permission-mode", "default", "--", "Fix the flaky login test\nmore"}
	if !slices.Equal(argv, want) {
		t.Fatalf("argv = %q", argv)
	}
	if e := ft.env[v.Window]; e["ORCHESTRA_SESSION"] != id || e["ORCHESTRA_HOME"] != "/h" {
		t.Fatalf("env = %v", e)
	}
	if ft.uiCalls != 1 {
		t.Fatal("spawn must make sure the tmux session exists")
	}

	id2, err := srv.Spawn(proto.SpawnReq{Cwd: dir, Prompt: "Fix the flaky login test"})
	if err != nil {
		t.Fatal(err)
	}
	if n := session(t, srv, id2).Name; n != "fix-the-flaky-2" {
		t.Fatalf("second name = %q", n)
	}
	if id3, _ := srv.Spawn(proto.SpawnReq{Cwd: dir}); !strings.HasPrefix(session(t, srv, id3).Name, strings.ToLower(dir[len(dir)-3:])) {
		t.Fatalf("no prompt: name from folder, got %q", session(t, srv, id3).Name)
	}
}

func TestSpawnRejectsBadFolder(t *testing.T) {
	srv, _, _, _ := startOwned(t)
	for _, cwd := range []string{"relative/dir", "/does/not/exist"} {
		if _, err := srv.Spawn(proto.SpawnReq{Cwd: cwd}); err == nil {
			t.Fatalf("%q accepted", cwd)
		}
	}
	if len(srv.Snapshot().Sessions) != 0 {
		t.Fatal("failed spawn left a session")
	}
}

func TestSpawnOverSocketThenHooksJoin(t *testing.T) {
	srv, sock, _, _ := startOwned(t)
	res := request(t, sock, proto.Msg{Type: proto.TypeSpawn, Spawn: &proto.SpawnReq{Cwd: t.TempDir(), Prompt: "hi"}})
	if !res.OK || res.ID == "" {
		t.Fatalf("spawn: %+v", res)
	}
	send(t, sock, "SessionStart", map[string]any{"session_id": res.ID})
	send(t, sock, "UserPromptSubmit", map[string]any{"session_id": res.ID, "prompt": "hi"})
	if v := session(t, srv, res.ID); v.State != "working" || v.Name != "hi" || len(srv.Snapshot().Sessions) != 1 {
		t.Fatalf("hooks did not join the spawned session: %+v", srv.Snapshot().Sessions)
	}
	if res := request(t, sock, proto.Msg{Type: proto.TypeSpawn}); res.OK {
		t.Fatal("spawn without request accepted")
	}
}

func TestWindowGoneEndsSession(t *testing.T) {
	srv, sock, ft, _ := startOwned(t)
	id, _ := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Prompt: "x"})
	send(t, sock, "UserPromptSubmit", map[string]any{"session_id": id})
	ft.set(session(t, srv, id).Window, "", false)
	srv.tick()
	if st := session(t, srv, id).State; st != "ended" {
		t.Fatalf("state = %s", st)
	}
}

func TestTrustDialogDetected(t *testing.T) {
	srv, sock, ft, clk := startOwned(t)
	id, _ := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Prompt: "x"})
	win := session(t, srv, id).Window
	ft.set(win, " Do you trust the files in this folder?\n ❯ 1. Yes, proceed\n   2. No, exit", true)

	srv.tick() // too early
	if st := session(t, srv, id).State; st != "starting" {
		t.Fatalf("checked before TrustAfter: %s", st)
	}
	clk.add(4 * time.Second)
	srv.tick()
	v := session(t, srv, id)
	if v.State != "asking" || len(v.Pending) != 1 || v.Pending[0].Tool != "TrustFolder" {
		t.Fatalf("view = %+v", v)
	}
	srv.tick() // no second request
	if n := len(session(t, srv, id).Pending); n != 1 {
		t.Fatalf("pending = %d", n)
	}

	send(t, sock, "SessionStart", map[string]any{"session_id": id})
	send(t, sock, "UserPromptSubmit", map[string]any{"session_id": id})
	if v := session(t, srv, id); v.State != "working" || len(v.Pending) != 0 {
		t.Fatalf("after trust: %+v", v)
	}
}

func TestNoTrustDialogStaysStarting(t *testing.T) {
	srv, _, ft, clk := startOwned(t)
	id, _ := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir()})
	ft.set(session(t, srv, id).Window, "loading…", true)
	clk.add(10 * time.Second)
	srv.tick()
	if st := session(t, srv, id).State; st != "starting" {
		t.Fatalf("state = %s", st)
	}
}

func TestQuietPaneMeansInterrupted(t *testing.T) {
	srv, sock, ft, clk := startOwned(t)
	id, _ := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Prompt: "x"})
	win := session(t, srv, id).Window
	send(t, sock, "UserPromptSubmit", map[string]any{"session_id": id})

	ft.set(win, "✻ Thinking… (12s · esc to interrupt)", true)
	clk.add(10 * time.Second)
	srv.tick()
	srv.tick()
	if st := session(t, srv, id).State; st != "working" {
		t.Fatalf("busy pane: %s", st)
	}

	ft.set(win, "❯ x\n  ⏸ manual mode on", true)
	srv.tick()
	if st := session(t, srv, id).State; st != "working" {
		t.Fatalf("one quiet look must not be enough: %s", st)
	}
	srv.tick()
	if v := session(t, srv, id); v.State != "done" || v.Activity != "interrupted" {
		t.Fatalf("view = %+v", v)
	}
}

func TestQuietCountResetsOnBusy(t *testing.T) {
	srv, sock, ft, clk := startOwned(t)
	id, _ := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Prompt: "x"})
	win := session(t, srv, id).Window
	send(t, sock, "UserPromptSubmit", map[string]any{"session_id": id})
	clk.add(10 * time.Second)
	ft.set(win, "idle", true)
	srv.tick()
	ft.set(win, "esc to interrupt", true)
	srv.tick()
	ft.set(win, "idle", true)
	srv.tick()
	if st := session(t, srv, id).State; st != "working" {
		t.Fatalf("misses must be in a row: %s", st)
	}
}

func TestRecentEventSkipsPaneCheck(t *testing.T) {
	srv, sock, ft, clk := startOwned(t)
	id, _ := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Prompt: "x"})
	send(t, sock, "UserPromptSubmit", map[string]any{"session_id": id})
	ft.set(session(t, srv, id).Window, "idle", true)
	clk.add(2 * time.Second)
	srv.tick()
	srv.tick()
	if st := session(t, srv, id).State; st != "working" {
		t.Fatalf("checked a pane with a fresh event: %s", st)
	}
}

func TestAttachAndAck(t *testing.T) {
	srv, sock, ft, _ := startOwned(t)
	id, _ := srv.Spawn(proto.SpawnReq{Cwd: t.TempDir(), Prompt: "x"})
	send(t, sock, "UserPromptSubmit", map[string]any{"session_id": id})
	send(t, sock, "Stop", map[string]any{"session_id": id, "last_assistant_message": "Done."})

	if res := request(t, sock, proto.Msg{Type: proto.TypeAttach, ID: id}); !res.OK || ft.selected != session(t, srv, id).Window {
		t.Fatalf("attach: %+v, selected %q", res, ft.selected)
	}
	if res := request(t, sock, proto.Msg{Type: proto.TypeAck, ID: id}); !res.OK {
		t.Fatalf("ack: %+v", res)
	}
	if st := session(t, srv, id).State; st != "idle" {
		t.Fatalf("state = %s", st)
	}
	if res := request(t, sock, proto.Msg{Type: proto.TypeAttach, ID: "nope"}); res.OK || res.Error == "" {
		t.Fatalf("attach unknown: %+v", res)
	}

	// Sessions that came in through hooks alone have no window.
	send(t, sock, "SessionStart", map[string]any{"session_id": "adopted"})
	if res := request(t, sock, proto.Msg{Type: proto.TypeAttach, ID: "adopted"}); res.OK {
		t.Fatal("attached a session with no window")
	}
}

func TestSlugAndNames(t *testing.T) {
	cases := map[string]string{
		"Fix the   login":       "fix-the-login",
		"  --weird!!name--  ":   "weird-name",
		"émigré café":           "émigré-café",
		"a/b/c":                 "a-b-c",
		strings.Repeat("x", 40): strings.Repeat("x", 24),
	}
	for in, want := range cases {
		if got := slug(in, 24); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
	if got := sessionName(proto.SpawnReq{Name: "My API", Prompt: "ignored"}); got != "my-api" {
		t.Errorf("explicit name: %q", got)
	}
	if got := sessionName(proto.SpawnReq{Cwd: "/", Prompt: "!!!"}); got != "session" {
		t.Errorf("fallback: %q", got)
	}
}

func TestHookSettings(t *testing.T) {
	var cfg struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(HookSettings("/a b/orchestra", 10*time.Minute), &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Hooks) != len(HookEvents) {
		t.Fatalf("events = %d", len(cfg.Hooks))
	}
	pr := cfg.Hooks["PermissionRequest"][0].Hooks[0]
	if pr.Timeout != 660 || pr.Command != `"/a b/orchestra" hook PermissionRequest` {
		t.Fatalf("PermissionRequest hook = %+v", pr)
	}
}

func request(t *testing.T, sock string, msg proto.Msg) proto.Result {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = json.NewEncoder(c).Encode(msg)
	var res proto.Result
	if err := json.NewDecoder(c).Decode(&res); err != nil {
		t.Fatal(err)
	}
	return res
}

func TestShutdownKillsTmuxAndStops(t *testing.T) {
	ft := newFakeTmux()
	sock := filepath.Join(sockDir(t), "o.sock")
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(Config{Socket: sock, Tmux: ft, TickEvery: time.Hour})
	done := make(chan error, 1)
	go func() { done <- srv.Serve(context.Background(), ln) }()

	if res := request(t, sock, proto.Msg{Type: proto.TypeShutdown}); !res.OK {
		t.Fatalf("shutdown: %+v", res)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("daemon still serving after shutdown")
	}
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if !ft.killed {
		t.Fatal("tmux server not closed")
	}
}
