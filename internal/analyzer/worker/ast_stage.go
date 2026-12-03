package worker

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"pdfnest-backend/internal/analyzer/engine/ast"
	"pdfnest-backend/internal/analyzer/engine/inventory"
)

// astTimeBudget is a variable only so tests can shrink it.
var astTimeBudget = ASTTimeBudget

// astOutcome is the result of the bounded static-analysis stage.
type astOutcome struct {
	Facts    *ast.ASTAnalysisResult
	Warnings []string
	Aliases  map[string]string
}

var astExts = map[string]bool{".py": true, ".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true}

// runASTStage parses supported source files with the static AST engine under hard caps. It never
// fails the job: parse errors, caps and time-budget stops become warnings and partial facts.
// Warnings contain counts and file paths only.
func runASTStage(ctx context.Context, rootDir string, inv *inventory.ScopeInventory) (out astOutcome) {
	defer func() {
		if r := recover(); r != nil {
			out = astOutcome{Warnings: []string{"source analysis stopped unexpectedly; relationships are not available"}}
		}
	}()

	var targets []string
	for _, f := range inv.Files {
		if f.IsExcluded || f.IsDirectory || f.IsSymlink || f.Category != inventory.CategorySource {
			continue
		}
		if astExts[strings.ToLower(path.Ext(f.RelPath))] {
			targets = append(targets, strings.ReplaceAll(f.RelPath, "\\", "/"))
		}
	}
	if len(targets) == 0 {
		return out
	}
	sort.Strings(targets)

	budget := astTimeBudget
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < ASTMinRemainingForStage {
			out.Warnings = append(out.Warnings, "source relationship analysis was skipped because the job had little time left")
			return out
		}
		if remaining-ASTMinRemainingForStage < budget {
			budget = remaining - ASTMinRemainingForStage
		}
	}

	capped := 0
	if len(targets) > ASTMaxFiles {
		capped = len(targets) - ASTMaxFiles
		targets = targets[:ASTMaxFiles]
	}

	stageCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	limits := &ast.ResourceLimits{MaxFileSize: ASTMaxFileBytes, MaxCandidateFiles: ASTMaxFiles}
	res, err := ast.NewAnalyzer(limits).Analyze(stageCtx, ast.ASTRequest{RootDir: rootDir, TargetFiles: targets, Limits: limits})
	if res == nil {
		out.Warnings = append(out.Warnings, "source relationship analysis failed; relationships are not available")
		return out
	}
	out.Facts = res

	if capped > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("source analysis parsed the first %d files; %d more were skipped (file cap)", ASTMaxFiles, capped))
	}
	if err != nil && stageCtx.Err() != nil {
		out.Warnings = append(out.Warnings, fmt.Sprintf("source analysis stopped at its %ds time budget after %d files; relationships are partial", int(budget/time.Second), res.FilesAnalyzed))
	}

	var oversize, parseFail []string
	for _, d := range res.Diagnostics {
		switch d.Code {
		case "FILE_SIZE_LIMIT_EXCEEDED":
			oversize = append(oversize, d.SourceFile)
		case "PARSER_ERROR", "PARSE_SYNTAX_ERROR", "PANIC_RECOVERED", "FILE_READ_ERROR":
			parseFail = append(parseFail, d.SourceFile)
		}
	}
	if len(oversize) > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("source analysis skipped %d file(s) over %d KB%s", len(oversize), ASTMaxFileBytes/1024, pathList(oversize)))
	}
	if len(parseFail) > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("source analysis could not parse %d file(s)%s", len(parseFail), pathList(parseFail)))
	}

	out.Aliases = readPathAliases(rootDir, inv)
	return out
}

func pathList(paths []string) string {
	sort.Strings(paths)
	if len(paths) > 3 {
		return ": " + strings.Join(paths[:3], ", ") + ", ..."
	}
	return ": " + strings.Join(paths, ", ")
}

var reAliasPaths = regexp.MustCompile(`"([^"*]+)/\*"\s*:\s*\[\s*"([^"*]*)/?\*?"`)

// readPathAliases reads simple `"@/*": ["./src/*"]` mappings from a root tsconfig/jsconfig.
// Anything it cannot read stays an unresolved import (no edge), never a guess.
func readPathAliases(rootDir string, inv *inventory.ScopeInventory) map[string]string {
	aliases := map[string]string{}
	for _, f := range inv.Files {
		rel := strings.ToLower(f.RelPath)
		if f.IsExcluded || (rel != "tsconfig.json" && rel != "jsconfig.json") {
			continue
		}
		data, err := readSmallFile(rootDir, f.RelPath, 256*1024)
		if err != nil {
			continue
		}
		for _, m := range reAliasPaths.FindAllStringSubmatch(string(data), -1) {
			target := path.Clean(strings.TrimPrefix(m[2], "./"))
			if target == "." {
				target = ""
			}
			aliases[m[1]+"/"] = target
		}
	}
	return aliases
}

func readSmallFile(rootDir, rel string, max int64) ([]byte, error) {
	abs := path.Join(strings.ReplaceAll(rootDir, "\\", "/"), rel)
	f, err := os.Open(abs)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, max))
}
