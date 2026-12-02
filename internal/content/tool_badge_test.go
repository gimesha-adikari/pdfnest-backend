package content

import (
	"strings"
	"testing"

	"pdfnest-backend/config"
	"pdfnest-backend/internal/models"
)

func TestValidateToolMapBadge(t *testing.T) {
	ok := map[string]interface{}{"href": "/a", "badge": strings.Repeat("é", 24)}
	if err := validateToolMap(ok, false); err != nil {
		t.Fatalf("24 characters must be accepted: %v", err)
	}
	long := map[string]interface{}{"href": "/a", "badge": strings.Repeat("x", 25)}
	if err := validateToolMap(long, false); err == nil || !strings.Contains(err.Error(), "badge") {
		t.Fatalf("25 characters must be rejected, got %v", err)
	}
	if err := validateToolMap(map[string]interface{}{"href": "/a", "badge": float64(3)}, false); err == nil {
		t.Fatal("non-string badge must be rejected")
	}
	if err := validateToolMap(map[string]interface{}{"href": "/a", "badge": ""}, false); err != nil {
		t.Fatalf("empty badge clears it and must be accepted: %v", err)
	}
}

func TestNormalizeMapKeysTrimsBadge(t *testing.T) {
	if got := normalizeMapKeys(map[string]interface{}{"Badge": "  OCR  "})["badge"]; got != "OCR" {
		t.Fatalf("got %q", got)
	}
}

func TestValidateToolMapRejectsEmptyRequiredFieldsOnUpdate(t *testing.T) {
	for field, bad := range map[string]interface{}{"title": "  ", "category": "", "href": " "} {
		m := map[string]interface{}{"href": "/a", field: bad}
		if err := validateToolMap(m, false); err == nil {
			t.Fatalf("empty %s must be rejected on update", field)
		}
	}
	// null means absent and is dropped later, not rejected
	if err := validateToolMap(map[string]interface{}{"href": "/a", "title": nil}, false); err != nil {
		t.Fatalf("null title is treated as absent: %v", err)
	}
	// other fields may still be cleared explicitly
	if err := validateToolMap(map[string]interface{}{"href": "/a", "description": "", "iconName": ""}, false); err != nil {
		t.Fatalf("explicit empty for other fields must stay allowed: %v", err)
	}
}

func TestToolUpdateSetAllowsBadge(t *testing.T) {
	got := toolUpdateSet(map[string]interface{}{"badge": "OCR", "href": "/a", "id": 1, "createdAt": "x", "bogus": 1})
	if len(got) != 1 || got["badge"] != "OCR" {
		t.Fatalf("got %v", got)
	}
}

func TestBulkSaveWithBadgeAndEmptyFieldRejection(t *testing.T) {
	app := setupToolContentDB(t)
	a := seedTool(t, "/merge-pdf", "Merge PDF")

	if status, body := putJSON(t, app, "/tools-config/bulk", []map[string]any{{"href": "/merge-pdf", "badge": "  Scanned PDFs "}}); status != 200 {
		t.Fatalf("status=%d body=%s", status, body)
	}
	got := loadTool(t, a.ID)
	if got.Badge == nil || *got.Badge != "Scanned PDFs" {
		t.Fatalf("badge not stored trimmed: %v", got.Badge)
	}

	for _, bad := range []map[string]any{
		{"href": "/merge-pdf", "badge": strings.Repeat("x", 25)},
		{"href": "/merge-pdf", "title": ""},
		{"href": "/merge-pdf", "category": " "},
	} {
		if status, body := putJSON(t, app, "/tools-config/bulk", []map[string]any{bad}); status != 400 {
			t.Fatalf("%v: status=%d body=%s", bad, status, body)
		}
	}
	after := loadTool(t, a.ID)
	if after.Title != "Merge PDF" || after.Category != "organize" || *after.Badge != "Scanned PDFs" {
		t.Fatalf("rejected payload mutated row: %+v", after)
	}

	// explicit empty clears; public read exposes badge
	if status, _ := putJSON(t, app, "/tools-config/bulk", []map[string]any{{"href": "/merge-pdf", "badge": "", "description": ""}}); status != 200 {
		t.Fatalf("clearing failed")
	}
	cleared := loadTool(t, a.ID)
	if cleared.Description != "" || cleared.Badge == nil || *cleared.Badge != "" {
		t.Fatalf("explicit empty not written: %+v", cleared)
	}
}

func TestCreatePathsStoreBadgeAndEmptyIconDefault(t *testing.T) {
	app := setupToolContentDB(t)
	if status, body := putJSON(t, app, "/tools-config/bulk", []map[string]any{{"href": "/new-one", "title": "New One", "badge": "OCR"}}); status != 200 {
		t.Fatalf("status=%d body=%s", status, body)
	}
	if status, body := putJSON(t, app, "/tools-config", map[string]any{"href": "/new-two", "title": "New Two", "badge": "x"}); status != 200 {
		t.Fatalf("status=%d body=%s", status, body)
	}
	var items []models.DynamicToolItem
	config.DB.Order("id").Find(&items)
	if len(items) != 2 || items[0].IconName != "" || items[1].IconName != "" {
		t.Fatalf("icon default should be empty: %+v", items)
	}
	if items[0].Badge == nil || *items[0].Badge != "OCR" || items[1].Badge == nil || *items[1].Badge != "x" {
		t.Fatalf("badge not stored on create")
	}
}
