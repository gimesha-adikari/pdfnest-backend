package graph

import (
	"context"
	
	"pdfnest-backend/internal/analyzer/engine/ast"
	"pdfnest-backend/internal/analyzer/engine/inventory"
	"pdfnest-backend/internal/analyzer/engine/parsers"
)

func BuildRelationshipGraph(
	ctx context.Context, 
	inv *inventory.ScopeInventory, 
	astFacts *ast.ASTAnalysisResult, 
	parserFacts *parsers.AnalysisFacts,
) (*RelationshipGraph, *GraphMetrics, error) {
	return BuildRelationshipGraphWithOptions(ctx, inv, astFacts, parserFacts, BuildOptions{})
}

// BuildRelationshipGraphWithOptions builds the graph with import resolution and size caps.
// Structural nodes (files, routes, config) are added before symbols, so a cap drops symbols first.
func BuildRelationshipGraphWithOptions(
	ctx context.Context,
	inv *inventory.ScopeInventory,
	astFacts *ast.ASTAnalysisResult,
	parserFacts *parsers.AnalysisFacts,
	opts BuildOptions,
) (*RelationshipGraph, *GraphMetrics, error) {

	g := NewRelationshipGraph()
	unresolvedCount := 0

	// 1. Extract from all sources (structural first, symbols last)
	var astRes, modelRes, handlerRes *ExtractionResult
	if astFacts != nil {
		astRes = ExtractASTGraph(astFacts, inv, opts)
		modelRes = ExtractModelEntitiesAndEdges(astFacts)
		handlerRes = ExtractHandlerEdges(parserFacts, astFacts)
	}
	allResults := []*ExtractionResult{
		ExtractInventoryEntitiesAndEdges(inv, parserFacts),
		ExtractRouteEntitiesAndEdges(parserFacts),
		ExtractConfigEntitiesAndEdges(parserFacts),
		ExtractTestEntitiesAndEdges(inv, parserFacts),
		ExtractDeploymentEntitiesAndEdges(parserFacts),
		astRes, modelRes, handlerRes,
	}

	// 2. Add all entities first
	droppedEntities, droppedEdges := 0, 0
	for _, res := range allResults {
		if res == nil {
			continue
		}
		for _, ent := range res.Entities {
			if opts.MaxNodes > 0 && len(g.Entities) >= opts.MaxNodes {
				if _, exists := g.Entities[ent.ID]; !exists {
					droppedEntities++
					continue
				}
			}
			_ = g.AddEntity(ent)
		}
	}

	// 3. Add edges, recording unresolved references instead of creating dangling edges
	for _, res := range allResults {
		if res == nil {
			continue
		}
		for _, edge := range res.Edges {
			if opts.MaxEdges > 0 && len(g.Edges) >= opts.MaxEdges {
				droppedEdges++
				continue
			}
			if err := g.AddEdge(edge); err != nil {
				unresolvedCount++
			}
		}
	}

	metrics := ComputeGraphMetrics(g)
	metrics.UnresolvedReferences = unresolvedCount
	metrics.DroppedEntities = droppedEntities
	metrics.DroppedEdges = droppedEdges

	return g, metrics, nil
}
