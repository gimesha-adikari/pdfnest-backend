package parsers

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"pdfnest-backend/internal/analyzer/engine"
)

const (
	envStatusRequired = "required"
	envStatusOptional = "optional"
	envStatusUnknown  = "unknown"

	envExposureServer  = "server"
	envExposureBrowser = "browser-public"
	envExposureCI      = "ci"

	envKindCode     = "code"
	envKindTemplate = "template"
	envKindCompose  = "compose"
	envKindDocker   = "docker"
	envKindCI       = "ci"
	envKindConfig   = "config"

	maxEnvVariables = 500
	maxEnvEvidence  = 5
	maxEnvDefault   = 200
)

// envObs is one observation of a variable in one place.
type envObs struct {
	name       string
	file       string
	line       int
	kind       string
	status     string // required | optional | unknown
	hasDefault bool
	def        string // literal default (code or template); empty when none or not a literal
	hasDef     bool   // def is set
	public     bool   // read through a browser-exposed channel (import.meta.env)
}

var reEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var browserPublicPrefixes = []string{"NEXT_PUBLIC_", "VITE_"}

func isBrowserPublicName(name string) bool {
	for _, p := range browserPublicPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// looksLikeSecretValue reports values shaped like credentials even under an innocent variable name.
func looksLikeSecretValue(v string) bool {
	if len(v) < 20 || strings.ContainsAny(v, " \t") {
		return false
	}
	hasDigit, hasLetter := false, false
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= '0' && c <= '9':
			hasDigit = true
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			hasLetter = true
		case c == '+' || c == '/' || c == '=' || c == '_' || c == '-':
		default:
			return false
		}
	}
	return hasDigit && hasLetter
}

// displayableDefault returns the default as it may be shown in results (masked for URLs), and
// whether it was displayable at all. Secret-typed variables never show a default.
func displayableDefault(name, raw string) (string, bool) {
	if raw == "" || len(raw) > maxEnvDefault || strings.ContainsAny(raw, "\r\n") {
		return "", false
	}
	if isSecretEnvName(name) || looksLikeSecretValue(raw) {
		return "", false
	}
	return MaskSensitiveText(raw), true
}

type envAcc struct {
	name string
	obs  []envObs
}

// envSorted orders evidence: code first, then templates, compose, docker, config, ci.
var envKindOrder = map[string]int{envKindCode: 0, envKindTemplate: 1, envKindCompose: 2, envKindDocker: 3, envKindConfig: 4, envKindCI: 5}

// finalizeEnvironment merges observations into one entry per variable (case-sensitive names).
func finalizeEnvironment(all []envObs) ([]engine.EnvironmentVariable, []string) {
	accs := map[string]*envAcc{}
	for _, o := range all {
		if !reEnvName.MatchString(o.name) {
			continue
		}
		a := accs[o.name]
		if a == nil {
			a = &envAcc{name: o.name}
			accs[o.name] = a
		}
		// An empty-string fallback means "unset", not a real default: the handling is unknown.
		if o.kind == envKindCode && o.hasDef && o.def == "" && o.status == envStatusOptional {
			o.status, o.hasDefault, o.hasDef = envStatusUnknown, false, false
		}
		a.obs = append(a.obs, o)
	}

	vars := make([]engine.EnvironmentVariable, 0, len(accs))
	hasCode := map[string]bool{}
	for _, a := range accs {
		v := buildEnvVariable(a)
		for _, o := range a.obs {
			if o.kind == envKindCode {
				hasCode[a.name] = true
			}
		}
		vars = append(vars, v)
	}
	sort.Slice(vars, func(i, j int) bool { return vars[i].Name < vars[j].Name })

	var warnings []string
	if len(vars) > maxEnvVariables {
		sort.SliceStable(vars, func(i, j int) bool {
			if hasCode[vars[i].Name] != hasCode[vars[j].Name] {
				return hasCode[vars[i].Name]
			}
			return vars[i].Name < vars[j].Name
		})
		dropped := len(vars) - maxEnvVariables
		vars = vars[:maxEnvVariables]
		sort.Slice(vars, func(i, j int) bool { return vars[i].Name < vars[j].Name })
		warnings = append(warnings, fmt.Sprintf("environment inventory capped at %d variables: %d variable(s) were left out", maxEnvVariables, dropped))
	}
	return vars, warnings
}

