package parsers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// goSource is one Go file handed to the environment scanner.
type goSource struct {
	rel string
	src []byte
}

type goReadRes struct {
	status     string
	hasDefault bool
	def        string
	hasLit     bool
	defParam   int // helper only: index of the parameter returned as fallback, or -1
}

func newGoReadRes(status string) goReadRes { return goReadRes{status: status, defParam: -1} }

type goHelper struct {
	keyIdx int
	res    goReadRes
}

var reGoConstName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

var goWrapperFuncs = map[string]bool{
	"TrimSpace": true, "ToLower": true, "ToUpper": true, "TrimRight": true, "TrimLeft": true,
	"Trim": true, "TrimSuffix": true, "TrimPrefix": true, "Title": true, "Clean": true,
}

type parsedGo struct {
	rel  string
	file *ast.File
	fset *token.FileSet
}

// scanGoEnv finds variable reads in Go source by AST shape: os.Getenv / os.LookupEnv with a literal
// or constant name, calls to repo helpers that wrap them, and viper.BindEnv / viper.Get* names.
func scanGoEnv(files []goSource) []envObs {
	var parsed []parsedGo
	consts := map[string]string{}
	dup := map[string]bool{}
	for _, f := range files {
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, f.rel, f.src, parser.SkipObjectResolution)
		if err != nil || af == nil {
			continue
		}
		parsed = append(parsed, parsedGo{rel: f.rel, file: af, fset: fset})
		for _, d := range af.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, sp := range gd.Specs {
				vs := sp.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if i < len(vs.Values) {
						if v, ok := stringLit(vs.Values[i]); ok && reGoConstName.MatchString(v) {
							if _, exists := consts[n.Name]; exists && consts[n.Name] != v {
								dup[n.Name] = true
							}
							consts[n.Name] = v
						}
					}
				}
			}
		}
	}
	for n := range dup {
		delete(consts, n)
	}
	// Pass 1: helpers (functions that pass a parameter to os.Getenv / os.LookupEnv).
	helpers := map[string]goHelper{}
	viperEnv := false
	for _, pf := range parsed {
		ast.Inspect(pf.file, func(n ast.Node) bool {
			if ce, ok := n.(*ast.CallExpr); ok {
				if sel, ok := ce.Fun.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "viper" && (sel.Sel.Name == "AutomaticEnv" || sel.Sel.Name == "BindEnv") {
						viperEnv = true
					}
				}
			}
			return true
		})
		for _, d := range pf.file.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Type.Params == nil {
				continue
			}
			params := map[string]int{}
			idx := 0
			for _, fld := range fd.Type.Params.List {
				if len(fld.Names) == 0 {
					idx++
				}
				for _, nm := range fld.Names {
					params[nm.Name] = idx
					idx++
				}
			}
			w := &goWalker{params: params, consts: consts, body: fd.Body}
			w.walk(fd.Body)
			for _, r := range w.reads {
				if r.keyParam >= 0 {
					res := r.res
					helpers[fd.Name.Name] = goHelper{keyIdx: r.keyParam, res: res}
					break
				}
			}
		}
	}

	// Pass 2: reads and helper call sites.
	var out []envObs
	for _, pf := range parsed {
		fs := pf.fset
		w := &goWalker{consts: consts, helpers: helpers, viperEnv: viperEnv, callSites: true,
			lines: func(p token.Pos) int { return fs.Position(p).Line }}
		for _, d := range pf.file.Decls {
			switch dd := d.(type) {
			case *ast.FuncDecl:
				if dd.Body != nil {
					w.params = paramIndex(dd)
					w.body = dd.Body
					w.walk(dd.Body)
				}
			case *ast.GenDecl:
				w.params = nil
				w.body = nil
				w.walk(dd)
			}
		}
		for _, r := range w.reads {
			if r.name == "" {
				continue
			}
			out = append(out, envObs{name: r.name, file: pf.rel, line: r.line, kind: envKindCode, status: r.res.status,
				hasDefault: r.res.hasDefault, def: r.res.def, hasDef: r.res.hasLit})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].file != out[j].file {
			return out[i].file < out[j].file
		}
		return out[i].line < out[j].line
	})
	return out
}

