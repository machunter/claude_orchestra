package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"orchestra/internal/hook"
	"orchestra/internal/proto"
	"orchestra/internal/state"
)

// sockDir returns a directory short enough for a unix socket path (macOS: 104 bytes).
func sockDir(t *testing.T) string {
	d := t.TempDir()
	if len(d) > 80 {
		var err error
		d, err = os.MkdirTemp("/tmp", "orc")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(d) })
	}
	return d
}

func start(t *testing.T, cfg Config) (*Server, string) {
	t.Helper()
	sock := filepath.Join(sockDir(t), "o.sock")
	cfg.Socket = sock
	if cfg.TranscriptPoll == 0 {
		cfg.TranscriptPoll = 10 * time.Millisecond
	}
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go srv.Serve(ctx, ln)
	// Answered only once recovery is done: until then it would take a window the
	// test opens for one left by an earlier daemon, and mark its session idle.
	request(t, sock, proto.Msg{Type: proto.TypeList})
	return srv, sock
}

func payload(fields map[string]any) string {
	if _, ok := fields["session_id"]; !ok {
		fields["session_id"] = "sess-1"
	}
	b, _ := json.Marshal(fields)
	return string(b)
}

func send(t *testing.T, sock, event string, fields map[string]any) string {
	t.Helper()
	var out bytes.Buffer
	if code := hook.Run(event, strings.NewReader(payload(fields)), &out, sock); code != 0 {
		t.Fatalf("hook exit %d", code)
	}
	return out.String()
}

func waitFor(t *testing.T, srv *Server, cond func(proto.SessionView) bool) proto.SessionView {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, s := range srv.Snapshot().Sessions {
			if cond(s) {
				return s
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met; snapshot: %+v", srv.Snapshot().Sessions)
	return proto.SessionView{}
}

func TestShimSilentWhenDaemonDown(t *testing.T) {
	var out bytes.Buffer
	code := hook.Run("PermissionRequest", strings.NewReader(`{"session_id":"x","tool_name":"Bash"}`), &out,
		filepath.Join(sockDir(t), "none.sock"))
	if code != 0 || out.Len() != 0 {
		t.Fatalf("want silent exit 0, got %d %q", code, out.String())
	}
}

func TestShimSilentOnBadStdin(t *testing.T) {
	_, sock := start(t, Config{})
	var out bytes.Buffer
	if code := hook.Run("PermissionRequest", strings.NewReader("not json"), &out, sock); code != 0 || out.Len() != 0 {
		t.Fatalf("got %d %q", code, out.String())
	}
}

// A daemon that replies with anything but exactly "allow" must never produce an allow.
func TestShimNeverAllowsOnOddReplies(t *testing.T) {
	for _, reply := range []string{"garbage\n", `{"decision":"ALLOW"}` + "\n", `{"decision":"allow"`, "", `{}` + "\n", `{"decision":"yes"}` + "\n"} {
		sock := filepath.Join(sockDir(t), "fake.sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			bufio.NewReader(c).ReadBytes('\n')
			c.Write([]byte(reply))
			c.Close()
		}()
		var out bytes.Buffer
		hook.Run("PermissionRequest", strings.NewReader(`{"session_id":"x"}`), &out, sock)
		ln.Close()
		if strings.Contains(out.String(), "allow") {
			t.Fatalf("reply %q produced allow output %q", reply, out.String())
		}
	}
}

func TestTurnLifecycle(t *testing.T) {
	srv, sock := start(t, Config{})
	send(t, sock, "SessionStart", map[string]any{"cwd": "/work/api", "source": "startup"})
	send(t, sock, "UserPromptSubmit", map[string]any{"prompt": "fix it", "permission_mode": "default"})
	send(t, sock, "PreToolUse", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "npm test"}})
	s := srv.Snapshot().Sessions[0]
	if s.State != "working" || s.Activity != "Bash: npm test" || s.Cwd != "/work/api" || s.PermissionMode != "default" {
		t.Fatalf("after PreToolUse: %+v", s)
	}
	send(t, sock, "PostToolUse", map[string]any{"tool_name": "Bash"})
	send(t, sock, "Stop", map[string]any{"last_assistant_message": "Tests pass. Should I push?"})
	s = srv.Snapshot().Sessions[0]
	if s.State != "asking" || !s.AskingHeuristic {
		t.Fatalf("after Stop: %+v", s)
	}
}

