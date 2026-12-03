package report

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"pdfnest-backend/internal/analyzer/engine"
)

// Diagram caps. All diagrams are deterministic: the same result yields byte-identical output.
const (
	// DiagramMaxNodes is the most nodes a diagram shows; the rest collapse into "+N more" nodes.
	DiagramMaxNodes = 40
	// DiagramMaxEdges is the most edges a diagram shows (highest counts first).
	DiagramMaxEdges = 120
	// DiagramMaxBytes caps the total Mermaid plus SVG text of all diagrams.
	DiagramMaxBytes = 150 * 1024

	diagramLabelMax   = 48
	routeExampleLines = 3
)

// Node kinds drive the SVG palette.
const (
	kindModule         = "module"
	kindGroup          = "group"
	kindGroupRelative  = "group-relative"
	kindCollapsed      = "collapsed"
	collapsedGroupsKey = "\x00groups"
)

type dNode struct {
	ID     string // stable sort key
	Label  string // already sanitized
	Kind   string
	Parent string   // directory used to collapse overflow nodes
	Lines  []string // extra sanitized lines (SVG only)
	rank   int
}

type dEdge struct {
	From, To string
	Count    int
}

type dGraph struct {
	Nodes []dNode
	Edges []dEdge
}

// DiagramStats reports sizes before and after the caps (used by tests and verification).
type DiagramStats struct {
	NodesBefore, NodesAfter int
	EdgesBefore, EdgesAfter int
}

type builtDiagram struct {
	engine.Diagram
	Stats DiagramStats
	graph dGraph
}

// ---- sanitizing ----

var reScriptScheme = regexp.MustCompile(`(?i)\b(javascript|vbscript)\s*:`)

var reDirective = regexp.MustCompile(`(?i)^\s*(click|href|call|callback|style|classdef|class|linkstyle|subgraph|end|direction|accTitle|accDescr)\b`)

