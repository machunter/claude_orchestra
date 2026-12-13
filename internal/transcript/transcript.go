// Package transcript follows a Claude Code session transcript (JSONL).
//
// For now it only detects interrupts, which fire no hook (spike F4). The
// transcript format is not a stable API, so unknown records are ignored.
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

// Event is something noticed in the transcript.
type Event int

const (
	Interrupted Event = iota
)

const interruptPrefix = "[Request interrupted by user"

// Follow polls path from its current end and calls fn for each event, until
// ctx is cancelled. A file that doesn't exist yet is read from the start once
// it appears.
func Follow(ctx context.Context, path string, poll time.Duration, fn func(Event)) {
	var off int64
	if fi, err := os.Stat(path); err == nil {
		off = fi.Size()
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
			if ev, ok := Parse(line); ok {
				fn(ev)
			}
		}
	}
}

// Parse classifies one transcript line.
func Parse(line []byte) (Event, bool) {
	var rec struct {
		Type    string `json:"type"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "user" {
		return 0, false
	}
	var text string
	if json.Unmarshal(rec.Message.Content, &text) != nil {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(rec.Message.Content, &blocks) != nil {
			return 0, false
		}
		for _, b := range blocks {
			if b.Type == "text" && strings.HasPrefix(b.Text, interruptPrefix) {
				return Interrupted, true
			}
		}
		return 0, false
	}
	if strings.HasPrefix(text, interruptPrefix) {
		return Interrupted, true
	}
	return 0, false
}
