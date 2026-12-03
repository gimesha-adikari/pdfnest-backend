package parsers

import (
	"strings"
)

// literalAt inspects the token at i as a default value. It returns the literal text, whether the
// token is a plain literal (string, number, true/false/True/False), and whether it is None/null/
// undefined (which means "no default").
func literalAt(toks []envTok, i int) (val string, isLit bool, isNone bool) {
	if i >= len(toks) {
		return "", false, false
	}
	t := toks[i]
	switch t.k {
	case 's':
		return t.v, true, false
	case 'n':
		return t.v, true, false
	case 'i':
		switch t.v {
		case "true", "false", "True", "False":
			return strings.ToLower(t.v), true, false
		case "None", "null", "undefined":
			return "", false, true
		}
	}
	return "", false, false
}

// endsExpr reports whether the literal at i is the whole expression (followed by ) , ; ] } or end of line).
func endsExpr(toks []envTok, i int) bool {
	if i+1 >= len(toks) {
		return true
	}
	n := toks[i+1]
	if n.bol {
		return true
	}
	return n.k == 'p' && (n.v == ")" || n.v == "," || n.v == ";" || n.v == "]" || n.v == "}")
}

func isP(toks []envTok, i int, v string) bool {
	return i >= 0 && i < len(toks) && toks[i].k == 'p' && toks[i].v == v
}
func isI(toks []envTok, i int, v string) bool {
	return i >= 0 && i < len(toks) && toks[i].k == 'i' && toks[i].v == v
}
func isS(toks []envTok, i int) bool { return i >= 0 && i < len(toks) && toks[i].k == 's' }

// scanJSEnv finds variable reads in JS/TS source.
func scanJSEnv(file string, src []byte) []envObs {
	toks := tokenizeEnv(src, false)
	var out []envObs
	add := func(name string, line int, status string, hasDef bool, def string, hasLit bool, public bool) {
		if !reEnvName.MatchString(name) {
			return
		}
		out = append(out, envObs{name: name, file: file, line: line, kind: envKindCode, status: status,
			hasDefault: hasDef, def: def, hasDef: hasLit, public: public})
	}
	for i := 0; i < len(toks); i++ {
		// destructuring: const { A, B = "x" } = process.env
		if toks[i].k == 'p' && toks[i].v == "=" && (jsEnvObjectAt(toks, i+1) > 0) {
			if j := i - 1; isP(toks, j, "}") {
				out = append(out, jsDestructure(file, toks, j)...)
			}
			continue
		}
		n := jsEnvObjectAt(toks, i)
		if n == 0 || (i > 0 && isP(toks, i-1, ".")) {
			continue
		}
		public := toks[i].v == "import"
		k := i + n // token after "process.env" / "import.meta.env"
		var name string
		end := k
		switch {
		case isP(toks, k, ".") && k+1 < len(toks) && toks[k+1].k == 'i':
			name, end = toks[k+1].v, k+2
		case isP(toks, k, "[") && isS(toks, k+1) && isP(toks, k+2, "]"):
			name, end = toks[k+1].v, k+3
		default:
			continue // dynamic key, bare process.env, or a method call
		}
		if isP(toks, end, "=") || isP(toks, end, "||=") || isP(toks, end, "??=") || isI(toks, i-1, "delete") {
			continue // a write, not a read
		}
		status, hasDef, def, hasLit := jsReadStatus(toks, i, end)
		add(name, toks[i].line, status, hasDef, def, hasLit, public)
	}
	return out
}

// jsEnvObjectAt returns the number of tokens of "process.env" or "import.meta.env" starting at i.
func jsEnvObjectAt(toks []envTok, i int) int {
	if isI(toks, i, "process") && isP(toks, i+1, ".") && isI(toks, i+2, "env") {
		return 3
	}
	if isI(toks, i, "import") && isP(toks, i+1, ".") && isI(toks, i+2, "meta") && isP(toks, i+3, ".") && isI(toks, i+4, "env") {
		return 5
	}
	return 0
}

