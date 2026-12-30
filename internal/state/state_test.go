package state

import (
	"encoding/json"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

func perm(id, tool string, sec int) Event {
	return Event{Kind: PermissionRequest, At: at(sec), Pending: &Pending{ID: id, Tool: tool, Since: at(sec)}}
}

func TestSequences(t *testing.T) {
	cfg := Config{StallAfter: time.Minute}
	cases := []struct {
		name    string
		events  []Event
		want    State
		pending int
	}{
		{"start is idle", []Event{{Kind: SessionStart, At: at(0)}}, Idle, 0},
		{"prompt works", []Event{{Kind: SessionStart}, {Kind: PromptSubmit, At: at(1)}}, Working, 0},
		{"stop plain is done", []Event{{Kind: PromptSubmit}, {Kind: Stop, Text: "All tests pass."}}, Done, 0},
		{"stop question is asking", []Event{{Kind: PromptSubmit}, {Kind: Stop, Text: "Done.\n\nShould I also push it?"}}, Asking, 0},
		{"stop bold question is asking", []Event{{Kind: PromptSubmit}, {Kind: Stop, Text: "**Want me to continue?**"}}, Asking, 0},
		{"question mid-text is done", []Event{{Kind: PromptSubmit}, {Kind: Stop, Text: "Why? Because.\nFixed."}}, Done, 0},
		{"permission blocks", []Event{{Kind: PromptSubmit}, {Kind: PreTool, Tool: "Bash"}, perm("r1", "Bash", 2)}, Blocked, 1},
		{"answered on screen resumes", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), {Kind: PermissionClosed, RequestID: "r1"}}, Working, 0},
		{"two requests, one closed stays blocked", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), perm("r2", "Edit", 2), {Kind: PermissionClosed, RequestID: "r1"}}, Blocked, 1},
		{"ask user question is asking", []Event{{Kind: PromptSubmit}, perm("q1", "AskUserQuestion", 2)}, Asking, 1},
		{"question + bash is blocked", []Event{{Kind: PromptSubmit}, perm("q1", "AskUserQuestion", 2), perm("r1", "Bash", 2)}, Blocked, 2},
		{"question answered resumes", []Event{{Kind: PromptSubmit}, perm("q1", "AskUserQuestion", 2), {Kind: PermissionClosed, RequestID: "q1"}}, Working, 0},
		{"pre-tool while blocked stays blocked", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), {Kind: PreTool, Tool: "Read"}}, Blocked, 1},
		{"released stays blocked", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), {Kind: PermissionReleased, RequestID: "r1"}}, Blocked, 1},
		{"released then tool ran", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), {Kind: PermissionReleased, RequestID: "r1"}, {Kind: PostTool, Tool: "Bash"}}, Working, 0},
		{"yes on screen: tool ran clears request", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), {Kind: PostTool, Tool: "Bash"}}, Working, 0},
		{"trust dialog asks", []Event{{Kind: TrustPrompt, At: at(3)}}, Asking, 1},
		{"trust accepted, no prompt is idle", []Event{{Kind: TrustPrompt}, {Kind: SessionStart}}, Idle, 0},
		{"trust accepted, prompt works", []Event{{Kind: TrustPrompt}, {Kind: SessionStart}, {Kind: PromptSubmit}}, Working, 0},
		{"trust prompt after start is ignored", []Event{{Kind: SessionStart}, {Kind: PromptSubmit}, {Kind: TrustPrompt}}, Working, 0},
		{"trust prompt twice adds one", []Event{{Kind: TrustPrompt}, {Kind: TrustPrompt}}, Asking, 1},
		{"tool ran clears the matching input, not the oldest", []Event{{Kind: PromptSubmit},
			{Kind: PermissionRequest, Pending: &Pending{ID: "r1", Tool: "Bash", Key: "A"}},
			{Kind: PermissionRequest, Pending: &Pending{ID: "r2", Tool: "Bash", Key: "B"}},
			{Kind: PostTool, Tool: "Bash", Key: "B"},
			{Kind: PermissionClosed, RequestID: "r1"}}, Working, 0},
		{"tool ran clears only oldest of same tool", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), perm("r2", "Bash", 3), {Kind: PostTool, Tool: "Bash"}}, Blocked, 1},
		{"late close after tool ran is harmless", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), {Kind: PostTool, Tool: "Bash"}, {Kind: Stop, Text: "ok"}, {Kind: PermissionClosed, RequestID: "r1"}}, Done, 0},
		{"released other tool ran stays", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), {Kind: PermissionReleased, RequestID: "r1"}, {Kind: PostTool, Tool: "Read"}}, Blocked, 1},
		{"interrupt while working is done", []Event{{Kind: PromptSubmit}, {Kind: PreTool, Tool: "Bash"}, {Kind: Interrupted}}, Done, 0},
		{"interrupt while blocked is done", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), {Kind: Interrupted}}, Done, 0},
		{"late close after stop stays done", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), {Kind: Stop, Text: "ok"}, {Kind: PermissionClosed, RequestID: "r1"}}, Done, 0},
		{"late close after interrupt stays done", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), {Kind: Interrupted}, {Kind: PermissionClosed, RequestID: "r1"}}, Done, 0},
		{"ack done is idle", []Event{{Kind: PromptSubmit}, {Kind: Stop, Text: "ok"}, {Kind: Ack}}, Idle, 0},
		{"ack heuristic asking is idle", []Event{{Kind: PromptSubmit}, {Kind: Stop, Text: "ok?"}, {Kind: Ack}}, Idle, 0},
		{"ack does not clear real question", []Event{{Kind: PromptSubmit}, perm("q1", "AskUserQuestion", 2), {Kind: Ack}}, Asking, 1},
		{"ack working is noop", []Event{{Kind: PromptSubmit}, {Kind: Ack}}, Working, 0},
		{"stall after quiet", []Event{{Kind: PromptSubmit, At: at(0)}, {Kind: Tick, At: at(61)}}, Stalled, 0},
		{"no stall before limit", []Event{{Kind: PromptSubmit, At: at(0)}, {Kind: Tick, At: at(59)}}, Working, 0},
		{"no stall while blocked", []Event{{Kind: PromptSubmit, At: at(0)}, perm("r1", "Bash", 1), {Kind: Tick, At: at(300)}}, Blocked, 1},
		{"stalled recovers on tool", []Event{{Kind: PromptSubmit, At: at(0)}, {Kind: Tick, At: at(61)}, {Kind: PreTool, At: at(62), Tool: "Bash"}}, Working, 0},
		{"stop failure is stalled", []Event{{Kind: PromptSubmit}, {Kind: StopFailure}}, Stalled, 0},
		{"self-started turn works from idle", []Event{{Kind: PromptSubmit}, {Kind: Stop, Text: "ok"}, {Kind: Ack}, {Kind: PromptSubmit}}, Working, 0},
		{"end", []Event{{Kind: PromptSubmit}, {Kind: SessionEnd}}, Ended, 0},
		{"resume after end", []Event{{Kind: SessionEnd}, {Kind: SessionStart}}, Idle, 0},
		{"notification changes nothing", []Event{{Kind: PromptSubmit}, perm("r1", "Bash", 2), {Kind: Notification, NotificationType: "permission_prompt"}}, Blocked, 1},
		{"idle_prompt hint ignored", []Event{{Kind: PromptSubmit}, {Kind: Notification, NotificationType: "idle_prompt"}}, Working, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var s Session
			for _, e := range c.events {
				s = Apply(s, e, cfg)
			}
			if s.State != c.want || len(s.Pending) != c.pending {
				t.Fatalf("got %v with %d pending, want %v with %d", s.State, len(s.Pending), c.want, c.pending)
			}
		})
	}
}