func paramIndex(fd *ast.FuncDecl) map[string]int {
	params := map[string]int{}
	if fd.Type.Params == nil {
		return params
	}
	idx := 0
	for _, fld := range fd.Type.Params.List {
		if len(fld.Names) == 0 {
			idx++
		}
		for _, nm := range fld.Names {
			params[nm.Name] = idx
			idx++
		}
	}
	return params
}

func stringLit(e ast.Expr) (string, bool) {
	bl, ok := e.(*ast.BasicLit)
	if !ok || bl.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(bl.Value)
	if err != nil {
		return "", false
	}
	return s, true
}

type goRead struct {
	name     string
	line     int
	res      goReadRes
	keyParam int // index of the parameter used as the name (helper detection), else -1
}

type goWalker struct {
	params    map[string]int
	consts    map[string]string
	helpers   map[string]goHelper
	viperEnv  bool
	callSites bool
	reads     []goRead
	claimed   map[token.Pos]bool
	lines     func(token.Pos) int
	body      *ast.BlockStmt // enclosing function body, for guards that follow in an outer block
}

func (w *goWalker) walk(root ast.Node) {
	w.claimed = map[token.Pos]bool{}
	// Statements with guard analysis come first: assignments, if-init reads, in every statement list.
	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BlockStmt:
			w.visitList(x.List)
		case *ast.CaseClause:
			w.visitList(x.Body)
		case *ast.CommClause:
			w.visitList(x.Body)
		}
		return true
	})
	// Everything else: bare reads, wrappers, comparisons, helper calls, viper.
	w.visitExprs(root, nil)
}

// readCall recognizes os.Getenv/os.LookupEnv, optionally wrapped by strings.TrimSpace-style calls.
func readCall(e ast.Expr) (call *ast.CallExpr, lookup bool) {
	ce, ok := e.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	if sel, ok := ce.Fun.(*ast.SelectorExpr); ok {
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == "os" && (sel.Sel.Name == "Getenv" || sel.Sel.Name == "LookupEnv") && len(ce.Args) == 1 {
			return ce, sel.Sel.Name == "LookupEnv"
		}
		if goWrapperFuncs[sel.Sel.Name] && len(ce.Args) >= 1 {
			return readCall(ce.Args[0])
		}
	}
	return nil, false
}

// keyOf resolves the variable name of a read call: a literal, a unique constant, or a parameter.
func (w *goWalker) keyOf(call *ast.CallExpr) (name string, param int) {
	param = -1
	arg := call.Args[0]
	if s, ok := stringLit(arg); ok {
		return s, -1
	}
	switch a := arg.(type) {
	case *ast.Ident:
		if v, ok := w.consts[a.Name]; ok {
			return v, -1
		}
		if p, ok := w.params[a.Name]; ok {
			return "", p
		}
	case *ast.SelectorExpr:
		if v, ok := w.consts[a.Sel.Name]; ok {
			return v, -1
		}
	}
	return "", -1
}

func (w *goWalker) record(call *ast.CallExpr, res goReadRes, fset int) {
	name, param := w.keyOf(call)
	if name == "" && param < 0 {
		return
	}
	w.claimed[call.Pos()] = true
	w.reads = append(w.reads, goRead{name: name, line: fset, res: res, keyParam: param})
}

