package content

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"pdfnest-backend/config"
	"pdfnest-backend/internal/models"

	"github.com/gofiber/fiber/v2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// These tests need an isolated PostgreSQL (the model uses Postgres-specific
// behaviour for duplicate assignments). Set TOOLCONTENT_TEST_DATABASE_URL to a
// throwaway database; the dynamic_tool_items table is truncated per test.
func setupToolContentDB(t *testing.T) *fiber.App {
	t.Helper()
	dsn := os.Getenv("TOOLCONTENT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL via TOOLCONTENT_TEST_DATABASE_URL")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&models.DynamicToolItem{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := db.Exec("TRUNCATE TABLE dynamic_tool_items RESTART IDENTITY").Error; err != nil {
		t.Fatalf("truncate: %v", err)
	}
	prev := config.DB
	config.DB = db
	t.Cleanup(func() { config.DB = prev })

	ctrl := NewToolController()
	app := fiber.New()
	app.Put("/tools-config", ctrl.UpdateToolConfiguration)
	app.Put("/tools-config/bulk", ctrl.BulkUpdateToolConfiguration)
	app.Get("/tools", ctrl.GetPublicTools)
	return app
}

func putJSON(t *testing.T, app *fiber.App, path string, body any) (int, string) {
	t.Helper()
	var raw []byte
	if s, ok := body.(string); ok {
		raw = []byte(s)
	} else {
		raw, _ = json.Marshal(body)
	}
	req := httptest.NewRequest("PUT", path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, -1)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String()
}

func seedTool(t *testing.T, href, title string) models.DynamicToolItem {
	t.Helper()
	old := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Microsecond)
	item := models.DynamicToolItem{
		Href: href, Title: title, Description: "orig desc", Category: "organize",
		KeywordsJson: `["a"]`, SeoTitle: "orig seo", SeoDescription: "orig seo desc",
		Intent: "orig intent", RelatedJson: `["/x"]`,
		FaqJson: `[{"q":"1"}]`, FeaturesJson: `["f1"]`, IsNew: true, Accept: ".pdf",
		Multiple: true, IconName: "Scissors", SortOrder: 7, IsActive: true,
		CreatedAt: old, UpdatedAt: old,
	}
	if err := config.DB.Create(&item).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	return item
}

func normTimes(it models.DynamicToolItem) models.DynamicToolItem {
	it.CreatedAt, it.UpdatedAt = it.CreatedAt.UTC(), it.UpdatedAt.UTC()
	return it
}

func loadTool(t *testing.T, id uint) models.DynamicToolItem {
	t.Helper()
	var it models.DynamicToolItem
	if err := config.DB.First(&it, id).Error; err != nil {
		t.Fatalf("load: %v", err)
	}
	return it
}

func TestBulkUpdateExistingRowsSucceedsAndChangesValues(t *testing.T) {
	app := setupToolContentDB(t)
	a := seedTool(t, "/merge-pdf", "Merge PDF")
	b := seedTool(t, "/split-pdf", "Split PDF")

	status, body := putJSON(t, app, "/tools-config/bulk", []map[string]any{
		{"href": "/merge-pdf", "title": "Merge PDF", "description": "new A"},
		{"href": "/split-pdf", "title": "Split PDF", "description": "new B", "sortOrder": 3},
	})
	if status != 200 {
		t.Fatalf("status=%d body=%s", status, body)
	}
	ga, gb := loadTool(t, a.ID), loadTool(t, b.ID)
	if ga.Description != "new A" || gb.Description != "new B" || gb.SortOrder != 3 {
		t.Fatalf("values not updated: %+v %+v", ga, gb)
	}
	if !ga.UpdatedAt.After(a.UpdatedAt) || !gb.UpdatedAt.After(b.UpdatedAt) {
		t.Fatalf("updated_at did not advance")
	}
	if !ga.CreatedAt.Equal(a.CreatedAt) {
		t.Fatalf("created_at changed")
	}
}

func TestBulkUpdatePreservesAbsentFieldsSlugAndOrder(t *testing.T) {
	app := setupToolContentDB(t)
	a := seedTool(t, "/merge-pdf", "Merge PDF")

	status, body := putJSON(t, app, "/tools-config/bulk", []map[string]any{
		{"href": "/merge-pdf", "description": "only this"},
	})
	if status != 200 {
		t.Fatalf("status=%d body=%s", status, body)
	}
	got := loadTool(t, a.ID)
	want := a
	want.Description = "only this"
	want.UpdatedAt = got.UpdatedAt
	if normTimes(got) != normTimes(want) {
		t.Fatalf("absent fields changed:\n got=%+v\nwant=%+v", got, want)
	}
}

func TestBulkUpdateIdenticalSecondSaveKeepsContent(t *testing.T) {
	app := setupToolContentDB(t)
	a := seedTool(t, "/merge-pdf", "Merge PDF")
	payload := []map[string]any{{
		"href": "/merge-pdf", "title": "Merge PDF", "description": "same",
		"iconName": "Scissors", "faq": []any{map[string]any{"q": "1"}}, "isActive": true,
	}}
	for i := 0; i < 2; i++ {
		if status, body := putJSON(t, app, "/tools-config/bulk", payload); status != 200 {
			t.Fatalf("save %d status=%d body=%s", i, status, body)
		}
	}
	first := loadTool(t, a.ID)
	if status, body := putJSON(t, app, "/tools-config/bulk", payload); status != 200 {
		t.Fatalf("status=%d body=%s", status, body)
	}
	second := loadTool(t, a.ID)
	first.UpdatedAt, second.UpdatedAt = time.Time{}, time.Time{}
	if first != second {
		t.Fatalf("content changed on identical save:\n%+v\n%+v", first, second)
	}
}

