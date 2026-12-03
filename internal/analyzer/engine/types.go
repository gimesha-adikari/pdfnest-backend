package engine

import (
	"time"

)

// SchemaVersion defines the authoritative version of the CanonicalAnalysisResult schema.
const SchemaVersion = "1.0.0"

// EngineNameGoAnalyzerWorker is the identifier for the dedicated Go analyzer worker engine.
const EngineNameGoAnalyzerWorker = "go_analyzer_worker"

// EngineNamePythonWorkerEscalated is the identifier for the Python worker escalation engine.
const EngineNamePythonWorkerEscalated = "python_worker_escalated"

// SourceType represents the origin medium of the analyzed repository.
type SourceType string

const (
	SourceTypeGit         SourceType = "git"
	SourceTypeZip         SourceType = "zip"
	SourceTypeLocalFolder SourceType = "local_folder"
)

// ConfidenceLevel represents the evidence certainty for a detected technology.
type ConfidenceLevel string

const (
	ConfidenceConfirmed   ConfidenceLevel = "confirmed"
	ConfidenceProbable    ConfidenceLevel = "probable"
	ConfidencePossible    ConfidenceLevel = "possible"
	ConfidenceNotDetected ConfidenceLevel = "not_detected"
)

// TechnologyCategory categorizes detected architectural tools and runtimes.
type TechnologyCategory string

const (
	CategoryLanguage       TechnologyCategory = "language"
	CategoryFramework      TechnologyCategory = "framework"
	CategoryDatabase       TechnologyCategory = "database"
	CategoryCache          TechnologyCategory = "cache"
	CategoryInfrastructure TechnologyCategory = "infrastructure"
	CategoryTesting        TechnologyCategory = "testing"
	CategoryBuildTool      TechnologyCategory = "build_tool"
)

// RuleType defines the category of deterministic evidence found.
type RuleType string

const (
	RuleManifestDep  RuleType = "manifest_dep"
	RuleConfigFile   RuleType = "config_file"
	RuleSourceImport RuleType = "source_import"
	RuleDockerImage  RuleType = "docker_image"
	RuleEnvVar       RuleType = "env_var"
	RuleFilePresence RuleType = "file_presence"
)

// EvidenceItem represents a concrete file/line evidence proof.
type EvidenceItem struct {
	FilePath   string   `json:"filePath"`
	RuleType   RuleType `json:"ruleType"`
	Detail     string   `json:"detail"`
	LineNumber *int     `json:"lineNumber"`
	Snippet    *string  `json:"snippet"`
}

// TechnologyItem represents a verified technology with traceable evidence.
type TechnologyItem struct {
	ID                       string             `json:"id"`
	Name                     string             `json:"name"`
	Category                 TechnologyCategory `json:"category"`
	Version                  *string            `json:"version"`
	Confidence               ConfidenceLevel    `json:"confidence"`
	Evidence                 []EvidenceItem     `json:"evidence"`
	CanonicalEvidence        []Evidence         `json:"canonicalEvidence,omitempty"`
	NegativeAssertionsPassed []string           `json:"negativeAssertionsPassed"`
}

// DependencyItem represents a direct runtime or development package dependency.
type DependencyItem struct {
	Name    string  `json:"name"`
	Version string  `json:"version"`
	Manager string  `json:"manager"`
	License *string `json:"license"`
	IsDev   bool    `json:"isDev"`
	// Scope says why the package is listed: runtime, dev, peer, indirect, "optional: <group>".
	Scope string `json:"scope,omitempty"`
}

// ApiRouteItem represents a detected REST or RPC endpoint.
type ApiRouteItem struct {
	Method          string  `json:"method"`
	Path            string  `json:"path"`
	SourceFile      string  `json:"sourceFile"`
	LineNumber      *int    `json:"lineNumber"`
	InferredHandler *string `json:"inferredHandler"`
	AuthRequired    bool    `json:"authRequired"`
	// PathRelative is true when Path is relative to a router whose mount prefix
	// is not visible in the same file (for example a router passed in as a
	// parameter). The real public path may carry an additional prefix.
	PathRelative bool `json:"pathRelative,omitempty"`
}

