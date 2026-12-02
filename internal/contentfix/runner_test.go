package contentfix

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"pdfnest-backend/internal/models"
)

func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("TOOLCONTENT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL via TOOLCONTENT_TEST_DATABASE_URL")
	}
	db, err := gorm.Open(postgres.New(postgres.Config{DSN: dsn, PreferSimpleProtocol: true}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{ToolsTable, AboutTable, HomeTable, SubscribeTable} {
		db.Exec("DROP TABLE IF EXISTS " + tbl)
	}
	if err := db.AutoMigrate(&models.DynamicToolItem{}, &models.AboutPageContent{}, &models.HomePageContent{}, &models.SubscribePageContent{}); err != nil {
		t.Fatal(err)
	}
	// Legacy shape: production has no badge column until the first apply.
	if err := db.Exec("ALTER TABLE dynamic_tool_items DROP COLUMN badge").Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func insertTool(t *testing.T, db *gorm.DB, href, title, desc, icon string, extra map[string]any) {
	t.Helper()
	row := map[string]any{"href": href, "title": title, "description": desc, "category": "organize", "icon_name": icon,
		"sort_order": 5, "is_active": true, "faq_json": "[]", "features_json": "[]", "keywords_json": "[]", "related_json": "[]",
		"created_at": time.Now().Add(-24 * time.Hour), "updated_at": time.Now().Add(-24 * time.Hour)}
	for k, v := range extra {
		row[k] = v
	}
	if err := db.Table(ToolsTable).Create(row).Error; err != nil {
		t.Fatal(err)
	}
}

func cell(t *testing.T, db *gorm.DB, table, where, col string) string {
	t.Helper()
	var v *string
	if err := db.Raw("SELECT " + col + "::text FROM " + table + " WHERE " + where).Scan(&v).Error; err != nil {
		t.Fatal(err)
	}
	if v == nil {
		return "<NULL>"
	}
	return *v
}

func TestRunEndToEnd(t *testing.T) {
	db := testDB(t)
	insertTool(t, db, "/rotate-pdf", "Rotate PDF", "Rotate PDF pages easily and permanently change document orientations layout grids.", "FileText", nil)
	insertTool(t, db, "/delete-pages", "Delete Pages", "Hand edited by an admin.", "Trash2", nil)
	insertTool(t, db, "/pdf-to-powerpoint", "PDF to PowerPoint", "Make slides, entirely editable.", "", nil)
	insertTool(t, db, "/highlight-pdf-v2", "Highlight PDF V2", "Select native or scanned text visually and apply durable Highlight markup.", "Highlighter", nil)
	insertTool(t, db, "/ocr-text-v2", "OCR Text V2", "Extract copyable text from native or scanned PDFs with the durable OCR Text V2 workflow.", "ScanText", nil)
	insertTool(t, db, "/compress-pdf", "Compress PDF", "Reduce.", "", map[string]any{"faq_json": `[{"question":"Q","answer":"Yes, you can upload and significantly reduce the size of large PDF documents securely right in your browser."}]`})
	insertTool(t, db, "/unlock-pdf", "Unlock PDF", "x", "Lock", map[string]any{"faq_json": `{broken`})
	// Title conflict: another tool already uses the new V2 title.
	insertTool(t, db, "/underline-pdf-v2", "Underline PDF V2", "Select native or scanned text visually and apply durable Underline markup.", "Underline", nil)
	insertTool(t, db, "/other", "Underline text in PDF", "x", "", nil)
	if err := db.Create(&models.AboutPageContent{ID: 1, HeroTitle: "Built for Performance, Security, and Local-First Reliability",
		StatsJson:           `[{"value":"39+","label":"PDF Tools"},{"value":"100%","label":"Privacy First"}]`,
		SecurityDescription: oldAboutSecurityDesc,
		HighlightsJson:      `[{"title":"Privacy First","description":"Zero document telemetry. Files are never stored permanently."}]`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.HomePageContent{ID: 1, Feature3Description: oldHomeFeature3Description}).Error; err != nil {
		t.Fatal(err)
	}

	// 1. Report only: nothing changes and no badge column is created.
	res, err := Run(db, DefaultSpec(), false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Totals[ActionUpdated] == 0 {
		t.Fatal("report should list pending updates")
	}
	if db.Migrator().HasColumn(ToolsTable, "badge") {
		t.Fatal("report-only run must not alter the schema")
	}
	if got := cell(t, db, ToolsTable, "href='/rotate-pdf'", "description"); got[:6] != "Rotate" || got == "Rotate PDF pages and save the new page orientation." {
		t.Fatalf("report-only run wrote: %q", got)
	}

	// 2. Apply.
	before := cell(t, db, ToolsTable, "href='/rotate-pdf'", "updated_at")
	res, err = Run(db, DefaultSpec(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(ToolsTable, "badge") {
		t.Fatal("apply must add the badge column")
	}
	checks := map[[3]string]string{
		{ToolsTable, "href='/rotate-pdf'", "description"}:        "Rotate PDF pages and save the new page orientation.",
		{ToolsTable, "href='/rotate-pdf'", "icon_name"}:          "RotateCw",
		{ToolsTable, "href='/delete-pages'", "description"}:      "Hand edited by an admin.", // preserved
		{ToolsTable, "href='/delete-pages'", "icon_name"}:        "Trash2",                   // not generic: preserved
		{ToolsTable, "href='/pdf-to-powerpoint'", "description"}: "Make slides, image-based.",
		{ToolsTable, "href='/pdf-to-powerpoint'", "icon_name"}:   "Presentation",
		{ToolsTable, "href='/highlight-pdf-v2'", "title"}:        "Highlight text in PDF",
		{ToolsTable, "href='/highlight-pdf-v2'", "badge"}:        "Scanned PDFs",
		{ToolsTable, "href='/ocr-text-v2'", "badge"}:             "OCR",
		{ToolsTable, "href='/ocr-text-v2'", "title"}:             "Extract text from scanned PDFs",
		{ToolsTable, "href='/underline-pdf-v2'", "title"}:        "Underline PDF V2", // conflict: skipped
		{ToolsTable, "href='/unlock-pdf'", "faq_json"}:           `{broken`,
		{ToolsTable, "href='/rotate-pdf'", "sort_order"}:         "5",
		{AboutTable, "id=1", "hero_title"}:                       "Built for Performance, Security, and Reliability",
		{AboutTable, "id=1", "security_description"}:             NewAboutSecurityDesc,
		{HomeTable, "id=1", "feature3_description"}:              NewHomeFeature3Description,
	}
	for k, want := range checks {
		if got := cell(t, db, k[0], k[1], k[2]); got != want {
			t.Errorf("%s %s %s = %q, want %q", k[0], k[1], k[2], got, want)
		}
	}
	faq := cell(t, db, ToolsTable, "href='/compress-pdf'", "faq_json")
	var parsed []map[string]string
	if err := json.Unmarshal([]byte(faq), &parsed); err != nil || parsed[0]["answer"] == "" || len(parsed[0]["answer"]) < 100 {
		t.Fatalf("faq not valid/updated: %s (%v)", faq, err)
	}
	if got := cell(t, db, ToolsTable, "href='/rotate-pdf'", "updated_at"); got == before {
		t.Error("updated_at did not change on an updated row")
	}
	for _, c := range []string{`"value":"7"`, "Tool Categories"} {
		if s := cell(t, db, AboutTable, "id=1", "stats_json"); !contains(s, c) || contains(s, "Privacy First") {
			t.Errorf("stats_json: %s", s)
		}
	}
	if s := cell(t, db, AboutTable, "id=1", "highlights_json"); !contains(s, "Cloud file retention varies by tool") {
		t.Errorf("highlights_json: %s", s)
	}
	skippedTitle := false
	for _, l := range res.Lines {
		if l.Key == "/underline-pdf-v2" && l.Field == "title" && l.Action == ActionSkipped {
			skippedTitle = true
		}
	}
	if !skippedTitle {
		t.Error("title conflict must be reported as skipped")
	}

	// 3. Second apply: zero updates, and nothing differs afterwards.
	again, err := Run(db, DefaultSpec(), true)
	if err != nil {
		t.Fatal(err)
	}
	if again.Totals[ActionUpdated] != 0 {
		for _, l := range again.Lines {
			if l.Action == ActionUpdated {
				t.Logf("unexpected update: %+v", l)
			}
		}
		t.Fatalf("second run updated %d fields", again.Totals[ActionUpdated])
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool { return stringsContains(s, sub) })()
}

func stringsContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
