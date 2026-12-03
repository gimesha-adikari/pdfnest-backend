package intelligence

import (
	"pdfnest-backend/internal/analyzer/engine/graph"
	"sort"
)

// maxHotspots bounds the ranked list.
const maxHotspots = 100

type HotspotScore struct {
	EntityID      string  `json:"entityId"`
	FanIn         int     `json:"fanIn"`
	FanOut        int     `json:"fanOut"`
	Centrality    float64 `json:"centrality"`
	Complexity    float64 `json:"complexity"`
	IsTested      bool    `json:"isTested"`
	HotspotMetric float64 `json:"hotspotMetric"`
	// SizeBytes is the file size used as a signal (additive; zero for non-file entities).
	SizeBytes int64 `json:"sizeBytes,omitempty"`
}

// structuralEdges describe containment or declaration, not coupling, so they never count as fan-in/out.
var structuralEdges = map[graph.RelationType]bool{
	"contains": true, graph.RelDefines: true, graph.RelExposes: true,
	graph.RelConfigures: true, graph.RelHandledBy: true,
}

// nonCodeKinds are entities that are not code units and are not ranked as hotspots.
var nonCodeKinds = map[graph.EntityKind]bool{
	graph.EntityRoute: true, graph.EntityConfig: true,
	graph.EntityPackage: true, graph.EntityDeployment: true,
}

// sizeSignal turns a file size into 0..10 points (100 KB and above saturate).
func sizeSignal(size int64) float64 {
	kb := float64(size) / 1024.0
	if kb > 100 {
		kb = 100
	}
	return kb / 10.0
}

type EdgeWeights map[graph.RelationType]float64

var DefaultEdgeWeights = EdgeWeights{
	graph.RelImports:    1.0,
	graph.RelCalls:      2.0,
	graph.RelExposes:    5.0,
	graph.RelDependsOn:  3.0,
	graph.RelConsumes:   2.0,
	graph.RelPersistsTo: 4.0,
	graph.RelTests:      1.0,
}

type HotspotEngine struct {
	graph   *graph.RelationshipGraph
	weights EdgeWeights
}

func NewHotspotEngine(g *graph.RelationshipGraph) *HotspotEngine {
	return &HotspotEngine{
		graph:   g,
		weights: DefaultEdgeWeights,
	}
}

func (e *HotspotEngine) Analyze() []HotspotScore {
	scores := make([]HotspotScore, 0)

	for id, entity := range e.graph.Entities {
		if nonCodeKinds[entity.Kind] {
			continue
		}
		// Only source code is ranked: skip tests, docs, manifests, config and assets.
		if cat, ok := entity.Properties["category"].(string); ok && cat != "SOURCE" {
			continue
		}
		fanIn := 0
		fanOut := 0
		var weightedIn float64
		var weightedOut float64
		isTested := false

		if e.graph.Inbound != nil {
			for _, edge := range e.graph.Inbound[id] {
				if edge.Type == graph.RelTests {
					isTested = true
					continue
				}
				if structuralEdges[edge.Type] {
					continue
				}
				fanIn++
				weight := 1.0
				if w, ok := e.weights[edge.Type]; ok {
					weight = w
				}
				weightedIn += weight
			}
		}

		if e.graph.Outbound != nil {
			for _, edge := range e.graph.Outbound[id] {
				if structuralEdges[edge.Type] || edge.Type == graph.RelTests {
					continue
				}
				fanOut++
				weight := 1.0
				if w, ok := e.weights[edge.Type]; ok {
					weight = w
				}
				weightedOut += weight
			}
		}

		centrality := weightedIn + weightedOut

		complexity := 0.0
		if entity.Properties != nil {
			if val, ok := entity.Properties["complexity"].(float64); ok {
				complexity = val
			} else if val, ok := entity.Properties["complexity"].(int); ok {
				complexity = float64(val)
			}
		}

		var size int64
		switch v := entity.Properties["size"].(type) {
		case int64:
			size = v
		case int:
			size = int64(v)
		case float64:
			size = int64(v)
		}
		hotspot := centrality + (complexity * 2.0) + sizeSignal(size)

		// If node has high fan-in or centrality but lacks tests, penalize it to highlight as hotspot
		if !isTested && (fanIn > 0 || complexity > 5) {
			hotspot *= 1.5
		}

		scores = append(scores, HotspotScore{
			EntityID:      id,
			FanIn:         fanIn,
			FanOut:        fanOut,
			Centrality:    centrality,
			Complexity:    complexity,
			IsTested:      isTested,
			HotspotMetric: hotspot,
			SizeBytes:     size,
		})
	}

	// Sort by hotspot metric descending
	sort.Slice(scores, func(i, j int) bool {
		if scores[i].HotspotMetric != scores[j].HotspotMetric {
			return scores[i].HotspotMetric > scores[j].HotspotMetric
		}
		return scores[i].EntityID < scores[j].EntityID
	})
	// Entities with no signal at all are not hotspots; keep the list focused.
	trimmed := scores[:0]
	for _, sc := range scores {
		if sc.HotspotMetric > 0 {
			trimmed = append(trimmed, sc)
		}
	}
	scores = trimmed
	if len(scores) > maxHotspots {
		scores = scores[:maxHotspots]
	}

	return scores
}
