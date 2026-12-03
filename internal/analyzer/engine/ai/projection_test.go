package ai

import (
	"encoding/json"
	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/intelligence"
	"strings"
	"testing"
)

func TestFactProjection(t *testing.T) {
	canonical := &engine.CanonicalAnalysisResult{
		Repository: engine.RepositoryInfo{Name: "test-repo"},
		Intelligence: &engine.IntelligenceAnalysis{
			Architecture: []intelligence.ArchitectureComponent{
				{EntityID: "frontend", Tier: intelligence.TierFrontend, Confidence: engine.EpistemicConfidenceConfirmed},
			},
			Flow: []intelligence.ExecutionFlow{
				{ID: "flow-1"},
			},
			Scorecard: &engine.Scorecard{
				OverallGrade: "A",
				OverallScore: 95.0,
			},
		},
	}

	proj, cat, err := BuildSafeFactProjection(canonical)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if proj.RepositoryName != "test-repo" {
		t.Errorf("expected test-repo, got %s", proj.RepositoryName)
	}

	if len(proj.Topology) != 1 {
		t.Errorf("expected 1 topology item, got %d", len(proj.Topology))
	}

	if len(proj.ExecutionFlows) != 1 {
		t.Errorf("expected 1 flow item, got %d", len(proj.ExecutionFlows))
	}

	if len(proj.Scorecards) != 1 {
		t.Errorf("expected 1 scorecard item, got %d", len(proj.Scorecards))
	}

	if cat.TotalFactsCount != 3 {
		t.Errorf("expected 3 facts in catalog, got %d", cat.TotalFactsCount)
	}
}

func TestSynthesisInputNeverIncludesRepoBrief(t *testing.T) {
	const marker = "BRIEF-MARKER-must-not-reach-the-model"
	res := createCanonicalFixture()
	res.Brief = "# Repo brief\n" + marker
	res.BriefApproxTokens = 42

	facts, catalog, err := BuildSafeFactProjection(res)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), marker) {
		t.Fatal("the safe fact projection contains the repo brief")
	}
	payload, err := BuildPromptPayload(facts, catalog, 64*1024)
	if err != nil {
		t.Fatal(err)
	}
	all := payload.SystemInstruction + payload.UserData
	if strings.Contains(all, marker) || strings.Contains(all, "Repo brief") {
		t.Fatal("the synthesis prompt contains the repo brief")
	}
}