// diagLabel makes a repository-derived string safe for both SVG text and Mermaid labels: credentials are
// masked, control characters and line breaks removed, and every character that could break Mermaid
// syntax or open markup is replaced. Long labels are truncated with an ellipsis.
func diagLabel(s string, max int) string {
	s = briefScrub(s, 0)
	s = strings.Map(func(r rune) rune {
		switch r {
		case '"', '`':
			return '\''
		case '[', '{':
			return '('
		case ']', '}':
			return ')'
		case '<', '>', '|', '\\', '#', ';', '%', '&', ' ', ' ':
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = reScriptScheme.ReplaceAllString(s, "$1 ")
	s = strings.Join(strings.Fields(s), " ")
	if reDirective.MatchString(s) {
		s = "· " + s
	}
	if max > 0 && utf8.RuneCountInString(s) > max {
		r := []rune(s)
		s = strings.TrimSpace(string(r[:max-1])) + "…"
	}
	return s
}

// moduleOfPath mirrors the analyzer's module rule: the first directory, or the first two when the
// first is a generic container such as internal/ or src/. Root files map to ".".
func moduleOfPath(filePath string) string {
	segs := strings.Split(strings.Trim(filePath, "/"), "/")
	if len(segs) <= 1 {
		return "."
	}
	switch segs[0] {
	case "internal", "src", "app", "lib", "pkg", "packages", "apps", "cmd", "services", "modules", "components":
		if len(segs) > 2 {
			return segs[0] + "/" + segs[1]
		}
	}
	return segs[0]
}

func parentDir(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i+1]
	}
	return ""
}

// ---- collapse ----

// collapseGraph applies the node and edge caps. The highest-ranked nodes are kept; the rest collapse
// into one node per parent directory (named "+N more in <dir>/"), with edges aggregated onto them.
func collapseGraph(g dGraph, maxNodes, maxEdges int) (dGraph, DiagramStats, bool, bool) {
	st := DiagramStats{NodesBefore: len(g.Nodes), EdgesBefore: len(g.Edges)}
	nodes := append([]dNode(nil), g.Nodes...)

	incident := map[string]int{}
	for _, e := range g.Edges {
		incident[e.From] += e.Count
		incident[e.To] += e.Count
	}
	for i := range nodes {
		nodes[i].rank += incident[nodes[i].ID]
	}
	sort.SliceStable(nodes, func(i, j int) bool {
		if nodes[i].rank != nodes[j].rank {
			return nodes[i].rank > nodes[j].rank
		}
		return nodes[i].ID < nodes[j].ID
	})

	collapsedNodes := false
	remap := map[string]string{}
	var out []dNode
	if len(nodes) <= maxNodes {
		out = nodes
	} else {
		collapsedNodes = true
		k := maxNodes
		parents := func(rest []dNode) int {
			seen := map[string]bool{}
			for _, n := range rest {
				seen[collapseKey(n)] = true
			}
			return len(seen)
		}
		for k > 0 && k+parents(nodes[k:]) > maxNodes {
			k--
		}
		rest := nodes[k:]
		single := k+parents(rest) > maxNodes // too many distinct parents: one node per kind
		out = append(out, nodes[:k]...)
		type bucket struct {
			key   string
			kind  string
			count int
		}
		buckets := map[string]*bucket{}
		var order []string
		for _, n := range rest {
			key := collapseKey(n)
			if single {
				key = "\x01" + n.Kind
			}
			b := buckets[key]
			if b == nil {
				b = &bucket{key: key, kind: n.Kind}
				buckets[key] = b
				order = append(order, key)
			}
			b.count++
			remap[n.ID] = "more:" + key
		}
		sort.Strings(order)
		for _, key := range order {
			b := buckets[key]
			label := fmt.Sprintf("+%d more in %s", b.count, diagLabel(displayParent(key), 36))
			if key == collapsedGroupsKey || strings.HasPrefix(key, "\x01group") {
				label = fmt.Sprintf("+%d more route groups", b.count)
			} else if strings.HasPrefix(key, "\x01") {
				label = fmt.Sprintf("+%d more modules", b.count)
			}
			out = append(out, dNode{ID: "more:" + key, Label: label, Kind: kindCollapsed, Parent: key, rank: 0})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	agg := map[[2]string]int{}
	for _, e := range g.Edges {
		from, to := e.From, e.To
		if r, ok := remap[from]; ok {
			from = r
		}
		if r, ok := remap[to]; ok {
			to = r
		}
		if from == to {
			continue
		}
		agg[[2]string{from, to}] += e.Count
	}
	edges := make([]dEdge, 0, len(agg))
	for k, c := range agg {
		edges = append(edges, dEdge{From: k[0], To: k[1], Count: c})
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].Count != edges[j].Count {
			return edges[i].Count > edges[j].Count
		}
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		return edges[i].To < edges[j].To
	})
	cappedEdges := false
	if len(edges) > maxEdges {
		edges = edges[:maxEdges]
		cappedEdges = true
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		return edges[i].To < edges[j].To
	})
	st.NodesAfter, st.EdgesAfter = len(out), len(edges)
	return dGraph{Nodes: out, Edges: edges}, st, collapsedNodes, cappedEdges
}

func collapseKey(n dNode) string {
	if n.Kind == kindGroup || n.Kind == kindGroupRelative {
		return collapsedGroupsKey
	}
	return n.Parent
}

func displayParent(key string) string {
	if key == "" {
		return "the repository root"
	}
	return key
}

func collapseNote(noun string, st DiagramStats, collapsed, capped bool) string {
	var parts []string
	if collapsed {
		parts = append(parts, fmt.Sprintf("Showing %d of %d %s; the rest are collapsed into \"+N more\" nodes.", st.NodesAfter, st.NodesBefore, noun))
	}
	if capped {
		parts = append(parts, fmt.Sprintf("Showing the %d strongest of the connections between the shown nodes (edge cap %d).", st.EdgesAfter, DiagramMaxEdges))
	}
	return strings.Join(parts, " ")
}

// ---- Mermaid ----

