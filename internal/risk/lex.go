package risk

import "strings"

// word is one shell word after quote removal.
type word struct {
	s      string
	quoted bool // any part was quoted: never an operator or redirection
}

// seg is one simple command: the words between control operators.
type seg struct {
	words  []word
	pipeIn bool // its stdin is the previous segment's output
}

// split breaks a command line into simple commands. Commands inside $(…) and
// `…` become segments of their own. Heredoc bodies are skipped. ok is false
// when quotes or parentheses don't close.
func split(cmd string) ([]seg, bool) {
	l := &lexer{src: []rune(cmd)}
	segs, closed := l.run(false)
	if l.bad || closed {
		return nil, false
	}
	return segs, true
}

type lexer struct {
	src []rune
	i   int
	bad bool

	segs     []seg
	words    []word
	cur      strings.Builder
	inWord   bool
	quoted   bool
	pipeNext bool
	heredocs []heredoc
}

type heredoc struct {
	delim string
	tabs  bool // <<-
}

func (l *lexer) peek(n int) rune {
	if l.i+n < len(l.src) {
		return l.src[l.i+n]
	}
	return 0
}

func (l *lexer) endWord() {
	if l.inWord {
		l.words = append(l.words, word{l.cur.String(), l.quoted})
	}
	l.cur.Reset()
	l.inWord, l.quoted = false, false
}

func (l *lexer) endSeg(pipe bool) {
	l.endWord()
	if len(l.words) > 0 {
		l.segs = append(l.segs, seg{words: l.words, pipeIn: l.pipeNext})
	}
	l.words = nil
	l.pipeNext = pipe
}

func (l *lexer) emit(op string) {
	l.endWord()
	l.words = append(l.words, word{s: op})
}

// run lexes until the end, or, with sub, until the ')' closing a $( or (.
// closed reports that it stopped at such a ')'.
func (l *lexer) run(sub bool) (segs []seg, closed bool) {
	for l.i < len(l.src) && !l.bad {
		c := l.src[l.i]
		switch {
		case c == '\\':
			if n := l.peek(1); n == '\n' {
				l.i += 2 // line continuation
				continue
			} else if n != 0 {
				l.cur.WriteRune(n)
				l.inWord = true
				l.i += 2
				continue
			}
			l.i++
		case c == '\'':
			end := indexFrom(l.src, l.i+1, '\'')
			if end < 0 {
				l.bad = true
				return
			}
			l.cur.WriteString(string(l.src[l.i+1 : end]))
			l.inWord, l.quoted = true, true
			l.i = end + 1
		case c == '"':
			l.inWord, l.quoted = true, true
			l.i++
			l.dquote()
		case c == '$' && l.peek(1) == '(':
			l.i += 2
			if l.peek(0) == '(' { // $(( arithmetic ))
				l.i++
				l.skipArith()
			} else {
				l.subshell()
			}
			l.cur.WriteString("$(…)")
			l.inWord = true
		case c == '`':
			l.backtick()
			l.cur.WriteString("$(…)")
			l.inWord = true
		case c == '#' && !l.inWord:
			for l.i < len(l.src) && l.src[l.i] != '\n' {
				l.i++
			}
		case c == ' ' || c == '\t':
			l.endWord()
			l.i++
		case c == '\n':
			l.endSeg(false)
			l.i++
			l.skipHeredocs()
		case c == ';':
			l.endSeg(false)
			l.i++
		case c == '&':
			switch l.peek(1) {
			case '&':
				l.endSeg(false)
				l.i += 2
			case '>':
				l.emit("&>")
				l.i += 2
				if l.peek(0) == '>' {
					l.i++
				}
			default: // background
				l.endSeg(false)
				l.i++
			}
		case c == '|':
			if l.peek(1) == '|' {
				l.endSeg(false)
				l.i += 2
			} else {
				l.endSeg(true)
				l.i++
				if l.peek(0) == '&' {
					l.i++
				}
			}
		case c == '(':
			l.endSeg(false)
			l.i++
			l.nested()
		case c == ')':
			if sub {
				l.endSeg(false)
				l.i++
				return l.segs, true
			}
			l.bad = true
			return
		case c == '>':
			op := ">"
			if l.inWord && !l.quoted && isDigits(l.cur.String()) {
				op = l.cur.String() + ">"
				l.cur.Reset()
				l.inWord = false
			}
			l.endWord()
			l.i++
			if l.peek(0) == '>' {
				op += ">"
				l.i++
			}
			if l.peek(0) == '|' {
				l.i++
			}
			if l.peek(0) == '&' { // >&2, 2>&1: to a descriptor
				l.i++
				for l.i < len(l.src) && (l.src[l.i] >= '0' && l.src[l.i] <= '9' || l.src[l.i] == '-') {
					l.i++
				}
				continue
			}
			l.words = append(l.words, word{s: op})
		case c == '<':
			l.endWord()
			if l.peek(1) == '<' && l.peek(2) == '<' { // herestring
				l.i += 3
				l.words = append(l.words, word{s: "<<<"})
				continue
			}
			if l.peek(1) == '<' {
				l.i += 2
				l.readHeredocStart()
				continue
			}
			l.i++
			if l.peek(0) == '(' { // <(process substitution)
				l.i++
				l.subshell()
				continue
			}
			l.words = append(l.words, word{s: "<"})
		default:
			l.cur.WriteRune(c)
			l.inWord = true
			l.i++
		}
	}
	l.endSeg(false)
	return l.segs, false
}

