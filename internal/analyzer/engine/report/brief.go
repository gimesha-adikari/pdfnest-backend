package report

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/parsers"
)

// BriefMaxBytes is the hard size cap of the repo brief text.
const BriefMaxBytes = 24 * 1024

// Per-section budgets, as fractions of the space left after the fixed title and footer lines.
const (
	budgetOverview = 0.11
	budgetRun      = 0.13
	budgetEntry    = 0.08
	budgetArch     = 0.20
	budgetAPI      = 0.16
	budgetEnv      = 0.15
	budgetKeyFiles = 0.10
	budgetNotes    = 0.07
)

const briefFooter = "_This brief contains no secrets and no source code: names, paths, counts and short labels only._"

// GenerateBrief builds the deterministic repo brief for a result and a rough token estimate
// (characters / 4, approximate). It never calls an LLM.
func GenerateBrief(res *engine.CanonicalAnalysisResult) (string, int) {
	return generateBrief(res, BriefMaxBytes)
}

type briefSection struct {
	title  string
	budget float64
	lines  []string // ranked best first; every entry is one complete line
	intro  []string // fixed leading lines that are never dropped
}

func generateBrief(res *engine.CanonicalAnalysisResult, maxBytes int) (string, int) {
	if res == nil {
		return "", 0
	}
	name := briefScrub(res.Repository.Name, 80)
	if name == "" {
		name = "repository"
	}
	head := "# Repo brief: " + name + "\n\n"
	gen := "Generated from analysis " + briefScrub(res.AnalysisID, 64)
	if sha := res.Provenance.SourceArtifactSha256; len(sha) >= 12 {
		gen += " (source " + sha[:12] + ")"
	}
	gen += ". Deterministic summary, no AI involved.\n"
	fixed := len(head) + len(gen) + len(briefFooter) + 4

	sections := []briefSection{
		briefOverview(res), briefRun(res), briefEntry(res), briefArchitecture(res),
		briefAPI(res), briefEnvironment(res), briefKeyFiles(res), briefNotes(res),
	}
	avail := maxBytes - fixed
	if avail < 0 {
		avail = 0
	}

	weights := []float64{budgetOverview, budgetRun, budgetEntry, budgetArch, budgetAPI, budgetEnv, budgetKeyFiles, budgetNotes}
	for i := range sections {
		sections[i].budget = weights[i]
	}
	budgets := allocateBriefBudgets(sections, avail)

	var sb strings.Builder
	sb.WriteString(head)
	sb.WriteString(gen)
	for i := range sections {
		sb.WriteString(renderBriefSection(sections[i], budgets[i]))
	}
	sb.WriteString("\n" + briefFooter + "\n")
	out := sb.String()
	return out, (len(out) + 3) / 4
}

// renderBriefSection renders a section within a byte budget, dropping the lowest-ranked lines first.
// A section with no data renders nothing.
func renderBriefSection(s briefSection, budget int) string {
	if len(s.lines) == 0 && len(s.intro) == 0 {
		return ""
	}
	header := "\n## " + s.title + "\n\n"
	used := len(header)
	var body strings.Builder
	for _, l := range s.intro {
		body.WriteString(l + "\n")
		used += len(l) + 1
	}
	const truncFmt = "Truncated: %d more items omitted\n"
	kept := 0
	all := used
	for _, l := range s.lines {
		all += len(l) + 1
	}
	if all <= budget {
		for _, l := range s.lines {
			body.WriteString(l + "\n")
		}
		return header + body.String()
	}
	for i, l := range s.lines {
		need := len(l) + 1
		remaining := len(s.lines) - i - 1
		reserve := 0
		if remaining > 0 {
			reserve = len(fmt.Sprintf(truncFmt, remaining))
		}
		if used+need+reserve > budget {
			break
		}
		body.WriteString(l + "\n")
		used += need
		kept++
	}
	if omitted := len(s.lines) - kept; omitted > 0 {
		trunc := fmt.Sprintf(truncFmt, omitted)
		if used+len(trunc) > budget && kept == 0 && len(s.intro) == 0 {
			return "" // not even one line fits
		}
		body.WriteString(trunc)
	}
	return header + body.String()
}

// ---- scrubbing ----