// jsReadStatus classifies a single read from its immediate context.
func jsReadStatus(toks []envTok, start, end int) (status string, hasDef bool, def string, hasLit bool) {
	// X || "default", X ?? 1
	if isP(toks, end, "||") || isP(toks, end, "??") {
		if v, lit, none := literalAt(toks, end+1); lit && endsExpr(toks, end+1) {
			return envStatusOptional, true, v, true
		} else if none {
			return envStatusOptional, false, "", false
		}
		return envStatusOptional, true, "", false
	}
	if isP(toks, end, "!") {
		return envStatusRequired, false, "", false // non-null assertion
	}
	// comparison used as a flag
	if end < len(toks) && toks[end].k == 'p' {
		switch toks[end].v {
		case "===", "!==", "==", "!=", "?", "&&":
			return envStatusOptional, false, "", false
		}
	}
	if isI(toks, start-1, "typeof") {
		return envStatusOptional, false, "", false
	}
	if isP(toks, start-1, "(") && isP(toks, end, ")") {
		if isI(toks, start-2, "if") || isI(toks, start-2, "Boolean") || isI(toks, start-2, "while") {
			return envStatusOptional, false, "", false
		}
	}
	// returned straight to the caller (`() => process.env.X`): the caller decides
	if (isP(toks, start-1, "=>") || isI(toks, start-1, "return")) && (end >= len(toks) || toks[end].bol || isP(toks, end, ";") || isP(toks, end, ",") || isP(toks, end, ")") || isP(toks, end, "}")) {
		return envStatusUnknown, false, "", false
	}
	// passed straight to another function: that function decides, so it cannot be told here
	if (isP(toks, start-1, "(") || isP(toks, start-1, ",") || isP(toks, start-1, "??") || isP(toks, start-1, "||")) &&
		(isP(toks, end, ")") || isP(toks, end, ",")) {
		return envStatusUnknown, false, "", false
	}
	if isP(toks, start-1, "!") {
		// !process.env.X followed by throw/exit/return on the next few tokens
		for j := end; j < len(toks) && j < end+14; j++ {
			if toks[j].k == 'i' && (toks[j].v == "throw" || toks[j].v == "exit") {
				return envStatusRequired, false, "", false
			}
		}
		return envStatusUnknown, false, "", false
	}
	return envStatusUnknown, false, "", false // bare read: no default, no guard, no strict evidence
}

// jsDestructure parses the entries of "{ A, B: alias, C = 'x' }" ending at the closing brace index.
func jsDestructure(file string, toks []envTok, closeIdx int) []envObs {
	open := -1
	depth := 0
	for j := closeIdx; j >= 0 && j > closeIdx-400; j-- {
		if isP(toks, j, "}") {
			depth++
		} else if isP(toks, j, "{") {
			depth--
			if depth == 0 {
				open = j
				break
			}
		}
	}
	if open < 0 || !(isI(toks, open-1, "const") || isI(toks, open-1, "let") || isI(toks, open-1, "var")) {
		return nil
	}
	var out []envObs
	j := open + 1
	for j < closeIdx {
		if toks[j].k != 'i' {
			// skip to the next top-level comma
			d := 0
			for j < closeIdx && !(d == 0 && isP(toks, j, ",")) {
				if isP(toks, j, "{") || isP(toks, j, "[") || isP(toks, j, "(") {
					d++
				} else if isP(toks, j, "}") || isP(toks, j, "]") || isP(toks, j, ")") {
					d--
				}
				j++
			}
			j++
			continue
		}
		name := toks[j].v
		line := toks[j].line
		j++
		if isP(toks, j, ":") { // rename: A: alias
			j += 2
		}
		status, hasDef, def, hasLit := envStatusUnknown, false, "", false
		if isP(toks, j, "=") {
			v, lit, _ := literalAt(toks, j+1)
			status, hasDef, def, hasLit = envStatusOptional, true, v, lit && endsDestructureEntry(toks, j+1, closeIdx)
		}
		if reEnvName.MatchString(name) {
			out = append(out, envObs{name: name, file: file, line: line, kind: envKindCode, status: status,
				hasDefault: hasDef, def: def, hasDef: hasLit})
		}
		d := 0
		for j < closeIdx && !(d == 0 && isP(toks, j, ",")) {
			if isP(toks, j, "{") || isP(toks, j, "[") || isP(toks, j, "(") {
				d++
			} else if isP(toks, j, "}") || isP(toks, j, "]") || isP(toks, j, ")") {
				d--
			}
			j++
		}
		j++
	}
	return out
}

func endsDestructureEntry(toks []envTok, i, closeIdx int) bool {
	return i+1 >= closeIdx || isP(toks, i+1, ",")
}

// ---- Python ----

type pyScan struct {
	file string
	toks []envTok
	out  []envObs
	// imports
	fromOS, decouple, environLib bool
	envObjs                      map[string]bool
}

func (s *pyScan) add(name string, line int, status string, hasDef bool, def string, hasLit bool) {
	if !reEnvName.MatchString(name) {
		return
	}
	s.out = append(s.out, envObs{name: name, file: s.file, line: line, kind: envKindCode, status: status,
		hasDefault: hasDef, def: def, hasDef: hasLit})
}

