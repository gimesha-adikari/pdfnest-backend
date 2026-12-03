package ast

import (
	"context"
	"regexp"
	"strings"
)

// parsePythonFile extracts import statements from a Python source file using a small, static,
// line-based scanner. It never executes code, never calls the Python worker, and makes no
// network or subprocess calls. Imports inside strings, docstrings and comments are ignored.
//
// Each import produces ImportItems whose ImportPath keeps relative-import dots:
//
//	import a.b as c        -> "a.b"
//	from x.y import a, b   -> "x.y", "x.y.a", "x.y.b"  (a name may be a submodule)
//	from . import y        -> ".", ".y"
//	from ..pkg import y    -> "..pkg", "..pkg.y"
func parsePythonFile(ctx context.Context, relPath string, content []byte, limits *ResourceLimits) (res *fileASTResult, err error) {
	res = &fileASTResult{}
	defer func() {
		if r := recover(); r != nil {
			res.Diagnostics = append(res.Diagnostics, DiagnosticItem{
				SourceFile: relPath, Code: "PANIC_RECOVERED", Message: "recovered from Python scanner panic", Severity: "warning",
			})
			err = nil
		}
	}()

	for _, stmt := range pythonLogicalStatements(string(content)) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		res.NodesProcessed++
		for _, path := range parsePythonImportStatement(stmt.text) {
			res.Imports = append(res.Imports, ImportItem{SourceFile: relPath, ImportPath: path, LineNumber: stmt.line})
		}
	}
	return res, nil
}

type pyStatement struct {
	text string
	line int
}

// stripPythonNoise returns the source with comments and the contents of string literals
// (including triple-quoted blocks) blanked out. Newlines are preserved so line numbers hold.
func stripPythonNoise(src string) string {
	var out strings.Builder
	out.Grow(len(src))
	n := len(src)
	for i := 0; i < n; {
		c := src[i]
		switch {
		case c == '#':
			for i < n && src[i] != '\n' {
				i++
			}
		case c == '"' || c == '\'':
			if i+2 < n && src[i+1] == c && src[i+2] == c { // triple quoted
				i += 3
				for i < n {
					if src[i] == '\\' {
						i += 2
						continue
					}
					if i+2 < n && src[i] == c && src[i+1] == c && src[i+2] == c {
						i += 3
						break
					}
					if src[i] == '\n' {
						out.WriteByte('\n')
					}
					i++
				}
				out.WriteString(`""`)
				continue
			}
			i++
			for i < n && src[i] != c && src[i] != '\n' {
				if src[i] == '\\' && i+1 < n && src[i+1] != '\n' {
					i++
				}
				i++
			}
			if i < n && src[i] == c {
				i++
			}
			out.WriteString(`""`)
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String()
}

// pythonLogicalStatements joins backslash- and bracket-continued lines and splits on ';'.
func pythonLogicalStatements(src string) []pyStatement {
	lines := strings.Split(stripPythonNoise(src), "\n")
	var stmts []pyStatement
	for i := 0; i < len(lines); i++ {
		start := i + 1
		cur := strings.TrimRight(lines[i], "\r")
		depth := strings.Count(cur, "(") + strings.Count(cur, "[") + strings.Count(cur, "{") -
			strings.Count(cur, ")") - strings.Count(cur, "]") - strings.Count(cur, "}")
		for (depth > 0 || strings.HasSuffix(cur, "\\")) && i+1 < len(lines) {
			if strings.HasSuffix(cur, "\\") {
				cur = strings.TrimSuffix(cur, "\\")
			}
			i++
			next := strings.TrimRight(lines[i], "\r")
			depth += strings.Count(next, "(") + strings.Count(next, "[") + strings.Count(next, "{") -
				strings.Count(next, ")") - strings.Count(next, "]") - strings.Count(next, "}")
			cur += " " + next
		}
		for _, part := range strings.Split(cur, ";") {
			if t := strings.TrimSpace(part); strings.HasPrefix(t, "import ") || strings.HasPrefix(t, "from ") {
				stmts = append(stmts, pyStatement{text: t, line: start})
			}
		}
	}
	return stmts
}

var (
	rePyImport = regexp.MustCompile(`^import\s+(.+)$`)
	rePyFrom   = regexp.MustCompile(`^from\s+(\.*)([A-Za-z_][\w.]*)?\s+import\s+(.+)$`)
	rePyName   = regexp.MustCompile(`^[A-Za-z_]\w*(\.[A-Za-z_]\w*)*$`)
	rePyIdent  = regexp.MustCompile(`^[A-Za-z_]\w*$`)
)

// parsePythonImportStatement returns the import paths named by one import statement ("" when
// the statement is not a well-formed import).
func parsePythonImportStatement(stmt string) []string {
	if m := rePyImport.FindStringSubmatch(stmt); m != nil {
		var out []string
		for _, part := range strings.Split(m[1], ",") {
			name := strings.TrimSpace(strings.SplitN(strings.TrimSpace(part), " as ", 2)[0])
			if rePyName.MatchString(name) {
				out = append(out, name)
			}
		}
		return out
	}
	m := rePyFrom.FindStringSubmatch(stmt)
	if m == nil {
		return nil
	}
	dots, mod := m[1], m[2]
	if dots == "" && mod == "" {
		return nil
	}
	base := dots + mod
	out := []string{base}
	list := strings.TrimSpace(m[3])
	list = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(list, "("), ")"))
	for _, part := range strings.Split(list, ",") {
		name := strings.TrimSpace(strings.SplitN(strings.TrimSpace(part), " as ", 2)[0])
		if !rePyIdent.MatchString(name) {
			continue // "*" or trailing comma
		}
		if strings.HasSuffix(base, ".") {
			out = append(out, base+name)
		} else {
			out = append(out, base+"."+name)
		}
	}
	return out
}
