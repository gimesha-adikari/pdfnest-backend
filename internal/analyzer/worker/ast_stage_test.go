package worker

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/graph"
	"pdfnest-backend/internal/analyzer/engine/intelligence"
	"pdfnest-backend/internal/analyzer/engine/inventory"
)

func zipOf(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		f, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		require.NoError(t, err)
		_, err = f.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	p := filepath.Join(t.TempDir(), "repo.zip")
	require.NoError(t, os.WriteFile(p, buf.Bytes(), 0644))
	return p
}

func runZip(t *testing.T, files map[string]string) *engine.CanonicalAnalysisResult {
	t.Helper()
	job := &AnalyzerJob{JobVersion: JobVersion1, TaskID: "t", SessionID: "s", SourceType: engine.SourceTypeZip, StagedArchivePath: zipOf(t, files)}
	res, err := ExecutePipeline(context.Background(), job, t.TempDir(), nil)
	require.NoError(t, err)
	return res
}

func TestPipelineWiresASTIntoGraphArchitectureAndFlow(t *testing.T) {
	res := runZip(t, map[string]string{
		"go.mod":               "module example.com/app\n\ngo 1.22\n",
		"main.go":              "package main\n\nimport (\n\t\"example.com/app/internal/web\"\n\t\"github.com/gofiber/fiber/v2\"\n)\n\nfunc main() { web.Register(fiber.New()) }\n",
		"internal/web/web.go":  "package web\n\nimport (\n\t\"example.com/app/internal/store\"\n\t\"github.com/gofiber/fiber/v2\"\n)\n\ntype Controller struct{}\n\nfunc (c *Controller) List(ctx *fiber.Ctx) error { return store.Load() }\n\nfunc Register(router fiber.Router) {\n\tctrl := &Controller{}\n\tg := router.Group(\"/items\")\n\tg.Get(\"/list\", ctrl.List)\n}\n",
		"internal/store/db.go": "package store\n\nfunc Load() error { return nil }\n",
		"web/src/a.ts":         "import { b } from './b';\nexport function a() { return b(); }\n",
		"web/src/b.ts":         "export function b() { return 1; }\n",
	})

	require.NotNil(t, res.GraphMetrics)
	edges := map[string]bool{}
	var imports []string
	for _, e := range serialized(t, res).Edges {
		if e.Type == "imports" {
			imports = append(imports, e.SourceID+"->"+e.TargetID)
		}
		edges[string(e.Type)] = true
	}
	assert.ElementsMatch(t, []string{
		"file:main.go->dir:internal/web",
		"file:internal/web/web.go->dir:internal/store",
		"file:web/src/a.ts->file:web/src/b.ts",
	}, imports)
	assert.True(t, edges["handled_by"])

	arch, ok := res.Intelligence.Architecture.([]intelligence.ArchitectureComponent)
	require.True(t, ok)
	deps := map[string][]intelligence.ArchitectureDependency{}
	for _, c := range arch {
		deps[c.EntityID] = c.DependsOn
	}
	assert.Equal(t, []intelligence.ArchitectureDependency{{TargetID: "dir:internal/store", Imports: 1}}, deps["dir:internal/web"])

	flows, ok := res.Intelligence.Flow.([]intelligence.ExecutionFlow)
	require.True(t, ok)
	require.Len(t, flows, 1)
	assert.Equal(t, "flow_route:GET:/items/list", flows[0].ID)
	assert.Equal(t, "sym:internal/web/web.go:Controller.List", flows[0].Steps[0].TargetID)
}

func TestPipelineParseErrorAndOversizeFileBecomeWarningsNotFailure(t *testing.T) {
	res := runZip(t, map[string]string{
		"go.mod":    "module example.com/app\n",
		"ok.go":     "package app\n\nfunc Ok() {}\n",
		"broken.go": "package app\n\nfunc Broken( {\n",
		"huge.js":   "// " + noise(ASTMaxFileBytes+10) + "\nexport const a = 1;\n",
		"secret.js": "const k = 'SUPERSECRETCONTENT';\n",
	})
	require.NotNil(t, res)
	joined := strings.Join(res.Warnings, "\n")
	assert.Contains(t, joined, "could not parse 1 file(s): broken.go")
	assert.Contains(t, joined, "over 512 KB")
	assert.Contains(t, joined, "huge.js")
	assert.NotContains(t, joined, "SUPERSECRETCONTENT")
	assert.NotEmpty(t, res.Graph)
}

