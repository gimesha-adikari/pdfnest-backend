package report

import (
	"fmt"
	"sort"
	"strings"

	"pdfnest-backend/internal/analyzer/engine"
)

// DocsMaxBytes caps the total size of all generated documentation files.
const DocsMaxBytes = 200 * 1024

const docNote = "> Generated from static analysis by Platen Repository Analyzer; review before publishing."

// Doc file paths.
const (
	DocReadme       = "README.generated.md"
	DocArchitecture = "ARCHITECTURE.md"
	DocAPI          = "API.md"
	DocEnvExample   = ".env.example"
	DocBrief        = "REPO_BRIEF.md"
)

// docText makes a repository-derived string safe for Markdown prose and tables.
func docText(s string, max int) string {
	s = briefScrub(s, max)
	s = strings.ReplaceAll(s, "|", "\\|")
	return s
}

func docRepoName(res *engine.CanonicalAnalysisResult) string {
	if n := briefScrub(res.Repository.Name, 80); n != "" {
		return n
	}
	return "repository"
}

func mermaidBlock(ds []engine.Diagram, id string) string {
	for _, d := range ds {
		if d.ID == id && d.Mermaid != "" {
			return "```mermaid\n" + strings.TrimRight(d.Mermaid, "\n") + "\n```\n"
		}
	}
	return ""
}