// EnvVarType describes the inferred data type of an environment variable.
type EnvVarType string

const (
	EnvVarString  EnvVarType = "string"
	EnvVarNumber  EnvVarType = "number"
	EnvVarBoolean EnvVarType = "boolean"
	EnvVarURL     EnvVarType = "url"
	EnvVarSecret  EnvVarType = "secret"
)

// EnvironmentVariable represents an environment variable configuration entry.
type EnvironmentVariable struct {
	Name         string     `json:"name"`
	Required     bool       `json:"required"`
	DefaultValue *string    `json:"defaultValue"`
	InferredType EnvVarType `json:"inferredType"`
	Source       string     `json:"source"`
	// References lists up to five "file:line" evidence locations (see Sources).
	References []string `json:"references"`

	// Status is "required", "optional" or "unknown"; it is never guessed.
	Status string `json:"status,omitempty"`
	// HasDefault is true when a read, compose file or Dockerfile supplies a fallback.
	// The fallback itself is shown in DefaultValue only when it is safe to display.
	HasDefault bool `json:"hasDefault,omitempty"`
	// Exposure is "server", "browser-public" or "ci".
	Exposure string `json:"exposure,omitempty"`
	// Group is the name-prefix group used to organize the generated .env.example.
	Group string `json:"group,omitempty"`
	// Sources holds up to five evidence entries (file and line, never code); SourceCount is the total.
	Sources     []EnvSource `json:"sources,omitempty"`
	SourceCount int         `json:"sourceCount,omitempty"`
}

// EnvSource is one piece of evidence for an environment variable: a file and line, never code.
type EnvSource struct {
	File string `json:"file"`
	Line int    `json:"line,omitempty"`
	// Kind is "code", "template", "compose", "docker", "ci" or "config".
	Kind string `json:"kind"`
}

// LanguageMetric summarizes bytes and file counts per language.
type LanguageMetric struct {
	Name       string  `json:"name"`
	Percentage float64 `json:"percentage"`
	FileCount  int     `json:"fileCount"`
	Bytes      int64   `json:"bytes"`
}

// RepositoryInfo contains source origin metadata.
type RepositoryInfo struct {
	Name          string     `json:"name"`
	SourceType    SourceType `json:"sourceType"`
	URL           *string    `json:"url"`
	DefaultBranch *string    `json:"defaultBranch"`
	CommitHash    *string    `json:"commitHash"`
}

// AnalysisMetrics contains aggregate numerical counts.
type AnalysisMetrics struct {
	TotalFiles    int              `json:"totalFiles"`
	IncludedFiles int              `json:"includedFiles"`
	ExcludedFiles int              `json:"excludedFiles"`
	TotalBytes    int64            `json:"totalBytes"`
	LinesOfCode   int              `json:"linesOfCode,omitempty"`
	Languages     []LanguageMetric `json:"languages"`
}

// DependenciesBlock groups runtime and development packages.
type DependenciesBlock struct {
	Runtime     []DependencyItem `json:"runtime"`
	Development []DependencyItem `json:"development"`
}

// EnvironmentBlock groups environment variables.
type EnvironmentBlock struct {
	Variables []EnvironmentVariable `json:"variables"`
	// EnvExample is a generated .env.example: names only, no secret or masked values.
	EnvExample string `json:"envExample,omitempty"`
}

// SetupCommands describes a single setup command.
type SetupCommand struct {
	Label string `json:"label"`
	Cmd   string `json:"cmd"`
	// Source is the repository file that is the evidence for this command.
	Source string `json:"source,omitempty"`
}

// SetupInfo provides onboarding and build commands.
type SetupInfo struct {
	Prerequisites   []string       `json:"prerequisites"`
	InstallCommands []SetupCommand `json:"installCommands"`
	RunCommands     []SetupCommand `json:"runCommands"`
	BuildCommands   []SetupCommand `json:"buildCommands"`
	// Message explains an empty result (for example "No setup commands detected").
	Message string `json:"message,omitempty"`
	// SearchedFor lists the files that were looked for when nothing was detected.
	SearchedFor []string `json:"searchedFor,omitempty"`
}

