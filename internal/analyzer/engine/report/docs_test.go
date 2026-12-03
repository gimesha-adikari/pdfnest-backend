package report

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"pdfnest-backend/internal/analyzer/engine"
)

func docByPath(docs []engine.DocFile, p string) *engine.DocFile {
	for i := range docs {
		if docs[i].Path == p {
			return &docs[i]
		}
	}
	return nil
}

func fullDocsResult() *engine.CanonicalAnalysisResult {
	res := fullBriefResult()
	h := "ListUsers"
	line := 7
	res.Routes[0].SourceFile = "internal/api/users.go"
	res.Routes[0].LineNumber = &line
	res.Routes[0].InferredHandler = &h
	res.Environment.EnvExample = "# generated\nPORT=\nJWT_SECRET=\n"
	res.Structure = &engine.ProjectStructure{Root: &engine.StructureNode{Type: engine.StructureNodeDir, Children: []*engine.StructureNode{
		{Name: "internal", Type: engine.StructureNodeDir}, {Name: "cmd", Type: engine.StructureNodeDir}, {Name: "main.go", Type: engine.StructureNodeFile},
	}}}
	res.Brief, res.BriefApproxTokens = GenerateBrief(res)
	return res
}

func TestDocsBundleAndNotes(t *testing.T) {
	res := fullDocsResult()
	ds, _ := GenerateDiagrams(res)
	docs := GenerateDocs(res, ds)
	var paths []string
	for _, d := range docs {
		paths = append(paths, d.Path)
	}
	assert.Equal(t, []string{DocReadme, DocArchitecture, DocAPI, DocEnvExample, DocBrief}, paths)
	for _, p := range []string{DocReadme, DocArchitecture, DocAPI} {
		assert.True(t, strings.HasPrefix(docByPath(docs, p).Content, docNote), p)
	}
	readme := docByPath(docs, DocReadme).Content
	for _, want := range []string{"# demo", "Languages: Go, TypeScript", "Frameworks: Fiber, Next.js", "Prerequisites", "`go mod download` (from go.mod)", "Project structure", "`cmd/`", "[`.env.example`](.env.example)", "## API"} {
		assert.Contains(t, readme, want)
	}
	arch := docByPath(docs, DocArchitecture).Content
	assert.Contains(t, arch, "```mermaid\nflowchart LR")
	assert.Contains(t, arch, "`internal/api` depends on `internal/store` (5)")
	assert.Contains(t, arch, "## Key files")
	assert.Contains(t, arch, "`GET /api/users` handled by `ListUsers` (internal/api/users.go:7)")
	api := docByPath(docs, DocAPI).Content
	assert.Contains(t, api, "prefix unresolved")
	assert.Contains(t, api, "| GET | `/api/users` | `ListUsers` | `internal/api/users.go:7` |")
	assert.Contains(t, api, "## Route map")
	assert.Equal(t, res.Environment.EnvExample, docByPath(docs, DocEnvExample).Content)
	assert.Equal(t, res.Brief, docByPath(docs, DocBrief).Content)
}

func TestDocsOmitSectionsWithoutData(t *testing.T) {
	assert.Empty(t, GenerateDocs(engine.NewEmptyCanonicalResult("a", "demo", engine.SourceTypeZip), nil), "nothing detected, no docs")
	assert.Empty(t, GenerateDocs(nil, nil))

	res := engine.NewEmptyCanonicalResult("a", "demo", engine.SourceTypeZip)
	res.Setup.RunCommands = []engine.SetupCommand{{Cmd: "make run"}}
	docs := GenerateDocs(res, nil)
	require.Len(t, docs, 1)
	r := docs[0].Content
	assert.Contains(t, r, "## Setup and run")
	for _, absent := range []string{"What was detected", "Prerequisites", "Project structure", "Environment variables", "## API"} {
		assert.NotContains(t, r, absent)
	}
	assert.Nil(t, docByPath(docs, DocAPI))
	assert.Nil(t, docByPath(docs, DocArchitecture))
	assert.Nil(t, docByPath(docs, DocEnvExample))

	// Routes only: API.md without a Mermaid block of modules; no ARCHITECTURE.md without modules.
	res = routeResult()
	ds, _ := GenerateDiagrams(res)
	docs = GenerateDocs(res, ds)
	assert.NotNil(t, docByPath(docs, DocAPI))
	a := docByPath(docs, DocArchitecture)
	require.NotNil(t, a, "a handler highlight alone still makes a section")
	assert.NotContains(t, a.Content, "## Modules")
	assert.NotContains(t, a.Content, "```mermaid")
	res.Routes[0].InferredHandler = nil
	assert.Nil(t, docByPath(GenerateDocs(res, ds), DocArchitecture), "no modules and no handlers: no ARCHITECTURE.md")
}