func TestSinceOnlyMovesOnChange(t *testing.T) {
	s := Apply(Session{}, Event{Kind: PromptSubmit, At: at(1)}, DefaultConfig)
	s = Apply(s, Event{Kind: PreTool, At: at(5), Tool: "Bash"}, DefaultConfig)
	if !s.Since.Equal(at(1)) {
		t.Fatalf("Since moved without a state change: %v", s.Since)
	}
}

func TestApplyDoesNotAliasPending(t *testing.T) {
	s := Apply(Session{}, perm("r1", "Bash", 1), DefaultConfig)
	before := s
	_ = Apply(s, Event{Kind: PermissionClosed, RequestID: "r1"}, DefaultConfig)
	if len(before.Pending) != 1 || before.Pending[0].ID != "r1" {
		t.Fatal("Apply mutated the caller's pending slice")
	}
}

func TestSummarize(t *testing.T) {
	cases := map[string]struct{ tool, in, want string }{
		"bash":     {"Bash", `{"command":"npm test\n--watch"}`, "Bash: npm test …"},
		"edit":     {"Edit", `{"file_path":"/a/b/c.go"}`, "Edit: c.go"},
		"unknown":  {"Foo", `{}`, "Foo"},
		"bad json": {"Bash", `nope`, "Bash"},
		"question": {"AskUserQuestion", `{"questions":[{"question":"Which color?","options":[{"label":"Red"}]}]}`, "AskUserQuestion: Which color?"},
	}
	for name, c := range cases {
		if got := Summarize(c.tool, json.RawMessage(c.in)); got != c.want {
			t.Errorf("%s: got %q want %q", name, got, c.want)
		}
	}
	qs := ParseQuestions(json.RawMessage(`{"questions":[{"header":"Color","question":"Which?","options":[{"label":"Red"},{"label":"Blue"}]}]}`))
	if len(qs) != 1 || len(qs[0].Options) != 2 || qs[0].Options[1] != "Blue" {
		t.Fatalf("ParseQuestions: %+v", qs)
	}
}

