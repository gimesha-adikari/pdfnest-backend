package parsers

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/inventory"
)

// RouteExtractor extracts static REST/RPC routes from supported framework source files.
type RouteExtractor struct{}

// NewRouteExtractor creates a new route extractor instance.
func NewRouteExtractor() *RouteExtractor {
	return &RouteExtractor{}
}

// ExtractRoutes inspects repository files for Next.js, Express, FastAPI, Flask, Fiber, and Gin route definitions.
func (e *RouteExtractor) ExtractRoutes(
	rootDir string,
	inv *inventory.ScopeInventory,
) []engine.ApiRouteItem {
	routes, _ := e.ExtractRoutesDetailed(rootDir, inv)
	return routes
}

// maxRouteScanBytes is the per-file size cap for route detection.
const maxRouteScanBytes = 512 * 1024

// ExtractRoutesDetailed behaves like ExtractRoutes and also returns warnings
// (for example, source files skipped because they exceed the size cap).
func (e *RouteExtractor) ExtractRoutesDetailed(
	rootDir string,
	inv *inventory.ScopeInventory,
) ([]engine.ApiRouteItem, []string) {
	routes := make([]engine.ApiRouteItem, 0, 64)
	skippedLarge := 0

	// Regexp definitions for supported frameworks
	// Express/Node: any identifier receiver, a path literal starting with "/" and at
	// least one more argument (the handler). Client-style receivers are excluded below.
	reExpress := regexp.MustCompile("(?:^|[^\\w$.])([A-Za-z_$][\\w$]*)\\.(get|post|put|delete|patch|options|head|all)\\s*\\(\\s*[\"'`](/[^\"'`]*)[\"'`]\\s*,\\s*([^)]*)")
	// Python decorators: any receiver (app, router, users_router, bp ...), decorator form only, and a
	// literal path starting with "/". A plain function call such as get("/x") never matches.
	reFastAPI := regexp.MustCompile(`^@([A-Za-z_][\w.]*)\.(get|post|put|delete|patch|options|head)\s*\(\s*["'](/[^"']*)["']`)
	reFlask := regexp.MustCompile(`^@([A-Za-z_][\w.]*)\.route\s*\(\s*["'](/[^"']*)["'](?:.*methods\s*=\s*\[([^\]]+)\])?`)
	rePyDef := regexp.MustCompile(`(?:async\s+)?def\s+([a-zA-Z0-9_]+)\s*\(`)

	for _, file := range inv.Files {
		if file.IsExcluded || file.Category != inventory.CategorySource {
			continue
		}
		if file.Size > maxRouteScanBytes {
			skippedLarge++
			continue
		}

		normPath := strings.ToLower(file.RelPath)
		absPath := filepath.Join(rootDir, file.RelPath)

		// 1. Next.js App Router (app/**/route.ts, app/**/route.js)
		if strings.HasSuffix(normPath, "/route.ts") || strings.HasSuffix(normPath, "/route.js") ||
			strings.HasSuffix(normPath, "/route.tsx") || strings.HasSuffix(normPath, "/route.jsx") {
			extracted := parseNextAppRoute(absPath, file.RelPath)
			routes = append(routes, extracted...)
			continue
		}

		// 2. Next.js Pages Router (pages/api/**/*.ts, pages/api/**/*.js)
		if strings.Contains(normPath, "pages/api/") {
			extracted := parseNextPagesRoute(absPath, file.RelPath)
			routes = append(routes, extracted...)
			continue
		}

		// Go (Fiber, Gin, Echo): AST based, resolves group prefixes within a file.
		if strings.HasSuffix(normPath, ".go") {
			if strings.HasSuffix(normPath, "_test.go") {
				continue
			}
			content, err := os.ReadFile(absPath)
			if err != nil {
				continue
			}
			routes = append(routes, extractGoRoutes(file.RelPath, content)...)
			continue
		}

		// Scan standard backend files
		content, err := os.ReadFile(absPath)
		if err != nil {
			continue
		}
		isJS := isJSFamily(normPath)

		scanner := bufio.NewScanner(bytes.NewReader(content))
		lineIdx := 0
		var pendingDecoratorMethod string
		var pendingDecoratorPath string
		var pendingDecoratorLine int
		var pendingDecoratorRelative bool
		isPython := strings.HasSuffix(normPath, ".py")

		for scanner.Scan() {
			lineIdx++
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#") {
				continue
			}

			// Python Function Handler Attachment for @app.get(...)
			if pendingDecoratorMethod != "" {
				if m := rePyDef.FindStringSubmatch(line); len(m) == 2 {
					handler := m[1]
					routes = append(routes, engine.ApiRouteItem{
						Method:          pendingDecoratorMethod,
						Path:            pendingDecoratorPath,
						SourceFile:      file.RelPath,
						LineNumber:      &pendingDecoratorLine,
						InferredHandler: &handler,
						AuthRequired:    checkAuthPresence(line),
						PathRelative:    pendingDecoratorRelative,
					})
					pendingDecoratorMethod = ""
					pendingDecoratorPath = ""
					continue
				}
			}

			// Express / Node routers
			if isJS {
				if m := reExpress.FindStringSubmatch(line); len(m) >= 5 && isRouteReceiver(m[1]) && !startsWithObjectLiteral(m[4]) {
					lineNum := lineIdx
					var handler *string
					if h := lastJSHandler(m[4]); h != "" {
						handler = &h
					}
					routes = append(routes, engine.ApiRouteItem{
						Method:          strings.ToUpper(m[2]),
						Path:            m[3],
						SourceFile:      file.RelPath,
						LineNumber:      &lineNum,
						InferredHandler: handler,
						AuthRequired:    checkAuthPresence(line),
						PathRelative:    m[1] != "app",
					})
					continue
				}
			}

			if !isPython {
				continue
			}

			// FastAPI
			if m := reFastAPI.FindStringSubmatch(line); len(m) == 4 {
				pendingDecoratorMethod = strings.ToUpper(m[2])
				pendingDecoratorPath = m[3]
				pendingDecoratorLine = lineIdx
				pendingDecoratorRelative = m[1] != "app"
				continue
			}

			// Flask
			if m := reFlask.FindStringSubmatch(line); len(m) >= 3 {
				methods := []string{"GET"}
				if len(m) >= 4 && m[3] != "" {
					methods = parseFlaskMethods(m[3])
				}
				for _, method := range methods {
					pendingDecoratorMethod = method
					pendingDecoratorPath = m[2]
					pendingDecoratorLine = lineIdx
					pendingDecoratorRelative = m[1] != "app"
				}
				continue
			}
		}
	}

	// Guarantee deterministic sort order by method then path
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Path == routes[j].Path {
			return routes[i].Method < routes[j].Method
		}
		return routes[i].Path < routes[j].Path
	})

	var warnings []string
	if skippedLarge > 0 {
		warnings = append(warnings, fmt.Sprintf("route detection skipped %d source file(s) larger than %d KB", skippedLarge, maxRouteScanBytes/1024))
	}
	return routes, warnings
}

