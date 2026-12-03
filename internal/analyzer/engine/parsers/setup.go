package parsers

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/inventory"
)

// setupSearchTargets are the files looked for when building setup guidance.
var setupSearchTargets = []string{
	"package.json", "go.mod", "Cargo.toml", "pom.xml", "pyproject.toml", "requirements*.txt",
	"Makefile", "Dockerfile", "docker-compose.yml / compose.yml",
	".python-version", ".nvmrc", ".tool-versions",
}

var reMakeTarget = regexp.MustCompile(`^([A-Za-z0-9_.-]+)\s*:([^=]|$)`)

// versionFileLabels maps a version-pin file to the tool it describes.
var versionFileLabels = map[string]string{
	".python-version": "Python",
	".nvmrc":          "Node.js",
}

// generateSetupInfo builds prerequisites and commands only from evidence in the analyzed repository.
// Every command carries the source file that justifies it; nothing is emitted from generic defaults.
func generateSetupInfo(rootDir string, inv *inventory.ScopeInventory, manifests []*ManifestResult) engine.SetupInfo {
	prereqs := make([]string, 0)
	installCmds := make([]engine.SetupCommand, 0)
	runCmds := make([]engine.SetupCommand, 0)
	buildCmds := make([]engine.SetupCommand, 0)

	present := make(map[string]struct{})
	if inv != nil {
		for _, f := range inv.Files {
			if !f.IsExcluded {
				present[f.RelPath] = struct{}{}
			}
		}
	}
	has := func(rel string) bool { _, ok := present[rel]; return ok }
	dirOf := func(rel string) string {
		d := path.Dir(rel)
		if d == "." {
			return ""
		}
		return d
	}
	join := func(dir, name string) string {
		if dir == "" {
			return name
		}
		return dir + "/" + name
	}
	within := func(dir, cmd string) string {
		if dir == "" {
			return cmd
		}
		return "cd " + dir + " && " + cmd
	}
	prereqSeen := make(map[string]struct{})
	addPrereq := func(text, src string) {
		line := fmt.Sprintf("%s (%s)", text, src)
		if _, ok := prereqSeen[line]; !ok {
			prereqSeen[line] = struct{}{}
			prereqs = append(prereqs, line)
		}
	}

	for _, m := range manifests {
		if m == nil {
			continue
		}
		dir := dirOf(m.Path)
		for _, r := range m.Requires {
			addPrereq(r, m.Path)
		}
		switch m.Type {
		case ManifestPackageJSON:
			install, tool := "npm install", "npm"
			switch {
			case has(join(dir, "pnpm-lock.yaml")):
				install, tool = "pnpm install", "pnpm"
			case has(join(dir, "yarn.lock")):
				install, tool = "yarn install", "yarn"
			case has(join(dir, "package-lock.json")):
				install = "npm ci"
			}
			installCmds = append(installCmds, engine.SetupCommand{Label: "Install Node dependencies", Cmd: within(dir, install), Source: m.Path})
			runner := map[string]string{"npm": "npm run", "pnpm": "pnpm run", "yarn": "yarn"}[tool]
			for _, name := range []string{"dev", "start"} {
				if _, ok := m.Scripts[name]; ok {
					runCmds = append(runCmds, engine.SetupCommand{Label: "Run script \"" + name + "\"", Cmd: within(dir, runner+" "+name), Source: m.Path})
					break
				}
			}
			if _, ok := m.Scripts["build"]; ok {
				buildCmds = append(buildCmds, engine.SetupCommand{Label: "Run script \"build\"", Cmd: within(dir, runner+" build"), Source: m.Path})
			}
		case ManifestGoMod:
			installCmds = append(installCmds, engine.SetupCommand{Label: "Download Go modules", Cmd: within(dir, "go mod download"), Source: m.Path})
			buildCmds = append(buildCmds, engine.SetupCommand{Label: "Build all packages", Cmd: within(dir, "go build ./..."), Source: m.Path})
			if has(join(dir, "main.go")) {
				runCmds = append(runCmds, engine.SetupCommand{Label: "Run main package", Cmd: within(dir, "go run ."), Source: join(dir, "main.go")})
			}
			for rel := range present {
				if strings.HasPrefix(rel, join(dir, "cmd")+"/") && path.Base(rel) == "main.go" {
					prefix := ""
					if dir != "" {
						prefix = dir + "/"
					}
					pkg := "./" + strings.TrimPrefix(path.Dir(rel), prefix)
					runCmds = append(runCmds, engine.SetupCommand{Label: "Run " + path.Base(path.Dir(rel)), Cmd: within(dir, "go run "+pkg), Source: rel})
				}
			}
		case ManifestCargoTOML:
			installCmds = append(installCmds, engine.SetupCommand{Label: "Fetch Rust crates", Cmd: within(dir, "cargo fetch"), Source: m.Path})
			buildCmds = append(buildCmds, engine.SetupCommand{Label: "Build release binary", Cmd: within(dir, "cargo build --release"), Source: m.Path})
			if has(join(dir, "src/main.rs")) {
				runCmds = append(runCmds, engine.SetupCommand{Label: "Run Rust binary", Cmd: within(dir, "cargo run"), Source: join(dir, "src/main.rs")})
			}
		case ManifestPyprojectTOML:
			if has(join(dir, "uv.lock")) {
				installCmds = append(installCmds, engine.SetupCommand{Label: "Sync environment from lockfile", Cmd: within(dir, "uv sync"), Source: join(dir, "uv.lock")})
			} else {
				installCmds = append(installCmds, engine.SetupCommand{Label: "Install the project", Cmd: within(dir, "pip install ."), Source: m.Path})
			}
			for _, g := range m.OptionalGroups {
				installCmds = append(installCmds, engine.SetupCommand{Label: "Install optional group: " + g, Cmd: within(dir, fmt.Sprintf("pip install \".[%s]\"", g)), Source: m.Path})
			}
			names := make([]string, 0, len(m.Scripts))
			for k := range m.Scripts {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, k := range names {
				runCmds = append(runCmds, engine.SetupCommand{Label: "Console script " + k, Cmd: k, Source: m.Path})
			}
		case ManifestRequirementsTxt:
			installCmds = append(installCmds, engine.SetupCommand{Label: "Install Python requirements", Cmd: "pip install -r " + m.Path, Source: m.Path})
		case ManifestPomXML:
			installCmds = append(installCmds, engine.SetupCommand{Label: "Install Maven dependencies", Cmd: within(dir, "mvn install"), Source: m.Path})
			buildCmds = append(buildCmds, engine.SetupCommand{Label: "Package", Cmd: within(dir, "mvn package"), Source: m.Path})
			for _, d := range append(append([]DependencyRecord{}, m.RuntimeDeps...), m.DevDeps...) {
				if strings.Contains(d.Name, "spring-boot-starter") {
					runCmds = append(runCmds, engine.SetupCommand{Label: "Run Spring Boot app", Cmd: within(dir, "mvn spring-boot:run"), Source: m.Path})
					break
				}
			}
		}
	}

	// Version pin files and Makefile / container evidence.
	rels := make([]string, 0, len(present))
	for rel := range present {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		base := path.Base(rel)
		switch {
		case versionFileLabels[base] != "":
			if v := readSmallFile(rootDir, rel); v != "" {
				addPrereq(versionFileLabels[base]+" "+v, rel)
			}
		case base == ".tool-versions":
			for _, line := range strings.Split(readSmallFile(rootDir, rel), "\n") {
				if f := strings.Fields(line); len(f) >= 2 && !strings.HasPrefix(f[0], "#") {
					addPrereq(f[0]+" "+f[1], rel)
				}
			}
		case base == "Makefile" || base == "makefile" || base == "GNUmakefile":
			dir := dirOf(rel)
			targets := makeTargets(readSmallFile(rootDir, rel))
			for _, t := range []string{"install", "setup", "deps"} {
				if targets[t] {
					installCmds = append(installCmds, engine.SetupCommand{Label: "make " + t, Cmd: within(dir, "make "+t), Source: rel})
				}
			}
			for _, t := range []string{"run", "dev", "serve", "start"} {
				if targets[t] {
					runCmds = append(runCmds, engine.SetupCommand{Label: "make " + t, Cmd: within(dir, "make "+t), Source: rel})
				}
			}
			if targets["build"] {
				buildCmds = append(buildCmds, engine.SetupCommand{Label: "make build", Cmd: within(dir, "make build"), Source: rel})
			}
		case base == "docker-compose.yml" || base == "docker-compose.yaml" || base == "compose.yml" || base == "compose.yaml":
			dir := dirOf(rel)
			runCmds = append(runCmds, engine.SetupCommand{Label: "Start services with Compose", Cmd: within(dir, "docker compose up"), Source: rel})
		case base == "Dockerfile":
			dir := dirOf(rel)
			buildCmds = append(buildCmds, engine.SetupCommand{Label: "Build container image", Cmd: within(dir, "docker build -t <image-name> ."), Source: rel})
		}
	}

	sort.Strings(prereqs)
	info := engine.SetupInfo{
		Prerequisites:   prereqs,
		InstallCommands: installCmds,
		RunCommands:     runCmds,
		BuildCommands:   buildCmds,
	}
	if len(prereqs) == 0 && len(installCmds)+len(runCmds)+len(buildCmds) == 0 {
		info.Message = "No setup commands detected"
		info.SearchedFor = append([]string(nil), setupSearchTargets...)
	}
	return info
}

func readSmallFile(rootDir, rel string) string {
	b, err := os.ReadFile(filepath.Join(rootDir, filepath.FromSlash(rel)))
	if err != nil || len(b) > 64*1024 {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func makeTargets(src string) map[string]bool {
	out := make(map[string]bool)
	for _, line := range strings.Split(src, "\n") {
		if m := reMakeTarget.FindStringSubmatch(line); m != nil {
			out[m[1]] = true
		}
	}
	return out
}
