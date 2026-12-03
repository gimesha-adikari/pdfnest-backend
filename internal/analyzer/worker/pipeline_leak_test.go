package worker

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/report"
)

// All values below are fake and exist only to prove they never reach the result.
var leakProbeValues = []string{
	"leakuser", "leakpass123", "qpwd999", "redispw456", "leak-jwt-secret-value-789",
	"depuser", "deptoken321", "scriptuser", "scriptpw654", "stripe-fake-key-555",
}

func TestPipelineNeverLeaksCredentialsOrSecrets(t *testing.T) {
	files := map[string]string{
		".env.example": "DATABASE_URL=postgres://leakuser:leakpass123@db.example.test:5432/app?sslmode=disable&password=qpwd999\n" +
			"REDIS_URL=redis://:redispw456@cache.example.test:6379/0\n" +
			"JWT_SECRET=leak-jwt-secret-value-789\n" +
			"STRIPE_API_KEY=stripe-fake-key-555\n" +
			"AI_MAX_OUTPUT_TOKENS=2048\n",
		"package.json": `{"name":"leakfixture","scripts":{"start":"node server.js --db postgres://scriptuser:scriptpw654@h.example.test/db"},` +
			`"dependencies":{"private-lib":"git+https://depuser:deptoken321@github.example.test/org/lib.git"}}`,
		"server.js": "const db = process.env.DATABASE_URL;\nconst k = process.env.STRIPE_API_KEY;\n",
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		f, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		require.NoError(t, err)
		_, err = f.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	zipPath := filepath.Join(t.TempDir(), "leak.zip")
	require.NoError(t, os.WriteFile(zipPath, buf.Bytes(), 0644))

	job := &AnalyzerJob{
		JobVersion: JobVersion1, TaskID: "task-leak", SessionID: "session-leak",
		SourceType: engine.SourceTypeZip, StagedArchivePath: zipPath,
	}
	res, err := ExecutePipeline(context.Background(), job, t.TempDir(), nil)
	require.NoError(t, err)

	raw, err := json.Marshal(res)
	require.NoError(t, err)
	md := report.GenerateMarkdownReport(res)

	for _, probe := range leakProbeValues {
		assert.NotContains(t, string(raw), probe, "result JSON leaked %q", probe)
		assert.NotContains(t, md, probe, "Markdown export leaked %q", probe)
	}

	// Generated docs are part of the JSON above; also prove they exist and were scanned.
	require.NotEmpty(t, res.Docs, "generated docs are attached")
	var docsText string
	for _, d := range res.Docs {
		docsText += d.Content
	}
	for _, d := range res.Diagrams {
		docsText += d.Mermaid + d.Svg
	}
	for _, probe := range leakProbeValues {
		assert.NotContains(t, docsText, probe, "docs or diagrams leaked %q", probe)
	}

	// The harmless parts survive.
	var dbDefault string
	for _, v := range res.Environment.Variables {
		if v.Name == "DATABASE_URL" && v.DefaultValue != nil {
			dbDefault = *v.DefaultValue
		}
	}
	assert.Equal(t, "postgres://<credentials>@db.example.test:5432/app?sslmode=disable&password=<redacted>", dbDefault)
}
