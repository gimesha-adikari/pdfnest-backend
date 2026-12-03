package parsers

import (
	"bufio"
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"pdfnest-backend/internal/analyzer/engine"
)

// Config files are read for variable NAMES and structure only. No value from compose files,
// Dockerfiles, CI workflows or platform configs is ever copied into an observation.

var (
	reComposeRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?[-?+])[^}]*)?\}`)
	reCISecret   = regexp.MustCompile(`\$\{\{\s*(?:secrets|vars)\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
	reYamlKey    = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*:`)
	reListItem   = regexp.MustCompile(`^-\s*["']?([A-Za-z_][A-Za-z0-9_]*)(=|["']?\s*$)`)
	reTomlKey    = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*=`)
)

func indentOf(line string) int {
	n := 0
	for _, c := range line {
		if c == ' ' {
			n++
		} else if c == '\t' {
			n += 2
		} else {
			break
		}
	}
	return n
}

func lines(src []byte) []string {
	sc := bufio.NewScanner(bytes.NewReader(src))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var out []string
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out
}

func isCommentOrBlank(t string) bool {
	t = strings.TrimSpace(t)
	return t == "" || strings.HasPrefix(t, "#")
}

// yamlEnvBlocks returns the names listed under every `<key>:` block (list or map form) at any depth.
func yamlEnvBlocks(file string, ls []string, key, kind string) []envObs {
	var out []envObs
	for i := 0; i < len(ls); i++ {
		t := strings.TrimSpace(ls[i])
		if t != key+":" && !strings.HasPrefix(t, key+": ") && !strings.HasPrefix(t, "- "+key+":") {
			continue
		}
		base := indentOf(ls[i])
		if strings.HasPrefix(t, "- ") {
			base += 2
		}
		for j := i + 1; j < len(ls); j++ {
			if isCommentOrBlank(ls[j]) {
				continue
			}
			if indentOf(ls[j]) <= base {
				break
			}
			item := strings.TrimSpace(ls[j])
			var name string
			if m := reListItem.FindStringSubmatch(item); m != nil {
				name = m[1]
			} else if m := reYamlKey.FindStringSubmatch(item); m != nil {
				name = m[1]
			}
			if name != "" {
				out = append(out, envObs{name: name, file: file, line: j + 1, kind: kind, status: envStatusUnknown})
			}
		}
	}
	return out
}

// scanComposeEnv reads docker-compose files: environment entries and ${VAR} interpolation forms.
func scanComposeEnv(file string, src []byte) []envObs {
	ls := lines(src)
	out := yamlEnvBlocks(file, ls, "environment", envKindCompose)
	for i, l := range ls {
		if isCommentOrBlank(l) {
			continue
		}
		for _, m := range reComposeRef.FindAllStringSubmatch(l, -1) {
			o := envObs{name: m[1], file: file, line: i + 1, kind: envKindCompose, status: envStatusUnknown}
			switch m[2] {
			case ":?", "?":
				o.status = envStatusRequired
			case ":-", "-":
				o.status, o.hasDefault = envStatusOptional, true
			}
			out = append(out, o)
		}
	}
	return out
}

// scanDockerfileEnv reads ENV and ARG instructions: names and whether a fallback value exists.
func scanDockerfileEnv(file string, src []byte) []envObs {
	var out []envObs
	for i, l := range lines(src) {
		t := strings.TrimSpace(l)
		fields := strings.Fields(t)
		if len(fields) < 2 {
			continue
		}
		switch strings.ToUpper(fields[0]) {
		case "ENV":
			if strings.Contains(fields[1], "=") {
				for _, f := range fields[1:] {
					if k, _, ok := strings.Cut(f, "="); ok && reEnvName.MatchString(k) {
						out = append(out, envObs{name: k, file: file, line: i + 1, kind: envKindDocker, status: envStatusOptional, hasDefault: true})
					}
				}
			} else if reEnvName.MatchString(fields[1]) {
				out = append(out, envObs{name: fields[1], file: file, line: i + 1, kind: envKindDocker, status: envStatusOptional, hasDefault: true})
			}
		case "ARG":
			k, _, hasVal := strings.Cut(fields[1], "=")
			if reEnvName.MatchString(k) {
				o := envObs{name: k, file: file, line: i + 1, kind: envKindDocker, status: envStatusUnknown}
				if hasVal {
					o.status, o.hasDefault = envStatusOptional, true
				}
				out = append(out, o)
			}
		}
	}
	return out
}

// scanWorkflowEnv reads GitHub Actions files: env blocks and secrets./vars. references.
func scanWorkflowEnv(file string, src []byte) []envObs {
	ls := lines(src)
	out := yamlEnvBlocks(file, ls, "env", envKindCI)
	for i, l := range ls {
		if isCommentOrBlank(l) {
			continue
		}
		for _, m := range reCISecret.FindAllStringSubmatch(l, -1) {
			out = append(out, envObs{name: m[1], file: file, line: i + 1, kind: envKindCI, status: envStatusUnknown})
		}
	}
	// GITHUB_TOKEN is provided by the platform, not configured by the repository owner.
	filtered := out[:0]
	for _, o := range out {
		if o.name != "GITHUB_TOKEN" {
			filtered = append(filtered, o)
		}
	}
	return filtered
}

// scanPlatformConfigEnv reads vercel.json, netlify.toml and fly.toml for variable names.
func scanPlatformConfigEnv(file string, base string, src []byte) []envObs {
	var out []envObs
	switch base {
	case "vercel.json":
		var doc struct {
			Env   map[string]json.RawMessage `json:"env"`
			Build struct {
				Env map[string]json.RawMessage `json:"env"`
			} `json:"build"`
		}
		if json.Unmarshal(src, &doc) != nil {
			return nil
		}
		for k := range doc.Env {
			out = append(out, envObs{name: k, file: file, kind: envKindConfig, status: envStatusUnknown})
		}
		for k := range doc.Build.Env {
			out = append(out, envObs{name: k, file: file, kind: envKindConfig, status: envStatusUnknown})
		}
	case "netlify.toml", "fly.toml":
		inEnv := false
		for i, l := range lines(src) {
			t := strings.TrimSpace(l)
			if strings.HasPrefix(t, "[") {
				sec := strings.Trim(t, "[] ")
				inEnv = sec == "env" || strings.HasSuffix(sec, ".environment") || sec == "build.environment"
				continue
			}
			if inEnv {
				if m := reTomlKey.FindStringSubmatch(t); m != nil {
					out = append(out, envObs{name: m[1], file: file, line: i + 1, kind: envKindConfig, status: envStatusUnknown})
				}
			}
		}
	}
	return out
}

// scanEnvTemplate reads .env.example-style files. Values of secret-typed variables are dropped and
// others are masked by finalizeEnvironment's default handling; template values are examples, not
// code defaults, so they do not set hasDefault.
func scanEnvTemplate(file string, src []byte) []envObs {
	var out []envObs
	for i, l := range lines(src) {
		line := strings.TrimSpace(l)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		name, raw, hasEq := strings.Cut(line, "=")
		name = strings.TrimSpace(name)
		if !reEnvName.MatchString(name) {
			continue
		}
		o := envObs{name: name, file: file, line: i + 1, kind: envKindTemplate, status: envStatusUnknown}
		if hasEq {
			raw = strings.Trim(strings.TrimSpace(raw), "\"'")
			if raw != "" && inferEnvType(name, "") != engine.EnvVarSecret {
				o.def, o.hasDef = raw, true
			}
		}
		out = append(out, o)
	}
	return out
}
