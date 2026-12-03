package parsers

import (
	"bufio"
	"bytes"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// RequirementsTxtParser parses Python requirements.txt files.
type RequirementsTxtParser struct{}

func (p *RequirementsTxtParser) CanParse(filename string) bool {
	lower := strings.ToLower(filename)
	return lower == "requirements.txt" ||
		lower == "requirements-dev.txt" ||
		lower == "requirements_dev.txt" ||
		strings.HasPrefix(lower, "requirements-") ||
		strings.HasPrefix(lower, "requirements/")
}

func (p *RequirementsTxtParser) Parse(relPath string, content []byte) (*ManifestResult, error) {
	scanner := bufio.NewScanner(bytes.NewReader(content))
	isDevManifest := strings.Contains(strings.ToLower(relPath), "dev") ||
		strings.Contains(strings.ToLower(relPath), "test")

	runtimeDeps := make([]DependencyRecord, 0)
	devDeps := make([]DependencyRecord, 0)

	rePkg := regexp.MustCompile(`^([a-zA-Z0-9_.-]+)(\[.*\])?\s*([=><~^!].*)?$`)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "-") {
			continue
		}

		// Strip inline comments
		line = strings.TrimSpace(strings.Split(line, "#")[0])
		if line == "" {
			continue
		}

		if m := rePkg.FindStringSubmatch(line); len(m) >= 2 {
			pkgName := m[1]
			version := ""
			if len(m) >= 4 {
				version = strings.TrimSpace(m[3])
			}

			record := DependencyRecord{
				Name:       pkgName,
				Version:    version,
				Manager:    "pip",
				IsDev:      isDevManifest,
				Scope:      requirementsScope(isDevManifest, relPath),
				SourcePath: relPath,
			}

			if isDevManifest {
				devDeps = append(devDeps, record)
			} else {
				runtimeDeps = append(runtimeDeps, record)
			}
		}
	}

	sort.Slice(runtimeDeps, func(i, j int) bool { return runtimeDeps[i].Name < runtimeDeps[j].Name })
	sort.Slice(devDeps, func(i, j int) bool { return devDeps[i].Name < devDeps[j].Name })

	return &ManifestResult{
		Path:        relPath,
		Type:        ManifestRequirementsTxt,
		Ecosystem:   "pip",
		RuntimeDeps: runtimeDeps,
		DevDeps:     devDeps,
	}, nil
}

// PyprojectTOMLParser parses Python pyproject.toml files (PEP 621, PEP 735, Poetry).
type PyprojectTOMLParser struct{}

func (p *PyprojectTOMLParser) CanParse(filename string) bool {
	return filename == "pyproject.toml"
}

