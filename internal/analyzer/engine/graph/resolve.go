package graph

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/ast"
	"pdfnest-backend/internal/analyzer/engine/inventory"
	"pdfnest-backend/internal/analyzer/engine/parsers"
)

// GoModule maps a Go module path to the repository directory holding its go.mod.
type GoModule struct {
	Path string
	Dir  string // "" for the repository root
}

// BuildOptions tunes graph construction.
type BuildOptions struct {
	GoModules []GoModule
	// Aliases maps an import prefix such as "@/" to a repository-relative directory.
	Aliases map[string]string
	// MaxNodes and MaxEdges cap the graph size; zero means unlimited.
	MaxNodes int
	MaxEdges int
}

// GoModulesFromFacts reads module paths from parsed go.mod manifests.
func GoModulesFromFacts(facts *parsers.AnalysisFacts) []GoModule {
	var mods []GoModule
	if facts == nil {
		return mods
	}
	for _, m := range facts.Manifests {
		if m == nil || m.Type != parsers.ManifestGoMod || m.ProjectName == "" {
			continue
		}
		dir := path.Dir(strings.ReplaceAll(m.Path, "\\", "/"))
		if dir == "." {
			dir = ""
		}
		mods = append(mods, GoModule{Path: m.ProjectName, Dir: dir})
	}
	sort.Slice(mods, func(i, j int) bool { return len(mods[i].Path) > len(mods[j].Path) })
	return mods
}

var tsExts = []string{"", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".json"}

// resolveImport maps an import to the repository file or directory it points at.
// Only imports that resolve to something inside the repository return ok.
func resolveImport(srcFile, spec string, files, dirs map[string]bool, opts BuildOptions) (targetID string, ok bool) {
	if strings.HasSuffix(srcFile, ".go") {
		for _, m := range opts.GoModules {
			if spec != m.Path && !strings.HasPrefix(spec, m.Path+"/") {
				continue
			}
			rel := strings.TrimPrefix(strings.TrimPrefix(spec, m.Path), "/")
			rel = path.Join(m.Dir, rel)
			if rel == "." {
				rel = ""
			}
			if dirs[rel] {
				return "dir:" + rel, true
			}
			return "", false
		}
		return "", false
	}

	var base string
	switch {
	case strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") || spec == "." || spec == "..":
		base = path.Join(path.Dir(srcFile), spec)
	default:
		matched := false
		for prefix, dir := range opts.Aliases {
			if strings.HasPrefix(spec, prefix) {
				base = path.Join(dir, strings.TrimPrefix(spec, prefix))
				matched = true
				break
			}
		}
		if !matched {
			return "", false
		}
	}
	candidates := []string{base}
	if ext := path.Ext(base); ext == ".js" || ext == ".jsx" || ext == ".mjs" || ext == ".cjs" {
		stem := strings.TrimSuffix(base, ext)
		candidates = append(candidates, stem+".ts", stem+".tsx")
	}
	for _, c := range candidates {
		for _, e := range tsExts {
			if files[c+e] {
				return "file:" + c + e, true
			}
		}
	}
	for _, e := range tsExts[1:] {
		if files[base+"/index"+e] {
			return "file:" + base + "/index" + e, true
		}
	}
	return "", false
}

func symbolID(sym ast.SymbolItem) string {
	if r := cleanReceiver(sym.Receiver); r != "" {
		return fmt.Sprintf("sym:%s:%s.%s", sym.SourceFile, r, sym.Name)
	}
	return fmt.Sprintf("sym:%s:%s", sym.SourceFile, sym.Name)
}

func cleanReceiver(r string) string {
	r = strings.TrimLeft(strings.TrimSpace(r), "*")
	if i := strings.IndexAny(r, "[ "); i > 0 {
		r = r[:i]
	}
	return r
}