func buildEnvVariable(a *envAcc) engine.EnvironmentVariable {
	obs := a.obs
	sort.SliceStable(obs, func(i, j int) bool {
		if envKindOrder[obs[i].kind] != envKindOrder[obs[j].kind] {
			return envKindOrder[obs[i].kind] < envKindOrder[obs[j].kind]
		}
		if obs[i].file != obs[j].file {
			return obs[i].file < obs[j].file
		}
		return obs[i].line < obs[j].line
	})

	// Evidence, deduplicated by file, line and kind.
	seen := map[string]bool{}
	var sources []engine.EnvSource
	total := 0
	for _, o := range obs {
		key := fmt.Sprintf("%s:%d:%s", o.file, o.line, o.kind)
		if seen[key] {
			continue
		}
		seen[key] = true
		total++
		if len(sources) < maxEnvEvidence {
			sources = append(sources, engine.EnvSource{File: o.file, Line: o.line, Kind: o.kind})
		}
	}

	// Status: required when no source offers a fallback, optional only when every code read is optional.
	anyRequired, anyOptional, codeUnknown := false, false, false
	hasDefault := false
	for _, o := range obs {
		switch o.status {
		case envStatusRequired:
			anyRequired = true
		case envStatusOptional:
			anyOptional = true
		default:
			if o.kind == envKindCode {
				codeUnknown = true
			}
		}
		if o.hasDefault {
			hasDefault = true
		}
	}
	// Sources that disagree (one program requires it, another has a fallback) stay unknown.
	status := envStatusUnknown
	switch {
	case anyRequired && !anyOptional:
		status = envStatusRequired
	case anyOptional && !anyRequired && !codeUnknown:
		status = envStatusOptional
	}

	// Default value: a code literal wins over a template example; conflicting literals show nothing.
	var defRaw string
	haveDef := false
	for _, kind := range []string{envKindCode, envKindTemplate} {
		vals := map[string]bool{}
		for _, o := range obs {
			if o.kind == kind && o.hasDef {
				vals[o.def] = true
			}
		}
		if len(vals) == 1 {
			for v := range vals {
				defRaw, haveDef = v, true
			}
		}
		if len(vals) > 0 {
			break
		}
	}

	var sample string
	if haveDef {
		sample = defRaw
	}
	inferred := inferEnvType(a.name, sample)

	var defPtr *string
	if haveDef {
		if shown, ok := displayableDefault(a.name, defRaw); ok {
			defPtr = &shown
		}
	}

	exposure := envExposureServer
	if isBrowserPublicName(a.name) {
		exposure = envExposureBrowser
	} else {
		onlyCI := true
		for _, o := range obs {
			if o.kind != envKindCI {
				onlyCI = false
			}
		}
		if onlyCI {
			exposure = envExposureCI
		}
	}

	refs := make([]string, 0, len(sources))
	for _, s := range sources {
		if s.Line > 0 {
			refs = append(refs, fmt.Sprintf("%s:%d", s.File, s.Line))
		} else {
			refs = append(refs, s.File)
		}
	}

	return engine.EnvironmentVariable{
		Name:         a.name,
		Required:     status == envStatusRequired,
		DefaultValue: defPtr,
		InferredType: inferred,
		Source:       sources[0].File,
		References:   refs,
		Status:       status,
		HasDefault:   hasDefault,
		Exposure:     exposure,
		Group:        envGroup(a.name),
		Sources:      sources,
		SourceCount:  total,
	}
}

// envGroup groups by the first underscore-separated word of the name; names whose prefix is not
// shared with another variable are grouped later under "General" by the generator.
func envGroup(name string) string {
	if i := strings.Index(name, "_"); i > 0 {
		return name[:i]
	}
	return "General"
}

var envPlaceholders = map[engine.EnvVarType]string{
	engine.EnvVarURL:     "<your-url>",
	engine.EnvVarNumber:  "0",
	engine.EnvVarBoolean: "false",
	engine.EnvVarString:  "<value>",
}

func envPlaceholder(v engine.EnvironmentVariable) string {
	if v.InferredType == engine.EnvVarSecret {
		return "<set-me>"
	}
	upper := strings.ToUpper(v.Name)
	if v.InferredType == engine.EnvVarURL {
		for _, w := range []string{"DATABASE", "DB", "POSTGRES"} {
			if strings.Contains(upper, w) {
				return "<your-database-url>"
			}
		}
		for _, w := range []string{"REDIS"} {
			if strings.Contains(upper, w) {
				return "<your-redis-url>"
			}
		}
	}
	if p, ok := envPlaceholders[v.InferredType]; ok {
		return p
	}
	return "<value>"
}

// GenerateEnvExample renders .env.example text from the inventory: names only, grouped with
// comment headers. A value appears only when it is a non-secret default that passed masking
// unchanged; masked, secret-typed and secret-shaped values are replaced by placeholders.
func GenerateEnvExample(vars []engine.EnvironmentVariable) string {
	if len(vars) == 0 {
		return ""
	}
	// Prefixes shared by fewer than two variables fall into General.
	prefixCount := map[string]int{}
	for _, v := range vars {
		prefixCount[envGroup(v.Name)]++
	}
	groups := map[string][]engine.EnvironmentVariable{}
	for _, v := range vars {
		g := envGroup(v.Name)
		if prefixCount[g] < 2 {
			g = "General"
		}
		groups[g] = append(groups[g], v)
	}
	names := make([]string, 0, len(groups))
	for g := range groups {
		names = append(names, g)
	}
	sort.Slice(names, func(i, j int) bool {
		if names[i] == "General" || names[j] == "General" {
			return names[j] == "General" && names[i] != "General"
		}
		return names[i] < names[j]
	})

	var sb strings.Builder
	sb.WriteString("# Generated by the Repository Analyzer from static analysis.\n")
	sb.WriteString("# Names only: secret and masked values are never included.\n")
	for _, g := range names {
		sb.WriteString("\n# ---- " + g + " ----\n")
		for _, v := range groups[g] {
			var notes []string
			if v.Status == envStatusRequired || v.Status == envStatusOptional {
				notes = append(notes, v.Status) // unknown carries no label
			}
			if v.Exposure == envExposureBrowser {
				notes = append(notes, "exposed to the browser")
			}
			if len(notes) > 0 {
				sb.WriteString("# " + strings.Join(notes, "; ") + "\n")
			}
			value := envPlaceholder(v)
			if v.InferredType != engine.EnvVarSecret && v.DefaultValue != nil && *v.DefaultValue != "" &&
				!strings.Contains(*v.DefaultValue, maskedCredentials) && !strings.Contains(*v.DefaultValue, maskedValue) &&
				*v.DefaultValue == MaskSensitiveText(*v.DefaultValue) && !looksLikeSecretValue(*v.DefaultValue) &&
				!strings.ContainsAny(*v.DefaultValue, "\r\n") {
				value = *v.DefaultValue
			}
			sb.WriteString(v.Name + "=" + value + "\n")
		}
	}
	return sb.String()
}
