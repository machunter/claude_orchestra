// Package transcript follows a Claude Code session transcript (JSONL).
//
// It detects interrupts, which fire no hook (spike F4), and background shells
// and agents starting and finishing. The transcript format is not a stable
// API, so unknown records are ignored.
package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"time"
)

// Kind is the type of an Event.
type Kind int

const (
	Interrupted       Kind = iota // "[Request interrupted by user…]"
	BackgroundStarted             // a background shell or agent was launched
	BackgroundDone                // a background task reported in (completed, failed or killed), or Claude stopped it
)

// Event is something noticed in the transcript.
type Event struct {
	Kind  Kind
	Task  string    // background task id: the shell's task id or the agent's id
	What  string    // background: "shell" or "agent"
	Label string    // background: the agent's or the command's description
	Call  string    // background started: the tool call (tool_use id) that launched it
	At    time.Time // the record's timestamp, if it has one
}

const interruptPrefix = "[Request interrupted by user"

// stoppedPrefix starts the result of Claude's TaskStop tool. A task it stops
// sends no task notification, so this result is the only word of its end.
const stoppedPrefix = "Successfully stopped task"

// Follow calls fn for each event in path until ctx is cancelled. What the
// file already holds is replayed for background tasks only, so work launched
// before orchestra started still counts; old interrupts are not replayed.
// Then it polls from the end. A file that doesn't exist yet is read from the
// start once it appears.
func Follow(ctx context.Context, path string, poll time.Duration, fn func(Event)) {
	var off int64
	labels := map[string]string{} // background tool call → its description, from Claude's tool_use
	handle := func(line []byte, replay bool) {
		for id, l := range BackgroundCalls(line) {
			labels[id] = l
		}
		ev, ok := Parse(line)
		if !ok || replay && ev.Kind == Interrupted {
			return
		}
		if ev.Kind == BackgroundStarted && ev.Label == "" {
			ev.Label = labels[ev.Call]
		}
		delete(labels, ev.Call)
		fn(ev)
	}
	if data, err := os.ReadFile(path); err == nil {
		end := bytes.LastIndexByte(data, '\n') + 1
		off = int64(end)
		for _, line := range bytes.Split(data[:end], []byte("\n")) {
			handle(line, true)
		}
	}
	var partial []byte
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		fi, err := os.Stat(path)
		if err != nil {
			continue
		}
		if fi.Size() < off { // truncated or replaced
			off, partial = 0, nil
		}
		if fi.Size() == off {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		_, _ = f.Seek(off, io.SeekStart)
		chunk, err := io.ReadAll(io.LimitReader(f, fi.Size()-off))
		f.Close()
		if err != nil {
			continue
		}
		off += int64(len(chunk))
		partial = append(partial, chunk...)
		for {
			i := bytes.IndexByte(partial, '\n')
			if i < 0 {
				break
			}
			line := partial[:i]
			partial = partial[i+1:]
			handle(line, false)
		}
	}
}

