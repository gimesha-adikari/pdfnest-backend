package intelligence

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"pdfnest-backend/internal/analyzer/engine/graph"
)

func addFile(g *graph.RelationshipGraph, path string, size int64) string {
	id := "file:" + path
	_ = g.AddEntity(&graph.GraphEntity{ID: id, Kind: graph.EntityFile, Name: path, Path: path,
		Properties: map[string]any{"category": "SOURCE", "size": size}})
	return id
}

func addDir(g *graph.RelationshipGraph, path string) string {
	id := "dir:" + path
	_ = g.AddEntity(&graph.GraphEntity{ID: id, Kind: graph.EntityDirectory, Name: path, Path: path})
	return id
}

func TestModuleComponentsFromImports(t *testing.T) {
	g := graph.NewRelationshipGraph()
	main := addFile(g, "main.go", 100)
	a1 := addFile(g, "internal/web/routes.go", 100)
	a2 := addFile(g, "internal/web/other.go", 100)
	addFile(g, "internal/lonely/x.go", 100) // no relationship: must not appear
	store := addDir(g, "internal/store")
	addDir(g, ".")
	addDir(g, "internal/web")
	addDir(g, "internal/lonely")
	_ = g.AddEntity(&graph.GraphEntity{ID: "route:GET:/x", Kind: graph.EntityRoute, Name: "/x", Path: "internal/web/routes.go"})

	imp := func(id, from, to string) {
		require.NoError(t, g.AddEdge(&graph.GraphEdge{ID: id, SourceID: from, TargetID: to, Type: graph.RelImports}))
	}
	imp("e1", a1, store)
	imp("e2", a2, store)
	imp("e3", main, "dir:internal/web")

	comps := NewArchitectureEngine(g).Analyze()
	byID := map[string]ArchitectureComponent{}
	for _, c := range comps {
		byID[c.EntityID] = c
	}
	require.Contains(t, byID, "dir:internal/web")
	require.Contains(t, byID, "dir:internal/store")
	require.Contains(t, byID, "dir:.")
	assert.NotContains(t, byID, "dir:internal/lonely")

	web := byID["dir:internal/web"]
	assert.Equal(t, TierAPI, web.Tier) // exposes a route
	assert.Equal(t, 2, web.FileCount)
	assert.Equal(t, []ArchitectureDependency{{TargetID: "dir:internal/store", Imports: 2}}, web.DependsOn)
	assert.Equal(t, 1, web.ImportedBy)
	assert.Equal(t, TierModule, byID["dir:internal/store"].Tier)
	assert.Equal(t, 2, byID["dir:internal/store"].ImportedBy)
}

func TestModuleOf(t *testing.T) {
	tests := map[string]string{
		"main.go":                ".",
		"internal/web/routes.go": "internal/web",
		"internal/x.go":          "internal",
		"cmd/tool/main.go":       "cmd/tool",
		"components/tools/a.tsx": "components/tools",
		"lib/api.ts":             "lib",
		"lib/server/db.ts":       "lib/server",
		"app/(site)/page.tsx":    "app/(site)",
		"scripts/deploy/run.sh":  "scripts",
	}
	for in, want := range tests {
		assert.Equal(t, want, moduleOf(in), in)
	}
}

func TestFlowFollowsHandledByAndStopsWithoutData(t *testing.T) {
	g := graph.NewRelationshipGraph()
	_ = g.AddEntity(&graph.GraphEntity{ID: "route:GET:/a", Kind: graph.EntityRoute, Name: "/a"})
	_ = g.AddEntity(&graph.GraphEntity{ID: "route:GET:/b", Kind: graph.EntityRoute, Name: "/b"})
	_ = g.AddEntity(&graph.GraphEntity{ID: "sym:a.go:H", Kind: graph.EntitySymbol, Name: "H"})
	require.NoError(t, g.AddEdge(&graph.GraphEdge{ID: "e", SourceID: "route:GET:/a", TargetID: "sym:a.go:H", Type: graph.RelHandledBy, Confidence: "STRONGLY_INFERRED"}))

	flows := NewExecutionFlowEngine(g).Analyze()
	require.Len(t, flows, 1) // /b has no resolved handler: no invented flow
	assert.Equal(t, "flow_route:GET:/a", flows[0].ID)
	assert.Equal(t, "Handled By", flows[0].Steps[0].Action)
	assert.Equal(t, "STRONGLY_INFERRED", string(flows[0].Steps[0].Confidence))
}

func TestHotspotsUseImportCouplingAndSize(t *testing.T) {
	g := graph.NewRelationshipGraph()
	big := addFile(g, "big.py", 80*1024)
	small := addFile(g, "small.py", 1024)
	a := addFile(g, "a.go", 100)
	pkg := addDir(g, "internal/core")
	_ = g.AddEntity(&graph.GraphEntity{ID: "route:GET:/x", Kind: graph.EntityRoute})
	require.NoError(t, g.AddEdge(&graph.GraphEdge{ID: "i1", SourceID: a, TargetID: pkg, Type: graph.RelImports}))
	require.NoError(t, g.AddEdge(&graph.GraphEdge{ID: "x1", SourceID: a, TargetID: "route:GET:/x", Type: graph.RelExposes}))

	scores := NewHotspotEngine(g).Analyze()
	require.NotEmpty(t, scores)
	ids := []string{}
	for _, s := range scores {
		ids = append(ids, s.EntityID)
		assert.Greater(t, s.HotspotMetric, 0.0, s.EntityID)
	}
	assert.Contains(t, ids, big)
	assert.Contains(t, ids, small)
	assert.Contains(t, ids, pkg)
	assert.NotContains(t, ids, "route:GET:/x")
	// structural "exposes" does not count as fan-out
	for _, s := range scores {
		if s.EntityID == a {
			assert.Equal(t, 1, s.FanOut)
		}
	}
	assert.Equal(t, big, scores[0].EntityID)
}