func isJSFamily(normPath string) bool {
	for _, ext := range []string{".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs"} {
		if strings.HasSuffix(normPath, ext) {
			return true
		}
	}
	return false
}

var nonRouterReceivers = map[string]bool{
	"c": true, "ctx": true, "context": true, "cctx": true, "req": true, "request": true,
	"res": true, "resp": true, "response": true, "axios": true, "http": true, "https": true,
	"client": true, "fetch": true, "headers": true, "header": true, "supertest": true, "agent": true,
	"cache": true, "map": true, "params": true, "query": true, "cookies": true,
}

func isRouteReceiver(name string) bool {
	return !nonRouterReceivers[strings.ToLower(name)]
}

func startsWithObjectLiteral(args string) bool {
	return strings.HasPrefix(strings.TrimSpace(args), "{")
}

// lastJSHandler returns the last simple identifier/member argument on the line.
func lastJSHandler(args string) string {
	parts := strings.Split(args, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		p := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(parts[i]), ");"))
		if p != "" && reJSIdent.MatchString(p) {
			return p
		}
	}
	return ""
}

var reJSIdent = regexp.MustCompile(`^[A-Za-z_$][\w$.]*$`)

func parseNextAppRoute(absPath string, relPath string) []engine.ApiRouteItem {
	results := make([]engine.ApiRouteItem, 0)
	dir := filepath.Dir(relPath)
	routePath := deriveNextPath(dir, "app")

	content, err := os.ReadFile(absPath)
	if err != nil {
		return results
	}

	reNextFn := regexp.MustCompile(`export\s+(?:async\s+)?function\s+(GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS)\s*\(`)
	scanner := bufio.NewScanner(bytes.NewReader(content))
	lineIdx := 0

	for scanner.Scan() {
		lineIdx++
		line := strings.TrimSpace(scanner.Text())
		if m := reNextFn.FindStringSubmatch(line); len(m) == 2 {
			lineNum := lineIdx
			method := m[1]
			handler := method
			results = append(results, engine.ApiRouteItem{
				Method:          method,
				Path:            routePath,
				SourceFile:      relPath,
				LineNumber:      &lineNum,
				InferredHandler: &handler,
				AuthRequired:    checkAuthPresence(line),
			})
		}
	}

	return results
}

func parseNextPagesRoute(absPath string, relPath string) []engine.ApiRouteItem {
	results := make([]engine.ApiRouteItem, 0)
	dir := relPath
	ext := filepath.Ext(dir)
	dir = strings.TrimSuffix(dir, ext)
	routePath := deriveNextPath(dir, "pages")

	handler := "handler"
	lineNum := 1
	results = append(results, engine.ApiRouteItem{
		Method:          "ALL",
		Path:            routePath,
		SourceFile:      relPath,
		LineNumber:      &lineNum,
		InferredHandler: &handler,
		AuthRequired:    false,
	})

	return results
}

func deriveNextPath(relDir string, baseFolder string) string {
	norm := filepath.ToSlash(relDir)
	idx := strings.Index(norm, baseFolder+"/")
	if idx != -1 {
		norm = norm[idx+len(baseFolder):]
	}
	norm = strings.TrimPrefix(norm, "/")

	// Replace [param] with :param
	reParam := regexp.MustCompile(`\[([^\]]+)\]`)
	norm = reParam.ReplaceAllString(norm, ":$1")

	if !strings.HasPrefix(norm, "/") {
		norm = "/" + norm
	}
	return norm
}

func parseFlaskMethods(methodsStr string) []string {
	parts := strings.Split(methodsStr, ",")
	results := make([]string, 0, len(parts))
	for _, p := range parts {
		cleaned := strings.Trim(strings.TrimSpace(p), "\"'")
		if cleaned != "" {
			results = append(results, strings.ToUpper(cleaned))
		}
	}
	if len(results) == 0 {
		results = append(results, "GET")
	}
	return results
}

func checkAuthPresence(line string) bool {
	lower := strings.ToLower(line)
	return strings.Contains(lower, "auth") ||
		strings.Contains(lower, "jwt") ||
		strings.Contains(lower, "protect") ||
		strings.Contains(lower, "require_user") ||
		strings.Contains(lower, "authenticated") ||
		strings.Contains(lower, "bearer")
}
