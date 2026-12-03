package parsers

// A small tokenizer for JS/TS and Python used by the environment scanner. Comments never produce
// tokens and string contents are carried as a single string token, so text such as
// "process.env.X" inside a comment or a string literal can never be read as a variable access.
// Template literal and f-string expressions are tokenized as code.

type envTok struct {
	k    byte // 'i' identifier, 's' string, 'n' number, 'p' punctuation
	v    string
	line int
	col  int
	bol  bool // first token on its line
}

type envLexer struct {
	src  []byte
	i    int
	line int
	col0 int // index of the first byte of the current line
	toks []envTok
	last int // line of the last emitted token
	py   bool
}

const maxEnvTokens = 600000

func tokenizeEnv(src []byte, python bool) []envTok {
	lx := &envLexer{src: src, line: 1, py: python}
	lx.run(0)
	return lx.toks
}

func (lx *envLexer) emit(k byte, v string, start int) {
	if len(lx.toks) >= maxEnvTokens {
		return
	}
	bol := len(lx.toks) == 0 || lx.last != lx.line
	lx.toks = append(lx.toks, envTok{k: k, v: v, line: lx.line, col: start - lx.col0, bol: bol})
	lx.last = lx.line
}

func isIdentStart(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}
func isIdentPart(c byte) bool { return isIdentStart(c) || (c >= '0' && c <= '9') }

// run tokenizes until the end of input or, when depth > 0, until the unmatched closing brace.
func (lx *envLexer) run(depth int) {
	braces := 0
	for lx.i < len(lx.src) {
		c := lx.src[lx.i]
		switch {
		case c == '\n':
			lx.i++
			lx.line++
			lx.col0 = lx.i
		case c == ' ' || c == '\t' || c == '\r':
			lx.i++
		case lx.py && c == '#':
			lx.skipLine()
		case !lx.py && c == '/' && lx.peek(1) == '/':
			lx.skipLine()
		case !lx.py && c == '/' && lx.peek(1) == '*':
			lx.skipBlockComment()
		case c == '"' || c == '\'' || (!lx.py && c == '`'):
			lx.readString(c, "")
		case lx.py && lx.pyStringPrefix():
			// handled inside pyStringPrefix
		case isIdentStart(c):
			st := lx.i
			for lx.i < len(lx.src) && isIdentPart(lx.src[lx.i]) {
				lx.i++
			}
			lx.emit('i', string(lx.src[st:lx.i]), st)
		case c >= '0' && c <= '9':
			st := lx.i
			for lx.i < len(lx.src) && (isIdentPart(lx.src[lx.i]) || lx.src[lx.i] == '.') {
				lx.i++
			}
			lx.emit('n', string(lx.src[st:lx.i]), st)
		case !lx.py && c == '/' && lx.regexAllowed():
			lx.skipRegex()
		default:
			if depth > 0 {
				if c == '{' {
					braces++
				} else if c == '}' {
					if braces == 0 {
						lx.i++
						return
					}
					braces--
				}
			}
			st := lx.i
			lx.i += lx.punctLen()
			lx.emit('p', string(lx.src[st:lx.i]), st)
		}
	}
}

func (lx *envLexer) peek(n int) byte {
	if lx.i+n < len(lx.src) {
		return lx.src[lx.i+n]
	}
	return 0
}

func (lx *envLexer) skipLine() {
	for lx.i < len(lx.src) && lx.src[lx.i] != '\n' {
		lx.i++
	}
}

func (lx *envLexer) skipBlockComment() {
	lx.i += 2
	for lx.i < len(lx.src) {
		if lx.src[lx.i] == '*' && lx.peek(1) == '/' {
			lx.i += 2
			return
		}
		if lx.src[lx.i] == '\n' {
			lx.line++
			lx.col0 = lx.i + 1
		}
		lx.i++
	}
}

// punctLen returns the length of the punctuation token at the cursor.
func (lx *envLexer) punctLen() int {
	for _, op := range []string{"===", "!==", "...", "||", "??", "&&", "==", "!=", "=>", "?.", "<=", ">=", "++", "--", "+=", "-=", "||=", "??="} {
		if len(op) <= len(lx.src)-lx.i && string(lx.src[lx.i:lx.i+len(op)]) == op {
			if op == "||" && lx.peek(2) == '=' {
				return 3
			}
			if op == "??" && lx.peek(2) == '=' {
				return 3
			}
			return len(op)
		}
	}
	return 1
}

