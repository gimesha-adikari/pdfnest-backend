package report

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"pdfnest-backend/internal/analyzer/engine"
)

func fullBriefResult() *engine.CanonicalAnalysisResult {
	def := "8080"
	res := engine.NewEmptyCanonicalResult("analysis-1", "demo", engine.SourceTypeZip)
	res.Provenance.SourceArtifactSha256 = "0123456789abcdef0123456789abcdef"
	res.Metrics = engine.AnalysisMetrics{TotalFiles: 120, IncludedFiles: 100, TotalBytes: 3 * 1024 * 1024, LinesOfCode: 9000,
		Languages: []engine.LanguageMetric{{Name: "Go", Percentage: 70.2, Bytes: 700}, {Name: "TypeScript", Percentage: 29.8, Bytes: 298}}}
	res.Technologies = []engine.TechnologyItem{
		{Name: "Fiber", Category: "framework"}, {Name: "PostgreSQL", Category: "database"},
		{Name: "Next.js", Category: "framework"},
	}
	res.Setup = engine.SetupInfo{
		Prerequisites:   []string{"Go 1.26"},
		InstallCommands: []engine.SetupCommand{{Label: "deps", Cmd: "go mod download", Source: "go.mod"}},
		RunCommands:     []engine.SetupCommand{{Label: "run", Cmd: "go run .", Source: "go.mod"}},
	}
	res.Routes = []engine.ApiRouteItem{
		{Method: "GET", Path: "/api/users"}, {Method: "POST", Path: "/api/users"}, {Method: "GET", Path: "/api/orders/:id"},
		{Method: "GET", Path: "/health", PathRelative: true},
	}
	res.Environment.Variables = []engine.EnvironmentVariable{
		{Name: "JWT_SECRET", Status: "required", InferredType: engine.EnvVarSecret, Exposure: "server"},
		{Name: "PORT", Status: "optional", DefaultValue: &def, Exposure: "server"},
		{Name: "NEXT_PUBLIC_API_URL", Status: "unknown", Exposure: "browser-public"},
		{Name: "DEPLOY_KEY", Status: "unknown", Exposure: "ci"},
	}
	res.Deployment = engine.DeploymentInfo{DockerfilePaths: []string{"Dockerfile"}}
	res.Warnings = []string{"route detection skipped 1 source file(s) larger than 512 KB"}
	res.Graph = map[string]any{"entities": []map[string]any{
		{"id": "symbol:cmd/api/main.go:main", "kind": "symbol", "name": "main", "path": "cmd/api/main.go"},
		{"id": "file:manage.py", "kind": "file", "name": "manage.py", "path": "manage.py"},
		{"id": "symbol:x_test.go:main", "kind": "symbol", "name": "main", "path": "x_test.go"},
	}}
	res.Intelligence = &engine.IntelligenceAnalysis{
		Architecture: []map[string]any{
			{"entityId": "dir:internal/api", "tier": "Module", "path": "internal/api", "fileCount": 4, "importedBy": 1,
				"dependsOn": []map[string]any{{"targetId": "dir:internal/store", "imports": 5}, {"targetId": "dir:config", "imports": 1}}},
			{"entityId": "dir:internal/store", "tier": "Module", "path": "internal/store", "fileCount": 9, "importedBy": 3},
		},
		Hotspots: []map[string]any{
			{"entityId": "file:internal/store/db.go", "fanIn": 7, "fanOut": 2, "hotspotMetric": 30.5},
			{"entityId": "file:internal/api/h.go", "fanIn": 1, "fanOut": 4, "hotspotMetric": 12.0},
		},
	}
	return res
}