// visitList analyzes `v := os.Getenv("X")` (and `v, ok := os.LookupEnv`) followed by an emptiness check.
func (w *goWalker) visitList(stmts []ast.Stmt) {
	for i, st := range stmts {
		switch s := st.(type) {
		case *ast.AssignStmt:
			if len(s.Rhs) != 1 {
				continue
			}
			call, lookup := readCall(s.Rhs[0])
			if call == nil {
				continue
			}
			watch := map[string]string{}
			if id, ok := s.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
				watch[id.Name] = "val"
			}
			if lookup && len(s.Lhs) == 2 {
				if id, ok := s.Lhs[1].(*ast.Ident); ok && id.Name != "_" {
					watch[id.Name] = "ok"
				}
			}
			resp, _ := w.classifyFollowingFound(stmts, i, watch)
			if resp == nil && s.Tok == token.ASSIGN {
				resp = w.guardInFunction(call.Pos(), watch)
			}
			var res goReadRes
			switch {
			case resp != nil:
				res = *resp
			case lookup:
				res = newGoReadRes(envStatusUnknown)
			default:
				res = newGoReadRes(envStatusRequired)
			}
			w.record(call, res, w.lineOf(call))
		case *ast.IfStmt:
			as, ok := s.Init.(*ast.AssignStmt)
			if !ok || len(as.Rhs) != 1 {
				continue
			}
			call, lookup := readCall(as.Rhs[0])
			if call == nil {
				continue
			}
			watch := map[string]string{}
			if id, ok := as.Lhs[0].(*ast.Ident); ok {
				watch[id.Name] = "val"
			}
			if lookup && len(as.Lhs) == 2 {
				if id, ok := as.Lhs[1].(*ast.Ident); ok {
					watch[id.Name] = "ok"
				}
			}
			res := newGoReadRes(envStatusUnknown)
			switch condKind(s.Cond, watch) {
			case "present":
				res = newGoReadRes(envStatusOptional)
				if b, ok := s.Else.(*ast.BlockStmt); ok {
					res = w.absentBody(b, watch)
				} else {
					w.trailingDefault(stmts[i+1:], &res)
				}
			case "absent":
				res = w.absentBody(s.Body, watch)
			}
			w.record(call, res, w.lineOf(call))
		case *ast.DeclStmt:
			gd, ok := s.Decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, sp := range gd.Specs {
				vs := sp.(*ast.ValueSpec)
				if len(vs.Values) != 1 || len(vs.Names) < 1 {
					continue
				}
				call, lookup := readCall(vs.Values[0])
				if call == nil {
					continue
				}
				watch := map[string]string{vs.Names[0].Name: "val"}
				res := w.classifyFollowing(stmts, i, watch, lookup)
				w.record(call, res, w.lineOf(call))
			}
		}
	}
}

// lineOf is set by the caller through the position table; without one the line is 0.
func (w *goWalker) lineOf(n ast.Node) int {
	if w.lines != nil {
		return w.lines(n.Pos())
	}
	return 0
}

func (w *goWalker) classifyFollowing(stmts []ast.Stmt, i int, watch map[string]string, lookup bool) goReadRes {
	res, _ := w.classifyFollowingFound(stmts, i, watch)
	if res != nil {
		return *res
	}
	if lookup {
		return newGoReadRes(envStatusUnknown)
	}
	return newGoReadRes(envStatusRequired)
}

// classifyFollowingFound looks for an emptiness, presence or flag check on the watched variables
// among the next statements. It returns nil when none is found.
func (w *goWalker) classifyFollowingFound(stmts []ast.Stmt, i int, watch map[string]string) (*goReadRes, bool) {
	for j := i + 1; j < len(stmts) && j <= i+8; j++ {
		ifs, ok := stmts[j].(*ast.IfStmt)
		if !ok {
			continue
		}
		if res := w.classifyIf(ifs, stmts[j+1:], watch); res != nil {
			return res, true
		}
	}
	return nil, false
}

func (w *goWalker) classifyIf(ifs *ast.IfStmt, rest []ast.Stmt, watch map[string]string) *goReadRes {
	switch condKind(ifs.Cond, watch) {
	case "absent":
		r := w.absentBody(ifs.Body, watch)
		return &r
	case "present":
		if b, ok := ifs.Else.(*ast.BlockStmt); ok {
			r := w.absentBody(b, watch)
			return &r
		}
		r := newGoReadRes(envStatusOptional)
		w.trailingDefault(rest, &r)
		return &r
	case "flag":
		r := newGoReadRes(envStatusOptional)
		return &r
	}
	return nil
}

