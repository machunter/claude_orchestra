package state

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"orchestra/internal/proto"
)

// Summarize turns a tool call into a one-line activity description.
func Summarize(tool string, input json.RawMessage) string {
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	str := func(k string) string {
		v, _ := in[k].(string)
		return v
	}
	var detail string
	switch tool {
	case "Bash":
		detail = firstLine(str("command"))
	case "Read", "Write", "Edit", "NotebookEdit":
		detail = filepath.Base(str("file_path"))
		if detail == "." {
			detail = ""
		}
	case "Grep", "Glob":
		detail = str("pattern")
	case "WebFetch":
		detail = str("url")
	case "WebSearch":
		detail = str("query")
	case "Task", "Agent":
		detail = str("description")
	case "AskUserQuestion":
		if qs := ParseQuestions(input); len(qs) > 0 {
			detail = qs[0].Question
		}
	}
	if detail == "" {
		return tool
	}
	return truncate(tool+": "+detail, 120)
}

// InputKey identifies one tool call by tool name and canonical input, so a
// PostToolUse can be matched to the PermissionRequest it answers.
func InputKey(tool string, input json.RawMessage) string {
	var v any
	if json.Unmarshal(input, &v) != nil {
		return tool
	}
	canon, err := json.Marshal(v) // map keys come out sorted
	if err != nil {
		return tool
	}
	return tool + "\x00" + string(canon)
}

// ParseQuestions extracts AskUserQuestion questions and option labels.
func ParseQuestions(input json.RawMessage) []proto.Question {
	var in struct {
		Questions []struct {
			Header      string `json:"header"`
			Question    string `json:"question"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				Label string `json:"label"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(input, &in) != nil {
		return nil
	}
	out := make([]proto.Question, 0, len(in.Questions))
	for _, q := range in.Questions {
		pq := proto.Question{Header: q.Header, Question: q.Question, Multi: q.MultiSelect}
		for _, o := range q.Options {
			pq.Options = append(pq.Options, o.Label)
		}
		out = append(out, pq)
	}
	return out
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	return s
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// NumberedOptions counts the options in a numbered list ("1. …", "2) …") at
// the end of a message, so a digit can answer "which one?" (0 if none). The
// list must start at 1 and sit in the last 20 lines.
func NumberedOptions(text string) int {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	best, next := 0, 1
	for _, l := range lines {
		l = strings.TrimLeft(strings.TrimSpace(l), "*_")
		if len(l) >= 3 && l[0] >= '1' && l[0] <= '9' && (l[1] == '.' || l[1] == ')') && l[2] == ' ' {
			switch n := int(l[0] - '0'); n {
			case next:
				next++
			case 1:
				next = 2
			default:
				continue
			}
			best = next - 1
		}
	}
	return best
}
