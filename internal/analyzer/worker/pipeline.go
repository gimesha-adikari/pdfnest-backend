package worker

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/acquisition"
	"pdfnest-backend/internal/analyzer/engine/ai"
	"pdfnest-backend/internal/analyzer/engine/exclusion"
	"pdfnest-backend/internal/analyzer/engine/graph"
	"pdfnest-backend/internal/analyzer/engine/intelligence"
	"pdfnest-backend/internal/analyzer/engine/inventory"
	"pdfnest-backend/internal/analyzer/engine/parsers"
	"pdfnest-backend/internal/analyzer/engine/report"
	"pdfnest-backend/internal/analyzer/engine/structure"
)

// ValidateJob validates the integrity and supported boundaries of an incoming analyzer job.
func ValidateJob(job *AnalyzerJob) error { return validateJobContext(context.Background(), job) }

func validateJobContext(ctx context.Context, job *AnalyzerJob) error {
	if job == nil {
		return fmt.Errorf("%w: nil job payload", ErrInvalidJob)
	}
	if job.TaskID == "" {
		return fmt.Errorf("%w: missing taskId", ErrInvalidJob)
	}
	if job.SessionID == "" {
		return fmt.Errorf("%w: missing sessionId", ErrInvalidJob)
	}

	switch job.SourceType {
	case engine.SourceTypeGit:
		if job.GitURL == "" {
			return fmt.Errorf("%w: gitUrl required for source type git", ErrInvalidJob)
		}
		if err := acquisition.ValidateGitURLContext(ctx, job.GitURL); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidJob, err)
		}
	case engine.SourceTypeZip:
		if job.StagedArchivePath == "" {
			return fmt.Errorf("%w: stagedArchivePath required for source type zip", ErrInvalidJob)
		}
	case engine.SourceTypeLocalFolder:
		// Allowed in testing and local sandbox environments
	default:
		return fmt.Errorf("%w: unsupported sourceType '%s'", ErrInvalidJob, job.SourceType)
	}

	// Reject unsupported future phase requests in Phase 4B
	if job.DeepAst {
		return fmt.Errorf("%w: deep AST semantic analysis requires Phase 7 engine", ErrUnsupportedOperation)
	}

	return nil
}

// ProgressFunc reports step transitions and completion percentages.
type ProgressFunc func(status TaskStatus, percent int, message string)