func TestDocsRolesOnlyFromArchitecture(t *testing.T) {
	res := fullDocsResult()
	res.Intelligence.Architecture = []map[string]any{
		{"entityId": "dir:internal", "tier": "API", "path": "internal"},
		{"entityId": "dir:cmd", "tier": "Module", "path": "cmd"},
	}
	readme := GenerateDocs(res, nil)[0].Content
	assert.Contains(t, readme, "`internal/` (API)")
	assert.Contains(t, readme, "- `cmd/`\n", "generic Module tier is not a role")
}

func TestDocsCapAndTruncationLines(t *testing.T) {
	res := engine.NewEmptyCanonicalResult("a", "demo", engine.SourceTypeZip)
	for i := 0; i < 6000; i++ {
		res.Routes = append(res.Routes, engine.ApiRouteItem{Method: "GET", Path: fmt.Sprintf("/api/g%d/item/%d", i%5, i), SourceFile: "internal/x/r.go"})
	}
	docs := GenerateDocs(res, nil)
	total := 0
	for _, d := range docs {
		total += len(d.Content)
	}
	assert.LessOrEqual(t, total, DocsMaxBytes)
	api := docByPath(docs, DocAPI).Content
	assert.Regexp(t, `_Truncated: \d+ more lines omitted \(size cap\)_\n$`, api)
	again := GenerateDocs(res, nil)
	assert.Equal(t, docs, again, "deterministic")

	assert.Equal(t, "abc\n", truncateDoc("abc\n", 100))
	assert.Contains(t, truncateDoc(strings.Repeat("line\n", 100), 200), "_Truncated:")
}

func TestDocsNeverLeakHostileOrSecretValues(t *testing.T) {
	res := fullDocsResult()
	res.Repository.Name = "repo postgres://leakuser:leakpass123@h.example.test/db"
	res.Setup.RunCommands = []engine.SetupCommand{{Cmd: "node app.js --db postgres://leakuser:leakpass123@h/db TOKEN=tok-abc-123456", Source: "package.json"}}
	res.Routes = append(res.Routes, engine.ApiRouteItem{Method: "GET", Path: "/api/x?password=qpwd999&a=1", SourceFile: "internal/postgres://leakuser:leakpass123@h/x.go"})
	res.Intelligence.Architecture = []map[string]any{
		{"entityId": "dir:evil", "tier": "Module", "path": "evil```\n| x |<script>", "dependsOn": []map[string]any{{"targetId": "dir:evil```\n| x |<script>", "imports": 1}}},
	}
	res.Brief, _ = GenerateBrief(res)
	ds, _ := GenerateDiagrams(res)
	docs := GenerateDocs(res, ds)
	all := res.Brief
	for _, d := range ds {
		all += d.Mermaid + d.Svg
	}
	for _, d := range docs {
		all += d.Content
	}
	for _, probe := range []string{"leakuser", "leakpass123", "qpwd999", "tok-abc-123456"} {
		assert.NotContains(t, all, probe)
	}
	arch := docByPath(docs, DocArchitecture).Content
	assert.NotContains(t, arch, "<script>\n")
	assert.Equal(t, strings.Count(arch, "```"), strings.Count(arch, "```mermaid")*2, "code fences stay balanced")
}

func TestDocsIgnoreSetupCommandOrder(t *testing.T) {
	a := engine.NewEmptyCanonicalResult("a", "demo", engine.SourceTypeZip)
	a.Setup.RunCommands = []engine.SetupCommand{{Cmd: "go run ./b", Source: "b.go"}, {Cmd: "go run ./a", Source: "a.go"}}
	b := engine.NewEmptyCanonicalResult("a", "demo", engine.SourceTypeZip)
	b.Setup.RunCommands = []engine.SetupCommand{a.Setup.RunCommands[1], a.Setup.RunCommands[0]}
	assert.Equal(t, GenerateDocs(a, nil), GenerateDocs(b, nil))
}