// scanPythonEnv finds variable reads in Python source: os.environ, os.getenv, pydantic settings
// classes, python-decouple and django-environ call shapes.
func scanPythonEnv(file string, src []byte) []envObs {
	s := &pyScan{file: file, toks: tokenizeEnv(src, true), envObjs: map[string]bool{}}
	toks := s.toks
	for i := range toks {
		if isI(toks, i, "from") && isI(toks, i+1, "os") && isI(toks, i+2, "import") {
			for j := i + 3; j < len(toks) && !toks[j].bol; j++ {
				if toks[j].k == 'i' && (toks[j].v == "environ" || toks[j].v == "getenv") {
					s.fromOS = true
				}
			}
		}
		if isI(toks, i, "from") && isI(toks, i+1, "decouple") && isI(toks, i+2, "import") {
			s.decouple = true
		}
		if (isI(toks, i, "import") && isI(toks, i+1, "environ")) || (isI(toks, i, "from") && isI(toks, i+1, "environ") && isI(toks, i+2, "import")) {
			s.environLib = true
		}
		// env = environ.Env(...)
		if toks[i].k == 'i' && isP(toks, i+1, "=") && isI(toks, i+2, "environ") && isP(toks, i+3, ".") && isI(toks, i+4, "Env") {
			s.envObjs[toks[i].v] = true
		}
	}
	for i := 0; i < len(toks); i++ {
		s.scanAt(i)
	}
	s.scanSettingsClasses()
	return s.out
}

// osEnvironAt returns the index after "os.environ" (or bare "environ" when imported from os), or -1.
func (s *pyScan) osEnvironAt(i int) int {
	toks := s.toks
	if isI(toks, i, "os") && isP(toks, i+1, ".") && isI(toks, i+2, "environ") {
		return i + 3
	}
	if s.fromOS && isI(toks, i, "environ") && !isP(toks, i-1, ".") {
		return i + 1
	}
	return -1
}

func (s *pyScan) scanAt(i int) {
	toks := s.toks
	if toks[i].k != 'i' {
		// "X" in os.environ
		if toks[i].k == 's' && isI(toks, i+1, "in") && s.osEnvironAt(i+2) >= 0 {
			s.add(toks[i].v, toks[i].line, envStatusOptional, false, "", false)
		}
		return
	}
	if i > 0 && isP(toks, i-1, ".") && !(isI(toks, i, "os") || isI(toks, i, "environ")) {
		return
	}
	// os.environ[...] / os.environ.get(...) / os.environ.setdefault(...)
	if k := s.osEnvironAt(i); k >= 0 {
		if isP(toks, k, "[") && isS(toks, k+1) && isP(toks, k+2, "]") {
			if isP(toks, k+3, "=") || isI(toks, i-1, "del") {
				return // assignment or deletion, not a read
			}
			s.add(toks[k+1].v, toks[i].line, envStatusRequired, false, "", false)
			return
		}
		if isP(toks, k, ".") && isI(toks, k+1, "get") && isP(toks, k+2, "(") && isS(toks, k+3) {
			s.readWithDefault(toks[k+3].v, toks[i].line, k+4, i)
			return
		}
		if isP(toks, k, ".") && isI(toks, k+1, "setdefault") && isP(toks, k+2, "(") && isS(toks, k+3) && isP(toks, k+4, ",") {
			v, lit, _ := literalAt(toks, k+5)
			s.add(toks[k+3].v, toks[i].line, envStatusOptional, true, v, lit)
			return
		}
		return
	}
	// os.getenv("X") or getenv("X")
	if isI(toks, i, "os") && isP(toks, i+1, ".") && isI(toks, i+2, "getenv") && isP(toks, i+3, "(") && isS(toks, i+4) {
		s.readWithDefault(toks[i+4].v, toks[i].line, i+5, i)
		return
	}
	if s.fromOS && isI(toks, i, "getenv") && !isP(toks, i-1, ".") && isP(toks, i+1, "(") && isS(toks, i+2) {
		s.readWithDefault(toks[i+2].v, toks[i].line, i+3, i)
		return
	}
	// python-decouple: config("X", default=...)
	if s.decouple && isI(toks, i, "config") && !isP(toks, i-1, ".") && isP(toks, i+1, "(") && isS(toks, i+2) {
		s.callWithKeyword(toks[i+2].v, toks[i].line, i+3, envStatusRequired)
		return
	}
	// django-environ: env("X"), env.str("X", default=...)
	if s.environLib && s.envObjs[toks[i].v] && !isP(toks, i-1, ".") {
		if isP(toks, i+1, "(") && isS(toks, i+2) {
			s.callWithKeyword(toks[i+2].v, toks[i].line, i+3, envStatusRequired)
		} else if isP(toks, i+1, ".") && toks[i+2].k == 'i' && isP(toks, i+3, "(") && isS(toks, i+4) {
			s.callWithKeyword(toks[i+4].v, toks[i].line, i+5, envStatusRequired)
		}
	}
}