// TestingInfo summarizes test frameworks and runners.
type TestingInfo struct {
	Frameworks      []string `json:"frameworks"`
	TestCommands    []string `json:"testCommands"`
	TestDirectories []string `json:"testDirectories"`
	TestFileCount   int      `json:"testFileCount"`
}

// DeploymentCIWorkflow describes a single CI/CD pipeline workflow.
type DeploymentCIWorkflow struct {
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	Triggers []string `json:"triggers"`
}

// DeploymentInfo summarizes Docker and CI/CD configurations.
type DeploymentInfo struct {
	DockerAvailable bool                   `json:"dockerAvailable"`
	DockerfilePaths []string               `json:"dockerfilePaths"`
	ComposePaths    []string               `json:"composePaths"`
	CIWorkflows     []DeploymentCIWorkflow `json:"ciWorkflows"`
	TargetPlatforms []string               `json:"targetPlatforms"`
}

// Provenance tracks the exact execution and version lineage of an analysis result.
type Provenance struct {
	Engine               string  `json:"engine"`
	EngineVersion        string  `json:"engineVersion"`
	RulesVersion         string  `json:"rulesVersion"`
	SchemaVersion        string  `json:"schemaVersion"`
	DurationMs           int64   `json:"durationMs"`
	RulesEvaluatedCount  int     `json:"rulesEvaluatedCount"`
	ComplexityTier       string  `json:"complexityTier"`
	ComplexityScore      float64 `json:"complexityScore"`
	SourceArtifactSha256 string  `json:"sourceArtifactSha256"`
	ScopeHash            string  `json:"scopeHash"`
}

// EpistemicConfidence represents the degree of certainty for a detected feature.
type EpistemicConfidence string

const (
	EpistemicConfidenceConfirmed        EpistemicConfidence = "CONFIRMED"
	EpistemicConfidenceStronglyInferred EpistemicConfidence = "STRONGLY_INFERRED"
	EpistemicConfidenceWeaklyInferred   EpistemicConfidence = "WEAKLY_INFERRED"
)

// Evidence represents a canonical, traceable piece of evidence.
type Evidence struct {
	ID          string              `json:"id"`
	SourceType  string              `json:"sourceType"`
	FilePath    string              `json:"filePath"`
	LineStart   *int                `json:"lineStart,omitempty"`
	LineEnd     *int                `json:"lineEnd,omitempty"`
	Symbol      *string             `json:"symbol,omitempty"`
	Detector    string              `json:"detector"`
	Confidence  EpistemicConfidence `json:"confidence"`
	Description string              `json:"description"`
}

// StructureNodeType defines whether a node is a file or directory.
type StructureNodeType string

const (
	StructureNodeDir  StructureNodeType = "directory"
	StructureNodeFile StructureNodeType = "file"
)

// StructureNode represents a single file or directory in the project tree.
type StructureNode struct {
	Path     string            `json:"path"`
	Name     string            `json:"name"`
	Type     StructureNodeType `json:"type"`
	Size     int64             `json:"size,omitempty"`
	Category string            `json:"category,omitempty"`
	Language string            `json:"language,omitempty"`
	Children []*StructureNode  `json:"children,omitempty"`
}

// ProjectStructure represents the full hierarchical structure of a project.
type ProjectStructure struct {
	RootName   string         `json:"rootName"`
	Root       *StructureNode `json:"root"`
	TotalFiles int            `json:"totalFiles"`
	TotalDirs  int            `json:"totalDirs"`
}

// ScorecardRecommendation represents an actionable recommendation based on intelligence findings.
type ScorecardRecommendation struct {
	Title        string `json:"title"`
	Description  string `json:"description"`
	Priority     string `json:"priority"`
	TargetNodeID string `json:"targetNodeId,omitempty"`
}

