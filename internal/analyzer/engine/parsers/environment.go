package parsers

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/exclusion"
	"pdfnest-backend/internal/analyzer/engine/inventory"
)

// EnvironmentScanner builds the environment inventory from static evidence only: .env templates,
// source reads (Go, TS/JS, Python), docker-compose, Dockerfiles, CI workflows and platform configs.
type EnvironmentScanner struct{}

// NewEnvironmentScanner creates a new environment scanner.
func NewEnvironmentScanner() *EnvironmentScanner {
	return &EnvironmentScanner{}
}

// maxEnvScanBytes is the per-file size cap for environment scanning.
const maxEnvScanBytes = 512 * 1024

// ScanEnvironmentVariables returns the merged variable inventory.
func (s *EnvironmentScanner) ScanEnvironmentVariables(
	rootDir string,
	inv *inventory.ScopeInventory,
) []engine.EnvironmentVariable {
	vars, _ := s.ScanEnvironmentVariablesDetailed(rootDir, inv)
	return vars
}

// ScanEnvironmentVariablesDetailed also returns content-free warnings (counts only).
func (s *EnvironmentScanner) ScanEnvironmentVariablesDetailed(
	rootDir string,
	inv *inventory.ScopeInventory,
) ([]engine.EnvironmentVariable, []string) {
	var obs []envObs
	var goFiles []goSource
	skippedLarge := 0

	for _, file := range inv.Files {
		if file.IsExcluded || file.IsDirectory {
			continue
		}
		rel := file.RelPath
		norm := strings.ToLower(rel)
		base := filepath.Base(norm)
		abs := filepath.Join(rootDir, rel)

		isTemplate := exclusion.IsSafeEnvTemplate(rel)
		isCompose := base == "docker-compose.yml" || base == "docker-compose.yaml" || base == "compose.yml" || base == "compose.yaml" ||
			(strings.HasPrefix(base, "docker-compose.") && (strings.HasSuffix(base, ".yml") || strings.HasSuffix(base, ".yaml")))
		isDocker := base == "dockerfile" || strings.HasPrefix(base, "dockerfile.")
		isWorkflow := (strings.HasPrefix(norm, ".github/workflows/") || strings.Contains(norm, "/.github/workflows/")) &&
			(strings.HasSuffix(norm, ".yml") || strings.HasSuffix(norm, ".yaml"))
		isPlatform := base == "vercel.json" || base == "netlify.toml" || base == "fly.toml"
		ext := strings.ToLower(filepath.Ext(norm))
		isCode := file.Category == inventory.CategorySource && !isTemplate &&
			(ext == ".go" || ext == ".py" || isJSFamily(norm) || ext == ".mts" || ext == ".cts")
		if ext == ".go" && strings.HasSuffix(norm, "_test.go") {
			isCode = false
		}
		if !(isTemplate || isCompose || isDocker || isWorkflow || isPlatform || isCode) {
			continue
		}
		if file.Size > maxEnvScanBytes {
			skippedLarge++
			continue
		}
		content, err := os.ReadFile(abs)
		if err != nil {
			continue
		}

		switch {
		case isTemplate:
			obs = append(obs, scanEnvTemplate(rel, content)...)
		case isCompose:
			obs = append(obs, scanComposeEnv(rel, content)...)
		case isDocker:
			obs = append(obs, scanDockerfileEnv(rel, content)...)
		case isWorkflow:
			obs = append(obs, scanWorkflowEnv(rel, content)...)
		case isPlatform:
			obs = append(obs, scanPlatformConfigEnv(rel, base, content)...)
		case ext == ".go":
			goFiles = append(goFiles, goSource{rel: rel, src: content})
		case ext == ".py":
			obs = append(obs, scanPythonEnv(rel, content)...)
		default:
			obs = append(obs, scanJSEnv(rel, content)...)
		}
	}
	obs = append(obs, scanGoEnv(goFiles)...)

	vars, warnings := finalizeEnvironment(obs)
	if skippedLarge > 0 {
		warnings = append(warnings, fmt.Sprintf("environment scan skipped %d file(s) larger than %d KB", skippedLarge, maxEnvScanBytes/1024))
	}
	return vars, warnings
}

func inferEnvType(name string, sampleValue string) engine.EnvVarType {
	upper := strings.ToUpper(name)
	if isSecretEnvName(name) {
		return engine.EnvVarSecret
	}

	if strings.Contains(upper, "URL") ||
		strings.Contains(upper, "URI") ||
		strings.HasPrefix(sampleValue, "http://") ||
		strings.HasPrefix(sampleValue, "https://") ||
		strings.HasPrefix(sampleValue, "redis://") ||
		strings.HasPrefix(sampleValue, "postgres://") {
		return engine.EnvVarURL
	}

	if strings.Contains(upper, "PORT") ||
		strings.Contains(upper, "TIMEOUT") ||
		strings.Contains(upper, "COUNT") ||
		strings.Contains(upper, "LIMIT") ||
		strings.HasSuffix(upper, "_TTL") {
		return engine.EnvVarNumber
	}

	if strings.Contains(upper, "ENABLE") ||
		strings.Contains(upper, "DISABLE") ||
		strings.Contains(upper, "IS_") ||
		strings.Contains(upper, "DEBUG") {
		return engine.EnvVarBoolean
	}

	return engine.EnvVarString
}