var (
	reTomlArrayStart = regexp.MustCompile(`^([A-Za-z0-9_."-]+)\s*=\s*\[(.*)$`)
	reTomlQuoted     = regexp.MustCompile(`"([^"]*)"|'([^']*)'`)
	reTomlString     = regexp.MustCompile(`^([A-Za-z0-9_."-]+)\s*=\s*["']([^"']*)["']`)
	rePyRequirement  = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_.-]*)\s*(\[[^\]]*\])?\s*(.*)$`)
)

// parsePyRequirement splits a PEP 508 requirement into name and version spec.
func parsePyRequirement(spec string) (string, string, bool) {
	spec = strings.TrimSpace(strings.SplitN(spec, ";", 2)[0])
	m := rePyRequirement.FindStringSubmatch(spec)
	if m == nil {
		return "", "", false
	}
	version := strings.TrimSpace(strings.Trim(m[3], "()"))
	return m[1], version, true
}

// tomlArrayStrings collects the quoted strings of a (possibly multi-line) TOML array
// whose first line has already been read; it returns the strings and the next lines consumed.
func tomlArrayStrings(first string, lines []string, idx int) ([]string, int) {
	buf := first
	depth := 1 + strings.Count(first, "[") - strings.Count(first, "]")
	i := idx
	for depth > 0 && i+1 < len(lines) {
		i++
		l := lines[i]
		if c := strings.Index(l, "#"); c >= 0 && !strings.Contains(l[:c], "\"") {
			l = l[:c]
		}
		buf += "\n" + l
		depth += strings.Count(l, "[") - strings.Count(l, "]")
	}
	if end := strings.LastIndex(buf, "]"); end >= 0 {
		buf = buf[:end]
	}
	out := make([]string, 0)
	for _, m := range reTomlQuoted.FindAllStringSubmatch(buf, -1) {
		if m[1] != "" {
			out = append(out, m[1])
		} else if m[2] != "" {
			out = append(out, m[2])
		}
	}
	return out, i
}

func (p *PyprojectTOMLParser) Parse(relPath string, content []byte) (*ManifestResult, error) {
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")

	var currentSection string
	var projectName, projectVersion string
	requires := make([]string, 0)
	groupSet := make(map[string]struct{})
	scripts := make(map[string]string)
	runtimeDeps := make([]DependencyRecord, 0)
	devDeps := make([]DependencyRecord, 0)

	addDeps := func(specs []string, manager, scope string, dev bool) {
		for _, s := range specs {
			name, version, ok := parsePyRequirement(s)
			if !ok {
				continue
			}
			rec := DependencyRecord{Name: name, Version: version, Manager: manager, IsDev: dev, Scope: scope, SourcePath: relPath}
			if dev {
				devDeps = append(devDeps, rec)
			} else {
				runtimeDeps = append(runtimeDeps, rec)
			}
		}
	}
	rePoetryDep := regexp.MustCompile(`^([A-Za-z0-9_.-]+)\s*=\s*(?:"([^"]+)"|\{.*version\s*=\s*"([^"]+)".*\}|\{.*\})`)

	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") && !strings.Contains(line, "=") {
			currentSection = strings.ToLower(strings.Trim(line, "[] \t"))
			continue
		}

		switch {
		case currentSection == "project":
			if m := reTomlString.FindStringSubmatch(line); m != nil {
				switch m[1] {
				case "name":
					projectName = m[2]
				case "version":
					projectVersion = m[2]
				case "requires-python":
					requires = append(requires, "Python "+strings.TrimSpace(m[2]))
				}
			} else if m := reTomlArrayStart.FindStringSubmatch(line); m != nil && m[1] == "dependencies" {
				var specs []string
				specs, i = tomlArrayStrings(m[2], lines, i)
				addDeps(specs, "pip", "runtime", false)
			}
		case currentSection == "project.optional-dependencies":
			if m := reTomlArrayStart.FindStringSubmatch(line); m != nil {
				var specs []string
				specs, i = tomlArrayStrings(m[2], lines, i)
				group := strings.Trim(m[1], `"'`)
				groupSet[group] = struct{}{}
				addDeps(specs, "pip", "optional: "+group, true)
			}
		case currentSection == "dependency-groups":
			if m := reTomlArrayStart.FindStringSubmatch(line); m != nil {
				var specs []string
				specs, i = tomlArrayStrings(m[2], lines, i)
				group := strings.Trim(m[1], `"'`)
				groupSet[group] = struct{}{}
				addDeps(specs, "pip", "group: "+group, true)
			}
		case currentSection == "project.scripts":
			if m := reTomlString.FindStringSubmatch(line); m != nil {
				scripts[strings.Trim(m[1], `"'`)] = m[2]
			}
		case currentSection == "tool.poetry":
			if m := reTomlString.FindStringSubmatch(line); m != nil {
				switch m[1] {
				case "name":
					projectName = m[2]
				case "version":
					projectVersion = m[2]
				}
			}
		case currentSection == "tool.poetry.dependencies":
			if m := rePoetryDep.FindStringSubmatch(line); m != nil {
				ver := m[2]
				if ver == "" {
					ver = m[3]
				}
				if m[1] == "python" {
					requires = append(requires, "Python "+ver)
					continue
				}
				runtimeDeps = append(runtimeDeps, DependencyRecord{Name: m[1], Version: ver, Manager: "poetry", Scope: "runtime", SourcePath: relPath})
			}
		case currentSection == "tool.poetry.dev-dependencies" ||
			(strings.HasPrefix(currentSection, "tool.poetry.group.") && strings.HasSuffix(currentSection, ".dependencies")):
			group := "dev"
			if strings.HasPrefix(currentSection, "tool.poetry.group.") {
				group = strings.TrimSuffix(strings.TrimPrefix(currentSection, "tool.poetry.group."), ".dependencies")
			}
			if m := rePoetryDep.FindStringSubmatch(line); m != nil {
				ver := m[2]
				if ver == "" {
					ver = m[3]
				}
				groupSet[group] = struct{}{}
				devDeps = append(devDeps, DependencyRecord{Name: m[1], Version: ver, Manager: "poetry", IsDev: true, Scope: "optional: " + group, SourcePath: relPath})
			}
		}
	}

	groups := make([]string, 0, len(groupSet))
	for g := range groupSet {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	sort.Slice(runtimeDeps, func(i, j int) bool { return runtimeDeps[i].Name < runtimeDeps[j].Name })
	sort.Slice(devDeps, func(i, j int) bool { return devDeps[i].Name < devDeps[j].Name })

	return &ManifestResult{
		Path:           relPath,
		Type:           ManifestPyprojectTOML,
		Ecosystem:      "pip",
		ProjectName:    projectName,
		Version:        projectVersion,
		RuntimeDeps:    runtimeDeps,
		DevDeps:        devDeps,
		Scripts:        scripts,
		Requires:       requires,
		OptionalGroups: groups,
	}, nil
}

func requirementsScope(isDev bool, relPath string) string {
	if !isDev {
		return "runtime"
	}
	return "optional: " + strings.TrimSuffix(filepath.Base(relPath), ".txt")
}