func renderMermaid(g dGraph) string {
	ids := make(map[string]string, len(g.Nodes))
	var sb strings.Builder
	sb.WriteString("flowchart LR\n")
	for i, n := range g.Nodes {
		id := fmt.Sprintf("n%d", i)
		ids[n.ID] = id
		fmt.Fprintf(&sb, "  %s[\"%s\"]\n", id, n.Label)
	}
	for _, e := range g.Edges {
		fmt.Fprintf(&sb, "  %s -->|%d| %s\n", ids[e.From], e.Count, ids[e.To])
	}
	return sb.String()
}

// ---- builders ----

func buildArchitectureGraph(res *engine.CanonicalAnalysisResult) (dGraph, bool) {
	var g dGraph
	if res.Intelligence == nil {
		return g, false
	}
	var comps []briefArchComponent
	if !decodeInto(res.Intelligence.Architecture, &comps) {
		return g, false
	}
	have := map[string]bool{}
	for _, c := range comps {
		if c.Path != "" {
			have[c.Path] = true
		}
	}
	for _, c := range comps {
		if c.Path == "" {
			continue
		}
		g.Nodes = append(g.Nodes, dNode{ID: c.Path, Label: diagLabel(c.Path, diagramLabelMax), Kind: kindModule, Parent: parentDir(c.Path)})
		for _, d := range c.DependsOn {
			to := stripEntityPrefix(d.TargetID)
			if d.Imports > 0 && have[to] && to != c.Path {
				g.Edges = append(g.Edges, dEdge{From: c.Path, To: to, Count: d.Imports})
			}
		}
	}
	sort.SliceStable(g.Nodes, func(i, j int) bool { return g.Nodes[i].ID < g.Nodes[j].ID })
	// Duplicate paths would break node identity; keep the first.
	dedup := g.Nodes[:0]
	for i, n := range g.Nodes {
		if i == 0 || n.ID != g.Nodes[i-1].ID {
			dedup = append(dedup, n)
		}
	}
	g.Nodes = dedup
	return g, len(g.Nodes) > 0
}

type routeGroupInfo struct {
	prefix   string
	relative bool
	routes   []engine.ApiRouteItem
}

// groupRoutes groups routes by their resolved prefix. Routes whose mount prefix is not visible
// (PathRelative) are grouped separately and marked as unresolved.
func groupRoutes(routes []engine.ApiRouteItem) []*routeGroupInfo {
	byKey := map[string]*routeGroupInfo{}
	for _, r := range routes {
		key := routeGroup(r.Path)
		if r.PathRelative {
			key += "\x00relative"
		}
		g := byKey[key]
		if g == nil {
			g = &routeGroupInfo{prefix: routeGroup(r.Path), relative: r.PathRelative}
			byKey[key] = g
		}
		g.routes = append(g.routes, r)
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*routeGroupInfo, 0, len(keys))
	for _, k := range keys {
		g := byKey[k]
		sort.SliceStable(g.routes, func(i, j int) bool {
			a, b := g.routes[i], g.routes[j]
			if a.Path != b.Path {
				return a.Path < b.Path
			}
			if a.Method != b.Method {
				return a.Method < b.Method
			}
			return a.SourceFile < b.SourceFile
		})
		out = append(out, g)
	}
	return out
}

func (g *routeGroupInfo) key() string {
	if g.relative {
		return "grp:" + g.prefix + " (unresolved)"
	}
	return "grp:" + g.prefix
}

func (g *routeGroupInfo) title() string {
	n := len(g.routes)
	word := "routes"
	if n == 1 {
		word = "route"
	}
	t := fmt.Sprintf("%s · %d %s", diagLabel(g.prefix, 30), n, word)
	if g.relative {
		t += " · prefix unresolved"
	}
	return t
}

