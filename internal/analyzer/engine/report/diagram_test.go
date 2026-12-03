package report

import (
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"pdfnest-backend/internal/analyzer/engine"
)

func archResult(comps ...map[string]any) *engine.CanonicalAnalysisResult {
	res := engine.NewEmptyCanonicalResult("a", "demo", engine.SourceTypeZip)
	list := make([]map[string]any, 0, len(comps))
	list = append(list, comps...)
	res.Intelligence = &engine.IntelligenceAnalysis{Architecture: list}
	return res
}

func mod(path string, deps ...any) map[string]any {
	var d []map[string]any
	for i := 0; i+1 < len(deps); i += 2 {
		d = append(d, map[string]any{"targetId": "dir:" + deps[i].(string), "imports": deps[i+1]})
	}
	return map[string]any{"entityId": "dir:" + path, "tier": "Module", "path": path, "dependsOn": d}
}

func manyModules(n int) *engine.CanonicalAnalysisResult {
	var comps []map[string]any
	for i := 0; i < n; i++ {
		dir := "internal"
		if i%2 == 1 {
			dir = "pkg"
		}
		comps = append(comps, mod(fmt.Sprintf("%s/m%03d", dir, i), fmt.Sprintf("%s/m%03d", dir, (i+1)%n), i%7+1))
	}
	return archResult(comps...)
}

func byID(ds []engine.Diagram, id string) *engine.Diagram {
	for i := range ds {
		if ds[i].ID == id {
			return &ds[i]
		}
	}
	return nil
}

var forbiddenSVGElements = map[string]bool{"script": true, "foreignObject": true, "image": true, "style": true, "a": true, "use": true, "iframe": true, "object": true, "embed": true}

// assertSafeSVG parses the SVG and fails on any forbidden element or attribute.
func assertSafeSVG(t *testing.T, svg string) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(svg))
	elements := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		require.NoError(t, err, "SVG must be well-formed")
		if se, ok := tok.(xml.StartElement); ok {
			elements++
			assert.False(t, forbiddenSVGElements[se.Name.Local], "forbidden element <%s>", se.Name.Local)
			for _, a := range se.Attr {
				n := strings.ToLower(a.Name.Local)
				assert.False(t, strings.HasPrefix(n, "on"), "event handler attribute %s", n)
				assert.NotEqual(t, "href", n)
				assert.NotContains(t, strings.ToLower(a.Value), "javascript:")
				assert.NotContains(t, strings.ToLower(a.Value), "url(http")
				if a.Name.Local != "xmlns" {
					assert.NotContains(t, a.Value, "://", "attribute %s must not reference a URL", n)
				}
			}
		}
	}
	assert.Greater(t, elements, 0)
}

var mermaidLine = regexp.MustCompile(`^(flowchart LR|  n\d+\["[^"]*"\]|  n\d+ -->\|\d+\| n\d+)$`)

func assertSafeMermaid(t *testing.T, m string) {
	t.Helper()
	lines := strings.Split(strings.TrimRight(m, "\n"), "\n")
	require.NotEmpty(t, lines)
	for _, l := range lines {
		assert.Regexp(t, mermaidLine, l, "unexpected Mermaid line %q", l)
	}
	assert.NotContains(t, m, "%%")
	assert.NotContains(t, m, "`")
	assert.NotContains(t, m, "<")
	assert.NotContains(t, m, "javascript:")
}