func TestBulkUpdateInvalidJSONFieldsReturn400(t *testing.T) {
	app := setupToolContentDB(t)
	a := seedTool(t, "/merge-pdf", "Merge PDF")
	for _, field := range []string{"faqJson", "featuresJson"} {
		status, body := putJSON(t, app, "/tools-config/bulk", []map[string]any{
			{"href": "/merge-pdf", field: "{broken"},
		})
		if status != 400 {
			t.Fatalf("%s: status=%d body=%s", field, status, body)
		}
	}
	if got := loadTool(t, a.ID); got.FaqJson != a.FaqJson || got.FeaturesJson != a.FeaturesJson {
		t.Fatalf("row mutated by rejected save")
	}
}

func TestBulkUpdateMalformedBodyReturn400(t *testing.T) {
	app := setupToolContentDB(t)
	if status, _ := putJSON(t, app, "/tools-config/bulk", "{not json"); status != 400 {
		t.Fatalf("status=%d", status)
	}
}

func TestSingleUpdateExistingRowSucceeds(t *testing.T) {
	app := setupToolContentDB(t)
	a := seedTool(t, "/merge-pdf", "Merge PDF")
	status, body := putJSON(t, app, "/tools-config", map[string]any{"href": "/merge-pdf", "description": "single"})
	if status != 200 {
		t.Fatalf("status=%d body=%s", status, body)
	}
	got := loadTool(t, a.ID)
	if got.Description != "single" || !got.UpdatedAt.After(a.UpdatedAt) || got.IconName != "Scissors" {
		t.Fatalf("unexpected row: %+v", got)
	}
}

func TestPublicToolsReflectsBulkSave(t *testing.T) {
	app := setupToolContentDB(t)
	seedTool(t, "/merge-pdf", "Merge PDF")
	if status, body := putJSON(t, app, "/tools-config/bulk", []map[string]any{{"href": "/merge-pdf", "description": "fresh"}}); status != 200 {
		t.Fatalf("status=%d body=%s", status, body)
	}
	req := httptest.NewRequest("GET", "/tools", nil)
	resp, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	var tools []models.DynamicToolItem
	_ = json.NewDecoder(resp.Body).Decode(&tools)
	if len(tools) != 1 || tools[0].Description != "fresh" {
		t.Fatalf("public read stale: %+v", tools)
	}
}

func TestBulkUpdateToleratesUnknownKeysAndNulls(t *testing.T) {
	app := setupToolContentDB(t)
	a := seedTool(t, "/merge-pdf", "Merge PDF")
	status, body := putJSON(t, app, "/tools-config/bulk", []map[string]any{
		{"href": "/merge-pdf", "description": "kept", "someFutureField": "x", "seoTitle": nil, "title": nil},
	})
	if status != 200 {
		t.Fatalf("status=%d body=%s", status, body)
	}
	got := loadTool(t, a.ID)
	if got.Description != "kept" || got.Title != "Merge PDF" || got.SeoTitle != "orig seo" {
		t.Fatalf("unexpected row: %+v", got)
	}
}

func TestSiteContentPutsOnExistingRowsReturn200AndAdvanceUpdatedAt(t *testing.T) {
	setupToolContentDB(t)
	db := config.DB
	if err := db.AutoMigrate(&models.HomePageContent{}, &models.SubscribePageContent{}, &models.AboutPageContent{}); err != nil {
		t.Fatal(err)
	}
	db.Exec("TRUNCATE TABLE home_page_contents, subscribe_page_contents, about_page_contents")
	old := time.Now().Add(-48 * time.Hour)
	if err := db.Create(&models.HomePageContent{ID: 1, UpdatedAt: old}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.SubscribePageContent{ID: 1, UpdatedAt: old}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.AboutPageContent{ID: 1, CreatedAt: old, UpdatedAt: old}).Error; err != nil {
		t.Fatal(err)
	}

	ctrl := NewController()
	app := fiber.New()
	app.Put("/home", ctrl.UpdateHomePageContent)
	app.Put("/subscribe", ctrl.UpdateSubscribePageContent)
	app.Put("/about", ctrl.UpdateAboutPageContent)

	cases := map[string]map[string]any{
		"/home":      {"heroTitleGuest": "H", "updatedAt": "x", "bogus": 1},
		"/subscribe": {"heroTitle": "S", "updated_at": "x", "bogus": 1},
		"/about":     {"heroTitle": "A", "updatedAt": "x", "bogus": 1},
	}
	for path, body := range cases {
		if status, resp := putJSON(t, app, path, body); status != 200 {
			t.Fatalf("%s status=%d body=%s", path, status, resp)
		}
	}
	var h models.HomePageContent
	var s models.SubscribePageContent
	var a models.AboutPageContent
	db.First(&h, 1)
	db.First(&s, 1)
	db.First(&a, 1)
	if h.HeroTitleGuest != "H" || s.HeroTitle != "S" || a.HeroTitle != "A" {
		t.Fatalf("values not written: %q %q %q", h.HeroTitleGuest, s.HeroTitle, a.HeroTitle)
	}
	for name, ts := range map[string]time.Time{"home": h.UpdatedAt, "subscribe": s.UpdatedAt, "about": a.UpdatedAt} {
		if !ts.After(old.Add(time.Hour)) {
			t.Fatalf("%s updated_at did not advance: %v", name, ts)
		}
	}
}