// ScorecardQualityScore represents a component or overall quality score.
type ScorecardQualityScore struct {
	Component string  `json:"component"`
	Score     float64 `json:"score"`
	Grade     string  `json:"grade"`
	Rationale string  `json:"rationale"`
}

// Scorecard contains overall and component scores and recommendations.
type Scorecard struct {
	OverallScore    float64                   `json:"overallScore"`
	OverallGrade    string                    `json:"overallGrade"`
	Components      []ScorecardQualityScore   `json:"components"`
	Recommendations []ScorecardRecommendation `json:"recommendations"`
}

// IntelligenceAnalysis encapsulates all findings from intelligence engines.
type IntelligenceAnalysis struct {
	Architecture any        `json:"architecture,omitempty"`
	Flow         any        `json:"flow,omitempty"`
	Impact       any        `json:"impact,omitempty"`
	Hotspots     any        `json:"hotspots,omitempty"`
	Security     any        `json:"security,omitempty"`
	Test         any        `json:"test,omitempty"`
	Config       any        `json:"config,omitempty"`
	Scorecard    *Scorecard `json:"scorecard,omitempty"`
}

// CanonicalAnalysisResult is the single source of truth data structure for PDFNest Repository Analyzer.
type CanonicalAnalysisResult struct {
	SchemaVersion string                `json:"schemaVersion"`
	AnalysisID    string                `json:"analysisId"`
	CreatedAt     time.Time             `json:"createdAt"`
	Repository    RepositoryInfo        `json:"repository"`
	Metrics       AnalysisMetrics       `json:"metrics"`
	Technologies  []TechnologyItem      `json:"technologies"`
	Dependencies  DependenciesBlock     `json:"dependencies"`
	Routes        []ApiRouteItem        `json:"routes"`
	Environment   EnvironmentBlock      `json:"environment"`
	Setup         SetupInfo             `json:"setup"`
	Testing       TestingInfo           `json:"testing"`
	Deployment    DeploymentInfo        `json:"deployment"`
	StructureTree string                `json:"structureTree"`
	Structure     *ProjectStructure     `json:"structure,omitempty"`
	Graph         any                   `json:"graph,omitempty"`
	GraphMetrics  any                   `json:"graphMetrics,omitempty"`
	Evidence      []Evidence            `json:"evidence,omitempty"`
	Provenance    Provenance            `json:"provenance"`
	Intelligence  *IntelligenceAnalysis `json:"intelligence,omitempty"`
	AI            any                   `json:"ai,omitempty"`
	// Warnings are short, content-free notes about skipped or capped analysis (paths and counts only).
	Warnings []string `json:"warnings,omitempty"`
	// Brief is a deterministic, size-capped Markdown summary of the result for pasting into an AI
	// assistant. It is built from the result itself, never contains secrets or source code, and is
	// never sent to any AI provider. BriefApproxTokens is a rough estimate (characters / 4).
	Brief             string `json:"brief,omitempty"`
	BriefApproxTokens int    `json:"briefApproxTokens,omitempty"`
	// Diagrams are deterministic architecture and API route diagrams built from the result itself.
	// Like Brief, they are never sent to any AI provider.
	Diagrams []Diagram `json:"diagrams,omitempty"`
	// Docs are deterministic generated documentation files (README, ARCHITECTURE, API, .env.example,
	// repo brief). Never sent to any AI provider.
	Docs []DocFile `json:"docs,omitempty"`
}

// Diagram is one generated diagram: Mermaid text plus a standalone SVG. Svg may be empty when it was
// dropped to stay under the size cap; TruncatedNote explains collapsed nodes or capped edges.
type Diagram struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	Mermaid       string `json:"mermaid"`
	Svg           string `json:"svg,omitempty"`
	TruncatedNote string `json:"truncatedNote,omitempty"`
}

// DocFile is one generated documentation file.
type DocFile struct {
	Path    string `json:"path"`
	Title   string `json:"title"`
	Content string `json:"content"`
}