// subshell lexes the commands of $( … ) or <( … ) and adds them as segments.
func (l *lexer) subshell() {
	inner := &lexer{src: l.src, i: l.i}
	segs, closed := inner.run(true)
	if inner.bad || !closed {
		l.bad = true
		return
	}
	l.i = inner.i
	l.segs = append(l.segs, segs...)
}

// nested handles ( … ) grouping: its commands are segments of this line.
func (l *lexer) nested() {
	l.subshell()
}

func (l *lexer) backtick() {
	end := l.i + 1
	for end < len(l.src) && l.src[end] != '`' {
		if l.src[end] == '\\' {
			end++
		}
		end++
	}
	if end >= len(l.src) {
		l.bad = true
		return
	}
	segs, ok := split(string(l.src[l.i+1 : end]))
	if !ok {
		l.bad = true
		return
	}
	l.segs = append(l.segs, segs...)
	l.i = end + 1
}

func (l *lexer) skipArith() {
	depth := 2
	for l.i < len(l.src) && depth > 0 {
		switch l.src[l.i] {
		case '(':
			depth++
		case ')':
			depth--
		}
		l.i++
	}
	if depth > 0 {
		l.bad = true
	}
}

// dquote reads a double-quoted string; l.i is just past the opening quote.
func (l *lexer) dquote() {
	for l.i < len(l.src) {
		c := l.src[l.i]
		switch {
		case c == '"':
			l.i++
			return
		case c == '\\' && l.i+1 < len(l.src):
			n := l.src[l.i+1]
			if n == '"' || n == '\\' || n == '$' || n == '`' {
				l.cur.WriteRune(n)
			} else if n != '\n' {
				l.cur.WriteRune(c)
				l.cur.WriteRune(n)
			}
			l.i += 2
		case c == '$' && l.peek(1) == '(':
			l.i += 2
			if l.peek(0) == '(' {
				l.i++
				l.skipArith()
			} else {
				l.subshell()
			}
			if l.bad {
				return
			}
			l.cur.WriteString("$(…)")
		case c == '`':
			l.backtick()
			if l.bad {
				return
			}
			l.cur.WriteString("$(…)")
		default:
			l.cur.WriteRune(c)
			l.i++
		}
	}
	l.bad = true // unterminated
}

// readHeredocStart reads the delimiter after << or <<-; the body starts at the next newline.
func (l *lexer) readHeredocStart() {
	h := heredoc{}
	if l.peek(0) == '-' {
		h.tabs = true
		l.i++
	}
	for l.peek(0) == ' ' || l.peek(0) == '\t' {
		l.i++
	}
	var d strings.Builder
	for l.i < len(l.src) {
		c := l.src[l.i]
		if c == '\'' || c == '"' {
			end := indexFrom(l.src, l.i+1, c)
			if end < 0 {
				l.bad = true
				return
			}
			d.WriteString(string(l.src[l.i+1 : end]))
			l.i = end + 1
			continue
		}
		if c == '\\' {
			l.i++
			continue
		}
		if c == ' ' || c == '\t' || c == '\n' || c == ';' || c == '|' || c == '&' || c == ')' || c == '<' || c == '>' {
			break
		}
		d.WriteRune(c)
		l.i++
	}
	if d.Len() == 0 {
		l.bad = true
		return
	}
	h.delim = d.String()
	l.heredocs = append(l.heredocs, h)
}

// skipHeredocs skips the bodies of heredocs started on the line just ended.
// A body with no closing delimiter runs to the end, as in bash.
func (l *lexer) skipHeredocs() {
	for _, h := range l.heredocs {
		for l.i < len(l.src) {
			end := indexFrom(l.src, l.i, '\n')
			if end < 0 {
				end = len(l.src)
			}
			line := string(l.src[l.i:end])
			l.i = min(end+1, len(l.src))
			if h.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == h.delim {
				break
			}
		}
	}
	l.heredocs = nil
}

func indexFrom(r []rune, from int, c rune) int {
	for i := from; i < len(r); i++ {
		if r[i] == c {
			return i
		}
	}
	return -1
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
