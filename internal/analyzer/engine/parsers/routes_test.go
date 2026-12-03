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

func TestExtractRoutes(t *testing.T) {
	tempDir := t.TempDir()

	// 1. Next.js App Router (app/api/users/[id]/route.ts)
	nextAppContent := `
export async function GET(req: Request) { return new Response("ok"); }
export async function POST(req: Request) { return new Response("created"); }
`
	require.NoError(t, os.MkdirAll(filepath.Join(tempDir, "app", "api", "users", "[id]"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "app", "api", "users", "[id]", "route.ts"), []byte(nextAppContent), 0644))

	// 2. Express (src/routes.ts)
	expressContent := `
app.get('/health', healthHandler);
router.post('/login', authMiddleware, loginHandler);
`
	require.NoError(t, os.MkdirAll(filepath.Join(tempDir, "src"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "src", "routes.ts"), []byte(expressContent), 0644))

	// 3. FastAPI (app/main.py)
	fastApiContent := `
@app.get("/items/{item_id}")
async def read_item(item_id: int):
    return {"item_id": item_id}
`
	require.NoError(t, os.MkdirAll(filepath.Join(tempDir, "app"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "app", "main.py"), []byte(fastApiContent), 0644))

	// 4. Fiber (backend/server.go)
	fiberContent := `
api.Get("/v1/tasks/:id", getTaskHandler)
`
	require.NoError(t, os.MkdirAll(filepath.Join(tempDir, "backend"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "backend", "server.go"), []byte(fiberContent), 0644))

	inv := &inventory.ScopeInventory{
		Files: []inventory.FileEntry{
			{RelPath: "app/api/users/[id]/route.ts", Category: inventory.CategorySource, IsExcluded: false},
			{RelPath: "src/routes.ts", Category: inventory.CategorySource, IsExcluded: false},
			{RelPath: "app/main.py", Category: inventory.CategorySource, IsExcluded: false},
			{RelPath: "backend/server.go", Category: inventory.CategorySource, IsExcluded: false},
		},
	}

	extractor := NewRouteExtractor()
	routes := extractor.ExtractRoutes(tempDir, inv)
	require.NotEmpty(t, routes)

	routeMap := make(map[string]bool)
	for _, r := range routes {
		key := r.Method + " " + r.Path
		routeMap[key] = true
	}

	// Verify Next.js routes
	assert.True(t, routeMap["GET /api/users/:id"])
	assert.True(t, routeMap["POST /api/users/:id"])

	// Verify Express routes
	assert.True(t, routeMap["GET /health"])
	assert.True(t, routeMap["POST /login"])

	// Verify FastAPI routes
	assert.True(t, routeMap["GET /items/{item_id}"])

	// Verify Fiber routes
	assert.True(t, routeMap["GET /v1/tasks/:id"])
}

func extractFromSource(t *testing.T, relPath, content string) []engine.ApiRouteItem {
	t.Helper()
	dir := t.TempDir()
	abs := filepath.Join(dir, relPath)
	require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0755))
	require.NoError(t, os.WriteFile(abs, []byte(content), 0644))
	inv := &inventory.ScopeInventory{Files: []inventory.FileEntry{
		{RelPath: relPath, Category: inventory.CategorySource},
	}}
	return NewRouteExtractor().ExtractRoutes(dir, inv)
}

func routeKeys(routes []engine.ApiRouteItem) []string {
	keys := make([]string, 0, len(routes))
	for _, r := range routes {
		keys = append(keys, r.Method+" "+r.Path)
	}
	return keys
}