// guardInFunction finds a later check on an assigned variable anywhere in the enclosing function,
// for `if dir == "" { dir = os.Getenv("X") }` followed by `if dir == "" { dir = fallback }`.
func (w *goWalker) guardInFunction(after token.Pos, watch map[string]string) *goReadRes {
	if w.body == nil {
		return nil
	}
	var found *goReadRes
	ast.Inspect(w.body, func(n ast.Node) bool {
		if found != nil {
			return false
		}
		if ifs, ok := n.(*ast.IfStmt); ok && ifs.Pos() > after {
			if res := w.classifyIf(ifs, nil, watch); res != nil {
				found = res
				return false
			}
		}
		return true
	})
	return found
}

// trailingDefault finds `return "fallback"` / `return fallbackParam` right after a presence guard.
func (w *goWalker) trailingDefault(rest []ast.Stmt, res *goReadRes) {
	if len(rest) == 0 {
		return
	}
	rs, ok := rest[0].(*ast.ReturnStmt)
	if !ok || len(rs.Results) != 1 {
		return
	}
	w.applyReturnDefault(rs.Results[0], res)
}

func (w *goWalker) applyReturnDefault(e ast.Expr, res *goReadRes) {
	if v, ok := stringLit(e); ok {
		res.hasDefault, res.def, res.hasLit = true, v, true
		return
	}
	if bl, ok := e.(*ast.BasicLit); ok && bl.Kind == token.INT {
		res.hasDefault, res.def, res.hasLit = true, bl.Value, true
		return
	}
	if id, ok := e.(*ast.Ident); ok {
		if p, ok := w.params[id.Name]; ok {
			res.hasDefault, res.defParam = true, p
		}
	}
}

// condKind classifies a condition over the watched identifiers as an absence or presence check.
func condKind(cond ast.Expr, watch map[string]string) string {
	switch c := cond.(type) {
	case *ast.ParenExpr:
		return condKind(c.X, watch)
	case *ast.UnaryExpr:
		if c.Op == token.NOT {
			if id, ok := c.X.(*ast.Ident); ok && watch[id.Name] == "ok" {
				return "absent"
			}
			switch condKind(c.X, watch) {
			case "present":
				return "absent"
			case "absent":
				return "present"
			}
		}
	case *ast.Ident:
		if watch[c.Name] == "ok" {
			return "present"
		}
	case *ast.BinaryExpr:
		switch c.Op {
		case token.LAND:
			x, y := condKind(c.X, watch), condKind(c.Y, watch)
			if x == "present" || y == "present" {
				return "present"
			}
			if x == "flag" || y == "flag" {
				return "flag"
			}
		case token.LOR:
			x, y := condKind(c.X, watch), condKind(c.Y, watch)
			if x == "absent" || y == "absent" {
				return "absent"
			}
			if x == "flag" || y == "flag" {
				return "flag"
			}
		case token.EQL, token.NEQ:
			if ce, ok := c.X.(*ast.CallExpr); ok {
				if fn, ok := ce.Fun.(*ast.Ident); ok && fn.Name == "len" && len(ce.Args) == 1 {
					if id, ok := ce.Args[0].(*ast.Ident); ok && watch[id.Name] == "val" {
						if bl, ok := c.Y.(*ast.BasicLit); ok && bl.Value == "0" {
							if c.Op == token.EQL {
								return "absent"
							}
							return "present"
						}
					}
				}
			}
			id, lit := identAndLit(c)
			if id == nil || watch[id.Name] != "val" {
				return ""
			}
			if s, ok := stringLit(lit); ok {
				if s == "" {
					if c.Op == token.EQL {
						return "absent"
					}
					return "present"
				}
				return "flag" // compared with a concrete value: the variable acts as a switch
			}
		case token.GTR, token.LEQ:
			// len(v) > 0 / len(v) <= 0
			if ce, ok := c.X.(*ast.CallExpr); ok {
				if fn, ok := ce.Fun.(*ast.Ident); ok && fn.Name == "len" && len(ce.Args) == 1 {
					if id, ok := ce.Args[0].(*ast.Ident); ok && watch[id.Name] == "val" {
						if c.Op == token.GTR {
							return "present"
						}
						return "absent"
					}
				}
			}
		}
	}
	return ""
}

