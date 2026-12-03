package report

import (
	"encoding/xml"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// SVG palette. The SVG carries its own colours and an opaque background so it reads on light and dark
// pages and when exported. Every text/fill pair is at least 4.5:1 (checked in tests).
const (
	svgBackground = "#ffffff"
	svgEdge       = "#475569"
	svgEdgeLabel  = "#1e293b"
	svgLabelFill  = "#ffffff"
	svgLabelLine  = "#94a3b8"
	svgLegendText = "#334155"
)

type svgKindStyle struct {
	fill, stroke, text string
	dashed             bool
}

var svgKinds = map[string]svgKindStyle{
	kindModule:        {"#e0e7ff", "#4338ca", "#1e1b4b", false},
	kindGroup:         {"#d1fae5", "#047857", "#064e3b", false},
	kindGroupRelative: {"#fef3c7", "#b45309", "#78350f", true},
	kindCollapsed:     {"#e2e8f0", "#475569", "#0f172a", true},
}

const (
	legendArchitecture = "Arrow: module imports module · number: import count · dashed grey: collapsed modules"
	legendRoutes       = "Green: route prefix group · amber dashed: prefix unresolved (router mount not visible) · indigo: handler module · number: routes"
)

const (
	svgCharW    = 7.3 // monospace 12px
	svgLineH    = 14
	svgNodeH    = 30
	svgNodePadX = 14
	svgGapX     = 150
	svgGapY     = 20
	svgMargin   = 24
	svgMaxAttr  = 4000 // largest width/height attribute; the viewBox keeps the full coordinate space
)

func xmlEsc(s string) string {
	var sb strings.Builder
	_ = xml.EscapeText(&sb, []byte(s))
	return sb.String()
}

type laidNode struct {
	n     dNode
	layer int
	w, h  int
	x, y  int
	lines []string
	idx   int
}

func textW(s string) int { return int(float64(utf8.RuneCountInString(s))*svgCharW + 0.5) }

// layerAssign breaks cycles deterministically (DFS in sorted order; an edge to a node still on the
// stack is a back edge) and assigns each node its longest-path layer from the sources.
func layerAssign(g dGraph) (layers []int, back map[[2]int]bool) {
	n := len(g.Nodes)
	idx := make(map[string]int, n)
	for i, nd := range g.Nodes {
		idx[nd.ID] = i
	}
	adj := make([][]int, n)
	for _, e := range g.Edges {
		adj[idx[e.From]] = append(adj[idx[e.From]], idx[e.To])
	}
	for i := range adj {
		sort.Ints(adj[i])
	}
	back = map[[2]int]bool{}
	state := make([]int, n) // 0 new, 1 on stack, 2 done
	var dfs func(int)
	dfs = func(u int) {
		state[u] = 1
		for _, v := range adj[u] {
			switch state[v] {
			case 0:
				dfs(v)
			case 1:
				back[[2]int{u, v}] = true
			}
		}
		state[u] = 2
	}
	for u := 0; u < n; u++ {
		if state[u] == 0 {
			dfs(u)
		}
	}
	indeg := make([]int, n)
	dag := make([][]int, n)
	for u := range adj {
		for _, v := range adj[u] {
			if !back[[2]int{u, v}] {
				dag[u] = append(dag[u], v)
				indeg[v]++
			}
		}
	}
	layers = make([]int, n)
	var queue []int
	for u := 0; u < n; u++ {
		if indeg[u] == 0 {
			queue = append(queue, u)
		}
	}
	for len(queue) > 0 {
		sort.Ints(queue)
		u := queue[0]
		queue = queue[1:]
		for _, v := range dag[u] {
			if layers[u]+1 > layers[v] {
				layers[v] = layers[u] + 1
			}
			indeg[v]--
			if indeg[v] == 0 {
				queue = append(queue, v)
			}
		}
	}
	return layers, back
}

// renderSVG draws a layered left-to-right diagram without any library.
func renderSVG(g dGraph, title, legend, note string) string {
	if len(g.Nodes) == 0 {
		return ""
	}
	layers, back := layerAssign(g)
	nodes := make([]*laidNode, len(g.Nodes))
	maxLayer := 0
	for i, n := range g.Nodes {
		ln := &laidNode{n: n, layer: layers[i], idx: i}
		ln.lines = append([]string{n.Label}, n.Lines...)
		w := 0
		for _, l := range ln.lines {
			if tw := textW(l); tw > w {
				w = tw
			}
		}
		ln.w = w + 2*svgNodePadX
		ln.h = svgNodeH + svgLineH*len(n.Lines)
		nodes[i] = ln
		if ln.layer > maxLayer {
			maxLayer = ln.layer
		}
	}
	cols := make([][]*laidNode, maxLayer+1)
	for _, ln := range nodes {
		cols[ln.layer] = append(cols[ln.layer], ln)
	}
	colW := make([]int, len(cols))
	colH := make([]int, len(cols))
	maxH := 0
	for l, col := range cols {
		sort.SliceStable(col, func(i, j int) bool { return col[i].n.ID < col[j].n.ID })
		for _, ln := range col {
			if ln.w > colW[l] {
				colW[l] = ln.w
			}
			colH[l] += ln.h
		}
		colH[l] += svgGapY * (len(col) - 1)
		if colH[l] > maxH {
			maxH = colH[l]
		}
	}
	x := svgMargin
	for l, col := range cols {
		y := svgMargin + (maxH-colH[l])/2
		for _, ln := range col {
			ln.x = x + (colW[l]-ln.w)/2
			ln.y = y
			y += ln.h + svgGapY
		}
		x += colW[l] + svgGapX
	}
	width := x - svgGapX + svgMargin
	bodyBottom := svgMargin + maxH
	legendLines := []string{legend}
	if note != "" {
		legendLines = append(legendLines, note)
	}
	// Back edges arc below the nodes; reserve space for them and the legend.
	hasBack := len(back) > 0
	height := bodyBottom + 20
	if hasBack {
		height += 50
	}
	legendY := height + 14
	height = legendY + svgLineH*(len(legendLines)-1) + svgMargin - 8
	for _, l := range legendLines {
		if w := textW(l) + 2*svgMargin; w > width {
			width = w
		}
	}

	attrW, attrH := width, height
	if m := max(attrW, attrH); m > svgMaxAttr {
		attrW = attrW * svgMaxAttr / m
		attrH = attrH * svgMaxAttr / m
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-labelledby="t">`, width, height, attrW, attrH)
	fmt.Fprintf(&sb, `<title id="t">%s</title>`, xmlEsc(title))
	sb.WriteString(`<defs><marker id="a" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto-start-reverse"><path d="M0,0 L10,5 L0,10 z" fill="` + svgEdge + `"/></marker></defs>`)
	fmt.Fprintf(&sb, `<rect x="0" y="0" width="%d" height="%d" fill="%s"/>`, width, height, svgBackground)
	idx := make(map[string]int, len(g.Nodes))
	for i, nd := range g.Nodes {
		idx[nd.ID] = i
	}
	type label struct {
		x, y int
		text string
	}
	var labels []label
	for _, e := range g.Edges {
		a, b := nodes[idx[e.From]], nodes[idx[e.To]]
		isBack := back[[2]int{a.idx, b.idx}] || b.layer <= a.layer
		var d string
		var lx, ly int
		if !isBack {
			x1, y1 := a.x+a.w, a.y+a.h/2
			x2, y2 := b.x, b.y+b.h/2
			xm := (x1 + x2) / 2
			d = fmt.Sprintf("M%d,%d C%d,%d %d,%d %d,%d", x1, y1, xm, y1, xm, y2, x2, y2)
			lx, ly = (x1+x2)/2, (y1+y2)/2
		} else {
			x1, y1 := a.x+a.w/2, a.y+a.h
			x2, y2 := b.x+b.w/2, b.y+b.h
			depth := 36
			d = fmt.Sprintf("M%d,%d C%d,%d %d,%d %d,%d", x1, y1, x1, y1+depth, x2, y2+depth, x2, y2)
			lx, ly = (x1+x2)/2, (y1+y2)/2+depth*3/4
		}
		dash := ""
		if isBack {
			dash = ` stroke-dasharray="5 4"`
		}
		fmt.Fprintf(&sb, `<path d="%s" fill="none" stroke="%s" stroke-width="1.5"%s marker-end="url(#a)"/>`, d, svgEdge, dash)
		labels = append(labels, label{lx, ly, fmt.Sprintf("%d", e.Count)})
	}
	for _, ln := range nodes {
		st := svgKinds[ln.n.Kind]
		dash := ""
		if st.dashed {
			dash = ` stroke-dasharray="5 3"`
		}
		fmt.Fprintf(&sb, `<rect x="%d" y="%d" width="%d" height="%d" rx="8" ry="8" fill="%s" stroke="%s" stroke-width="1.5"%s/>`, ln.x, ln.y, ln.w, ln.h, st.fill, st.stroke, dash)
		ty := ln.y + 19
		for i, line := range ln.lines {
			weight, size := "700", 12
			if i > 0 {
				weight, size = "400", 11
			}
			fmt.Fprintf(&sb, `<text x="%d" y="%d" font-family="ui-monospace,Menlo,Consolas,monospace" font-size="%d" font-weight="%s" fill="%s">%s</text>`, ln.x+svgNodePadX, ty, size, weight, st.text, xmlEsc(line))
			ty += svgLineH
		}
	}
	for _, l := range labels {
		w := textW(l.text) + 10
		fmt.Fprintf(&sb, `<rect x="%d" y="%d" width="%d" height="16" rx="8" ry="8" fill="%s" stroke="%s"/>`, l.x-w/2, l.y-8, w, svgLabelFill, svgLabelLine)
		fmt.Fprintf(&sb, `<text x="%d" y="%d" text-anchor="middle" font-family="ui-monospace,Menlo,Consolas,monospace" font-size="11" fill="%s">%s</text>`, l.x, l.y+4, svgEdgeLabel, xmlEsc(l.text))
	}
	for i, l := range legendLines {
		fmt.Fprintf(&sb, `<text x="%d" y="%d" font-family="ui-monospace,Menlo,Consolas,monospace" font-size="11" fill="%s">%s</text>`, svgMargin, legendY+svgLineH*i, svgLegendText, xmlEsc(l))
	}
	sb.WriteString(`</svg>`)
	return sb.String()
}
