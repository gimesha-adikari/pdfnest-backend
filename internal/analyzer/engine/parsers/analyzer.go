package parsers

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/inventory"
)

// AnalysisFacts groups all deterministic static repository facts extracted during Phase 3.
type AnalysisFacts struct {
	Manifests    []*ManifestResult
	RuntimeDeps  []engine.DependencyItem
	DevDeps      []engine.DependencyItem
	Technologies []engine.TechnologyItem
	Environment  []engine.EnvironmentVariable
	Routes       []engine.ApiRouteItem
	Testing      engine.TestingInfo
	Deployment   engine.DeploymentInfo
	Setup        engine.SetupInfo
	Warnings     []string
}

// AnalyzeRepositoryFacts orchestrates static manifest parsing, dependency merging, technology evidence detection,
// negative assertion calculation, environment scanning, route extraction, and testing/deployment fact extraction.
func AnalyzeRepositoryFacts(
	ctx context.Context,
	rootDir string,
	inv *inventory.ScopeInventory,
) (*AnalysisFacts, error) {
	if inv == nil {
		return nil, fmt.Errorf("scope inventory is nil")
	}

	registry := NewRegistry()
	manifestResults := make([]*ManifestResult, 0, len(inv.ManifestsFound))
	allWarnings := make([]string, 0)

	// 1. Parse all discovered included manifest files
	for _, file := range inv.Files {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		if file.IsExcluded || file.Category != inventory.CategoryManifest {
			continue
		}

		absPath := filepath.Join(rootDir, file.RelPath)
		content, err := os.ReadFile(absPath)
		if err != nil {
			allWarnings = append(allWarnings, fmt.Sprintf("could not read manifest %s", file.RelPath))
			continue
		}

		res, err := registry.ParseManifest(file.RelPath, content)
		if err == nil && res != nil {
			manifestResults = append(manifestResults, res)
			for _, w := range res.Warnings {
				allWarnings = append(allWarnings, manifestWarning(file.RelPath, w))
			}
		}
	}

	// 2. Merge and sort all dependencies deterministically
	rawRuntime, rawDev := MergeDependencies(manifestResults)

	runtimeDeps := make([]engine.DependencyItem, 0, len(rawRuntime))
	allRawDeps := make([]DependencyRecord, 0, len(rawRuntime)+len(rawDev))
	for _, d := range rawRuntime {
		runtimeDeps = append(runtimeDeps, engine.DependencyItem{
			Name:    d.Name,
			Version: d.Version,
			Manager: d.Manager,
			IsDev:   false,
			Scope:   scopeOrDefault(d, "runtime"),
		})
		allRawDeps = append(allRawDeps, d)
	}

	devDeps := make([]engine.DependencyItem, 0, len(rawDev))
	for _, d := range rawDev {
		devDeps = append(devDeps, engine.DependencyItem{
			Name:    d.Name,
			Version: d.Version,
			Manager: d.Manager,
			IsDev:   true,
			Scope:   scopeOrDefault(d, "dev"),
		})
		allRawDeps = append(allRawDeps, d)
	}

	// 3. Scan environment variables
	envScanner := NewEnvironmentScanner()
	envVars, envWarnings := envScanner.ScanEnvironmentVariablesDetailed(rootDir, inv)
	allWarnings = append(allWarnings, envWarnings...)

	envNames := make([]string, 0, len(envVars))
	for _, ev := range envVars {
		envNames = append(envNames, ev.Name)
	}

	// 4. Detect technologies and evaluate negative assertions
	technologies := DetectTechnologies(inv, allRawDeps, envNames)

	// 5. Extract static API routes
	routeExtractor := NewRouteExtractor()
	routes, routeWarnings := routeExtractor.ExtractRoutesDetailed(rootDir, inv)
	allWarnings = append(allWarnings, routeWarnings...)

	// 6. Extract testing & deployment info
	testingInfo := ExtractTestingInfo(inv, manifestResults, technologies)
	deploymentInfo := ExtractDeploymentInfo(inv)

	// 7. Generate setup commands
	setupInfo := generateSetupInfo(rootDir, inv, manifestResults)

	maskFactValues(runtimeDeps, devDeps, technologies, &setupInfo)

	return &AnalysisFacts{
		Manifests:    manifestResults,
		RuntimeDeps:  runtimeDeps,
		DevDeps:      devDeps,
		Technologies: technologies,
		Environment:  envVars,
		Routes:       routes,
		Testing:      testingInfo,
		Deployment:   deploymentInfo,
		Setup:        setupInfo,
		Warnings:     allWarnings,
	}, nil
}

func scopeOrDefault(d DependencyRecord, fallback string) string {
	if d.Scope != "" {
		return d.Scope
	}
	return fallback
}

// maskFactValues hides URL credentials and secret-looking query values in every free-text
// value that originates from repository content: dependency specifiers (for example
// git+https://user:token@host/repo), setup commands, prerequisites and evidence snippets.
func maskFactValues(runtimeDeps, devDeps []engine.DependencyItem, techs []engine.TechnologyItem, setup *engine.SetupInfo) {
	for i := range runtimeDeps {
		runtimeDeps[i].Version = MaskSensitiveText(runtimeDeps[i].Version)
	}
	for i := range devDeps {
		devDeps[i].Version = MaskSensitiveText(devDeps[i].Version)
	}
	for i := range techs {
		if techs[i].Version != nil {
			v := MaskSensitiveText(*techs[i].Version)
			techs[i].Version = &v
		}
		for j := range techs[i].Evidence {
			techs[i].Evidence[j].Detail = MaskSensitiveText(techs[i].Evidence[j].Detail)
			if techs[i].Evidence[j].Snippet != nil {
				sn := MaskSensitiveText(*techs[i].Evidence[j].Snippet)
				techs[i].Evidence[j].Snippet = &sn
			}
		}
	}
	for i := range setup.Prerequisites {
		setup.Prerequisites[i] = MaskSensitiveText(setup.Prerequisites[i])
	}
	for _, list := range [][]engine.SetupCommand{setup.InstallCommands, setup.RunCommands, setup.BuildCommands} {
		for i := range list {
			list[i].Cmd = MaskSensitiveText(list[i].Cmd)
			list[i].Label = MaskSensitiveText(list[i].Label)
		}
	}
}

// manifestWarning names the manifest and keeps only the leading clause of the parser message
// (for example "malformed package.json"), dropping any decoder detail that could echo file content.
func manifestWarning(relPath, msg string) string {
	if i := strings.Index(msg, ":"); i > 0 {
		msg = msg[:i]
	}
	return fmt.Sprintf("%s: %s", relPath, strings.TrimSpace(msg))
}
