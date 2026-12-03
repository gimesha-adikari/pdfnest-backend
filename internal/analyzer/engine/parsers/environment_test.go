package parsers

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/inventory"
)

func TestEnvironmentScanner(t *testing.T) {
	tempDir := t.TempDir()

	// Safe .env.example
	envExampleContent := `
# App Config
PORT=3000
DATABASE_URL=postgres://localhost:5432/app
JWT_SECRET=super-secret-must-not-be-leaked
ENABLE_METRICS=true
`
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, ".env.example"), []byte(envExampleContent), 0644))

	// Source file with process.env references
	tsSource := `
const port = process.env.PORT || 3000;
const apiKey = process.env.STRIPE_API_KEY;
`
	require.NoError(t, os.MkdirAll(filepath.Join(tempDir, "src"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "src", "server.ts"), []byte(tsSource), 0644))

	inv := &inventory.ScopeInventory{
		Files: []inventory.FileEntry{
			{RelPath: ".env.example", Category: inventory.CategoryConfig, IsExcluded: false},
			{RelPath: "src/server.ts", Category: inventory.CategorySource, IsExcluded: false, Size: int64(len(tsSource))},
		},
	}

	scanner := NewEnvironmentScanner()
	vars := scanner.ScanEnvironmentVariables(tempDir, inv)
	require.NotEmpty(t, vars)

	varMap := make(map[string]engine.EnvironmentVariable)
	for _, v := range vars {
		varMap[v.Name] = v
	}

	// 1. PORT
	assert.Contains(t, varMap, "PORT")
	assert.Equal(t, engine.EnvVarNumber, varMap["PORT"].InferredType)
	assert.NotNil(t, varMap["PORT"].DefaultValue)
	assert.Equal(t, "3000", *varMap["PORT"].DefaultValue)

	// 2. DATABASE_URL
	assert.Contains(t, varMap, "DATABASE_URL")
	assert.Equal(t, engine.EnvVarURL, varMap["DATABASE_URL"].InferredType)

	// 3. JWT_SECRET - verify SECRET value is masked / not stored
	assert.Contains(t, varMap, "JWT_SECRET")
	assert.Equal(t, engine.EnvVarSecret, varMap["JWT_SECRET"].InferredType)
	assert.Nil(t, varMap["JWT_SECRET"].DefaultValue, "Secret default values must never be stored")

	// 4. STRIPE_API_KEY from source reference
	assert.Contains(t, varMap, "STRIPE_API_KEY")
	assert.Equal(t, engine.EnvVarSecret, varMap["STRIPE_API_KEY"].InferredType)
	assert.Contains(t, varMap["STRIPE_API_KEY"].References, "src/server.ts:3")
}

func TestIsSecretEnvName(t *testing.T) {
	tests := []struct {
		name   string
		secret bool
	}{
		{"AI_MAX_OUTPUT_TOKENS", false},
		{"KEY", false},
		{"AUTH", false},
		{"AUTH_URL", false},
		{"KEY_PREFIX", false},
		{"DATABASE_URL", false},
		{"ACCESS_TOKEN_TTL", false},
		{"JWT_SECRET_FILE", false},
		{"JWT_SECRET", true},
		{"STRIPE_API_KEY", true},
		{"SECRET_KEY_BASE", true},
		{"GITHUB_TOKEN", true},
		{"ADMIN_PASSWORD", true},
		{"DB_PASSWD", true},
		{"R2_ACCESS_KEY", true},
		{"AWS_SECRET_ACCESS_KEY", true},
		{"GOOGLE_CLIENT_SECRET", true},
		{"FILE_ENCRYPTION_KEY", true},
		{"PRIVATE_KEY", true},
		{"SERVICE_CREDENTIALS", true},
		{"stripeApiKey", true},
		{"PORT", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.secret, isSecretEnvName(tc.name))
			if tc.secret {
				assert.Equal(t, engine.EnvVarSecret, inferEnvType(tc.name, ""))
			} else {
				assert.NotEqual(t, engine.EnvVarSecret, inferEnvType(tc.name, ""))
			}
		})
	}
	assert.Equal(t, engine.EnvVarURL, inferEnvType("AUTH_URL", ""))
	assert.Equal(t, engine.EnvVarNumber, inferEnvType("ACCESS_TOKEN_TTL", ""))
}

func TestMaskSensitiveText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"user and password", "postgres://u:p@h/db", "postgres://<credentials>@h/db"},
		{"password only", "redis://:pw@host:6379/0", "redis://<credentials>@host:6379/0"},
		{"secret query value", "https://host/path?token=abc&x=1", "https://host/path?token=<redacted>&x=1"},
		{"camelCase query name", "https://host/p?apiKey=abc&page=2", "https://host/p?apiKey=<redacted>&page=2"},
		{"credentials and query together", "postgres://a:b@h:5432/db?sslmode=disable&password=zz", "postgres://<credentials>@h:5432/db?sslmode=disable&password=<redacted>"},
		{"plain value", "development", "development"},
		{"empty value", "", ""},
		{"url without credentials", "http://localhost:3000", "http://localhost:3000"},
		{"email-like text is untouched", "admin@example.com", "admin@example.com"},
		{"url inside a command", "node s.js --db postgres://u:p@h/db --x", "node s.js --db postgres://<credentials>@h/db --x"},
		{"git dependency specifier", "git+https://user:tok@github.com/o/r.git", "git+https://<credentials>@github.com/o/r.git"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, MaskSensitiveText(tc.in))
		})
	}
}

func TestEnvironmentScannerMasksTemplateValues(t *testing.T) {
	dir := t.TempDir()
	tpl := "DATABASE_URL=postgres://fakeuser:fakepw@localhost:5432/app?sslmode=disable\nJWT_SECRET=fake-secret-value\nAI_MAX_OUTPUT_TOKENS=2048\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env.example"), []byte(tpl), 0644))
	inv := &inventory.ScopeInventory{Files: []inventory.FileEntry{{RelPath: ".env.example", Category: inventory.CategoryConfig}}}
	vars := NewEnvironmentScanner().ScanEnvironmentVariables(dir, inv)
	byName := map[string]engine.EnvironmentVariable{}
	for _, v := range vars {
		byName[v.Name] = v
	}
	require.NotNil(t, byName["DATABASE_URL"].DefaultValue)
	assert.Equal(t, "postgres://<credentials>@localhost:5432/app?sslmode=disable", *byName["DATABASE_URL"].DefaultValue)
	assert.Nil(t, byName["JWT_SECRET"].DefaultValue)
	assert.Equal(t, engine.EnvVarSecret, byName["JWT_SECRET"].InferredType)
	require.NotNil(t, byName["AI_MAX_OUTPUT_TOKENS"].DefaultValue)
	assert.Equal(t, "2048", *byName["AI_MAX_OUTPUT_TOKENS"].DefaultValue)
	assert.NotEqual(t, engine.EnvVarSecret, byName["AI_MAX_OUTPUT_TOKENS"].InferredType)
}