func TestArchitectureDiagramCases(t *testing.T) {
	cases := []struct {
		name      string
		res       *engine.CanonicalAnalysisResult
		wantNil   bool
		nodes     int
		edges     int
		truncNote bool
	}{
		{"empty result", engine.NewEmptyCanonicalResult("a", "d", engine.SourceTypeZip), true, 0, 0, false},
		{"no modules", archResult(), true, 0, 0, false},
		{"single node", archResult(mod("cmd/api")), false, 1, 0, false},
		{"two nodes one edge", archResult(mod("a", "b", 3), mod("b")), false, 2, 1, false},
		{"cycle", archResult(mod("a", "b", 2), mod("b", "c", 1), mod("c", "a", 4)), false, 3, 3, false},
		{"edge to unknown module is dropped", archResult(mod("a", "ghost", 2)), false, 1, 0, false},
		{"over node cap collapses", manyModules(63), false, DiagramMaxNodes, -1, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ds, warns := GenerateDiagrams(c.res)
			assert.Empty(t, warns)
			d := byID(ds, "architecture")
			if c.wantNil {
				assert.Nil(t, d, "no data, no diagram")
				return
			}
			require.NotNil(t, d)
			assertSafeMermaid(t, d.Mermaid)
			assertSafeSVG(t, d.Svg)
			nodes := strings.Count(d.Mermaid, "[\"")
			assert.LessOrEqual(t, nodes, DiagramMaxNodes)
			if c.edges >= 0 {
				assert.Equal(t, c.nodes, nodes)
				assert.Equal(t, c.edges, strings.Count(d.Mermaid, "-->"))
			}
			assert.Equal(t, c.truncNote, d.TruncatedNote != "")
		})
	}
}

func TestCollapseNamesParentsAndAggregatesEdges(t *testing.T) {
	res := manyModules(63)
	built := buildDiagrams(res)
	require.Len(t, built, 1)
	b := built[0]
	assert.Equal(t, 63, b.Stats.NodesBefore)
	assert.LessOrEqual(t, b.Stats.NodesAfter, DiagramMaxNodes)
	assert.Contains(t, b.Mermaid, "more in pkg/")
	assert.Contains(t, b.TruncatedNote, "of 63 modules")
	// Collapsed counts add up: kept + collapsed members = 63.
	total := 0
	for _, n := range b.graph.Nodes {
		if n.Kind != kindCollapsed {
			total++
			continue
		}
		var k int
		_, err := fmt.Sscanf(n.Label, "+%d more", &k)
		require.NoError(t, err)
		total += k
	}
	assert.Equal(t, 63, total)
	ids := map[string]bool{}
	for _, n := range b.graph.Nodes {
		ids[n.ID] = true
	}
	for _, e := range b.graph.Edges {
		assert.True(t, ids[e.From] && ids[e.To], "edge endpoints must exist")
		assert.NotEqual(t, e.From, e.To)
	}
}

func TestEdgeCapAddsNote(t *testing.T) {
	var comps []map[string]any
	for i := 0; i < 30; i++ {
		var deps []any
		for j := 0; j < 30; j++ {
			if j != i {
				deps = append(deps, fmt.Sprintf("m%02d", j), 1+(i+j)%5)
			}
		}
		comps = append(comps, mod(fmt.Sprintf("m%02d", i), deps...))
	}
	b := buildDiagrams(archResult(comps...))[0]
	assert.Equal(t, 30*29, b.Stats.EdgesBefore)
	assert.Equal(t, DiagramMaxEdges, b.Stats.EdgesAfter)
	assert.Contains(t, b.TruncatedNote, "edge cap")
	assert.Equal(t, DiagramMaxEdges, strings.Count(b.Mermaid, "-->"))
}

func routeResult() *engine.CanonicalAnalysisResult {
	res := engine.NewEmptyCanonicalResult("a", "demo", engine.SourceTypeZip)
	h := "ListUsers"
	line := 12
	res.Routes = []engine.ApiRouteItem{
		{Method: "GET", Path: "/api/users", SourceFile: "internal/users/routes.go", LineNumber: &line, InferredHandler: &h},
		{Method: "POST", Path: "/api/users", SourceFile: "internal/users/routes.go"},
		{Method: "GET", Path: "/api/orders/:id", SourceFile: "internal/orders/routes.go"},
		{Method: "GET", Path: "/health", SourceFile: "main.go", PathRelative: true},
		{Method: "GET", Path: "/api/users/:id/extra"},
	}
	return res
}