func TestRecentKeepsLast(t *testing.T) {
	var s Session
	for i := 0; i < RecentMax+2; i++ {
		s = Apply(s, Event{Kind: PostTool, Tool: "Bash", Summary: string(rune('a' + i))}, DefaultConfig)
	}
	if len(s.Recent) != RecentMax || s.Recent[0] != "c" || s.Recent[RecentMax-1] != "g" {
		t.Fatalf("recent = %v", s.Recent)
	}
}

func TestTrustPromptKeepsLastEvent(t *testing.T) {
	s := Apply(Session{}, Event{Kind: TrustPrompt, At: at(3)}, DefaultConfig)
	if !s.LastEventAt.IsZero() {
		t.Fatal("trust dialog is seen on screen, not an event from Claude")
	}
}

func TestNumberedOptions(t *testing.T) {
	cases := map[string]int{
		"Two ways:\n1. Patch it\n2. Rewrite it\n\nWhich?":  2,
		"**1. Fast**\n**2. Safe**\n3) Both":                3,
		"Done. Ran 3 tests.":                               0,
		"Steps:\n1. a\n2. b\n3. c\n\nThen:\n1. yes\n2. no": 2,
		"2. starts at two\n3. nope":                        0,
		"1.5 GB freed":                                     0,
		"1. only one":                                      1,
	}
	for text, want := range cases {
		if got := NumberedOptions(text); got != want {
			t.Errorf("%q: got %d, want %d", text, got, want)
		}
	}
}

func TestBackgroundWorkKeepsTheSessionBusy(t *testing.T) {
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	s := Session{ID: "x", State: Working, Since: at}
	agent := &Task{ID: "a1", What: "agent", Label: "Adversary", Since: at}
	s = Apply(s, Event{Kind: BackgroundStarted, At: at, Task: agent}, DefaultConfig)
	if s.State != Working || len(s.Background) != 1 {
		t.Fatalf("launch mid-turn: %v %d", s.State, len(s.Background))
	}
	s = Apply(s, Event{Kind: Stop, At: at, Text: "It runs in the background; I'll report back."}, DefaultConfig)
	if s.State != Background {
		t.Fatalf("turn ended with work running: %v", s.State)
	}
	s = Apply(s, Event{Kind: Ack, At: at}, DefaultConfig)
	s = Apply(s, Event{Kind: SessionStart, At: at, Source: "compact"}, DefaultConfig)
	s = Apply(s, Event{Kind: Tick, At: at.Add(3 * time.Hour)}, DefaultConfig)
	if s.State != Background || len(s.Background) != 1 {
		t.Fatalf("ack, compaction or a tick ended it: %v %d", s.State, len(s.Background))
	}
	s = Apply(s, Event{Kind: Stop, At: at, Text: "Want me to wait?"}, DefaultConfig)
	if s.State != Asking {
		t.Fatalf("a question still asks: %v", s.State)
	}
	s.State = Background
	s = Apply(s, Event{Kind: BackgroundDone, At: at, Task: &Task{ID: "a1"}}, DefaultConfig)
	if s.State != Done || len(s.Background) != 0 {
		t.Fatalf("finished: %v %d", s.State, len(s.Background))
	}
}

func TestBackgroundTaskFoundLaterOrForgotten(t *testing.T) {
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	s := Session{ID: "x", State: Idle, Since: at}
	s = Apply(s, Event{Kind: BackgroundStarted, At: at, Task: &Task{ID: "b1", What: "shell", Since: at}}, DefaultConfig)
	if s.State != Background {
		t.Fatalf("replayed launch on an idle session: %v", s.State)
	}
	s = Apply(s, Event{Kind: Tick, At: at.Add(BackgroundMaxAge + time.Minute)}, DefaultConfig)
	if s.State != Done || len(s.Background) != 0 {
		t.Fatalf("a day-old task is kept: %v %d", s.State, len(s.Background))
	}
	s = Session{ID: "x", State: Background, Background: []Task{{ID: "b1", Since: at}}}
	if s = Apply(s, Event{Kind: SessionStart, At: at, Source: "resume"}, DefaultConfig); len(s.Background) != 0 {
		t.Fatal("background work survived a new Claude process")
	}
}

func TestStopDropsTasksClaudeNoLongerLists(t *testing.T) {
	at := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	two := Session{ID: "x", State: Working, Since: at, Background: []Task{{ID: "b1", Since: at}, {ID: "b2", Since: at}}}
	for _, c := range []struct {
		name    string
		running []string
		state   State
		left    int
	}{
		{"not said", nil, Background, 2},
		{"nothing runs", []string{}, Done, 0},
		{"one runs, plus a monitor we don't track", []string{"b2", "mon"}, Background, 1},
		{"only a monitor", []string{"mon"}, Done, 0},
	} {
		s := Apply(two, Event{Kind: Stop, At: at, Text: "ok", Running: c.running}, DefaultConfig)
		if s.State != c.state || len(s.Background) != c.left {
			t.Errorf("%s: %v with %d tasks, want %v with %d", c.name, s.State, len(s.Background), c.state, c.left)
		}
	}
	if len(two.Background) != 2 || two.Background[0].ID != "b1" {
		t.Error("Apply changed the caller's tasks")
	}
}