func TestBriefSectionsPresentAndOrdered(t *testing.T) {
	brief, tokens := GenerateBrief(fullBriefResult())
	order := []string{"## Overview", "## How to run", "## Entry points", "## Architecture", "## API surface", "## Environment", "## Key files", "## Analysis notes"}
	last := -1
	for _, h := range order {
		i := strings.Index(brief, h)
		require.GreaterOrEqual(t, i, 0, h)
		assert.Greater(t, i, last, h)
		last = i
	}
	assert.Contains(t, brief, "Go ~70%")
	assert.Contains(t, brief, "- framework: Fiber, Next.js")
	assert.Contains(t, brief, "`go run .` (go.mod)")
	assert.Contains(t, brief, "main (Go): cmd/api/main.go")
	assert.NotContains(t, brief, "x_test.go")
	assert.Contains(t, brief, "entry file: manage.py")
	assert.Contains(t, brief, "manifest: go.mod")
	assert.Contains(t, brief, "- internal/store (Module, 9 files, imported by 3)")
	assert.Contains(t, brief, "internal/api (Module, 4 files, imported by 1) depends on internal/store (5), config (1)")
	assert.Contains(t, brief, "/api/users: 2 routes")
	assert.Contains(t, brief, "- Total: 4 routes")
	assert.Contains(t, brief, "relative to a router")
	assert.Contains(t, brief, "1 required, 1 optional, 2 unknown")
	assert.Contains(t, brief, "- required: JWT_SECRET")
	assert.Contains(t, brief, "- browser-public: NEXT_PUBLIC_API_URL")
	assert.Contains(t, brief, "internal/store/db.go (fan-in 7, fan-out 2)")
	assert.Contains(t, brief, "route detection skipped")
	assert.Contains(t, brief, "contains no secrets and no source code")
	assert.Contains(t, brief, "source 0123456789ab")
	assert.Equal(t, (len(brief)+3)/4, tokens)
	assert.NotContains(t, brief, "Truncated:")
	assert.NotContains(t, brief, "8080") // defaults are never listed
}

func TestBriefOmitsEmptySections(t *testing.T) {
	empty := engine.NewEmptyCanonicalResult("a", "demo", engine.SourceTypeZip)
	brief, _ := GenerateBrief(empty)
	for _, h := range []string{"## Overview", "## How to run", "## Entry points", "## Architecture", "## API surface", "## Environment", "## Key files", "## Analysis notes"} {
		assert.NotContains(t, brief, h)
	}
	assert.Contains(t, brief, "# Repo brief: demo")
	assert.Contains(t, brief, "contains no secrets")

	cases := []struct {
		name   string
		mutate func(r *engine.CanonicalAnalysisResult)
		gone   string
		kept   string
	}{
		{"no routes", func(r *engine.CanonicalAnalysisResult) { r.Routes = nil }, "## API surface", "## Environment"},
		{"no env", func(r *engine.CanonicalAnalysisResult) { r.Environment.Variables = nil }, "## Environment", "## API surface"},
		{"no intelligence", func(r *engine.CanonicalAnalysisResult) { r.Intelligence = nil }, "## Key files", "## Overview"},
		{"no warnings", func(r *engine.CanonicalAnalysisResult) { r.Warnings = nil }, "## Analysis notes", "## Overview"},
		{"no setup", func(r *engine.CanonicalAnalysisResult) {
			r.Setup = engine.SetupInfo{}
			r.Testing = engine.TestingInfo{}
		}, "## How to run", "## Overview"},
		{"no graph", func(r *engine.CanonicalAnalysisResult) { r.Graph = nil }, "main (Go)", "## Overview"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := fullBriefResult()
			tc.mutate(r)
			b, _ := GenerateBrief(r)
			assert.NotContains(t, b, tc.gone)
			assert.Contains(t, b, tc.kept)
		})
	}
}

func TestBriefDeterministic(t *testing.T) {
	a, _ := GenerateBrief(fullBriefResult())
	b, _ := GenerateBrief(fullBriefResult())
	assert.Equal(t, a, b)
	// Reordering inputs does not change the output.
	r := fullBriefResult()
	r.Routes[0], r.Routes[3] = r.Routes[3], r.Routes[0]
	r.Environment.Variables[0], r.Environment.Variables[2] = r.Environment.Variables[2], r.Environment.Variables[0]
	c, _ := GenerateBrief(r)
	assert.Equal(t, a, c)
}