func archComponents(res *engine.CanonicalAnalysisResult) []briefArchComponent {
	if res.Intelligence == nil {
		return nil
	}
	var comps []briefArchComponent
	if !decodeInto(res.Intelligence.Architecture, &comps) {
		return nil
	}
	var out []briefArchComponent
	for _, c := range comps {
		if c.Path != "" {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// roleOf returns the architecture tier as a role, but never the generic "Module" tier.
func roleOf(c briefArchComponent) string {
	if c.Tier == "" || c.Tier == "Module" {
		return ""
	}
	return docText(c.Tier, 20)
}

func docReadme(res *engine.CanonicalAnalysisResult, comps []briefArchComponent) string {
	var sb strings.Builder
	sb.WriteString(docNote + "\n\n# " + docRepoName(res) + "\n")

	// What was detected.
	var detected []string
	langs := append([]engine.LanguageMetric(nil), res.Metrics.Languages...)
	sort.SliceStable(langs, func(i, j int) bool {
		if langs[i].Bytes != langs[j].Bytes {
			return langs[i].Bytes > langs[j].Bytes
		}
		return langs[i].Name < langs[j].Name
	})
	var ls []string
	for _, l := range langs {
		if l.Name != "" && int(l.Percentage+0.5) >= 1 && len(ls) < 8 {
			ls = append(ls, docText(l.Name, 40))
		}
	}
	if len(ls) > 0 {
		detected = append(detected, "- Languages: "+strings.Join(ls, ", "))
	}
	var fw []string
	seen := map[string]bool{}
	for _, t := range res.Technologies {
		n := docText(t.Name, 40)
		if t.Category == engine.CategoryFramework && n != "" && !seen[n] {
			seen[n] = true
			fw = append(fw, n)
		}
	}
	sort.Strings(fw)
	if len(fw) > 0 {
		detected = append(detected, "- Frameworks: "+strings.Join(fw, ", "))
	}
	if len(detected) > 0 {
		sb.WriteString("\n## What was detected\n\n" + strings.Join(detected, "\n") + "\n")
	}

	// Prerequisites and setup.
	var pre []string
	for _, p := range res.Setup.Prerequisites {
		if p = docText(p, 80); p != "" {
			pre = append(pre, "- "+p)
		}
	}
	if len(pre) > 0 {
		sb.WriteString("\n## Prerequisites\n\n" + strings.Join(pre, "\n") + "\n")
	}
	var steps []string
	add := func(label string, in []engine.SetupCommand) {
		// Detection order is not stable between runs; sort so the document is byte-identical.
		cmds := append([]engine.SetupCommand(nil), in...)
		sort.SliceStable(cmds, func(i, j int) bool {
			if cmds[i].Cmd != cmds[j].Cmd {
				return cmds[i].Cmd < cmds[j].Cmd
			}
			return cmds[i].Source < cmds[j].Source
		})
		for _, c := range cmds {
			cmd := docText(c.Cmd, 160)
			if cmd == "" {
				continue
			}
			line := fmt.Sprintf("- %s: `%s`", label, strings.ReplaceAll(cmd, "`", "'"))
			if c.Source != "" {
				line += " (from " + docText(c.Source, 80) + ")"
			}
			steps = append(steps, line)
		}
	}
	add("Install", res.Setup.InstallCommands)
	add("Build", res.Setup.BuildCommands)
	add("Run", res.Setup.RunCommands)
	for _, c := range res.Testing.TestCommands {
		if c = docText(c, 160); c != "" {
			steps = append(steps, fmt.Sprintf("- Test: `%s`", strings.ReplaceAll(c, "`", "'")))
		}
	}
	if len(steps) > 0 {
		sb.WriteString("\n## Setup and run\n\n" + strings.Join(steps, "\n") + "\n")
	}

	// Project structure: top-level directories; a role only where Architecture gives one.
	if res.Structure != nil && res.Structure.Root != nil {
		roles := map[string]string{}
		for _, c := range comps {
			if r := roleOf(c); r != "" {
				roles[c.Path] = r
			}
		}
		var dirs []string
		for _, ch := range res.Structure.Root.Children {
			if ch != nil && ch.Type == engine.StructureNodeDir && ch.Name != "" {
				dirs = append(dirs, ch.Name)
			}
		}
		sort.Strings(dirs)
		var lines []string
		for i, d := range dirs {
			if i >= 30 {
				lines = append(lines, fmt.Sprintf("- …and %d more directories", len(dirs)-30))
				break
			}
			line := "- `" + strings.ReplaceAll(docText(d, 60), "`", "'") + "/`"
			if r, ok := roles[d]; ok {
				line += " (" + r + ")"
			}
			lines = append(lines, line)
		}
		if len(lines) > 0 {
			sb.WriteString("\n## Project structure\n\n" + strings.Join(lines, "\n") + "\n")
		}
	}

	// Environment variables.
	if vars := res.Environment.Variables; len(vars) > 0 {
		req, opt, unk := 0, 0, 0
		for _, v := range vars {
			switch {
			case v.Status == "required" || (v.Status == "" && v.Required):
				req++
			case v.Status == "optional":
				opt++
			default:
				unk++
			}
		}
		sb.WriteString(fmt.Sprintf("\n## Environment variables\n\n%d variables detected: %d required, %d optional, %d unknown. Names only; values are never listed.", len(vars), req, opt, unk))
		if res.Environment.EnvExample != "" {
			sb.WriteString(" See [`.env.example`](.env.example).")
		}
		sb.WriteString("\n")
	}

	// API summary.
	if len(res.Routes) > 0 {
		groups := groupRoutes(res.Routes)
		sort.SliceStable(groups, func(i, j int) bool { return len(groups[i].routes) > len(groups[j].routes) })
		sb.WriteString(fmt.Sprintf("\n## API\n\n%d routes detected in %d groups. See [API.md](API.md).\n\n", len(res.Routes), len(groups)))
		for i, g := range groups {
			if i >= 15 {
				sb.WriteString(fmt.Sprintf("- …and %d more groups\n", len(groups)-15))
				break
			}
			extra := ""
			if g.relative {
				extra = " (prefix unresolved)"
			}
			sb.WriteString(fmt.Sprintf("- `%s`: %d%s\n", strings.ReplaceAll(docText(g.prefix, 60), "`", "'"), len(g.routes), extra))
		}
	}
	return sb.String()
}

func docArchitectureFile(res *engine.CanonicalAnalysisResult, comps []briefArchComponent, ds []engine.Diagram) string {
	var sb strings.Builder
	sb.WriteString(docNote + "\n\n# Architecture: " + docRepoName(res) + "\n")
	if len(comps) > 0 {
		sb.WriteString("\n## Modules\n\n| Module | Role | Files | Imported by |\n| --- | --- | ---: | ---: |\n")
		for _, c := range comps {
			role := roleOf(c)
			if role == "" {
				role = "-"
			}
			files := "-"
			if c.FileCount > 0 {
				files = fmt.Sprint(c.FileCount)
			}
			sb.WriteString(fmt.Sprintf("| `%s` | %s | %s | %d |\n", strings.ReplaceAll(docText(c.Path, 80), "`", "'"), role, files, c.ImportedBy))
		}
		var dep []string
		for _, c := range comps {
			deps := append(c.DependsOn[:0:0], c.DependsOn...)
			if len(deps) == 0 {
				continue
			}
			sort.SliceStable(deps, func(i, j int) bool {
				if deps[i].Imports != deps[j].Imports {
					return deps[i].Imports > deps[j].Imports
				}
				return deps[i].TargetID < deps[j].TargetID
			})
			var parts []string
			for i, d := range deps {
				if i >= 5 {
					parts = append(parts, fmt.Sprintf("+%d more", len(deps)-5))
					break
				}
				parts = append(parts, fmt.Sprintf("`%s` (%d)", strings.ReplaceAll(docText(stripEntityPrefix(d.TargetID), 80), "`", "'"), d.Imports))
			}
			dep = append(dep, fmt.Sprintf("- `%s` depends on %s", strings.ReplaceAll(docText(c.Path, 80), "`", "'"), strings.Join(parts, ", ")))
		}
		if len(dep) > 0 {
			sb.WriteString("\n## Dependencies\n\nImport counts between modules, strongest first.\n\n" + strings.Join(dep, "\n") + "\n")
		}
	}
	if b := mermaidBlock(ds, "architecture"); b != "" {
		sb.WriteString("\n## Diagram\n\n" + b)
		for _, d := range ds {
			if d.ID == "architecture" && d.TruncatedNote != "" {
				sb.WriteString("\n_" + d.TruncatedNote + "_\n")
			}
		}
	}
	if res.Intelligence != nil {
		var hs []briefHotspot
		if decodeInto(res.Intelligence.Hotspots, &hs) && len(hs) > 0 {
			sort.SliceStable(hs, func(i, j int) bool {
				if hs[i].HotspotMetric != hs[j].HotspotMetric {
					return hs[i].HotspotMetric > hs[j].HotspotMetric
				}
				return hs[i].EntityID < hs[j].EntityID
			})
			sb.WriteString("\n## Key files\n\nRanked by coupling (fan-in: files that use it, fan-out: files it uses).\n\n| File | Fan-in | Fan-out |\n| --- | ---: | ---: |\n")
			for i, h := range hs {
				if i >= 15 {
					break
				}
				sb.WriteString(fmt.Sprintf("| `%s` | %d | %d |\n", strings.ReplaceAll(docText(stripEntityPrefix(h.EntityID), 120), "`", "'"), h.FanIn, h.FanOut))
			}
		}
	}
	var hl []string
	for _, r := range sortedRoutes(res.Routes) {
		if r.InferredHandler == nil || *r.InferredHandler == "" {
			continue
		}
		if len(hl) >= 10 {
			break
		}
		hl = append(hl, fmt.Sprintf("- `%s %s` handled by `%s`%s", docText(strings.ToUpper(r.Method), 10), strings.ReplaceAll(docText(r.Path, 80), "`", "'"), strings.ReplaceAll(docText(*r.InferredHandler, 80), "`", "'"), fileLoc(r)))
	}
	if len(hl) > 0 {
		sb.WriteString("\n## Route to handler\n\n" + strings.Join(hl, "\n") + "\n")
	}
	if len(comps) == 0 && !strings.Contains(sb.String(), "## ") {
		return ""
	}
	return sb.String()
}

func sortedRoutes(in []engine.ApiRouteItem) []engine.ApiRouteItem {
	rs := append([]engine.ApiRouteItem(nil), in...)
	sort.SliceStable(rs, func(i, j int) bool {
		if rs[i].Path != rs[j].Path {
			return rs[i].Path < rs[j].Path
		}
		if rs[i].Method != rs[j].Method {
			return rs[i].Method < rs[j].Method
		}
		return rs[i].SourceFile < rs[j].SourceFile
	})
	return rs
}

func fileLoc(r engine.ApiRouteItem) string {
	if r.SourceFile == "" {
		return ""
	}
	loc := docText(r.SourceFile, 100)
	if r.LineNumber != nil && *r.LineNumber > 0 {
		loc += fmt.Sprintf(":%d", *r.LineNumber)
	}
	return " (" + strings.ReplaceAll(loc, "`", "'") + ")"
}

func docAPIFile(res *engine.CanonicalAnalysisResult, ds []engine.Diagram) string {
	if len(res.Routes) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(docNote + "\n\n# API: " + docRepoName(res) + "\n\n")
	groups := groupRoutes(res.Routes)
	rel := 0
	for _, g := range groups {
		if g.relative {
			rel += len(g.routes)
		}
	}
	sb.WriteString(fmt.Sprintf("%d routes in %d groups, grouped by path prefix.\n", len(res.Routes), len(groups)))
	if rel > 0 {
		sb.WriteString(fmt.Sprintf("\n> %d route(s) are marked \"prefix unresolved\": they are relative to a router whose mount prefix is not visible in the same file, so the real public path may carry an extra prefix.\n", rel))
	}
	if b := mermaidBlock(ds, "api-routes"); b != "" {
		sb.WriteString("\n## Route map\n\n" + b)
	}
	for _, g := range groups {
		title := "`" + strings.ReplaceAll(docText(g.prefix, 80), "`", "'") + "`"
		if g.relative {
			title += " (prefix unresolved)"
		}
		sb.WriteString(fmt.Sprintf("\n## %s: %d routes\n\n| Method | Path | Handler | File |\n| --- | --- | --- | --- |\n", title, len(g.routes)))
		for _, r := range g.routes {
			h := "-"
			if r.InferredHandler != nil && *r.InferredHandler != "" {
				h = "`" + strings.ReplaceAll(docText(*r.InferredHandler, 80), "`", "'") + "`"
			}
			f := "-"
			if r.SourceFile != "" {
				f = strings.TrimSuffix(strings.TrimPrefix(fileLoc(r), " ("), ")")
				f = "`" + f + "`"
			}
			sb.WriteString(fmt.Sprintf("| %s | `%s` | %s | %s |\n", docText(strings.ToUpper(r.Method), 10), strings.ReplaceAll(docText(r.Path, 100), "`", "'"), h, f))
		}
	}
	return sb.String()
}

// truncateDoc shortens content to at most max bytes at a line boundary and ends it with a
// deterministic truncation line.
func truncateDoc(content string, max int) string {
	if len(content) <= max {
		return content
	}
	lines := strings.SplitAfter(content, "\n")
	total := len(lines)
	used := 0
	kept := 0
	reserve := len("\n_Truncated: 99999 more lines omitted (size cap)_\n")
	for _, l := range lines {
		if used+len(l)+reserve > max {
			break
		}
		used += len(l)
		kept++
	}
	if kept == 0 {
		return ""
	}
	return strings.Join(lines[:kept], "") + fmt.Sprintf("\n_Truncated: %d more lines omitted (size cap)_\n", total-kept)
}

// capDocs enforces the total size by shrinking the largest file first. Deterministic.
func capDocs(docs []engine.DocFile, max int) []engine.DocFile {
	total := func() int {
		n := 0
		for _, d := range docs {
			n += len(d.Content)
		}
		return n
	}
	for guard := 0; total() > max && guard < 64; guard++ {
		big := 0
		for i, d := range docs {
			if len(d.Content) > len(docs[big].Content) {
				big = i
			}
		}
		excess := total() - max
		target := len(docs[big].Content) - excess - 64
		if target < 256 {
			target = 256
		}
		docs[big].Content = truncateDoc(docs[big].Content, target)
	}
	return docs
}

// GenerateDocs builds the documentation bundle from detected facts only. Sections without data are
// omitted. No code, file contents or secret values are included.
func GenerateDocs(res *engine.CanonicalAnalysisResult, ds []engine.Diagram) []engine.DocFile {
	if res == nil {
		return nil
	}
	comps := archComponents(res)
	var docs []engine.DocFile
	if r := docReadme(res, comps); strings.Contains(r, "\n## ") {
		docs = append(docs, engine.DocFile{Path: DocReadme, Title: "README (generated)", Content: r})
	}
	if a := docArchitectureFile(res, comps, ds); a != "" {
		docs = append(docs, engine.DocFile{Path: DocArchitecture, Title: "Architecture", Content: a})
	}
	if a := docAPIFile(res, ds); a != "" {
		docs = append(docs, engine.DocFile{Path: DocAPI, Title: "API", Content: a})
	}
	if res.Environment.EnvExample != "" {
		docs = append(docs, engine.DocFile{Path: DocEnvExample, Title: ".env.example", Content: res.Environment.EnvExample})
	}
	if res.Brief != "" {
		docs = append(docs, engine.DocFile{Path: DocBrief, Title: "Repo brief", Content: res.Brief})
	}
	return capDocs(docs, DocsMaxBytes)
}