// Parse classifies one transcript line.
func Parse(line []byte) (Event, bool) {
	// Most lines are none of these; skip them before decoding.
	if !bytes.Contains(line, []byte(interruptPrefix)) && !bytes.Contains(line, []byte("toolUseResult")) &&
		!bytes.Contains(line, []byte("<task-notification>")) {
		return Event{}, false
	}
	var rec struct {
		Type      string          `json:"type"`
		Timestamp time.Time       `json:"timestamp"`
		Result    json.RawMessage `json:"toolUseResult"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		// A notification that arrives while Claude is mid-turn is queued, and
		// recorded only as this attachment, never as a user record.
		Attachment struct {
			Type   string          `json:"type"`
			Prompt json.RawMessage `json:"prompt"`
		} `json:"attachment"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return Event{}, false
	}
	switch {
	case rec.Type == "user":
	case rec.Type == "attachment" && rec.Attachment.Type == "queued_command":
		return notification(rec.Attachment.Prompt, rec.Timestamp)
	default:
		return Event{}, false
	}
	call := ""
	var blocks []struct {
		Type      string `json:"type"`
		ToolUseID string `json:"tool_use_id"`
	}
	if json.Unmarshal(rec.Message.Content, &blocks) == nil {
		for _, b := range blocks {
			if b.Type == "tool_result" {
				call = b.ToolUseID
			}
		}
	}
	if len(rec.Result) > 0 && rec.Result[0] == '{' {
		var r struct {
			BackgroundTaskID string `json:"backgroundTaskId"`
			IsAsync          bool   `json:"isAsync"`
			Status           string `json:"status"`
			AgentID          string `json:"agentId"`
			Description      string `json:"description"`
			StoppedID        string `json:"task_id"`
			StoppedType      string `json:"task_type"`
			Message          string `json:"message"`
		}
		if json.Unmarshal(rec.Result, &r) == nil {
			switch {
			case r.StoppedID != "" && r.StoppedType != "" && strings.HasPrefix(r.Message, stoppedPrefix):
				return Event{Kind: BackgroundDone, Task: r.StoppedID, At: rec.Timestamp}, true
			case r.BackgroundTaskID != "":
				return Event{Kind: BackgroundStarted, Task: r.BackgroundTaskID, What: "shell", Call: call, At: rec.Timestamp}, true
			case r.AgentID != "" && (r.IsAsync || r.Status == "async_launched"):
				return Event{Kind: BackgroundStarted, Task: r.AgentID, What: "agent", Label: r.Description, Call: call, At: rec.Timestamp}, true
			}
		}
	}
	for _, text := range texts(rec.Message.Content) {
		if strings.HasPrefix(text, interruptPrefix) {
			return Event{Kind: Interrupted, At: rec.Timestamp}, true
		}
	}
	return notification(rec.Message.Content, rec.Timestamp)
}

// notification reads a background task's end from a task notification.
func notification(content json.RawMessage, at time.Time) (Event, bool) {
	for _, text := range texts(content) {
		if !strings.HasPrefix(text, "<task-notification>") {
			continue
		}
		// An agent can report that it is waiting on its own background work
		// before it finishes; that is not the end of it.
		if strings.Contains(tag(text, "summary"), " is waiting on ") {
			return Event{}, false
		}
		if id := tag(text, "task-id"); id != "" {
			return Event{Kind: BackgroundDone, Task: id, At: at}, true
		}
	}
	return Event{}, false
}

// BackgroundCalls finds Claude's tool calls that run in the background and
// returns a label for each (tool_use id → its description, else its command).
func BackgroundCalls(line []byte) map[string]string {
	if !bytes.Contains(line, []byte(`"run_in_background"`)) {
		return nil
	}
	var rec struct {
		Type    string `json:"type"`
		Message struct {
			Content []struct {
				Type  string `json:"type"`
				ID    string `json:"id"`
				Input struct {
					Background  any    `json:"run_in_background"`
					Description string `json:"description"`
					Command     string `json:"command"`
				} `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "assistant" {
		return nil
	}
	out := map[string]string{}
	for _, b := range rec.Message.Content {
		if b.Type != "tool_use" || (b.Input.Background != true && b.Input.Background != "true") {
			continue
		}
		label := b.Input.Description
		if label == "" {
			label = strings.TrimSpace(strings.SplitN(b.Input.Command, "\n", 2)[0])
		}
		if r := []rune(label); len(r) > 80 {
			label = string(r[:79]) + "…"
		}
		out[b.ID] = label
	}
	return out
}

// texts is a message's text: a plain string, or its text blocks.
func texts(content json.RawMessage) []string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return []string{text}
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return nil
	}
	var out []string
	for _, b := range blocks {
		if b.Type == "text" {
			out = append(out, b.Text)
		}
	}
	return out
}

// tag returns the text inside <name>…</name>.
func tag(s, name string) string {
	i := strings.Index(s, "<"+name+">")
	if i < 0 {
		return ""
	}
	s = s[i+len(name)+2:]
	if j := strings.Index(s, "</"+name+">"); j >= 0 {
		return strings.TrimSpace(s[:j])
	}
	return ""
}