func TestOrchestraIDWins(t *testing.T) {
	srv, sock := start(t, Config{})
	t.Setenv("ORCHESTRA_SESSION", "orc-7")
	send(t, sock, "UserPromptSubmit", map[string]any{"session_id": "claude-uuid"})
	s := srv.Snapshot().Sessions[0]
	if s.ID != "orc-7" || !s.Owned {
		t.Fatalf("got %+v", s)
	}
}

func holdAsync(sock string, fields map[string]any) chan string {
	done := make(chan string, 1)
	go func() {
		var out bytes.Buffer
		hook.Run("PermissionRequest", strings.NewReader(payload(fields)), &out, sock)
		done <- out.String()
	}()
	return done
}

func TestPermissionAllowAndDeny(t *testing.T) {
	srv, sock := start(t, Config{})
	send(t, sock, "UserPromptSubmit", map[string]any{})
	for _, c := range []struct {
		reply proto.HookReply
		want  string
	}{
		{proto.HookReply{Decision: proto.DecisionAllow}, `"behavior":"allow"`},
		{proto.HookReply{Decision: proto.DecisionDeny, Message: "use ok_ names"}, `"message":"use ok_ names"`},
		{proto.HookReply{Decision: proto.DecisionNone}, ""},
	} {
		done := holdAsync(sock, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "touch x"}})
		s := waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "blocked" })
		if err := srv.Decide(s.Pending[0].ID, c.reply); err != nil {
			t.Fatal(err)
		}
		out := <-done
		if c.want == "" && out != "" || c.want != "" && !strings.Contains(out, c.want) {
			t.Fatalf("decision %s: output %q", c.reply.Decision, out)
		}
		if c.want != "" && !strings.Contains(out, `"hookEventName":"PermissionRequest"`) {
			t.Fatalf("missing hookEventName: %q", out)
		}
		waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "working" && len(s.Pending) == 0 })
	}
}

// Claude kills the shim when the user answers on screen (spike F1).
func TestShimKilledMeansAnsweredOnScreen(t *testing.T) {
	srv, sock := start(t, Config{})
	send(t, sock, "UserPromptSubmit", map[string]any{})
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	json.NewEncoder(c).Encode(proto.Msg{Type: proto.TypeHook, Event: "PermissionRequest",
		Payload: json.RawMessage(payload(map[string]any{"tool_name": "Bash"}))})
	waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "blocked" })
	c.Close()
	waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "working" && len(s.Pending) == 0 })
}

// Answering "Yes" on screen leaves the shim running (live test); the tool's
// PostToolUse must let exactly that shim exit, silently.
func TestToolRanReleasesMatchingHook(t *testing.T) {
	srv, sock := start(t, Config{})
	send(t, sock, "UserPromptSubmit", map[string]any{})
	a := holdAsync(sock, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "touch a"}})
	waitFor(t, srv, func(s proto.SessionView) bool { return len(s.Pending) == 1 })
	b := holdAsync(sock, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "touch b"}})
	waitFor(t, srv, func(s proto.SessionView) bool { return len(s.Pending) == 2 })

	send(t, sock, "PostToolUse", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "touch b"}})
	select {
	case out := <-b:
		if out != "" {
			t.Fatalf("released hook must print nothing, got %q", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("hook for the tool that ran was not released")
	}
	s := waitFor(t, srv, func(s proto.SessionView) bool { return len(s.Pending) == 1 })
	if s.State != "blocked" || s.Pending[0].Summary != "Bash: touch a" {
		t.Fatalf("wrong request cleared: %+v", s)
	}
	select {
	case <-a:
		t.Fatal("the other request's hook was released too")
	case <-time.After(100 * time.Millisecond):
	}
	send(t, sock, "Stop", map[string]any{"last_assistant_message": "ok"})
	select {
	case out := <-a:
		if out != "" {
			t.Fatalf("got %q", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not release remaining hooks")
	}
	waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "done" && len(s.Pending) == 0 })
}

func TestApprovalTimeoutReleases(t *testing.T) {
	srv, sock := start(t, Config{ApprovalTimeout: 50 * time.Millisecond})
	send(t, sock, "UserPromptSubmit", map[string]any{})
	if out := <-holdAsync(sock, map[string]any{"tool_name": "Bash"}); out != "" {
		t.Fatalf("timeout must produce no output, got %q", out)
	}
	s := waitFor(t, srv, func(s proto.SessionView) bool { return len(s.Pending) == 1 && s.Pending[0].Released })
	if s.State != "blocked" {
		t.Fatalf("released request should stay blocked: %+v", s)
	}
	send(t, sock, "PostToolUse", map[string]any{"tool_name": "Bash"})
	waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "working" && len(s.Pending) == 0 })
}