// ExecutePipeline orchestrates the deterministic 10-step analysis pipeline inside a dedicated sandbox.
func ExecutePipeline(
	ctx context.Context,
	job *AnalyzerJob,
	sandboxBaseDir string,
	onProgress ProgressFunc,
) (result *engine.CanonicalAnalysisResult, pipelineErr error) {
	timeout := time.Hour
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		timeout = DefaultJobTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if job == nil {
		return nil, fmt.Errorf("%w: nil job payload", ErrInvalidJob)
	}
	release, err := pipelineAdmission.acquire(ctx, job.AdmissionIdentity)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := validateJobContext(ctx, job); err != nil {
		return nil, err
	}

	startTime := time.Now().UTC()

	// 1. Establish Ephemeral Sandbox
	sandbox, err := acquisition.NewSandbox(sandboxBaseDir, job.SessionID)
	if err != nil {
		return nil, fmt.Errorf("create sandbox: %w", err)
	}
	defer func() {
		if cleanupErr := sandbox.Cleanup(); cleanupErr != nil {
			result = nil
			pipelineErr = errors.Join(pipelineErr, fmt.Errorf("sandbox cleanup failed: %w", cleanupErr))
		}
	}()

	// 2. Acquire Source Repository
	if onProgress != nil {
		onProgress(StatusAcquiring, 15, "Acquiring repository source workspace")
	}

	var acqResult *acquisition.AcquisitionResult
	acqLimits := acquisition.DefaultAcquisitionLimits()

	switch job.SourceType {
	case engine.SourceTypeGit:
		res, cloneErr := acquisition.CloneGitRepository(ctx, job.GitURL, sandbox, acqLimits)
		if cloneErr != nil {
			return nil, fmt.Errorf("%w: %w", acquisition.ErrGitAcquisitionFailed, cloneErr)
		}
		acqResult = res

	case engine.SourceTypeZip:
		res, zipErr := acquisition.ExtractZipArchive(ctx, job.StagedArchivePath, sandbox, acqLimits)
		if zipErr != nil {
			return nil, fmt.Errorf("zip acquisition failed: %w", zipErr)
		}
		acqResult = res

	case engine.SourceTypeLocalFolder:
		acqResult = &acquisition.AcquisitionResult{
			SandboxPath:    sandbox.RootPath,
			SourceType:     engine.SourceTypeLocalFolder,
			RepositoryName: "local-repository",
		}
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// 3. Scan Repository Inventory & Apply 5-Tier Precedence
	if onProgress != nil {
		onProgress(StatusInventory, 40, "Scanning files and evaluating exclusion rules")
	}

	exEngine := exclusion.NewEngine(job.Scope.ToExclusionConfig())
	scopeHashInput := engine.ScopeHashInput{
		CustomExclusions: job.Scope.CustomPatterns,
		EnabledPresets:   job.Scope.EnabledPresets,
		ForceIncludes:    job.Scope.ForceIncludes,
		SelectedDomains:  job.SelectedDomains,
	}
	scopeHash := engine.ComputeScopeHash(scopeHashInput)

	opts := inventory.DefaultScannerOptions(exEngine)
	opts.ArtifactSha256 = acqResult.ArchiveSha256
	opts.ScopeHash = scopeHash

	inv, err := inventory.ScanRepository(ctx, sandbox.RootPath, opts)
	if err != nil {
		return nil, fmt.Errorf("inventory scanner failed: %w", err)
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	if name := SafeRepositoryName(job.RepositoryName); name != "" {
		acqResult.RepositoryName = name
	}

	if inv.IncludedFiles == 0 {
		return nil, acquisition.ErrNothingAnalyzable
	}

	repoNameStr := acqResult.RepositoryName
	if repoNameStr == "" {
		repoNameStr = "repository"
	}

	projStructure, asciiTree, structErr := structure.BuildProjectStructure(inv, repoNameStr, structure.DefaultDisplayOptions())
	if structErr != nil && inv.IncludedFiles > 0 {
		return nil, fmt.Errorf("structure builder failed on non-empty inventory: %w", structErr)
	}

	// 4. Deterministic Static Manifest & Evidence Analysis
	if onProgress != nil {
		onProgress(StatusAnalyzing, 70, "Parsing manifests and extracting technology evidence")
	}

	facts, err := parsers.AnalyzeRepositoryFacts(ctx, sandbox.RootPath, inv)
	if err != nil {
		return nil, fmt.Errorf("analyzer facts extraction failed: %w", err)
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// Static source analysis (bounded; never fails the job)
	if onProgress != nil {
		onProgress(StatusAnalyzing, 80, "Analyzing source relationships")
	}
	astOut := runASTStage(ctx, sandbox.RootPath, inv)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// Build Semantic Graph
	relGraph, graphMetrics, err := graph.BuildRelationshipGraphWithOptions(ctx, inv, astOut.Facts, facts, graph.BuildOptions{
		GoModules: graph.GoModulesFromFacts(facts),
		Aliases:   astOut.Aliases,
		MaxNodes:  GraphMaxNodes,
		MaxEdges:  GraphMaxEdges,
	})
	if err != nil {
		return nil, fmt.Errorf("relationship graph construction failed: %w", err)
	}

	// 5. Construct Canonical Result
	if onProgress != nil {
		onProgress(StatusFinalizing, 90, "Assembling canonical analysis result")
	}

	repoName := acqResult.RepositoryName
	if repoName == "" {
		repoName = "repository"
	}

	res := engine.NewEmptyCanonicalResult(job.SessionID, repoName, job.SourceType)
	res.CreatedAt = startTime

	if acqResult.CommitHash != "" {
		res.Repository.CommitHash = &acqResult.CommitHash
	}
	if acqResult.DefaultBranch != "" {
		res.Repository.DefaultBranch = &acqResult.DefaultBranch
	}

	// Metrics
	res.Metrics.TotalFiles = inv.TotalFiles
	res.Metrics.IncludedFiles = inv.IncludedFiles
	res.Metrics.ExcludedFiles = inv.ExcludedFiles
	res.Metrics.TotalBytes = inv.TotalBytes

	langStats := make(map[string]*engine.LanguageMetric)
	var totalLangBytes int64
	for _, f := range inv.Files {
		if f.IsExcluded || f.Language == "" {
			continue
		}
		if entry, ok := langStats[f.Language]; ok {
			entry.FileCount++
			entry.Bytes += f.Size
		} else {
			langStats[f.Language] = &engine.LanguageMetric{
				Name:      f.Language,
				FileCount: 1,
				Bytes:     f.Size,
			}
		}
		totalLangBytes += f.Size
	}

	res.Metrics.Languages = make([]engine.LanguageMetric, 0, len(langStats))
	for _, lm := range langStats {
		if totalLangBytes > 0 {
			lm.Percentage = float64(lm.Bytes) / float64(totalLangBytes) * 100.0
		}
		res.Metrics.Languages = append(res.Metrics.Languages, *lm)
	}
	sort.Slice(res.Metrics.Languages, func(i, j int) bool {
		return res.Metrics.Languages[i].Bytes > res.Metrics.Languages[j].Bytes
	})

	// Intelligence Blocks
	res.Technologies = facts.Technologies
	res.Dependencies.Runtime = facts.RuntimeDeps
	res.Dependencies.Development = facts.DevDeps
	res.Routes = facts.Routes
	res.Environment.Variables = facts.Environment
	res.Environment.EnvExample = parsers.GenerateEnvExample(facts.Environment)
	res.Setup = facts.Setup
	res.Testing = facts.Testing
	res.Deployment = facts.Deployment
	res.Structure = projStructure
	res.StructureTree = asciiTree
	res.Graph = relGraph.Serialize()
	res.GraphMetrics = graphMetrics

	// Content-free analysis notes: manifest warnings, skipped/capped files, stage stops.
	notes := append([]string{}, facts.Warnings...)
	notes = append(notes, astOut.Warnings...)
	if graphMetrics != nil && (graphMetrics.DroppedEntities > 0 || graphMetrics.DroppedEdges > 0) {
		notes = append(notes, fmt.Sprintf("graph size cap reached: %d node(s) and %d edge(s) were left out", graphMetrics.DroppedEntities, graphMetrics.DroppedEdges))
	}
	res.Warnings = capWarnings(notes)

	// Aggregate all canonical Evidence records across entities, edges, and technologies
	evidenceMap := make(map[string]engine.Evidence)
	if relGraph != nil {
		for _, ent := range relGraph.Entities {
			for _, ev := range ent.Evidence {
				if ev.ID != "" {
					evidenceMap[ev.ID] = ev
				}
			}
		}
		for _, ed := range relGraph.Edges {
			for _, ev := range ed.Evidence {
				if ev.ID != "" {
					evidenceMap[ev.ID] = ev
				}
			}
		}
	}
	for _, tech := range facts.Technologies {
		for idx, ev := range tech.Evidence {
			evID := fmt.Sprintf("ev:tech:%s:%d", tech.Name, idx+1)
			if _, exists := evidenceMap[evID]; !exists {
				lineStart := ev.LineNumber
				conf := engine.EpistemicConfidenceConfirmed
				if tech.Confidence == engine.ConfidenceProbable {
					conf = engine.EpistemicConfidenceStronglyInferred
				} else if tech.Confidence == engine.ConfidencePossible {
					conf = engine.EpistemicConfidenceWeaklyInferred
				}
				evidenceMap[evID] = engine.Evidence{
					ID:          evID,
					SourceType:  string(tech.Category),
					FilePath:    ev.FilePath,
					LineStart:   lineStart,
					Detector:    string(ev.RuleType),
					Confidence:  conf,
					Description: fmt.Sprintf("%s detected in %s: %s", tech.Name, ev.FilePath, ev.Detail),
				}
			}
		}
	}
	evList := make([]engine.Evidence, 0, len(evidenceMap))
	for _, ev := range evidenceMap {
		evList = append(evList, ev)
	}
	sort.Slice(evList, func(i, j int) bool {
		return evList[i].ID < evList[j].ID
	})
	res.Evidence = evList

	if relGraph != nil {
		intelRes, _ := intelligence.RunIntelligencePipeline(relGraph)
		res.Intelligence = intelRes
	}

	// Provenance & Complexity Policy
	durationMs := time.Since(startTime).Milliseconds()
	complexityInput := engine.ComplexityInput{
		TotalFiles:     inv.TotalFiles,
		IncludedFiles:  inv.IncludedFiles,
		TotalBytes:     inv.TotalBytes,
		IncludedBytes:  inv.IncludedBytes,
		ManifestCount:  len(inv.ManifestsFound),
		LanguageCount:  len(inv.LanguagesFound),
		MaxDepth:       inv.MaximumDepth,
		DeepASTRequest: false,
	}
	classification := engine.ClassifyWorkload(complexityInput, engine.DefaultPolicyLimits())

	res.Provenance = engine.Provenance{
		Engine:               engine.EngineNameGoAnalyzerWorker,
		EngineVersion:        "1.0.0",
		RulesVersion:         "1.0.0",
		SchemaVersion:        engine.SchemaVersion,
		DurationMs:           durationMs,
		ComplexityScore:      classification.ComplexityScore,
		ComplexityTier:       string(classification.Tier),
		RulesEvaluatedCount:  len(parsers.RuleCatalog()),
		ScopeHash:            scopeHash,
		SourceArtifactSha256: acqResult.ArchiveSha256,
	}

	// 6. Validate Canonical Schema
	if err := engine.ValidateCanonicalResult(res); err != nil {
		return nil, fmt.Errorf("canonical validation failed: %w", err)
	}

	// 7. Optional Phase 7C AI Architecture Synthesis (Non-fatal companion enrichment)
	if job.EnableAi {
		aiCfg := ai.LoadConfigFromEnv()
		if aiCfg.Enabled {
			if onProgress != nil {
				onProgress(StatusFinalizing, 95, "Synthesizing AI architecture summary")
			}
			_, _, _ = ai.SynthesizeArchitectureSummary(ctx, aiCfg, nil, res, job.TaskID, job.SessionID, true)
		}
	}

	// Repo brief: built last, from the finished result, and never handed to the AI step above.
	attachBrief(ctx, res)

	// Diagrams and generated docs: built last from the finished result (never handed to the AI step).
	attachDiagramsAndDocs(ctx, res)

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := sandbox.Cleanup(); err != nil {
		return nil, fmt.Errorf("sandbox cleanup failed: %w", err)
	}
	if onProgress != nil {
		onProgress(StatusCompleted, 100, "Repository analysis completed successfully")
	}

	return res, nil
}

var uuidNameRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// SafeRepositoryName reduces a user-supplied name to a display-safe base name: no folders,
// no .zip extension, no control characters, and never a bare storage UUID. Empty means "unknown".
func SafeRepositoryName(raw string) string {
	name := strings.TrimSpace(raw)
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSuffix(name, ".zip")
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || uuidNameRe.MatchString(name) {
		return ""
	}
	if len(name) > 80 {
		name = name[:80]
	}
	return name
}

// capWarnings removes duplicates and limits the list length.
func capWarnings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, w := range in {
		w = strings.TrimSpace(w)
		if w == "" || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	if len(out) > MaxResultWarnings {
		extra := len(out) - MaxResultWarnings
		out = append(out[:MaxResultWarnings], fmt.Sprintf("%d more note(s) not shown", extra))
	}
	return out
}

// briefMinTimeLeft is the least remaining job time for which the brief is still generated.
const briefMinTimeLeft = 2 * time.Second

// attachBrief adds the repo brief to the result. It never fails the job: a panic or a short
// deadline only adds a content-free note.
func attachBrief(ctx context.Context, res *engine.CanonicalAnalysisResult) {
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < briefMinTimeLeft {
		res.Warnings = append(res.Warnings, "repo brief skipped: not enough job time left")
		return
	}
	defer func() {
		if r := recover(); r != nil {
			res.Brief, res.BriefApproxTokens = "", 0
			res.Warnings = append(res.Warnings, "repo brief skipped: generation failed")
		}
	}()
	res.Brief, res.BriefApproxTokens = report.GenerateBrief(res)
}

// docsMinTimeLeft is the least remaining job time for which diagrams and docs are still generated.
const docsMinTimeLeft = 2 * time.Second

// attachDiagramsAndDocs adds the deterministic diagrams and generated documentation. It never fails
// the job: a panic or a short deadline only adds a content-free note.
func attachDiagramsAndDocs(ctx context.Context, res *engine.CanonicalAnalysisResult) {
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < docsMinTimeLeft {
		res.Warnings = append(res.Warnings, "diagrams and docs skipped: not enough job time left")
		return
	}
	defer func() {
		if r := recover(); r != nil {
			res.Diagrams, res.Docs = nil, nil
			res.Warnings = append(res.Warnings, "diagrams and docs skipped: generation failed")
		}
	}()
	diagrams, warns := report.GenerateDiagrams(res)
	res.Diagrams = diagrams
	res.Warnings = append(res.Warnings, warns...)
	res.Docs = report.GenerateDocs(res, diagrams)
}
