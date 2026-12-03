package graph

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/ast"
	"pdfnest-backend/internal/analyzer/engine/inventory"
	"pdfnest-backend/internal/analyzer/engine/parsers"
)

func srcFiles(paths ...string) *inventory.ScopeInventory {
	inv := &inventory.ScopeInventory{}
	for _, p := range paths {
		inv.Files = append(inv.Files, inventory.FileEntry{RelPath: p, Category: inventory.CategorySource, Size: 100})
	}
	return inv
}

func TestResolveImports(t *testing.T) {
	opts := BuildOptions{
		GoModules: []GoModule{{Path: "example.com/app", Dir: ""}},
		Aliases:   map[string]string{"@/": "src"},
	}
	tests := []struct {
		name  string
		files []string
		src   string
		spec  string
		want  string
	}{
		{"go internal package", []string{"main.go", "internal/store/db.go"}, "main.go", "example.com/app/internal/store", "dir:internal/store"},
		{"go external package", []string{"main.go", "internal/store/db.go"}, "main.go", "github.com/gofiber/fiber/v2", ""},
		{"go missing package", []string{"main.go"}, "main.go", "example.com/app/internal/nope", ""},
		{"ts relative with extension probing", []string{"src/a.ts", "src/b.ts"}, "src/a.ts", "./b", "file:src/b.ts"},
		{"ts parent relative", []string{"src/x/a.ts", "src/b.tsx"}, "src/x/a.ts", "../b", "file:src/b.tsx"},
		{"ts index file", []string{"src/a.ts", "src/lib/index.ts"}, "src/a.ts", "./lib", "file:src/lib/index.ts"},
		{"ts js specifier to ts file", []string{"src/a.ts", "src/b.ts"}, "src/a.ts", "./b.js", "file:src/b.ts"},
		{"ts alias", []string{"src/a.ts", "src/lib/util.ts"}, "src/a.ts", "@/lib/util", "file:src/lib/util.ts"},
		{"ts package import", []string{"src/a.ts"}, "src/a.ts", "react", ""},
		{"ts unknown alias", []string{"src/a.ts"}, "src/a.ts", "~/x", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			files, dirs := map[string]bool{}, map[string]bool{"": true}
			for _, f := range tc.files {
				files[f] = true
				for i := len(f) - 1; i > 0; i-- {
					if f[i] == '/' {
						dirs[f[:i]] = true
					}
				}
			}
			got, ok := resolveImport(tc.src, tc.spec, files, dirs, opts)
			assert.Equal(t, tc.want != "", ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestExtractASTGraph_ImportsSymbolsAndHandlers(t *testing.T) {
	inv := srcFiles("main.go", "internal/web/routes.go", "internal/web/controller.go", "internal/store/db.go")
	astFacts := &ast.ASTAnalysisResult{
		Symbols: []ast.SymbolItem{
			{Name: "Merge", Kind: ast.SymbolKindMethod, SourceFile: "internal/web/controller.go", Receiver: "*Controller"},
			{Name: "Dup", Kind: ast.SymbolKindMethod, SourceFile: "internal/web/controller.go", Receiver: "*Controller"},
			{Name: "Dup", Kind: ast.SymbolKindMethod, SourceFile: "internal/web/controller.go", Receiver: "*Other"},
		},
		Imports: []ast.ImportItem{
			{SourceFile: "main.go", ImportPath: "example.com/app/internal/web", LineNumber: 3},
			{SourceFile: "main.go", ImportPath: "example.com/app/internal/web", LineNumber: 4}, // duplicate
			{SourceFile: "main.go", ImportPath: "github.com/gofiber/fiber/v2", LineNumber: 5},
		},
	}
	h1, h2, h3 := "ctrl.Merge", "ctrl.Dup", "ctrl.Missing"
	line := 10
	facts := &parsers.AnalysisFacts{Routes: []engine.ApiRouteItem{
		{Method: "POST", Path: "/merge", SourceFile: "internal/web/routes.go", LineNumber: &line, InferredHandler: &h1},
		{Method: "POST", Path: "/dup", SourceFile: "internal/web/routes.go", LineNumber: &line, InferredHandler: &h2},
		{Method: "POST", Path: "/missing", SourceFile: "internal/web/routes.go", LineNumber: &line, InferredHandler: &h3},
	}}
	opts := BuildOptions{GoModules: []GoModule{{Path: "example.com/app"}}}

	g, metrics, err := BuildRelationshipGraphWithOptions(context.Background(), inv, astFacts, facts, opts)
	require.NoError(t, err)

	// one import edge (deduplicated), none for the external package
	imports := 0
	for _, e := range g.Edges {
		if e.Type == RelImports {
			imports++
			assert.Equal(t, "file:main.go", e.SourceID)
			assert.Equal(t, "dir:internal/web", e.TargetID)
		}
	}
	assert.Equal(t, 1, imports)

	// symbol ids include the receiver
	assert.Contains(t, g.Entities, "sym:internal/web/controller.go:Controller.Merge")

	// only the unambiguous handler is linked
	handled := map[string]string{}
	for _, e := range g.Edges {
		if e.Type == RelHandledBy {
			handled[e.SourceID] = e.TargetID
			assert.Equal(t, engine.EpistemicConfidenceStronglyInferred, e.Confidence)
		}
	}
	assert.Equal(t, map[string]string{"route:POST:/merge": "sym:internal/web/controller.go:Controller.Merge"}, handled)
	assert.Equal(t, 0, metrics.DroppedEntities)
}

func TestBuildGraphCapsDropSymbolsFirst(t *testing.T) {
	inv := srcFiles("a.go", "b.go")
	astFacts := &ast.ASTAnalysisResult{Symbols: []ast.SymbolItem{
		{Name: "A", Kind: ast.SymbolKindFunction, SourceFile: "a.go"},
		{Name: "B", Kind: ast.SymbolKindFunction, SourceFile: "b.go"},
	}}
	g, metrics, err := BuildRelationshipGraphWithOptions(context.Background(), inv, astFacts, &parsers.AnalysisFacts{}, BuildOptions{MaxNodes: 3})
	require.NoError(t, err)
	assert.Len(t, g.Entities, 3) // root dir + 2 files
	assert.Contains(t, g.Entities, "file:a.go")
	assert.Contains(t, g.Entities, "file:b.go")
	assert.Equal(t, 2, metrics.DroppedEntities)
}

func TestInventoryCreatesDirectoryEntities(t *testing.T) {
	res := ExtractInventoryEntitiesAndEdges(srcFiles("a.go", "x/y/b.go"), &parsers.AnalysisFacts{})
	ids := map[string]bool{}
	for _, e := range res.Entities {
		ids[e.ID] = true
	}
	for _, want := range []string{"dir:.", "dir:x", "dir:x/y", "file:a.go", "file:x/y/b.go"} {
		assert.True(t, ids[want], want)
	}
}

func TestConfigEdgesResolveLineSuffix(t *testing.T) {
	assert.Equal(t, "src/a.go", stripLineSuffix("src/a.go:42"))
	assert.Equal(t, "src/a.go", stripLineSuffix("src/a.go"))
}

func TestModelsWithoutFrameworkAreNotGraphModels(t *testing.T) {
	res := ExtractModelEntitiesAndEdges(&ast.ASTAnalysisResult{ModelStructures: []ast.ModelItem{
		{Name: "Plain", SourceFile: "a.go"},
		{Name: "User", SourceFile: "a.go", Framework: "gorm"},
	}})
	require.Len(t, res.Entities, 1)
	assert.Equal(t, "User", res.Entities[0].Name)
}

func TestResolvePythonImports(t *testing.T) {
	files := map[string]bool{}
	for _, f := range []string{
		"main.py",
		"src/app/__init__.py", "src/app/core.py", "src/app/util.py",
		"src/app/sub/__init__.py", "src/app/sub/leaf.py",
		"scripts/run.py", "scripts/helper.py",
		"backend/svc/__init__.py", "backend/svc/api.py", "backend/svc/models/__init__.py", "backend/svc/models/user.py",
		"top.py",
	} {
		files[f] = true
	}
	roots := pythonImportRoots(files)
	assert.Contains(t, roots, "")
	assert.Contains(t, roots, "src")
	assert.Contains(t, roots, "backend") // parent of the top-level package backend/svc

	tests := []struct {
		name, src, spec, want string
	}{
		{"relative sibling module", "src/app/core.py", ".util", "file:src/app/util.py"},
		{"relative package itself", "src/app/core.py", ".", "file:src/app/__init__.py"},
		{"relative name that is a submodule", "src/app/core.py", ".util", "file:src/app/util.py"},
		{"relative parent level", "src/app/sub/leaf.py", "..core", "file:src/app/core.py"},
		{"relative subpackage init", "src/app/core.py", ".sub", "file:src/app/sub/__init__.py"},
		{"absolute in src layout", "main.py", "app.core", "file:src/app/core.py"},
		{"absolute package init", "main.py", "app", "file:src/app/__init__.py"},
		{"absolute in nested project root", "backend/svc/api.py", "svc.models.user", "file:backend/svc/models/user.py"},
		{"__init__ re-export package", "backend/svc/api.py", "svc.models", "file:backend/svc/models/__init__.py"},
		{"repo root module", "scripts/run.py", "top", "file:top.py"},
		{"script directory sibling", "scripts/run.py", "helper", "file:scripts/helper.py"},
		{"stdlib is external", "main.py", "os.path", ""},
		{"third party is external", "main.py", "fastapi", ""},
		{"missing module", "main.py", "app.nothing", ""},
		{"sibling name inside a package is not implicit", "src/app/core.py", "util", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := resolvePythonImport(tc.src, tc.spec, files, roots)
			assert.Equal(t, tc.want != "", ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
