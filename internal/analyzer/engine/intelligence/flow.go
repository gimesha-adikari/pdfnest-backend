package intelligence

import (
	"sort"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/graph"
)

const (
	// maxFlowDepth bounds how many hops a flow follows from its entry point.
	maxFlowDepth = 4
	// maxFlows bounds the number of flows for very large repositories.
	maxFlows = 300
)

type FlowStep struct {
	EntityID   string                     `json:"entityId"`
	Action     string                     `json:"action"` // e.g., "HTTP Request", "Calls", "Persists To"
	TargetID   string                     `json:"targetId"`
	Confidence engine.EpistemicConfidence `json:"confidence"`
}

type ExecutionFlow struct {
	ID    string     `json:"id"`
	Steps []FlowStep `json:"steps"`
}

type ExecutionFlowEngine struct {
	graph *graph.RelationshipGraph
}

func NewExecutionFlowEngine(g *graph.RelationshipGraph) *ExecutionFlowEngine {
	return &ExecutionFlowEngine{graph: g}
}

func (e *ExecutionFlowEngine) Analyze() []ExecutionFlow {
	flows := make([]ExecutionFlow, 0)

	// Find entrypoints (e.g., routes), in a stable order
	routeIDs := make([]string, 0)
	for id, entity := range e.graph.Entities {
		if entity.Kind == graph.EntityRoute {
			routeIDs = append(routeIDs, id)
		}
	}
	sort.Strings(routeIDs)
	for _, id := range routeIDs {
		if len(flows) >= maxFlows {
			break
		}
		flow := ExecutionFlow{
			ID:    "flow_" + id,
			Steps: make([]FlowStep, 0),
		}
		visited := make(map[string]bool)
		e.trace(id, &flow, visited, 0)

		if len(flow.Steps) > 0 {
			flows = append(flows, flow)
		}
	}

	return flows
}

func (e *ExecutionFlowEngine) trace(currentID string, flow *ExecutionFlow, visited map[string]bool, depth int) {
	if depth >= maxFlowDepth || visited[currentID] {
		return // Cycle detection
	}
	visited[currentID] = true

	outbound := e.graph.Outbound[currentID]
	for _, edge := range outbound {
		action := ""
		conf := engine.EpistemicConfidenceWeaklyInferred

		switch edge.Type {
		case graph.RelHandledBy:
			action = "Handled By"
			conf = edge.Confidence
		case graph.RelCalls:
			action = "Calls"
			conf = engine.EpistemicConfidenceConfirmed
		case graph.RelPersistsTo:
			action = "Persists To"
			conf = engine.EpistemicConfidenceConfirmed
		case graph.RelPublishesTo:
			action = "Publishes To"
			conf = engine.EpistemicConfidenceConfirmed
		case graph.RelExposes: // If a controller exposes a route, wait... the route is the entrypoint.
			// A file exposes a route? No, a Route might call a Controller?
			action = "Delegates To"
			conf = engine.EpistemicConfidenceConfirmed
		case graph.RelConsumes:
			action = "Consumes"
			conf = engine.EpistemicConfidenceConfirmed
		}

		if action != "" && !visited[edge.TargetID] {
			flow.Steps = append(flow.Steps, FlowStep{
				EntityID:   currentID,
				Action:     action,
				TargetID:   edge.TargetID,
				Confidence: conf,
			})
			e.trace(edge.TargetID, flow, visited, depth+1)
		}
	}
}
