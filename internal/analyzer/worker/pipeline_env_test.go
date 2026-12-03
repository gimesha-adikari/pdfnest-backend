package worker

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/report"
)

// Every value below is fake. None of them may appear in the JSON result, the Markdown export or the
// generated .env.example.
var envLeakProbes = []string{
	"fakecomposepw111", "fakecomposeuser", "fakeciwebhook222", "fakedockertok333", "fakevercelval444",
	"fakegodefault555", "fakepydefault666", "fakejsdefault777", "fakeargpw888", "fakeurlpass999",
	"fakeenvexample000", "faketemplatepw12",
}

func envFixtureZip(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		f, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		require.NoError(t, err)
		_, err = f.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	p := filepath.Join(t.TempDir(), "env.zip")
	require.NoError(t, os.WriteFile(p, buf.Bytes(), 0644))
	return p
}

func TestPipelineEnvironmentInventoryAndNoLeaks(t *testing.T) {
	files := map[string]string{
		".env.example": "API_TOKEN=fakeenvexample000\nDB_PASSWORD=faketemplatepw12\nLOG_LEVEL=info\n",
		"docker-compose.yml": "services:\n  api:\n    environment:\n      - COMPOSE_DB_PASSWORD=fakecomposepw111\n      - COMPOSE_USER=fakecomposeuser\n" +
			"      - PUBLIC_HOST=${PUBLIC_HOST:-http://fakeurlpass999@localhost}\n      - MUST_SET=${MUST_SET:?required}\n",
		".github/workflows/ci.yml": "name: ci\non: push\njobs:\n  t:\n    runs-on: ubuntu-latest\n    env:\n      CI_WEBHOOK: fakeciwebhook222\n    steps:\n      - run: echo hi\n        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_SIGNING_KEY }}\n",
		"Dockerfile":               "FROM alpine\nENV IMAGE_TOKEN=fakedockertok333\nARG BUILD_PW=fakeargpw888\n",
		"vercel.json":              `{"env":{"VERCEL_ONLY":"fakevercelval444"}}`,
		"main.go": "package main\nimport \"os\"\nfunc main() {\n\tdsn := os.Getenv(\"APP_DB_URL\")\n\tif dsn == \"\" { dsn = \"postgres://fakeuser:fakeurlpass999@localhost/app\" }\n" +
			"\tsecret := os.Getenv(\"APP_SIGNING_SECRET\")\n\tif secret == \"\" { secret = \"fakegodefault555\" }\n\tmode := os.Getenv(\"APP_MODE\")\n\tif mode == \"\" { mode = \"dev\" }\n\t_, _, _ = dsn, secret, mode\n}\n",
		"app/settings.py": "import os\nfrom pydantic_settings import BaseSettings\nclass S(BaseSettings):\n    py_password: str = \"fakepydefault666\"\n    py_name: str = \"svc\"\nTOKEN = os.environ.get(\"PY_API_TOKEN\", \"fakepydefault666\")\nHOME = os.environ[\"PY_HOME\"]\n",
		"web/page.ts":     "export const a = process.env.NEXT_PUBLIC_SITE || \"https://example.test\";\nexport const b = process.env.JS_AUTH_TOKEN ?? \"fakejsdefault777\";\nexport const c = process.env.JS_REQUIRED!;\n",
	}
	job := &AnalyzerJob{
		JobVersion: JobVersion1, TaskID: "task-env", SessionID: "session-env",
		SourceType: engine.SourceTypeZip, StagedArchivePath: envFixtureZip(t, files),
	}
	res, err := ExecutePipeline(context.Background(), job, t.TempDir(), nil)
	require.NoError(t, err)

	raw, err := json.Marshal(res)
	require.NoError(t, err)
	md := report.GenerateMarkdownReport(res)
	example := res.Environment.EnvExample
	require.NotEmpty(t, example)

	for _, probe := range envLeakProbes {
		assert.NotContains(t, string(raw), probe, "result JSON leaked %q", probe)
		assert.NotContains(t, md, probe, "Markdown export leaked %q", probe)
		assert.NotContains(t, example, probe, ".env.example leaked %q", probe)
	}
	// The repo brief is part of the result and must be leak-free as well.
	require.NotEmpty(t, res.Brief)
	assert.Greater(t, res.BriefApproxTokens, 0)
	assert.LessOrEqual(t, len(res.Brief), report.BriefMaxBytes)
	assert.Contains(t, res.Brief, "## Environment")
	assert.Contains(t, res.Brief, "## How to run")
	for _, probe := range envLeakProbes {
		assert.NotContains(t, res.Brief, probe, "repo brief leaked %q", probe)
	}
	assert.NotContains(t, res.Brief, "<credentials>\n")
	assert.NotContains(t, example, "changeme")
	assert.NotContains(t, example, "<credentials>")
	assert.NotContains(t, example, "<redacted>")
	assert.Contains(t, md, "### Generated .env.example")

	byName := map[string]engine.EnvironmentVariable{}
	for _, v := range res.Environment.Variables {
		byName[v.Name] = v
	}
	status := func(n string) string { return byName[n].Status }
	assert.Equal(t, "optional", status("APP_DB_URL"))
	assert.True(t, byName["APP_DB_URL"].HasDefault)
	require.NotNil(t, byName["APP_DB_URL"].DefaultValue)
	assert.Equal(t, "postgres://<credentials>@localhost/app", *byName["APP_DB_URL"].DefaultValue)
	assert.Nil(t, byName["APP_SIGNING_SECRET"].DefaultValue)
	assert.True(t, byName["APP_SIGNING_SECRET"].HasDefault)
	require.NotNil(t, byName["APP_MODE"].DefaultValue)
	assert.Equal(t, "dev", *byName["APP_MODE"].DefaultValue)
	assert.Equal(t, "required", status("PY_HOME"))
	assert.Equal(t, "optional", status("PY_API_TOKEN"))
	assert.Nil(t, byName["PY_API_TOKEN"].DefaultValue)
	assert.Equal(t, "optional", status("PY_NAME"))
	assert.Equal(t, "required", status("JS_REQUIRED"))
	assert.Equal(t, "required", status("MUST_SET"))
	assert.Equal(t, "browser-public", byName["NEXT_PUBLIC_SITE"].Exposure)
	assert.Equal(t, "ci", byName["DEPLOY_SIGNING_KEY"].Exposure)
	assert.Contains(t, byName, "VERCEL_ONLY")
	assert.Contains(t, byName, "IMAGE_TOKEN")
	assert.Contains(t, byName, "COMPOSE_DB_PASSWORD")
	assert.Contains(t, example, "NEXT_PUBLIC_SITE=")
	assert.True(t, strings.Contains(example, "exposed to the browser"))
	assert.Contains(t, example, "APP_SIGNING_SECRET=<set-me>")
	for _, v := range res.Environment.Variables {
		assert.LessOrEqual(t, len(v.Sources), 5)
		assert.GreaterOrEqual(t, v.SourceCount, len(v.Sources))
	}
}