var (
	reSecretAssign = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)=("[^"]*"|'[^']*'|\S+)`)
	reBearer       = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	reCtl          = regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f]`)
)

// briefScrub makes a string safe for the brief: URL credentials and secret query values are masked,
// NAME=value pairs with secret-looking names and bearer tokens are redacted, control characters and
// line breaks are removed, and the result is shortened to max bytes.
func briefScrub(s string, max int) string {
	s = reCtl.ReplaceAllString(s, "")
	s = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(s)
	s = parsers.MaskSensitiveText(s)
	s = reSecretAssign.ReplaceAllStringFunc(s, func(m string) string {
		k, _, _ := strings.Cut(m, "=")
		if parsers.IsSecretEnvName(k) {
			return k + "=<redacted>"
		}
		return m
	})
	s = reBearer.ReplaceAllString(s, "$1 <redacted>")
	s = strings.TrimSpace(s)
	if max > 0 && len(s) > max {
		cut := max
		for cut > 0 && s[cut]&0xC0 == 0x80 { // do not split a UTF-8 sequence
			cut--
		}
		s = s[:cut] + "..."
	}
	// Markdown-significant line starts would break the document structure.
	s = strings.ReplaceAll(s, "```", "'''")
	return s
}

func decodeInto(v any, out any) bool {
	if v == nil {
		return false
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return false
	}
	return json.Unmarshal(raw, out) == nil
}

func stripEntityPrefix(id string) string {
	for _, p := range []string{"dir:", "file:", "symbol:", "route:"} {
		if strings.HasPrefix(id, p) {
			return strings.TrimPrefix(id, p)
		}
	}
	return id
}

// ---- sections ----

func briefOverview(res *engine.CanonicalAnalysisResult) briefSection {
	s := briefSection{title: "Overview"}
	langs := append([]engine.LanguageMetric(nil), res.Metrics.Languages...)
	sort.SliceStable(langs, func(i, j int) bool {
		if langs[i].Bytes != langs[j].Bytes {
			return langs[i].Bytes > langs[j].Bytes
		}
		return langs[i].Name < langs[j].Name
	})
	var parts []string
	for _, l := range langs {
		if l.Name == "" {
			continue
		}
		pct := int(l.Percentage + 0.5)
		if pct < 1 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s ~%d%%", briefScrub(l.Name, 40), pct))
	}
	if len(parts) > 8 {
		parts = parts[:8]
	}
	if len(parts) > 0 {
		s.intro = append(s.intro, "- Languages: "+strings.Join(parts, ", "))
	}
	if res.Metrics.IncludedFiles > 0 || res.Metrics.TotalFiles > 0 {
		size := fmt.Sprintf("- Size: %d files analyzed", res.Metrics.IncludedFiles)
		if res.Metrics.TotalFiles > res.Metrics.IncludedFiles {
			size += fmt.Sprintf(" of %d", res.Metrics.TotalFiles)
		}
		if res.Metrics.TotalBytes > 0 {
			size += fmt.Sprintf(", %.1f MB", float64(res.Metrics.TotalBytes)/(1024*1024))
		}
		if res.Metrics.LinesOfCode > 0 {
			size += fmt.Sprintf(", ~%d lines of code", res.Metrics.LinesOfCode)
		}
		if res.Structure != nil && res.Structure.TotalDirs > 0 {
			size += fmt.Sprintf(", %d directories", res.Structure.TotalDirs)
		}
		s.intro = append(s.intro, size)
	}
	byCat := map[string][]string{}
	for _, t := range res.Technologies {
		if t.Name == "" {
			continue
		}
		cat := string(t.Category)
		if cat == "" {
			cat = "other"
		}
		byCat[cat] = append(byCat[cat], briefScrub(t.Name, 40))
	}
	cats := make([]string, 0, len(byCat))
	for c := range byCat {
		cats = append(cats, c)
	}
	sort.Strings(cats)
	for _, c := range cats {
		names := byCat[c]
		sort.Strings(names)
		s.lines = append(s.lines, fmt.Sprintf("- %s: %s", briefScrub(c, 30), strings.Join(dedupStrings(names), ", ")))
	}
	return s
}

func dedupStrings(in []string) []string {
	out := in[:0:0]
	for i, v := range in {
		if i == 0 || v != in[i-1] {
			out = append(out, v)
		}
	}
	return out
}

func briefRun(res *engine.CanonicalAnalysisResult) briefSection {
	s := briefSection{title: "How to run"}
	var pre []string
	for _, p := range res.Setup.Prerequisites {
		if p = briefScrub(p, 80); p != "" {
			pre = append(pre, p)
		}
	}
	if len(pre) > 0 {
		s.intro = append(s.intro, "- Prerequisites: "+strings.Join(pre, "; "))
	}
	add := func(label string, cmds []engine.SetupCommand) {
		for _, c := range cmds {
			cmd := briefScrub(c.Cmd, 120)
			if cmd == "" {
				continue
			}
			line := fmt.Sprintf("- %s: `%s`", label, strings.ReplaceAll(cmd, "`", "'"))
			if c.Source != "" {
				line += " (" + briefScrub(c.Source, 80) + ")"
			}
			s.lines = append(s.lines, line)
		}
	}
	add("install", res.Setup.InstallCommands)
	add("run", res.Setup.RunCommands)
	add("build", res.Setup.BuildCommands)
	for _, c := range res.Testing.TestCommands {
		if c = briefScrub(c, 120); c != "" {
			s.lines = append(s.lines, fmt.Sprintf("- test: `%s`", strings.ReplaceAll(c, "`", "'")))
		}
	}
	return s
}

type briefGraph struct {
	Entities []struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
		Name string `json:"name"`
		Path string `json:"path"`
	} `json:"entities"`
}

var manifestNames = map[string]bool{
	"package.json": true, "go.mod": true, "pyproject.toml": true, "requirements.txt": true, "setup.py": true,
	"cargo.toml": true, "pom.xml": true, "composer.json": true, "gemfile": true, "build.gradle": true,
	"build.gradle.kts": true, "pipfile": true,
}

var entryFileNames = map[string]bool{
	"main.py": true, "__main__.py": true, "manage.py": true, "wsgi.py": true, "asgi.py": true, "cli.py": true,
	"server.js": true, "server.ts": true, "index.js": true, "index.ts": true, "app.py": true,
}

func isTestPath(p string) bool {
	l := strings.ToLower(p)
	return strings.Contains(l, "_test.") || strings.Contains(l, ".test.") || strings.Contains(l, ".spec.") ||
		strings.Contains(l, "/test/") || strings.Contains(l, "/tests/") || strings.HasPrefix(l, "test/") || strings.HasPrefix(l, "tests/")
}

func briefEntry(res *engine.CanonicalAnalysisResult) briefSection {
	s := briefSection{title: "Entry points"}
	seen := map[string]bool{}
	var mains, files, manifests, deploy []string
	var g briefGraph
	if decodeInto(res.Graph, &g) {
		for _, e := range g.Entities {
			p := e.Path
			if p == "" || isTestPath(p) {
				continue
			}
			base := strings.ToLower(path.Base(p))
			switch {
			case e.Kind == "symbol" && e.Name == "main" && strings.HasSuffix(p, ".go"):
				if !seen["m"+p] {
					seen["m"+p] = true
					mains = append(mains, p)
				}
			case e.Kind == "file" && entryFileNames[base] && strings.Count(p, "/") <= 2:
				if !seen["f"+p] {
					seen["f"+p] = true
					files = append(files, p)
				}
			}
		}
	}
	collect := func(p string) {
		if p == "" {
			return
		}
		if manifestNames[strings.ToLower(path.Base(p))] && !seen["x"+p] {
			seen["x"+p] = true
			manifests = append(manifests, p)
		}
	}
	for _, ev := range res.Evidence {
		collect(ev.FilePath)
	}
	for _, t := range res.Technologies {
		for _, ev := range t.Evidence {
			collect(ev.FilePath)
		}
	}
	for _, c := range res.Setup.InstallCommands {
		collect(c.Source)
	}
	for _, c := range res.Setup.RunCommands {
		collect(c.Source)
	}
	deploy = append(deploy, res.Deployment.DockerfilePaths...)
	deploy = append(deploy, res.Deployment.ComposePaths...)
	for _, w := range res.Deployment.CIWorkflows {
		deploy = append(deploy, w.Path)
	}
	for _, list := range []*[]string{&mains, &files, &manifests, &deploy} {
		sort.Strings(*list)
	}
	emit := func(label string, list []string) {
		for _, p := range list {
			s.lines = append(s.lines, fmt.Sprintf("- %s: %s", label, briefScrub(p, 120)))
		}
	}
	emit("main (Go)", mains)
	emit("entry file", files)
	emit("manifest", manifests)
	emit("deployment", deploy)
	return s
}

type briefArchComponent struct {
	EntityID   string `json:"entityId"`
	Tier       string `json:"tier"`
	Path       string `json:"path"`
	FileCount  int    `json:"fileCount"`
	ImportedBy int    `json:"importedBy"`
	DependsOn  []struct {
		TargetID string `json:"targetId"`
		Imports  int    `json:"imports"`
	} `json:"dependsOn"`
}

const briefTopDeps = 3

func briefArchitecture(res *engine.CanonicalAnalysisResult) briefSection {
	s := briefSection{title: "Architecture"}
	if res.Intelligence == nil {
		return s
	}
	var comps []briefArchComponent
	if !decodeInto(res.Intelligence.Architecture, &comps) {
		return s
	}
	label := func(c briefArchComponent) string {
		if c.Path != "" {
			return c.Path
		}
		return stripEntityPrefix(c.EntityID)
	}
	sort.SliceStable(comps, func(i, j int) bool {
		a, b := comps[i], comps[j]
		if a.ImportedBy != b.ImportedBy {
			return a.ImportedBy > b.ImportedBy
		}
		if a.FileCount != b.FileCount {
			return a.FileCount > b.FileCount
		}
		return label(a) < label(b)
	})
	for _, c := range comps {
		line := fmt.Sprintf("- %s (%s", briefScrub(label(c), 100), briefScrub(c.Tier, 20))
		if c.FileCount > 0 {
			line += fmt.Sprintf(", %d files", c.FileCount)
		}
		if c.ImportedBy > 0 {
			line += fmt.Sprintf(", imported by %d", c.ImportedBy)
		}
		line += ")"
		deps := append(c.DependsOn[:0:0], c.DependsOn...)
		sort.SliceStable(deps, func(i, j int) bool {
			if deps[i].Imports != deps[j].Imports {
				return deps[i].Imports > deps[j].Imports
			}
			return deps[i].TargetID < deps[j].TargetID
		})
		var parts []string
		for i, d := range deps {
			if i >= briefTopDeps {
				break
			}
			parts = append(parts, fmt.Sprintf("%s (%d)", briefScrub(stripEntityPrefix(d.TargetID), 80), d.Imports))
		}
		if len(parts) > 0 {
			line += " depends on " + strings.Join(parts, ", ")
			if len(deps) > briefTopDeps {
				line += fmt.Sprintf(", +%d more", len(deps)-briefTopDeps)
			}
		}
		s.lines = append(s.lines, line)
	}
	return s
}

func routeGroup(p string) string {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	if len(segs) == 0 || segs[0] == "" {
		return "/"
	}
	if (segs[0] == "api" || segs[0] == "v1") && len(segs) > 1 {
		return "/" + segs[0] + "/" + segs[1]
	}
	return "/" + segs[0]
}

func briefAPI(res *engine.CanonicalAnalysisResult) briefSection {
	s := briefSection{title: "API surface"}
	if len(res.Routes) == 0 {
		return s
	}
	methods := map[string]int{}
	groups := map[string][]engine.ApiRouteItem{}
	relative := 0
	for _, r := range res.Routes {
		methods[strings.ToUpper(r.Method)]++
		g := routeGroup(r.Path)
		groups[g] = append(groups[g], r)
		if r.PathRelative {
			relative++
		}
	}
	mk := make([]string, 0, len(methods))
	for m := range methods {
		mk = append(mk, m)
	}
	sort.Slice(mk, func(i, j int) bool {
		if methods[mk[i]] != methods[mk[j]] {
			return methods[mk[i]] > methods[mk[j]]
		}
		return mk[i] < mk[j]
	})
	var mp []string
	for _, m := range mk {
		mp = append(mp, fmt.Sprintf("%s %d", briefScrub(m, 10), methods[m]))
	}
	total := fmt.Sprintf("- Total: %d routes (%s)", len(res.Routes), strings.Join(mp, ", "))
	s.intro = append(s.intro, total)
	if relative > 0 {
		s.intro = append(s.intro, fmt.Sprintf("- %d route path(s) are relative to a router whose mount prefix is not visible", relative))
	}
	gk := make([]string, 0, len(groups))
	for g := range groups {
		gk = append(gk, g)
	}
	sort.Slice(gk, func(i, j int) bool {
		if len(groups[gk[i]]) != len(groups[gk[j]]) {
			return len(groups[gk[i]]) > len(groups[gk[j]])
		}
		return gk[i] < gk[j]
	})
	for _, g := range gk {
		rs := groups[g]
		sort.SliceStable(rs, func(i, j int) bool {
			if rs[i].Path != rs[j].Path {
				return rs[i].Path < rs[j].Path
			}
			return rs[i].Method < rs[j].Method
		})
		var ex []string
		for i, r := range rs {
			if i >= 3 {
				break
			}
			ex = append(ex, strings.ToUpper(briefScrub(r.Method, 10))+" "+briefScrub(r.Path, 80))
		}
		line := fmt.Sprintf("- %s: %d routes, e.g. %s", briefScrub(g, 60), len(rs), strings.Join(ex, "; "))
		if len(rs) > 3 {
			line += fmt.Sprintf("; +%d more", len(rs)-3)
		}
		s.lines = append(s.lines, line)
	}
	return s
}

func briefEnvironment(res *engine.CanonicalAnalysisResult) briefSection {
	s := briefSection{title: "Environment"}
	vars := res.Environment.Variables
	if len(vars) == 0 {
		return s
	}
	var req, pub []string
	opt, unk, ci := 0, 0, 0
	for _, v := range vars {
		switch v.Status {
		case "required":
			req = append(req, v.Name)
		case "optional":
			opt++
		default:
			if v.Status == "" && v.Required {
				req = append(req, v.Name)
			} else {
				unk++
			}
		}
		if v.Exposure == "browser-public" {
			pub = append(pub, v.Name)
		}
		if v.Exposure == "ci" {
			ci++
		}
	}
	sort.Strings(req)
	sort.Strings(pub)
	s.intro = append(s.intro, fmt.Sprintf("- %d variables: %d required, %d optional, %d unknown (names only; values are never listed)", len(vars), len(req), opt, unk))
	if ci > 0 {
		s.intro = append(s.intro, fmt.Sprintf("- %d variable(s) appear only in CI configuration", ci))
	}
	if len(pub) > 0 {
		s.intro = append(s.intro, fmt.Sprintf("- %d browser-public variable(s) (NEXT_PUBLIC_/VITE_ are embedded in client code and visible to users)", len(pub)))
	}
	for _, n := range req {
		s.lines = append(s.lines, "- required: "+briefScrub(n, 80))
	}
	for _, n := range pub {
		s.lines = append(s.lines, "- browser-public: "+briefScrub(n, 80))
	}
	return s
}

type briefHotspot struct {
	EntityID      string  `json:"entityId"`
	FanIn         int     `json:"fanIn"`
	FanOut        int     `json:"fanOut"`
	HotspotMetric float64 `json:"hotspotMetric"`
}

func briefKeyFiles(res *engine.CanonicalAnalysisResult) briefSection {
	s := briefSection{title: "Key files"}
	if res.Intelligence == nil {
		return s
	}
	var hs []briefHotspot
	if !decodeInto(res.Intelligence.Hotspots, &hs) {
		return s
	}
	sort.SliceStable(hs, func(i, j int) bool {
		if hs[i].HotspotMetric != hs[j].HotspotMetric {
			return hs[i].HotspotMetric > hs[j].HotspotMetric
		}
		return hs[i].EntityID < hs[j].EntityID
	})
	for _, h := range hs {
		s.lines = append(s.lines, fmt.Sprintf("- %s (fan-in %d, fan-out %d)", briefScrub(stripEntityPrefix(h.EntityID), 120), h.FanIn, h.FanOut))
	}
	return s
}

func briefNotes(res *engine.CanonicalAnalysisResult) briefSection {
	s := briefSection{title: "Analysis notes"}
	for _, w := range res.Warnings {
		if w = briefScrub(w, 160); w != "" {
			s.lines = append(s.lines, "- "+w)
		}
	}
	return s
}

// allocateBriefBudgets splits the available bytes between sections by weight. A section that needs
// less than its share keeps only what it needs and the surplus flows to the sections that are still
// too large, so the cap is used fully before anything is dropped.
func allocateBriefBudgets(sections []briefSection, avail int) []int {
	need := make([]int, len(sections))
	for i, s := range sections {
		need[i] = len(renderBriefSection(s, 1<<30))
	}
	out := make([]int, len(sections))
	done := make([]bool, len(sections))
	remaining := avail
	for {
		var sumW float64
		for i, s := range sections {
			if !done[i] {
				sumW += s.budget
			}
		}
		if sumW == 0 {
			return out
		}
		changed := false
		for i, s := range sections {
			if done[i] {
				continue
			}
			share := int(float64(remaining) * s.budget / sumW)
			if need[i] <= share {
				out[i], done[i] = need[i], true
				remaining -= need[i]
				changed = true
			}
		}
		if changed {
			continue
		}
		for i, s := range sections {
			if !done[i] {
				out[i] = int(float64(remaining) * s.budget / sumW)
			}
		}
		return out
	}
}
