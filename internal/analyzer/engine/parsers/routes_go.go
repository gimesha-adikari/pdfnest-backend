package parsers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"

	"pdfnest-backend/internal/analyzer/engine"
)

// goRouteMethods maps Go router method names (Fiber/Echo "Get", Gin "GET") to HTTP methods.
var goRouteMethods = map[string]string{
	"get": "GET", "post": "POST", "put": "PUT", "delete": "DELETE", "patch": "PATCH",
	"head": "HEAD", "options": "OPTIONS", "all": "ALL", "any": "ALL",
}

// goGroupState describes what is known about a router-like identifier inside one function.
type goGroupState struct {
	prefix   string
	relative bool // prefix is relative to a router whose mount point is not visible here
	auth     bool // an auth-looking middleware was passed when the group was created
}

// extractGoRoutes finds route registrations by call shape: <receiver>.<Method>("/path", handler...)
// and resolves `g := parent.Group("/prefix")` chains within the enclosing function.
// A router passed in as a parameter keeps its relative path and is flagged PathRelative.
func extractGoRoutes(relPath string, src []byte) []engine.ApiRouteItem {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		// Allow snippets without a package clause or function wrapper.
		wrapped := "package p\nfunc _() {\n" + string(src) + "\n}\n"
		file, err = parser.ParseFile(fset, relPath, wrapped, 0)
		if err != nil {
			return nil
		}
		src = []byte(wrapped)
	}

	var routes []engine.ApiRouteItem
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		routes = append(routes, goRoutesInBody(fset, src, relPath, fd.Body)...)
	}
	return routes
}

func goRoutesInBody(fset *token.FileSet, src []byte, relPath string, body *ast.BlockStmt) []engine.ApiRouteItem {
	var routes []engine.ApiRouteItem
	groups := map[string]goGroupState{}

	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if len(x.Lhs) == 1 && len(x.Rhs) == 1 {
				recordGoGroup(fset, src, groups, x.Lhs[0], x.Rhs[0])
			}
		case *ast.CallExpr:
			if item, ok := goRouteFromCall(fset, src, relPath, groups, x); ok {
				routes = append(routes, item)
			}
		}
		return true
	})
	return routes
}

func recordGoGroup(fset *token.FileSet, src []byte, groups map[string]goGroupState, lhs, rhs ast.Expr) {
	id, ok := lhs.(*ast.Ident)
	call, ok2 := rhs.(*ast.CallExpr)
	if !ok || !ok2 {
		return
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	// Locally created root router: fiber.New(), gin.Default(), echo.New() ...
	if (sel.Sel.Name == "New" || sel.Sel.Name == "Default") && isRouterPackage(exprName(sel.X)) {
		groups[id.Name] = goGroupState{}
		return
	}
	if sel.Sel.Name != "Group" || len(call.Args) == 0 {
		return
	}
	lit, ok := goStringLiteral(call.Args[0])
	if !ok {
		return
	}
	parent, known := groups[exprName(sel.X)]
	groups[id.Name] = goGroupState{
		prefix:   parent.prefix + lit,
		relative: !known || parent.relative,
		auth:     parent.auth || goArgsLookAuth(fset, src, call.Args[1:]),
	}
}

func goRouteFromCall(fset *token.FileSet, src []byte, relPath string, groups map[string]goGroupState, call *ast.CallExpr) (engine.ApiRouteItem, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) < 2 {
		return engine.ApiRouteItem{}, false
	}
	method, ok := goRouteMethods[strings.ToLower(sel.Sel.Name)]
	if !ok || !isRouterMethodCase(sel.Sel.Name) {
		return engine.ApiRouteItem{}, false
	}
	recv := exprName(sel.X)
	if recv == "" || !isRouteReceiver(recv) {
		return engine.ApiRouteItem{}, false
	}
	path, ok := goStringLiteral(call.Args[0])
	if !ok || (path != "" && !strings.HasPrefix(path, "/")) {
		return engine.ApiRouteItem{}, false
	}
	// A handler is never a string literal; this rejects HTTP-client style calls
	// such as client.Post("/x", "application/json", body).
	for _, a := range call.Args[1:] {
		if _, isStr := goStringLiteral(a); isStr {
			return engine.ApiRouteItem{}, false
		}
	}

	state, known := groups[recv]
	line := fset.Position(call.Pos()).Line
	if strings.HasPrefix(string(src), "package p\nfunc _() {\n") {
		line -= 2 // account for the snippet wrapper
	}
	item := engine.ApiRouteItem{
		Method:       method,
		Path:         state.prefix + path,
		SourceFile:   relPath,
		LineNumber:   &line,
		AuthRequired: state.auth || goArgsLookAuth(fset, src, call.Args[1:]),
		PathRelative: !known || state.relative,
	}
	if item.Path == "" {
		item.Path = "/"
	}
	if h := goHandlerName(call.Args[len(call.Args)-1]); h != "" {
		item.InferredHandler = &h
	}
	return item, true
}

func isRouterPackage(name string) bool {
	switch name {
	case "fiber", "gin", "echo":
		return true
	}
	return false
}

func exprName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		if base := exprName(x.X); base != "" {
			return base + "." + x.Sel.Name
		}
	case *ast.ParenExpr:
		return exprName(x.X)
	}
	return ""
}

func goStringLiteral(e ast.Expr) (string, bool) {
	b, ok := e.(*ast.BasicLit)
	if !ok || b.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(b.Value)
	return s, err == nil
}

// goHandlerName names the last argument when it is a plain identifier or selector.
func goHandlerName(e ast.Expr) string {
	switch e.(type) {
	case *ast.Ident, *ast.SelectorExpr:
		return exprName(e)
	}
	return ""
}

func goSourceText(fset *token.FileSet, src []byte, n ast.Node) string {
	start, end := fset.Position(n.Pos()).Offset, fset.Position(n.End()).Offset
	if start < 0 || end > len(src) || start >= end {
		return ""
	}
	return string(src[start:end])
}

// isRouterMethodCase accepts "Get" and "GET" but not "get" or "gET".
func isRouterMethodCase(name string) bool {
	return name == strings.ToUpper(name) || name == strings.ToUpper(name[:1])+strings.ToLower(name[1:])
}

// goArgsLookAuth checks middleware/handler arguments (never function-literal bodies) for auth wording.
func goArgsLookAuth(fset *token.FileSet, src []byte, args []ast.Expr) bool {
	for _, a := range args {
		if _, isLit := a.(*ast.FuncLit); isLit {
			continue
		}
		if checkAuthPresence(goSourceText(fset, src, a)) {
			return true
		}
	}
	return false
}
