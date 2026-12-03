package parsers

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pdfnest-backend/internal/analyzer/engine/exclusion"
	"pdfnest-backend/internal/analyzer/engine/inventory"
)

func analyzeFixture(t *testing.T, files map[string]string) *AnalysisFacts {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	opts := inventory.DefaultScannerOptions(exclusion.NewEngine(exclusion.Config{}))
	inv, err := inventory.ScanRepository(context.Background(), root, opts)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := AnalyzeRepositoryFacts(context.Background(), root, inv)
	if err != nil {
		t.Fatal(err)
	}
	return facts
}

const pyprojectFixture = `[project]
name = "demo"
version = "1.0"
requires-python = ">=3.12"
dependencies = [
    "pymupdf>=1.28.0",
    "Pillow>=12.3.0",
]

[project.optional-dependencies]
dev = [
    "pytest>=9.1.1",
    "twine>=6.0.0",
]
`

func TestPyprojectSeparatesRuntimeFromOptionalGroups(t *testing.T) {
	facts := analyzeFixture(t, map[string]string{"app/pyproject.toml": pyprojectFixture})
	var runtime []string
	for _, d := range facts.RuntimeDeps {
		runtime = append(runtime, d.Name)
		if d.Scope != "runtime" {
			t.Errorf("runtime dep %s has scope %q", d.Name, d.Scope)
		}
	}
	if strings.Join(runtime, ",") != "Pillow,pymupdf" {
		t.Fatalf("runtime deps = %v, want Pillow,pymupdf", runtime)
	}
	if len(facts.DevDeps) != 2 {
		t.Fatalf("optional deps = %d, want 2", len(facts.DevDeps))
	}
	for _, d := range facts.DevDeps {
		if d.Scope != "optional: dev" {
			t.Errorf("%s scope = %q", d.Name, d.Scope)
		}
	}
	joined := strings.Join(facts.Setup.Prerequisites, "|")
	if !strings.Contains(joined, "Python >=3.12 (app/pyproject.toml)") || strings.Contains(joined, "3.11") {
		t.Errorf("prerequisites = %v", facts.Setup.Prerequisites)
	}
}

const goModFixture = `module example.com/x

go 1.26

require (
	github.com/gofiber/fiber/v2 v2.52.0
	golang.org/x/sys v0.1.0 // indirect
)
`

func TestGoModIndirectAndGoDirective(t *testing.T) {
	facts := analyzeFixture(t, map[string]string{"go.mod": goModFixture, "main.go": "package main\nfunc main(){}\n"})
	if len(facts.RuntimeDeps) != 1 || facts.RuntimeDeps[0].Name != "github.com/gofiber/fiber/v2" {
		t.Fatalf("runtime = %+v", facts.RuntimeDeps)
	}
	if len(facts.DevDeps) != 1 || facts.DevDeps[0].Scope != "indirect" {
		t.Fatalf("indirect = %+v", facts.DevDeps)
	}
	if got := facts.Setup.Prerequisites; len(got) != 1 || got[0] != "Go 1.26 (go.mod)" {
		t.Fatalf("prerequisites = %v", got)
	}
	var run []string
	for _, c := range facts.Setup.RunCommands {
		run = append(run, c.Cmd+"@"+c.Source)
	}
	if strings.Join(run, ",") != "go run .@main.go" {
		t.Fatalf("run commands = %v", run)
	}
}

func TestNoSetupFilesYieldsNoDefaults(t *testing.T) {
	facts := analyzeFixture(t, map[string]string{"notes.txt": "hello", "script.sh": "echo hi\n"})
	s := facts.Setup
	if len(s.Prerequisites)+len(s.InstallCommands)+len(s.RunCommands)+len(s.BuildCommands) != 0 {
		t.Fatalf("unexpected setup output: %+v", s)
	}
	if s.Message != "No setup commands detected" || len(s.SearchedFor) == 0 {
		t.Fatalf("message=%q searched=%v", s.Message, s.SearchedFor)
	}
}

func TestPythonSetupOnlyFromExistingFiles(t *testing.T) {
	facts := analyzeFixture(t, map[string]string{"pyproject.toml": pyprojectFixture})
	for _, c := range append(facts.Setup.InstallCommands, facts.Setup.RunCommands...) {
		if strings.Contains(c.Cmd, "requirements.txt") || strings.Contains(c.Cmd, "main.py") {
			t.Errorf("fabricated command %q", c.Cmd)
		}
		if c.Source == "" {
			t.Errorf("command %q has no source", c.Cmd)
		}
	}
}

func TestPackageJSONEnginesAndScripts(t *testing.T) {
	facts := analyzeFixture(t, map[string]string{"package.json": `{"name":"a","engines":{"node":">=20"},"scripts":{"dev":"x","build":"y"},"dependencies":{"a":"1"},"devDependencies":{"b":"2"}}`})
	if got := facts.Setup.Prerequisites; len(got) != 1 || got[0] != "Node.js >=20 (package.json)" {
		t.Fatalf("prerequisites = %v", got)
	}
	if len(facts.RuntimeDeps) != 1 || len(facts.DevDeps) != 1 || facts.DevDeps[0].Scope != "dev" {
		t.Fatalf("deps wrong: %+v %+v", facts.RuntimeDeps, facts.DevDeps)
	}
}

func TestVersionPinFileIsDetected(t *testing.T) {
	facts := analyzeFixture(t, map[string]string{".nvmrc": "v20.11.0\n"})
	if got := facts.Setup.Prerequisites; len(got) != 1 || got[0] != "Node.js v20.11.0 (.nvmrc)" {
		t.Fatalf("prerequisites = %v", got)
	}
}

func TestGitHubWorkflowsDetectedUnderTopLevelFolder(t *testing.T) {
	for _, prefix := range []string{"", "proj/"} {
		facts := analyzeFixture(t, map[string]string{
			prefix + ".github/workflows/ci.yml": "name: ci\non: push\n",
			prefix + "main.py":                  "print(1)\n",
		})
		if len(facts.Deployment.CIWorkflows) != 1 {
			t.Fatalf("prefix %q: workflows = %+v", prefix, facts.Deployment.CIWorkflows)
		}
	}
}

func TestSecretFilesStillExcludedWithHiddenDirs(t *testing.T) {
	facts := analyzeFixture(t, map[string]string{
		".github/workflows/ci.yml": "name: ci\n",
		".env":                     "SECRET=1\n",
		"key.pem":                  "x",
	})
	for _, e := range facts.Environment {
		if e.Name == "SECRET" {
			t.Fatal("secret .env leaked into environment variables")
		}
	}
}