// regexAllowed reports whether a '/' at the cursor starts a regular expression literal.
func (lx *envLexer) regexAllowed() bool {
	if len(lx.toks) == 0 {
		return true
	}
	t := lx.toks[len(lx.toks)-1]
	if t.k == 'p' {
		switch t.v {
		case ")", "]", "}":
			return false
		}
		return true
	}
	if t.k == 'i' {
		switch t.v {
		case "return", "typeof", "case", "in", "of", "delete", "void", "throw", "new", "else":
			return true
		}
	}
	return false
}

func (lx *envLexer) skipRegex() {
	lx.i++
	inClass := false
	for lx.i < len(lx.src) {
		c := lx.src[lx.i]
		switch {
		case c == '\n':
			return
		case c == '\\':
			lx.i++
		case c == '[':
			inClass = true
		case c == ']':
			inClass = false
		case c == '/' && !inClass:
			lx.i++
			for lx.i < len(lx.src) && isIdentPart(lx.src[lx.i]) {
				lx.i++
			}
			return
		}
		lx.i++
	}
}

// pyStringPrefix handles r"..", b"..", f"..", rb"..", etc. It returns true when it consumed a string.
func (lx *envLexer) pyStringPrefix() bool {
	j := lx.i
	for j < len(lx.src) && j-lx.i < 3 {
		c := lx.src[j] | 0x20
		if c == 'r' || c == 'b' || c == 'u' || c == 'f' {
			j++
			continue
		}
		break
	}
	if j == lx.i || j >= len(lx.src) || (lx.src[j] != '"' && lx.src[j] != '\'') {
		return false
	}
	prefix := string(lx.src[lx.i:j])
	lx.i = j
	lx.readString(lx.src[j], prefix)
	return true
}

// readString consumes a string literal starting at the opening quote and emits one string token.
// Template literals (JS) and f-strings (Python) have their embedded expressions tokenized as code.
func (lx *envLexer) readString(q byte, prefix string) {
	startLine, startCol := lx.line, lx.i-lx.col0
	triple := false
	if lx.py && lx.peek(1) == q && lx.peek(2) == q {
		triple = true
		lx.i += 3
	} else {
		lx.i++
	}
	isF := false
	for _, p := range prefix {
		if p == 'f' || p == 'F' {
			isF = true
		}
	}
	raw := false
	for _, p := range prefix {
		if p == 'r' || p == 'R' {
			raw = true
		}
	}
	var val []byte
	var nested []envTok
	for lx.i < len(lx.src) {
		c := lx.src[lx.i]
		if c == '\\' && !raw && lx.i+1 < len(lx.src) {
			if lx.src[lx.i+1] == '\n' {
				lx.line++
				lx.col0 = lx.i + 2
			}
			val = append(val, c, lx.src[lx.i+1])
			lx.i += 2
			continue
		}
		if c == '\n' {
			if !triple && q != '`' {
				break // unterminated single-line string
			}
			lx.line++
			lx.col0 = lx.i + 1
		}
		if triple {
			if c == q && lx.peek(1) == q && lx.peek(2) == q {
				lx.i += 3
				break
			}
		} else if c == q {
			lx.i++
			break
		}
		if (q == '`' && c == '$' && lx.peek(1) == '{') || (isF && c == '{' && lx.peek(1) != '{') {
			if isF {
				lx.i++
			} else {
				lx.i += 2
			}
			sub := &envLexer{src: lx.src, i: lx.i, line: lx.line, col0: lx.col0, last: -1, py: lx.py}
			sub.run(1)
			nested = append(nested, sub.toks...)
			lx.i, lx.line, lx.col0 = sub.i, sub.line, sub.col0
			continue
		}
		if isF && c == '{' && lx.peek(1) == '{' {
			val = append(val, c)
			lx.i += 2
			continue
		}
		val = append(val, c)
		lx.i++
	}
	if len(lx.toks) < maxEnvTokens {
		bol := len(lx.toks) == 0 || lx.last != startLine
		lx.toks = append(lx.toks, envTok{k: 's', v: string(val), line: startLine, col: startCol, bol: bol})
		lx.last = lx.line
		lx.toks = append(lx.toks, nested...)
	}
}