func buildRouteGraph(res *engine.CanonicalAnalysisResult) (dGraph, bool) {
	var g dGraph
	if len(res.Routes) == 0 {
		return g, false
	}
	groups := groupRoutes(res.Routes)
	modules := map[string]bool{}
	edgeCount := map[[2]string]int{}
	for _, grp := range groups {
		kind := kindGroup
		if grp.relative {
			kind = kindGroupRelative
		}
		n := dNode{ID: grp.key(), Label: grp.title(), Kind: kind, rank: len(grp.routes)}
		for i, r := range grp.routes {
			if i >= routeExampleLines {
				n.Lines = append(n.Lines, fmt.Sprintf("+%d more", len(grp.routes)-routeExampleLines))
				break
			}
			n.Lines = append(n.Lines, diagLabel(strings.ToUpper(r.Method)+" "+r.Path, 40))
		}
		g.Nodes = append(g.Nodes, n)
		for _, r := range grp.routes {
			if r.SourceFile == "" {
				continue
			}
			m := moduleOfPath(r.SourceFile)
			modules[m] = true
			edgeCount[[2]string{n.ID, "dir:" + m}]++
		}
	}
	for m := range modules {
		g.Nodes = append(g.Nodes, dNode{ID: "dir:" + m, Label: diagLabel(m, diagramLabelMax), Kind: kindModule, Parent: parentDir(m)})
	}
	for k, c := range edgeCount {
		g.Edges = append(g.Edges, dEdge{From: k[0], To: k[1], Count: c})
	}
	sort.SliceStable(g.Nodes, func(i, j int) bool { return g.Nodes[i].ID < g.Nodes[j].ID })
	return g, true
}

// buildDiagrams builds every diagram that has data. Absent data yields no diagram.
func buildDiagrams(res *engine.CanonicalAnalysisResult) []builtDiagram {
	var out []builtDiagram
	if res == nil {
		return nil
	}
	if g, ok := buildArchitectureGraph(res); ok {
		cg, st, col, capd := collapseGraph(g, DiagramMaxNodes, DiagramMaxEdges)
		out = append(out, builtDiagram{
			Diagram: engine.Diagram{
				ID: "architecture", Title: "Architecture: module dependencies",
				Mermaid:       renderMermaid(cg),
				Svg:           renderSVG(cg, "Architecture: module dependencies", legendArchitecture, collapseNote("modules", st, col, capd)),
				TruncatedNote: collapseNote("modules", st, col, capd),
			},
			Stats: st, graph: cg,
		})
	}
	if g, ok := buildRouteGraph(res); ok {
		cg, st, col, capd := collapseGraph(g, DiagramMaxNodes, DiagramMaxEdges)
		out = append(out, builtDiagram{
			Diagram: engine.Diagram{
				ID: "api-routes", Title: "API route map",
				Mermaid:       renderMermaid(cg),
				Svg:           renderSVG(cg, "API route map", legendRoutes, collapseNote("nodes", st, col, capd)),
				TruncatedNote: collapseNote("nodes", st, col, capd),
			},
			Stats: st, graph: cg,
		})
	}
	return out
}

// GenerateDiagrams returns the deterministic diagrams for a result and content-free warnings for
// anything dropped to stay under DiagramMaxBytes. SVG is dropped before Mermaid.
func GenerateDiagrams(res *engine.CanonicalAnalysisResult) ([]engine.Diagram, []string) {
	built := buildDiagrams(res)
	if len(built) == 0 {
		return nil, nil
	}
	out := make([]engine.Diagram, len(built))
	for i, b := range built {
		out[i] = b.Diagram
	}
	return capDiagramBytes(out, DiagramMaxBytes)
}

func diagramBytes(ds []engine.Diagram) int {
	n := 0
	for _, d := range ds {
		n += len(d.Mermaid) + len(d.Svg)
	}
	return n
}

func capDiagramBytes(ds []engine.Diagram, max int) ([]engine.Diagram, []string) {
	var warns []string
	for i := len(ds) - 1; i >= 0 && diagramBytes(ds) > max; i-- {
		if ds[i].Svg != "" {
			ds[i].Svg = ""
			warns = append(warns, fmt.Sprintf("diagram %q: SVG omitted to stay under the size cap", ds[i].ID))
		}
	}
	for i := len(ds) - 1; i >= 0 && diagramBytes(ds) > max; i-- {
		if ds[i].Mermaid != "" {
			ds[i].Mermaid = ""
			warns = append(warns, fmt.Sprintf("diagram %q: Mermaid text omitted to stay under the size cap", ds[i].ID))
		}
	}
	kept := ds[:0]
	for _, d := range ds {
		if d.Mermaid != "" || d.Svg != "" {
			kept = append(kept, d)
		}
	}
	return kept, warns
}