func TestExtractRoutes_ShapeBasedMatching(t *testing.T) {
	const goHeader = "package x\n\nfunc Register(router fiber.Router) {\n"
	tests := []struct {
		name     string
		file     string
		src      string
		want     []string
		relative bool
	}{
		{
			name:     "camelCase group receiver with middleware before handler",
			file:     "internal/structure/routes.go",
			src:      goHeader + "structureGroup := router.Group(\"/structure\", uploads.Prepare())\nstructureGroup.Post(\"/merge\", billing.Use(billing.MergePDF), ctrl.Merge)\n}\n",
			want:     []string{"POST /structure/merge"},
			relative: true,
		},
		{
			name: "nested group prefixes",
			file: "internal/a/routes.go",
			src: goHeader + "api := router.Group(\"/api\")\nv1 := api.Group(\"/v1\")\nadmin := v1.Group(\"/admin\")\n" +
				"admin.Delete(\"/users/:id\", ctrl.Remove)\n}\n",
			want:     []string{"DELETE /api/v1/admin/users/:id"},
			relative: true,
		},
		{
			name: "locally created root router is not relative",
			file: "main.go",
			src:  "package main\n\nfunc main() {\napp := fiber.New()\napi := app.Group(\"/api\")\napi.Get(\"/ping\", ping)\n}\n",
			want: []string{"GET /api/ping"},
		},
		{
			name:     "gin uppercase methods",
			file:     "r.go",
			src:      "package x\nfunc R(r *gin.Engine) {\nadmin := r.Group(\"/admin\")\nadmin.GET(\"/stats\", stats)\n}\n",
			want:     []string{"GET /admin/stats"},
			relative: true,
		},
		{
			name:     "echo registration with func literal handler",
			file:     "e.go",
			src:      "package x\nfunc R(e *echo.Echo) {\nusers := e.Group(\"/users\")\nusers.POST(\"\", func(c echo.Context) error { return nil })\n}\n",
			want:     []string{"POST /users"},
			relative: true,
		},
		{
			name:     "multi-line registration",
			file:     "m.go",
			src:      "package x\nfunc R(router fiber.Router) {\nrouter.Get(\n\"/health\",\nmw,\nhandler,\n)\n}\n",
			want:     []string{"GET /health"},
			relative: true,
		},
		{
			name: "group names are scoped to their function",
			file: "s.go",
			src: "package x\nfunc A(router fiber.Router) {\ng := router.Group(\"/a\")\ng.Get(\"/x\", h)\n}\n" +
				"func B(router fiber.Router) {\ng := router.Group(\"/b\")\ng.Get(\"/x\", h)\n}\n",
			want:     []string{"GET /a/x", "GET /b/x"},
			relative: true,
		},
		{
			name:     "express receiver other than app",
			file:     "src/users.ts",
			src:      "usersRouter.get('/users/:id', requireAuth, getUser);\n",
			want:     []string{"GET /users/:id"},
			relative: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := extractFromSource(t, tc.file, tc.src)
			assert.ElementsMatch(t, tc.want, routeKeys(got))
			for _, r := range got {
				assert.Equal(t, tc.relative, r.PathRelative, r.Path)
			}
		})
	}
}

func TestExtractRoutes_RecordsHandlerAndAuth(t *testing.T) {
	got := extractFromSource(t, "r.go", "package x\nfunc R(router fiber.Router) {\nuser := router.Group(\"/user\", middleware.Protect())\nuser.Get(\"/me\", ctrl.Me)\nrouter.Get(\"/open\", ctrl.Open)\n}\n")
	require.Len(t, got, 2)
	byPath := map[string]engine.ApiRouteItem{}
	for _, r := range got {
		byPath[r.Path] = r
	}
	require.NotNil(t, byPath["/user/me"].InferredHandler)
	assert.Equal(t, "ctrl.Me", *byPath["/user/me"].InferredHandler)
	assert.True(t, byPath["/user/me"].AuthRequired)
	assert.False(t, byPath["/open"].AuthRequired)
}