// argSpan returns the index of the closing parenthesis for an argument list starting at i (after the key).
func argEnd(toks []envTok, i int) int {
	d := 0
	for j := i; j < len(toks); j++ {
		if toks[j].k == 'p' {
			switch toks[j].v {
			case "(", "[", "{":
				d++
			case ")", "]", "}":
				if d == 0 {
					return j
				}
				d--
			}
		}
	}
	return len(toks)
}

// readWithDefault handles os.environ.get / os.getenv: i is the index right after the key string.
func (s *pyScan) readWithDefault(name string, line, i, callStart int) {
	toks := s.toks
	if isP(toks, i, ",") {
		if _, lit, none := literalAt(toks, i+1); none {
			// explicit None default means no default
		} else if lit {
			v, _, _ := literalAt(toks, i+1)
			s.add(name, line, envStatusOptional, true, v, endsExpr(toks, i+1) || isP(toks, i+2, ")"))
			return
		} else {
			s.add(name, line, envStatusOptional, true, "", false)
			return
		}
	}
	// X or "default" right after the call
	if e := argEnd(toks, i); isI(toks, e+1, "or") {
		if v, lit, _ := literalAt(toks, e+2); lit {
			s.add(name, line, envStatusOptional, true, v, true)
		} else {
			s.add(name, line, envStatusOptional, true, "", false)
		}
		return
	}
	s.add(name, line, s.pyGuard(callStart, argEnd(toks, i)), false, "", false)
}

// pyGuard looks at "var = os.environ.get('X')" followed by an existence check.
func (s *pyScan) pyGuard(callStart, closeIdx int) string {
	toks := s.toks
	v := ""
	if callStart >= 2 && isP(toks, callStart-1, "=") && toks[callStart-2].k == 'i' && toks[callStart-2].bol {
		v = toks[callStart-2].v
	}
	if v == "" {
		return envStatusUnknown
	}
	for j := closeIdx + 1; j < len(toks) && j < closeIdx+40; j++ {
		if !(isI(toks, j, "if") && toks[j].bol) {
			continue
		}
		k := j + 1
		hasNot := false
		if isI(toks, k, "not") {
			hasNot = true
			k++
		}
		if !isI(toks, k, v) {
			continue
		}
		presence := !hasNot
		if isI(toks, k+1, "is") {
			presence = isI(toks, k+2, "not") // "v is not None" is a presence check, "v is None" an absence check
		}
		if !presence {
			for m := k; m < len(toks) && m < k+14; m++ {
				if toks[m].k == 'i' && (toks[m].v == "raise" || toks[m].v == "exit" || toks[m].v == "SystemExit") {
					return envStatusRequired
				}
			}
			return envStatusUnknown
		}
		return envStatusOptional
	}
	return envStatusUnknown
}

// callWithKeyword reads decouple/environ style calls: i is the index right after the key string.
func (s *pyScan) callWithKeyword(name string, line, i int, noDefault string) {
	toks := s.toks
	end := argEnd(toks, i)
	for j := i; j < end; j++ {
		if isI(toks, j, "default") && isP(toks, j+1, "=") {
			v, lit, none := literalAt(toks, j+2)
			if none {
				s.add(name, line, envStatusOptional, false, "", false)
				return
			}
			s.add(name, line, envStatusOptional, true, v, lit && (isP(toks, j+3, ",") || j+3 >= end))
			return
		}
	}
	s.add(name, line, noDefault, false, "", false)
}

