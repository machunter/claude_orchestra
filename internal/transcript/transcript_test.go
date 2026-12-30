package transcript

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	cases := map[string]bool{
		`{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`:              true,
		`{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user for tool use]"}]}}`: true,
		`{"type":"user","message":{"content":"[Request interrupted by user]"}}`:                                       true,
		`{"type":"user","message":{"content":"please continue"}}`:                                                     false,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`:         false,
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"x"}]}}`:                                false,
		`not json`: false,
	}
	for line, want := range cases {
		if _, got := Parse([]byte(line)); got != want {
			t.Errorf("Parse(%s) = %v, want %v", line, got, want)
		}
	}
}

func TestFollowSkipsHistoryAndHandlesPartialLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	old := `{"type":"user","message":{"content":"[Request interrupted by user]"}}` + "\n"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan Event, 4)
	go Follow(ctx, path, 10*time.Millisecond, func(e Event) { got <- e })
	time.Sleep(50 * time.Millisecond)

	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	line := `{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`
	f.WriteString(line[:30]) // half a line first
	time.Sleep(50 * time.Millisecond)
	f.WriteString(line[30:] + "\n")
	f.Close()

	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("interrupt not seen")
	}
	select {
	case <-got:
		t.Fatal("history was replayed or event duplicated")
	case <-time.After(100 * time.Millisecond):
	}
}

const (
	shellLaunch = `{"type":"user","timestamp":"2026-12-16T03:17:07.554Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"Command running in background with ID: b1lxs3x9a."}]},"toolUseResult":{"stdout":"","backgroundTaskId":"b1lxs3x9a"}}`
	agentLaunch = `{"type":"user","timestamp":"2026-12-18T03:14:31.382Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_2","content":[{"type":"text","text":"Async agent launched successfully."}]}]},"toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"a751a334e","description":"Adversary on step 10"}}`
	shellDone   = `{"type":"user","message":{"content":"<task-notification>\n<task-id>b1lxs3x9a</task-id>\n<tool-use-id>toolu_1</tool-use-id>\n<status>completed</status>\n<summary>Background command finished</summary>\n</task-notification>"}}`
	agentWaits  = `{"type":"user","message":{"content":"<task-notification>\n<task-id>a751a334e</task-id>\n<tool-use-id>toolu_9</tool-use-id>\n<status>completed</status>\n<summary>Agent \"Adversary\" is waiting on its own background task</summary>\n</task-notification>"}}`
	agentDone   = `{"type":"user","message":{"content":[{"type":"text","text":"<task-notification>\n<task-id>a751a334e</task-id>\n<tool-use-id>toolu_9</tool-use-id>\n<status>killed</status>\n<summary>Agent \"Adversary\" finished</summary>\n</task-notification>"}]}}`
	// Finished while Claude was mid-turn: queued, recorded only as an attachment.
	shellQueued  = `{"type":"attachment","timestamp":"2026-12-20T20:01:19.405Z","attachment":{"type":"queued_command","prompt":"<task-notification>\n<task-id>box9nd4fa</task-id>\n<tool-use-id>toolu_01</tool-use-id>\n<status>completed</status>\n<summary>Background command \"Run spike\" completed (exit code 0)</summary>\n</task-notification>","commandMode":"task-notification"}}`
	userQueued   = `{"type":"attachment","attachment":{"type":"queued_command","prompt":"yes, go on"}}`
	shellStopped = `{"type":"user","timestamp":"2026-12-29T05:13:19.692Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_4","content":"{}"}]},"toolUseResult":{"message":"Successfully stopped task: b1lxs3x9a (sleep 45)","task_id":"b1lxs3x9a","task_type":"local_bash","command":"sleep 45"}}`
	plainResult  = `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_3","content":"ok"}]},"toolUseResult":{"stdout":"ok","stderr":""}}`
)

func TestParseBackground(t *testing.T) {
	ev, ok := Parse([]byte(shellLaunch))
	if !ok || ev.Kind != BackgroundStarted || ev.Task != "b1lxs3x9a" || ev.What != "shell" || ev.At.IsZero() {
		t.Fatalf("shell launch: %+v %v", ev, ok)
	}
	ev, ok = Parse([]byte(agentLaunch))
	if !ok || ev.Kind != BackgroundStarted || ev.Task != "a751a334e" || ev.What != "agent" || ev.Label != "Adversary on step 10" {
		t.Fatalf("agent launch: %+v %v", ev, ok)
	}
	// Agents report under their own id, not the launching tool call's.
	for _, line := range []string{shellDone, agentDone} {
		if ev, ok := Parse([]byte(line)); !ok || ev.Kind != BackgroundDone || (ev.Task != "b1lxs3x9a" && ev.Task != "a751a334e") {
			t.Fatalf("done: %+v %v", ev, ok)
		}
	}
	if ev, ok := Parse([]byte(shellQueued)); !ok || ev.Kind != BackgroundDone || ev.Task != "box9nd4fa" || ev.At.IsZero() {
		t.Fatalf("queued done: %+v %v", ev, ok)
	}
	if ev, ok := Parse([]byte(shellStopped)); !ok || ev.Kind != BackgroundDone || ev.Task != "b1lxs3x9a" || ev.At.IsZero() {
		t.Fatalf("stopped by Claude: %+v %v", ev, ok)
	}
	if _, ok := Parse([]byte(userQueued)); ok {
		t.Fatal("a prompt the user queued is not background work")
	}
	if _, ok := Parse([]byte(agentWaits)); ok {
		t.Fatal("an agent waiting on its own work is not done")
	}
	if _, ok := Parse([]byte(plainResult)); ok {
		t.Fatal("an ordinary tool result is not background work")
	}
}

func TestFollowReplaysBackgroundButNotInterrupts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	old := shellLaunch + "\n" + agentLaunch + "\n" + shellDone + "\n" +
		`{"type":"user","message":{"content":"[Request interrupted by user]"}}` + "\n"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan Event, 8)
	go Follow(ctx, path, 10*time.Millisecond, func(e Event) { got <- e })
	var kinds []Kind
	for len(kinds) < 3 {
		select {
		case e := <-got:
			kinds = append(kinds, e.Kind)
		case <-time.After(2 * time.Second):
			t.Fatalf("replayed %v", kinds)
		}
	}
	if kinds[0] != BackgroundStarted || kinds[1] != BackgroundStarted || kinds[2] != BackgroundDone {
		t.Fatalf("replayed %v", kinds)
	}
	select {
	case e := <-got:
		t.Fatalf("also replayed %+v", e)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestShellLabelComesFromTheToolCall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	call := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"sleep 45","run_in_background":true}}]}}`
	if err := os.WriteFile(path, []byte(call+"\n"+shellLaunch+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan Event, 2)
	go Follow(ctx, path, 10*time.Millisecond, func(e Event) { got <- e })
	select {
	case e := <-got:
		if e.Kind != BackgroundStarted || e.Label != "sleep 45" {
			t.Fatalf("event %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
}