func TestExtractRoutes_NegativeCases(t *testing.T) {
	tests := []struct {
		name string
		file string
		src  string
	}{
		{"context header read", "a.go", "package x\nfunc f(c *fiber.Ctx) {\n_ = c.Get(\"X-Request-Id\")\n}\n"},
		{"ctx authorization read with extra arg", "a.go", "package x\nfunc f(ctx *fiber.Ctx) {\n_ = ctx.Get(\"/Authorization\", \"default\")\n}\n"},
		{"map-like get without leading slash", "a.go", "package x\nfunc f(store Store) {\nstore.Get(\"key\", fallback)\n}\n"},
		{"registration without handler argument", "a.go", "package x\nfunc f(router fiber.Router) {\nrouter.Get(\"/lonely\")\n}\n"},
		{"http client call with string arguments", "a.go", "package x\nfunc f(client Client) {\nclient.Post(\"/upload\", \"application/json\", body)\n}\n"},
		{"test files are ignored", "a_test.go", "package x\nfunc f(router fiber.Router) {\nrouter.Get(\"/t\", h)\n}\n"},
		{"lowercase go method", "a.go", "package x\nfunc f(router fiber.Router) {\nrouter.get(\"/x\", h)\n}\n"},
		{"axios client call in js", "src/api.ts", "axios.get('/api/users', { params: { a: 1 } });\n"},
		{"object literal config in js", "src/api.ts", "service.get('/api/users', {headers: h});\n"},
		{"js path without leading slash", "src/api.ts", "cache.get('users', fallback);\n"},
		{"js route without handler", "src/api.ts", "app.get('/x');\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Empty(t, extractFromSource(t, tc.file, tc.src))
		})
	}
}

func TestExtractRoutes_WarnsAboutSkippedLargeFiles(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "big.go"), []byte("package x\n"), 0644))
	inv := &inventory.ScopeInventory{Files: []inventory.FileEntry{
		{RelPath: "big.go", Category: inventory.CategorySource, Size: 600 * 1024},
	}}
	routes, warnings := NewRouteExtractor().ExtractRoutesDetailed(dir, inv)
	assert.Empty(t, routes)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "skipped 1 source file")
}

func TestExtractRoutes_PythonDecoratorShape(t *testing.T) {
	tests := []struct {
		name     string
		src      string
		want     []string
		relative bool
	}{
		{"fastapi app", "@app.get(\"/items\")\ndef items():\n    pass\n", []string{"GET /items"}, false},
		{"fastapi custom router name", "@users_router.post(\"/users\")\nasync def create():\n    pass\n", []string{"POST /users"}, true},
		{"fastapi dotted receiver", "@api.v1.delete('/x/{id}')\ndef rm(id):\n    pass\n", []string{"DELETE /x/{id}"}, true},
		{"flask blueprint with another name", "@admin_bp.route(\"/panel\")\ndef panel():\n    pass\n", []string{"GET /panel"}, true},
		{"flask app route", "@app.route('/ping')\ndef ping():\n    pass\n", []string{"GET /ping"}, false},
		{"flask methods", "@site.route(\"/form\", methods=[\"POST\"])\ndef form():\n    pass\n", []string{"POST /form"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := extractFromSource(t, "app/views.py", tc.src)
			assert.ElementsMatch(t, tc.want, routeKeys(got))
			for _, r := range got {
				assert.Equal(t, tc.relative, r.PathRelative)
				require.NotNil(t, r.InferredHandler)
			}
		})
	}

	negatives := map[string]string{
		"plain function call":          "result = get(\"/x\")\n",
		"call without decorator form":  "client.get(\"/items\")\n",
		"decorator without leading /":  "@app.get(\"items\")\ndef f():\n    pass\n",
		"decorator on non-route name":  "@cache.memoize(\"/x\")\ndef f():\n    pass\n",
		"decorator path is a variable": "@router.get(PATH)\ndef f():\n    pass\n",
	}
	for name, src := range negatives {
		t.Run("negative "+name, func(t *testing.T) {
			assert.Empty(t, extractFromSource(t, "app/views.py", src))
		})
	}
	t.Run("negative decorator form outside python", func(t *testing.T) {
		assert.Empty(t, extractFromSource(t, "src/x.ts", "@app.get(\"/x\")\nclass A {}\n"))
	})
}