func TestRouteMapGroupsAndUnresolvedPrefix(t *testing.T) {
	ds, _ := GenerateDiagrams(routeResult())
	d := byID(ds, "api-routes")
	require.NotNil(t, d)
	assertSafeMermaid(t, d.Mermaid)
	assertSafeSVG(t, d.Svg)
	assert.Contains(t, d.Mermaid, "/api/users · 3 routes")
	assert.Contains(t, d.Mermaid, "/api/orders · 1 route")
	assert.Contains(t, d.Mermaid, "/health · 1 route · prefix unresolved")
	assert.Contains(t, d.Svg, "GET /api/users")
	assert.Contains(t, d.Svg, "prefix unresolved")
	assert.Contains(t, d.Mermaid, "internal/users")
	// A route without a source file adds no handler link and no invented node.
	assert.NotContains(t, d.Mermaid, "extra")
}

func TestRouteMapOmittedWithoutRoutes(t *testing.T) {
	ds, _ := GenerateDiagrams(manyModules(3))
	assert.Nil(t, byID(ds, "api-routes"))
	assert.NotNil(t, byID(ds, "architecture"))
}

func TestRouteMapOverCapCollapses(t *testing.T) {
	res := engine.NewEmptyCanonicalResult("a", "demo", engine.SourceTypeZip)
	for i := 0; i < 70; i++ {
		res.Routes = append(res.Routes, engine.ApiRouteItem{Method: "GET", Path: fmt.Sprintf("/g%03d/x", i), SourceFile: fmt.Sprintf("internal/h%02d/r.go", i%20)})
	}
	b := buildDiagrams(res)[0]
	assert.LessOrEqual(t, b.Stats.NodesAfter, DiagramMaxNodes)
	assert.Less(t, b.Stats.NodesAfter, b.Stats.NodesBefore)
	assert.NotEmpty(t, b.TruncatedNote)
	assertSafeMermaid(t, b.Mermaid)
	assertSafeSVG(t, b.Svg)
}

func TestDiagramsAreByteDeterministic(t *testing.T) {
	for _, res := range []*engine.CanonicalAnalysisResult{manyModules(63), routeResult(), archResult(mod("a", "b", 2), mod("b", "a", 3))} {
		a, _ := GenerateDiagrams(res)
		b, _ := GenerateDiagrams(res)
		require.Equal(t, len(a), len(b))
		for i := range a {
			assert.Equal(t, a[i], b[i])
		}
	}
}

func TestHostileLabelsAreNeutralised(t *testing.T) {
	hostile := []string{
		`evil"]; click n0 "javascript:alert(1)`,
		"back`tick``` fence",
		"pct %% directive %%{init: {}}%%",
		"new\nline\r\nclick n1 href \"http://x\"",
		"<script>alert(1)</script>",
		"<foreignObject><img src=x onerror=alert(1)></foreignObject>",
		"click callback href",
		"a[b]{c}(d)|e|f;g#h&i\\j",
		strings.Repeat("very-long-segment/", 80),
		"postgres://leakuser:leakpass123@db.example.test/app",
	}
	var comps []map[string]any
	var routes []engine.ApiRouteItem
	for i, h := range hostile {
		comps = append(comps, mod(h, hostile[(i+1)%len(hostile)], 2))
		routes = append(routes, engine.ApiRouteItem{Method: "GET", Path: "/" + h, SourceFile: h + "/x.go"})
	}
	res := archResult(comps...)
	res.Routes = routes
	ds, _ := GenerateDiagrams(res)
	require.Len(t, ds, 2)
	for _, d := range ds {
		assertSafeMermaid(t, d.Mermaid)
		assertSafeSVG(t, d.Svg)
		assert.NotContains(t, d.Mermaid, "leakpass123")
		assert.NotContains(t, d.Svg, "leakpass123")
		assert.NotContains(t, d.Svg, "<script")
		assert.NotContains(t, d.Svg, "<foreignObject")
		for _, l := range strings.Split(d.Mermaid, "\n") {
			assert.False(t, regexp.MustCompile(`^\s*(click|href|call|style|class)\b`).MatchString(l), l)
		}
	}
	for _, n := range buildDiagrams(res)[0].graph.Nodes {
		assert.LessOrEqual(t, len([]rune(n.Label)), diagramLabelMax)
	}
}

func TestDiagLabelTruncatesWithEllipsis(t *testing.T) {
	got := diagLabel(strings.Repeat("x", 200), 20)
	assert.Equal(t, 20, len([]rune(got)))
	assert.True(t, strings.HasSuffix(got, "…"))
	assert.Equal(t, "· click me", diagLabel("click me", 48))
}