func TestASTStageFileCapAndTimeBudgetWarnings(t *testing.T) {
	dir := t.TempDir()
	inv := mustInventory(t, dir, ASTMaxFiles+3)

	out := runASTStage(context.Background(), dir, inv)
	require.NotNil(t, out.Facts)
	assert.Equal(t, ASTMaxFiles, out.Facts.FilesAnalyzed+out.Facts.FilesSkipped)
	assert.Contains(t, strings.Join(out.Warnings, "\n"), "3 more were skipped (file cap)")

	old := astTimeBudget
	astTimeBudget = time.Nanosecond
	defer func() { astTimeBudget = old }()
	out = runASTStage(context.Background(), dir, mustInventory(t, dir, 50))
	assert.Contains(t, strings.Join(out.Warnings, "\n"), "time budget")
}

func TestASTStageSkippedWhenJobDeadlineIsNear(t *testing.T) {
	dir := t.TempDir()
	inv := mustInventory(t, dir, 3)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out := runASTStage(ctx, dir, inv)
	assert.Nil(t, out.Facts)
	assert.Contains(t, strings.Join(out.Warnings, "\n"), "little time left")
}

func TestCapWarnings(t *testing.T) {
	var in []string
	for i := 0; i < MaxResultWarnings+5; i++ {
		in = append(in, fmt.Sprintf("w%d", i))
	}
	in = append(in, "w0", " ")
	out := capWarnings(in)
	assert.Len(t, out, MaxResultWarnings+1)
	assert.Equal(t, "5 more note(s) not shown", out[len(out)-1])
}

func mustInventory(t *testing.T, dir string, n int) *inventory.ScopeInventory {
	t.Helper()
	inv := &inventory.ScopeInventory{}
	for i := 0; i < n; i++ {
		rel := fmt.Sprintf("f%05d.js", i)
		require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte("export const a = 1;\n"), 0644))
		inv.Files = append(inv.Files, inventory.FileEntry{RelPath: rel, Category: inventory.CategorySource, Size: 20})
	}
	return inv
}

func serialized(t *testing.T, res *engine.CanonicalAnalysisResult) *graph.SerializedGraph {
	t.Helper()
	sg, ok := res.Graph.(*graph.SerializedGraph)
	require.True(t, ok)
	return sg
}

// noise returns deterministic, poorly compressible text of n bytes (avoids the zip-bomb ratio guard).
func noise(n int) string {
	r := rand.New(rand.NewSource(7))
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[r.Intn(len(alphabet))]
	}
	return string(b)
}

type failingTransport struct{ t *testing.T }

func (f failingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Errorf("unexpected network call to %s during analysis", r.URL)
	return nil, fmt.Errorf("network disabled")
}

func TestPipelinePythonImportsBecomeGraphEdgesWithoutNetwork(t *testing.T) {
	old := http.DefaultTransport
	http.DefaultTransport = failingTransport{t}
	defer func() { http.DefaultTransport = old }()

	res := runZip(t, map[string]string{
		"pyproject.toml":                  "[project]\nname = \"demo-pkg\"\nrequires-python = \">=3.11\"\n",
		"src/demo_pkg/__init__.py":        "",
		"src/demo_pkg/api/__init__.py":    "",
		"src/demo_pkg/api/views.py":       "\"\"\"import not_real\"\"\"\nimport fastapi\nfrom demo_pkg.engine import core\nfrom ..engine.core import run\n",
		"src/demo_pkg/engine/__init__.py": "from .core import run\n",
		"src/demo_pkg/engine/core.py":     "import os\n\ndef run():\n    return os.getcwd()\n",
		"main.py":                         "from demo_pkg.api import views\n",
	})

	var imports []string
	for _, e := range serialized(t, res).Edges {
		if e.Type == "imports" {
			imports = append(imports, e.SourceID+"->"+e.TargetID)
		}
	}
	assert.ElementsMatch(t, []string{
		"file:main.py->file:src/demo_pkg/api/__init__.py",
		"file:main.py->file:src/demo_pkg/api/views.py",
		"file:src/demo_pkg/api/views.py->file:src/demo_pkg/engine/__init__.py",
		"file:src/demo_pkg/api/views.py->file:src/demo_pkg/engine/core.py",
		"file:src/demo_pkg/engine/__init__.py->file:src/demo_pkg/engine/core.py",
	}, imports)

	arch, ok := res.Intelligence.Architecture.([]intelligence.ArchitectureComponent)
	require.True(t, ok)
	byID := map[string]intelligence.ArchitectureComponent{}
	for _, c := range arch {
		byID[c.EntityID] = c
	}
	api, ok := byID["dir:src/demo_pkg/api"]
	require.True(t, ok, "api sub-package should be its own module")
	assert.Equal(t, []intelligence.ArchitectureDependency{{TargetID: "dir:src/demo_pkg/engine", Imports: 2}}, api.DependsOn)
	assert.Empty(t, res.Warnings)
}
