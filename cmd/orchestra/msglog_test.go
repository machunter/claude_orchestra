package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"orchestra/internal/proto"
)

func step(event, id, from, to, text string) string {
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.Local)
	b, _ := json.Marshal(logStep{at, event, proto.Message{ID: id, From: from, ToName: to, Kind: "question", Text: text, At: at}})
	return string(b) + "\n"
}

func shown(log, session string, n int, short bool) string {
	var out bytes.Buffer
	showLog(&out, &msgLog{r: bufio.NewReader(strings.NewReader(log))}, session, n, short)
	return out.String()
}

func TestLogShowsEachMessageOnce(t *testing.T) {
	log := step("held", "m1", "api", "lib", "Is v2 out?\nI need it.") + step("sent by user", "m1", "api", "lib", "Is v2 out?\nI need it.") +
		`{"at":"2026-12-29T12:00:00Z","event":"messaging: free","message":{"id":""}}` + "\nnot json\n" +
		step("sent freely", "m2", "docs", "api", "Done.") + step("read", "m1", "api", "lib", "Is v2 out?\nI need it.") + step("read", "m2", "docs", "api", "Done.")
	want := "2026-12-29 12:00  m1  api → lib  question  (read)\n    Is v2 out?\n    I need it.\n\n" +
		"2026-12-29 12:00  m2  docs → api  question  (read, sent freely)\n    Done.\n\n"
	if got := shown(log, "", 20, false); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := shown(log, "LIB", 20, true); strings.Count(got, "\n") != 1 || !strings.Contains(got, "Is v2 out? I need it.") {
		t.Fatalf("one session, short:\n%s", got)
	}
	if got := shown(log, "", 1, true); !strings.HasPrefix(got, "… 1 earlier") || strings.Contains(got, "m1") {
		t.Fatalf("last one:\n%s", got)
	}
	if got := shown(log, "nobody", 20, false); !strings.Contains(got, "api, docs, lib") {
		t.Fatalf("unknown session:\n%s", got)
	}
}

func TestLogLeavesAHalfWrittenLineForLater(t *testing.T) {
	line := step("held", "m1", "api", "lib", "hi")
	var file bytes.Buffer
	file.WriteString(line[:20])
	l := &msgLog{r: bufio.NewReader(&file)}
	if _, ok := l.next(); ok {
		t.Fatal("took half a line")
	}
	file.WriteString(line[20:])
	if s, ok := l.next(); !ok || s.Message.Text != "hi" {
		t.Fatalf("step = %+v, %v", s, ok)
	}
}