// ExtractASTGraph turns AST facts into symbol entities, defines edges and import edges that
// resolve to a repository file or directory. External imports are not graph edges.
func ExtractASTGraph(astFacts *ast.ASTAnalysisResult, inv *inventory.ScopeInventory, opts BuildOptions) *ExtractionResult {
	res := &ExtractionResult{}
	if astFacts == nil || inv == nil {
		return res
	}
	files := map[string]bool{}
	dirs := map[string]bool{"": true}
	for _, f := range inv.Files {
		if f.IsExcluded || f.IsDirectory {
			continue
		}
		rel := strings.ReplaceAll(f.RelPath, "\\", "/")
		files[rel] = true
		for d := path.Dir(rel); d != "." && d != "/"; d = path.Dir(d) {
			dirs[d] = true
		}
	}

	for _, sym := range astFacts.Symbols {
		if !files[sym.SourceFile] {
			continue
		}
		fileID := "file:" + sym.SourceFile
		id := symbolID(sym)
		props := map[string]any{"kind": string(sym.Kind), "line": sym.LineNumber, "exported": sym.Exported}
		if r := cleanReceiver(sym.Receiver); r != "" {
			props["receiver"] = r
		}
		res.Entities = append(res.Entities, &GraphEntity{ID: id, Kind: EntitySymbol, Name: sym.Name, Path: sym.SourceFile, Properties: props})
		res.Edges = append(res.Edges, &GraphEdge{
			ID: fmt.Sprintf("edge:defines:%s:%s", fileID, id), SourceID: fileID, TargetID: id, Type: RelDefines,
			Confidence: engine.EpistemicConfidenceConfirmed,
			Provenance: RelationshipProvenance{Kind: RelationshipKindDirect, Detector: "ast_extractor"},
		})
	}

	seen := map[string]bool{}
	for _, imp := range astFacts.Imports {
		if !files[imp.SourceFile] {
			continue
		}
		target, ok := resolveImport(imp.SourceFile, imp.ImportPath, files, dirs, opts)
		if !ok {
			continue
		}
		fileID := "file:" + imp.SourceFile
		if target == fileID {
			continue
		}
		edgeID := fmt.Sprintf("edge:imports:%s:%s", fileID, target)
		if seen[edgeID] {
			continue
		}
		seen[edgeID] = true
		line := imp.LineNumber
		res.Edges = append(res.Edges, &GraphEdge{
			ID: edgeID, SourceID: fileID, TargetID: target, Type: RelImports,
			Confidence: engine.EpistemicConfidenceConfirmed,
			Provenance: RelationshipProvenance{Kind: RelationshipKindDirect, Detector: "ast_extractor"},
			Evidence: []engine.Evidence{{
				SourceType: "import", FilePath: imp.SourceFile, LineStart: &line, Detector: "ast_extractor",
				Confidence: engine.EpistemicConfidenceConfirmed, Description: "Imports a repository " + kindWord(target),
			}},
		})
	}
	return res
}

func kindWord(id string) string {
	if strings.HasPrefix(id, "dir:") {
		return "package"
	}
	return "module"
}

// ExtractHandlerEdges links a route to the function that serves it, but only when the handler
// name resolves to exactly one function or method (same file first, then same directory for Go).
// Ambiguous or unresolvable handlers produce no edge.
func ExtractHandlerEdges(facts *parsers.AnalysisFacts, astFacts *ast.ASTAnalysisResult) *ExtractionResult {
	res := &ExtractionResult{}
	if facts == nil || astFacts == nil {
		return res
	}
	byFile := map[string]map[string][]string{}
	byDir := map[string]map[string][]string{}
	for _, sym := range astFacts.Symbols {
		if sym.Kind != ast.SymbolKindFunction && sym.Kind != ast.SymbolKindMethod {
			continue
		}
		id := symbolID(sym)
		if byFile[sym.SourceFile] == nil {
			byFile[sym.SourceFile] = map[string][]string{}
		}
		byFile[sym.SourceFile][sym.Name] = append(byFile[sym.SourceFile][sym.Name], id)
		if strings.HasSuffix(sym.SourceFile, ".go") {
			d := path.Dir(sym.SourceFile)
			if byDir[d] == nil {
				byDir[d] = map[string][]string{}
			}
			byDir[d][sym.Name] = append(byDir[d][sym.Name], id)
		}
	}
	for _, r := range facts.Routes {
		if r.InferredHandler == nil || *r.InferredHandler == "" {
			continue
		}
		name := *r.InferredHandler
		if i := strings.LastIndex(name, "."); i >= 0 {
			name = name[i+1:]
		}
		cands := byFile[r.SourceFile][name]
		conf := engine.EpistemicConfidenceStronglyInferred
		if len(cands) == 0 && strings.HasSuffix(r.SourceFile, ".go") {
			cands = byDir[path.Dir(r.SourceFile)][name]
		}
		if len(cands) != 1 {
			continue
		}
		routeID := fmt.Sprintf("route:%s:%s", r.Method, r.Path)
		var ev []engine.Evidence
		if r.LineNumber != nil {
			ev = append(ev, engine.Evidence{SourceType: "route", FilePath: r.SourceFile, LineStart: r.LineNumber, Detector: "handler_resolver",
				Confidence: conf, Description: "Route handler name matches exactly one function in scope"})
		}
		res.Edges = append(res.Edges, &GraphEdge{
			ID: fmt.Sprintf("edge:handled_by:%s:%s", routeID, cands[0]), SourceID: routeID, TargetID: cands[0], Type: RelHandledBy,
			Confidence: conf,
			Provenance: RelationshipProvenance{Kind: RelationshipKindInferred, Detector: "handler_resolver"},
			Evidence:   ev,
		})
	}
	return res
}