// scanSettingsClasses finds fields of classes deriving from BaseSettings.
func (s *pyScan) scanSettingsClasses() {
	toks := s.toks
	for i := 0; i < len(toks); i++ {
		if !(isI(toks, i, "class") && toks[i].bol && i+1 < len(toks) && toks[i+1].k == 'i') {
			continue
		}
		classCol := toks[i].col
		j := i + 2
		isSettings := false
		if isP(toks, j, "(") {
			end := argEnd(toks, j+1)
			for m := j + 1; m < end; m++ {
				if toks[m].k == 'i' && toks[m].v == "BaseSettings" {
					isSettings = true
				}
			}
			j = end + 1
		}
		if !isSettings || !isP(toks, j, ":") {
			continue
		}
		// class body: tokens after ':' whose first token sits deeper than the class keyword
		bodyStart := j + 1
		if bodyStart >= len(toks) {
			continue
		}
		bodyCol := toks[bodyStart].col
		bodyEnd := bodyStart
		for bodyEnd < len(toks) && !(toks[bodyEnd].bol && toks[bodyEnd].col <= classCol) {
			bodyEnd++
		}
		prefix, caseSensitive := "", false
		for m := bodyStart; m < bodyEnd; m++ {
			if isI(toks, m, "env_prefix") && isP(toks, m+1, "=") && isS(toks, m+2) {
				prefix = toks[m+2].v
			}
			if isI(toks, m, "case_sensitive") && isP(toks, m+1, "=") && isI(toks, m+2, "True") {
				caseSensitive = true
			}
		}
		for m := bodyStart; m < bodyEnd; m++ {
			if !(toks[m].bol && toks[m].col == bodyCol && toks[m].k == 'i' && isP(toks, m+1, ":")) {
				continue
			}
			field := toks[m].v
			if strings.HasPrefix(field, "_") || field == "model_config" || field == "Config" {
				continue
			}
			// statement extent
			stEnd := m + 1
			depth := 0
			for stEnd < bodyEnd {
				t := toks[stEnd]
				if t.k == 'p' && (t.v == "(" || t.v == "[" || t.v == "{") {
					depth++
				} else if t.k == 'p' && (t.v == ")" || t.v == "]" || t.v == "}") {
					depth--
				}
				if stEnd > m+1 && t.bol && depth <= 0 && t.col <= bodyCol {
					break
				}
				stEnd++
			}
			eq := -1
			d := 0
			classVar := false
			for q := m + 2; q < stEnd; q++ {
				t := toks[q]
				if t.k == 'i' && t.v == "ClassVar" {
					classVar = true
				}
				if t.k == 'p' && (t.v == "(" || t.v == "[" || t.v == "{") {
					d++
				} else if t.k == 'p' && (t.v == ")" || t.v == "]" || t.v == "}") {
					d--
				} else if d == 0 && t.k == 'p' && t.v == "=" {
					eq = q
					break
				}
			}
			if classVar {
				continue
			}
			name := field
			if !caseSensitive {
				name = strings.ToUpper(field)
			}
			name = prefix + name
			if !caseSensitive {
				name = strings.ToUpper(name)
			}
			status, hasDef, def, hasLit := envStatusRequired, false, "", false
			if eq >= 0 {
				status, hasDef, def, hasLit = s.settingsDefault(eq+1, stEnd, &name)
			}
			s.add(name, toks[m].line, status, hasDef, def, hasLit)
		}
	}
}

// settingsDefault interprets the right-hand side of a settings field; alias may replace the env name.
func (s *pyScan) settingsDefault(i, end int, name *string) (string, bool, string, bool) {
	toks := s.toks
	if isI(toks, i, "Field") && isP(toks, i+1, "(") {
		close := argEnd(toks, i+2)
		status, hasDef, def, hasLit := envStatusRequired, false, "", false
		first := true
		for j := i + 2; j < close; j++ {
			t := toks[j]
			if first && !(t.k == 'i' && isP(toks, j+1, "=")) {
				first = false
				if isP(toks, j, "...") { // Field(...)
					continue
				}
				if t.k == 'i' && t.v == "Ellipsis" {
					continue
				}
				v, lit, none := literalAt(toks, j)
				if !none {
					status, hasDef, def, hasLit = envStatusOptional, true, v, lit && (isP(toks, j+1, ",") || j+1 >= close)
				}
			}
			if t.k == 'i' && isP(toks, j+1, "=") {
				switch t.v {
				case "default":
					v, lit, none := literalAt(toks, j+2)
					if !none {
						status, hasDef, def, hasLit = envStatusOptional, true, v, lit && (isP(toks, j+3, ",") || j+3 >= close)
					}
				case "default_factory":
					status, hasDef, def, hasLit = envStatusOptional, true, "", false
				case "alias", "validation_alias":
					if isS(toks, j+2) {
						*name = toks[j+2].v
					}
				}
			}
		}
		return status, hasDef, def, hasLit
	}
	v, lit, none := literalAt(toks, i)
	if none {
		return envStatusOptional, false, "", false
	}
	return envStatusOptional, true, v, lit && endsExpr(toks, i)
}