func TestSVGSizeCappedViaViewBox(t *testing.T) {
	// A long chain is wide; the width/height attributes are capped, the viewBox keeps the geometry.
	var comps []map[string]any
	for i := 0; i < 40; i++ {
		comps = append(comps, mod(fmt.Sprintf("internal/module-number-%02d", i), fmt.Sprintf("internal/module-number-%02d", i+1), 1))
	}
	d := buildDiagrams(archResult(comps...))[0]
	m := regexp.MustCompile(`viewBox="0 0 (\d+) (\d+)" width="(\d+)" height="(\d+)"`).FindStringSubmatch(d.Svg)
	require.Len(t, m, 5)
	var vw, vh, w, h int
	fmt.Sscan(m[1], &vw)
	fmt.Sscan(m[2], &vh)
	fmt.Sscan(m[3], &w)
	fmt.Sscan(m[4], &h)
	assert.LessOrEqual(t, w, svgMaxAttr)
	assert.LessOrEqual(t, h, svgMaxAttr)
	assert.InDelta(t, float64(vw)/float64(vh), float64(w)/float64(h), 0.2)
	assert.Contains(t, d.Svg, `<rect x="0" y="0"`) // opaque background
	assert.Contains(t, d.Svg, `fill="#ffffff"`)
}

func TestLayersFollowLongestPathAndBreakCycles(t *testing.T) {
	g := dGraph{
		Nodes: []dNode{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}},
		Edges: []dEdge{{"a", "b", 1}, {"b", "c", 1}, {"a", "c", 1}, {"c", "a", 1}, {"d", "c", 1}},
	}
	layers, back := layerAssign(g)
	assert.Equal(t, []int{0, 1, 2, 0}, layers) // a=0, b=1, c=2 (longest path), d=0
	assert.True(t, back[[2]int{2, 0}], "c->a closes a cycle and is the back edge")
}

func lumHex(h string) float64 {
	var r, g, b int
	fmt.Sscanf(h, "#%02x%02x%02x", &r, &g, &b)
	f := func(v int) float64 {
		x := float64(v) / 255
		if x <= 0.03928 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*f(r) + 0.7152*f(g) + 0.0722*f(b)
}

func contrast(a, b string) float64 {
	x, y := lumHex(a), lumHex(b)
	if x < y {
		x, y = y, x
	}
	return (x + 0.05) / (y + 0.05)
}

func TestSVGPaletteContrast(t *testing.T) {
	for kind, st := range svgKinds {
		assert.GreaterOrEqual(t, contrast(st.text, st.fill), 4.5, "%s text on fill", kind)
	}
	assert.GreaterOrEqual(t, contrast(svgEdgeLabel, svgLabelFill), 4.5)
	assert.GreaterOrEqual(t, contrast(svgLegendText, svgBackground), 4.5)
}

func TestDiagramByteCapDropsSVGBeforeMermaid(t *testing.T) {
	ds := []engine.Diagram{
		{ID: "architecture", Mermaid: strings.Repeat("m", 100), Svg: strings.Repeat("s", 500)},
		{ID: "api-routes", Mermaid: strings.Repeat("m", 100), Svg: strings.Repeat("s", 500)},
	}
	out, warns := capDiagramBytes(append([]engine.Diagram(nil), ds...), 900)
	require.Len(t, out, 2)
	assert.NotEmpty(t, out[0].Svg)
	assert.Empty(t, out[1].Svg)
	assert.NotEmpty(t, out[1].Mermaid)
	assert.Len(t, warns, 1)

	out, warns = capDiagramBytes(append([]engine.Diagram(nil), ds...), 250)
	for _, d := range out {
		assert.Empty(t, d.Svg)
	}
	assert.LessOrEqual(t, diagramBytes(out), 250)
	assert.NotEmpty(t, warns)
	out, _ = capDiagramBytes(append([]engine.Diagram(nil), ds...), 150)
	assert.Len(t, out, 1)
	assert.NotEmpty(t, out[0].Mermaid)
}