func TestAskUserQuestionIsAsking(t *testing.T) {
	srv, sock := start(t, Config{})
	send(t, sock, "UserPromptSubmit", map[string]any{})
	holdAsync(sock, map[string]any{"tool_name": "AskUserQuestion", "tool_input": map[string]any{
		"questions": []any{map[string]any{"question": "Which color?", "options": []any{
			map[string]any{"label": "Red"}, map[string]any{"label": "Green"}}}}}})
	s := waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "asking" })
	if s.AskingHeuristic || len(s.Pending[0].Questions) != 1 || s.Pending[0].Questions[0].Options[1] != "Green" {
		t.Fatalf("got %+v", s)
	}
}

func TestInterruptFromTranscript(t *testing.T) {
	srv, sock := start(t, Config{})
	tp := filepath.Join(t.TempDir(), "s.jsonl")
	os.WriteFile(tp, []byte(`{"type":"user","message":{"content":"hi"}}`+"\n"), 0o600)
	send(t, sock, "UserPromptSubmit", map[string]any{"transcript_path": tp})
	time.Sleep(50 * time.Millisecond) // let the tailer take its starting offset
	f, _ := os.OpenFile(tp, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}` + "\n")
	f.Close()
	s := waitFor(t, srv, func(s proto.SessionView) bool { return s.State == "done" })
	if s.Activity != "interrupted" {
		t.Fatalf("got %+v", s)
	}
}

func TestSubscribeGetsUpdates(t *testing.T) {
	_, sock := start(t, Config{})
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	json.NewEncoder(c).Encode(proto.Msg{Type: proto.TypeSubscribe})
	r := bufio.NewReader(c)
	r.ReadBytes('\n') // initial snapshot
	send(t, sock, "UserPromptSubmit", map[string]any{})
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var snap proto.Snapshot
		json.Unmarshal(line, &snap)
		if len(snap.Sessions) == 1 && snap.Sessions[0].State == "working" {
			return
		}
	}
}

func TestSecondDaemonRefused(t *testing.T) {
	_, sock := start(t, Config{})
	if _, err := Listen(sock); err != ErrAlreadyRunning {
		t.Fatalf("got %v", err)
	}
}

func TestStaleSocketReplaced(t *testing.T) {
	sock := filepath.Join(sockDir(t), "o.sock")
	ln, _ := net.Listen("unix", sock)
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close() // leaves the socket file behind, like a crashed daemon
	ln2, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	ln2.Close()
}

func TestStopHookListsWhatStillRuns(t *testing.T) {
	srv, sock := start(t, Config{})
	send(t, sock, "UserPromptSubmit", map[string]any{"prompt": "go"})
	srv.apply("sess-1", state.Event{Kind: state.BackgroundStarted, At: time.Now(), Task: &state.Task{ID: "b1", What: "shell", Since: time.Now()}})
	send(t, sock, "Stop", map[string]any{"last_assistant_message": "Waiting.", "background_tasks": []map[string]any{{"id": "b1", "type": "shell"}}})
	waitFor(t, srv, func(v proto.SessionView) bool { return v.State == "background" })
	send(t, sock, "Stop", map[string]any{"last_assistant_message": "ok"}) // an older Claude doesn't say
	waitFor(t, srv, func(v proto.SessionView) bool { return v.State == "background" })
	send(t, sock, "Stop", map[string]any{"last_assistant_message": "All done.", "background_tasks": []any{}})
	waitFor(t, srv, func(v proto.SessionView) bool { return v.State == "done" && len(v.Background) == 0 })
}