func identAndLit(b *ast.BinaryExpr) (*ast.Ident, ast.Expr) {
	if id, ok := b.X.(*ast.Ident); ok {
		return id, b.Y
	}
	if id, ok := b.Y.(*ast.Ident); ok {
		return id, b.X
	}
	return nil, nil
}

// absentBody classifies what happens when the variable is missing or empty.
func (w *goWalker) absentBody(body *ast.BlockStmt, watch map[string]string) goReadRes {
	res := newGoReadRes(envStatusUnknown)
	exits := false
	plainReturn := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, l := range x.Lhs {
				if id, ok := l.(*ast.Ident); ok && watch[id.Name] == "val" && i < len(x.Rhs) {
					res.hasDefault = true
					if v, ok := stringLit(x.Rhs[i]); ok {
						res.def, res.hasLit = v, true
					} else if bl, ok := x.Rhs[i].(*ast.BasicLit); ok && bl.Kind == token.INT {
						res.def, res.hasLit = bl.Value, true
					} else if rid, ok := x.Rhs[i].(*ast.Ident); ok {
						if p, ok := w.params[rid.Name]; ok {
							res.defParam = p
						}
					}
				}
			}
		case *ast.CallExpr:
			switch fn := x.Fun.(type) {
			case *ast.Ident:
				if fn.Name == "panic" {
					exits = true
				}
			case *ast.SelectorExpr:
				if id, ok := fn.X.(*ast.Ident); ok {
					if (id.Name == "log" && strings.HasPrefix(fn.Sel.Name, "Fatal")) || (id.Name == "os" && fn.Sel.Name == "Exit") {
						exits = true
					}
				}
			}
		case *ast.ReturnStmt:
			if len(x.Results) == 0 {
				plainReturn = true
				return true
			}
			for _, r := range x.Results {
				if ce, ok := r.(*ast.CallExpr); ok {
					if sel, ok := ce.Fun.(*ast.SelectorExpr); ok {
						if (sel.Sel.Name == "Errorf" || sel.Sel.Name == "New") && isIdentNamed(sel.X, "fmt", "errors") {
							exits = true
						}
					}
				}
				if id, ok := r.(*ast.Ident); ok && (id.Name == "err" || strings.HasPrefix(id.Name, "Err")) {
					exits = true
				}
			}
			if !exits && len(x.Results) == 1 {
				w.applyReturnDefault(x.Results[0], &res)
			}
		}
		return true
	})
	switch {
	case res.hasDefault:
		res.status = envStatusOptional
	case exits:
		res.status = envStatusRequired
	case plainReturn:
		res.status = envStatusOptional
	}
	return res
}

func isIdentNamed(e ast.Expr, names ...string) bool {
	id, ok := e.(*ast.Ident)
	if !ok {
		return false
	}
	for _, n := range names {
		if id.Name == n {
			return true
		}
	}
	return false
}

// visitExprs handles reads that were not claimed by a statement-level analysis.
func (w *goWalker) visitExprs(root ast.Node, _ []ast.Node) {
	var stack []ast.Node
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		ce, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if rc, lookup := readCall(ce); rc != nil && rc == ce && !w.claimed[ce.Pos()] {
			res := newGoReadRes(envStatusRequired)
			if lookup {
				res = newGoReadRes(envStatusUnknown)
			}
			res = w.contextStatus(stack, res)
			w.record(ce, res, w.lineOf(ce))
			return true
		}
		if sel, ok := ce.Fun.(*ast.SelectorExpr); ok && goWrapperFuncs[sel.Sel.Name] {
			// wrapper around a read: the read itself is handled when it is reached
			return true
		}
		if w.callSites {
			w.visitCallSite(ce)
		}
		return true
	})
}

