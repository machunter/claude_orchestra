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