func bigBriefResult() *engine.CanonicalAnalysisResult {
	r := fullBriefResult()
	var comps, hs []map[string]any
	for i := 0; i < 400; i++ {
		comps = append(comps, map[string]any{"entityId": fmt.Sprintf("dir:pkg/mod%03d", i), "tier": "Module", "path": fmt.Sprintf("pkg/mod%03d", i), "fileCount": i + 1, "importedBy": 400 - i})
		hs = append(hs, map[string]any{"entityId": fmt.Sprintf("file:pkg/mod%03d/f.go", i), "fanIn": i, "fanOut": 1, "hotspotMetric": float64(400 - i)})
	}
	r.Intelligence = &engine.IntelligenceAnalysis{Architecture: comps, Hotspots: hs}
	for i := 0; i < 600; i++ {
		r.Routes = append(r.Routes, engine.ApiRouteItem{Method: "GET", Path: fmt.Sprintf("/svc%03d/items", i)})
		r.Environment.Variables = append(r.Environment.Variables, engine.EnvironmentVariable{Name: fmt.Sprintf("REQ_VAR_%04d", i), Status: "required"})
		r.Warnings = append(r.Warnings, fmt.Sprintf("note number %d about a skipped file", i))
	}
	return r
}

func TestBriefSizeCapAndTruncation(t *testing.T) {
	r := bigBriefResult()
	brief, _ := GenerateBrief(r)
	assert.LessOrEqual(t, len(brief), BriefMaxBytes)
	assert.Greater(t, len(brief), BriefMaxBytes*9/10, "unused budget must flow to sections that need it")
	assert.True(t, strings.HasSuffix(brief, "\n"))
	for _, h := range []string{"## Architecture", "## API surface", "## Environment", "## Key files", "## Analysis notes"} {
		sec := briefSectionText(brief, h)
		require.NotEmpty(t, sec, h)
		assert.Equal(t, 1, strings.Count(sec, "Truncated: "), h)
	}
	// Highest ranked items are kept, lowest ranked are dropped.
	assert.Contains(t, brief, "pkg/mod000 (Module")
	assert.NotContains(t, brief, "pkg/mod399 (Module")
	// Every line is complete: no line is cut mid-way (each bullet line has balanced parentheses).
	for _, l := range strings.Split(brief, "\n") {
		assert.Equal(t, strings.Count(l, "("), strings.Count(l, ")"), l)
	}
	// A smaller cap truncates more and still respects the limit.
	small, _ := generateBrief(r, 4096)
	assert.LessOrEqual(t, len(small), 4096)
	assert.Contains(t, small, "Truncated: ")
	again, _ := generateBrief(r, 4096)
	assert.Equal(t, small, again)
}

func briefSectionText(brief, header string) string {
	i := strings.Index(brief, header)
	if i < 0 {
		return ""
	}
	rest := brief[i+len(header):]
	if j := strings.Index(rest, "\n## "); j >= 0 {
		rest = rest[:j]
	}
	if j := strings.Index(rest, "\n_This brief"); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

func TestBriefNeverLeaksSecrets(t *testing.T) {
	probes := []string{"fakepw1234", "fakeuser99", "faketoken5678", "fakebearer12345678", "fakequerysecret", "fakeapikeyvalue"}
	r := fullBriefResult()
	secretDefault := "fakeapikeyvalue"
	r.Environment.Variables = append(r.Environment.Variables, engine.EnvironmentVariable{Name: "STRIPE_API_KEY", Status: "required", DefaultValue: &secretDefault, InferredType: engine.EnvVarSecret})
	r.Setup.RunCommands = append(r.Setup.RunCommands,
		engine.SetupCommand{Label: "x", Cmd: "psql postgres://fakeuser99:fakepw1234@db.example.test/app?password=fakequerysecret", Source: "Makefile"},
		engine.SetupCommand{Label: "y", Cmd: "API_TOKEN=faketoken5678 node server.js", Source: "package.json"},
		engine.SetupCommand{Label: "z", Cmd: "curl -H 'Authorization: Bearer fakebearer12345678' http://localhost"},
	)
	r.Warnings = append(r.Warnings, "failed at https://fakeuser99:fakepw1234@host.example.test/x")
	r.Repository.Name = "repo https://fakeuser99:fakepw1234@h/x"
	brief, _ := GenerateBrief(r)
	for _, p := range probes {
		assert.NotContains(t, brief, p, "brief leaked %q", p)
	}
	assert.Contains(t, brief, "<credentials>")
	assert.Contains(t, brief, "API_TOKEN=<redacted>")
	assert.Contains(t, brief, "required: STRIPE_API_KEY") // the name is listed, never the value
	assert.NotContains(t, brief, "\r")
}