// contextStatus refines a bare read by its parent expression: comparison flags, cmp.Or, switch tags.
func (w *goWalker) contextStatus(stack []ast.Node, res goReadRes) goReadRes {
	// climb out of wrapper calls
	i := len(stack) - 2
	for i >= 0 {
		if ce, ok := stack[i].(*ast.CallExpr); ok {
			if sel, ok := ce.Fun.(*ast.SelectorExpr); ok && goWrapperFuncs[sel.Sel.Name] {
				i--
				continue
			}
		}
		break
	}
	if i < 0 {
		return res
	}
	switch p := stack[i].(type) {
	case *ast.BinaryExpr:
		if p.Op == token.EQL || p.Op == token.NEQ {
			return newGoReadRes(envStatusOptional)
		}
	case *ast.SwitchStmt:
		for _, c := range p.Body.List {
			if cc, ok := c.(*ast.CaseClause); ok && cc.List == nil {
				return newGoReadRes(envStatusOptional)
			}
		}
		return newGoReadRes(envStatusUnknown)
	case *ast.CallExpr:
		if sel, ok := p.Fun.(*ast.SelectorExpr); !(ok && sel.Sel.Name == "Or" && isIdentNamed(sel.X, "cmp")) {
			// passed straight to another function: that function decides, so it cannot be told here
			return newGoReadRes(envStatusUnknown)
		}
		if sel, ok := p.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Or" && isIdentNamed(sel.X, "cmp") {
			out := newGoReadRes(envStatusOptional)
			out.hasDefault = true
			for _, a := range p.Args {
				if v, ok := stringLit(a); ok {
					out.def, out.hasLit = v, true
				}
			}
			return out
		}
	}
	return res
}

// visitCallSite records calls to repo helpers (getEnv("X", "fallback")) and viper names.
func (w *goWalker) visitCallSite(ce *ast.CallExpr) {
	var fname string
	var sel *ast.SelectorExpr
	switch f := ce.Fun.(type) {
	case *ast.Ident:
		fname = f.Name
	case *ast.SelectorExpr:
		fname, sel = f.Sel.Name, f
	}
	if sel != nil {
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == "viper" {
			w.viperCall(ce, sel.Sel.Name)
			return
		}
	}
	h, ok := w.helpers[fname]
	if !ok || h.keyIdx >= len(ce.Args) {
		return
	}
	var name string
	switch a := ce.Args[h.keyIdx].(type) {
	case *ast.BasicLit:
		if s, ok := stringLit(a); ok {
			name = s
		}
	case *ast.Ident:
		name = w.consts[a.Name]
	case *ast.SelectorExpr:
		name = w.consts[a.Sel.Name]
	}
	if name == "" {
		return
	}
	res := h.res
	res.defParam = -1
	if h.res.defParam >= 0 {
		res.hasDefault = true
		res.status = envStatusOptional
		if h.res.defParam < len(ce.Args) {
			if v, ok := stringLit(ce.Args[h.res.defParam]); ok {
				res.def, res.hasLit = v, true
			} else if bl, ok := ce.Args[h.res.defParam].(*ast.BasicLit); ok && bl.Kind == token.INT {
				res.def, res.hasLit = bl.Value, true
			}
		}
	}
	w.reads = append(w.reads, goRead{name: name, line: w.lineOf(ce), res: res, keyParam: -1})
}

func (w *goWalker) viperCall(ce *ast.CallExpr, method string) {
	switch {
	case method == "BindEnv" && len(ce.Args) >= 1:
		var lits []string
		for _, a := range ce.Args {
			if s, ok := stringLit(a); ok {
				lits = append(lits, s)
			}
		}
		if len(lits) == 1 {
			w.reads = append(w.reads, goRead{name: strings.ToUpper(lits[0]), line: w.lineOf(ce), res: newGoReadRes(envStatusUnknown), keyParam: -1})
		}
		for _, n := range lits[min(1, len(lits)):] {
			w.reads = append(w.reads, goRead{name: n, line: w.lineOf(ce), res: newGoReadRes(envStatusUnknown), keyParam: -1})
		}
	case strings.HasPrefix(method, "Get") && w.viperEnv && len(ce.Args) >= 1:
		if s, ok := stringLit(ce.Args[0]); ok && reGoConstName.MatchString(s) {
			w.reads = append(w.reads, goRead{name: s, line: w.lineOf(ce), res: newGoReadRes(envStatusUnknown), keyParam: -1})
		}
	}
}
