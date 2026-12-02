package contentfix

import (
	"encoding/json"
	"strings"
	"testing"
)

func spec() Spec {
	return Spec{
		Text: []TextRule{
			{Table: ToolsTable, Key: "/a", Column: "description", Old: []string{"old   text"}, New: "new text"},
			{Table: ToolsTable, Key: "/a", Column: "faq_json", Old: []string{"old answer"}, New: "new answer"},
		},
		Phrases:  []PhraseRule{{ToolsTable, "/a", "seo_description", " completely manage", " manage"}},
		Elements: []ElementRule{{Table: AboutTable, Column: "stats_json", Old: `{"value":"100%","label":"Privacy First"}`, New: `{"value":"7","label":"Tool Categories"}`}},
		Global:   []Phrase{{"entirely editable", "image-based"}},
	}
}

func TestCompareAndSetUpdatesAfterWhitespaceNormalization(t *testing.T) {
	got, lines := spec().FixText(ToolsTable, "/a", "description", "  old text \n")
	if got != "new text" || len(lines) != 1 || lines[0].Action != ActionUpdated {
		t.Fatalf("got %q %+v", got, lines)
	}
}

func TestCompareAndSetSkipsHandEditedValue(t *testing.T) {
	got, lines := spec().FixText(ToolsTable, "/a", "description", "admin wrote this")
	if got != "admin wrote this" || lines[0].Action != ActionSkipped || !strings.Contains(lines[0].Note, "differs from known old text, skipped") {
		t.Fatalf("got %q %+v", got, lines)
	}
}

func TestIdempotent(t *testing.T) {
	first, _ := spec().FixText(ToolsTable, "/a", "description", "old text")
	second, lines := spec().FixText(ToolsTable, "/a", "description", first)
	if second != first || lines[0].Action != ActionAlreadyCorrect {
		t.Fatalf("second run changed value or action: %q %+v", second, lines)
	}
}

func TestJSONStringReplacementKeepsValidJSON(t *testing.T) {
	in := `[{"question":"Q?","answer":"old answer"},{"question":"R <&>","answer":"keep"}]`
	got, lines := spec().FixText(ToolsTable, "/a", "faq_json", in)
	if !json.Valid([]byte(got)) || !strings.Contains(got, `"new answer"`) || !strings.Contains(got, `"keep"`) || !strings.Contains(got, "R <&>") {
		t.Fatalf("got %s", got)
	}
	if lines[0].Action != ActionUpdated {
		t.Fatalf("%+v", lines)
	}
	again, l2 := spec().FixText(ToolsTable, "/a", "faq_json", got)
	if again != got || l2[0].Action != ActionAlreadyCorrect {
		t.Fatalf("not idempotent: %s %+v", again, l2)
	}
}

func TestInvalidJSONLeftUntouched(t *testing.T) {
	got, lines := spec().FixText(ToolsTable, "/a", "faq_json", "{broken")
	if got != "{broken" || lines[0].Action != ActionSkipped {
		t.Fatalf("got %q %+v", got, lines)
	}
}

func TestJSONSkipWhenDiffers(t *testing.T) {
	in := `[{"answer":"edited by admin"}]`
	got, lines := spec().FixText(ToolsTable, "/a", "faq_json", in)
	if got != in || lines[0].Action != ActionSkipped {
		t.Fatalf("got %s %+v", got, lines)
	}
}

func TestScopedPhraseOnlyInItsRowAndColumn(t *testing.T) {
	v := "process, and completely manage docs"
	if got, _ := spec().FixText(ToolsTable, "/a", "seo_description", v); got != "process, and manage docs" {
		t.Fatalf("got %q", got)
	}
	if got, _ := spec().FixText(ToolsTable, "/other", "seo_description", v); got != v {
		t.Fatalf("scoped phrase leaked to another row: %q", got)
	}
}

func TestGlobalPhraseTouchesOnlyFieldsContainingIt(t *testing.T) {
	got, lines := spec().FixText(ToolsTable, "/x", "description", "Create slides, entirely editable.")
	if got != "Create slides, image-based." || len(lines) != 1 {
		t.Fatalf("got %q %+v", got, lines)
	}
	same, lines := spec().FixText(ToolsTable, "/x", "description", "Nothing risky here.")
	if same != "Nothing risky here." || len(lines) != 0 {
		t.Fatalf("got %q %+v", same, lines)
	}
}

func TestGlobalPhraseInsideJSONRevalidates(t *testing.T) {
	got, _ := spec().FixText(ToolsTable, "/x", "features_json", `["entirely editable \"slides\""]`)
	if !json.Valid([]byte(got)) || !strings.Contains(got, "image-based") {
		t.Fatalf("got %s", got)
	}
}

func TestElementRule(t *testing.T) {
	in := `[{"value":"39+","label":"PDF Tools"},{"label":"Privacy First","value":"100%"}]`
	got, lines := spec().FixText(AboutTable, "", "stats_json", in)
	if !strings.Contains(got, `"Tool Categories"`) || strings.Contains(got, "Privacy First") || lines[0].Action != ActionUpdated {
		t.Fatalf("got %s %+v", got, lines)
	}
	again, l2 := spec().FixText(AboutTable, "", "stats_json", got)
	if again != got || l2[0].Action != ActionAlreadyCorrect {
		t.Fatalf("not idempotent %s %+v", again, l2)
	}
}

func TestIconOnlyWhenEmptyOrFileText(t *testing.T) {
	r := IconRule{"/merge-pdf", "Merge"}
	for _, cur := range []string{"", "  ", "FileText"} {
		if got, l := FixIcon(cur, r); got != "Merge" || l.Action != ActionUpdated {
			t.Fatalf("%q -> %q %+v", cur, got, l)
		}
	}
	if got, l := FixIcon("Scissors", r); got != "Scissors" || l.Action != ActionSkipped {
		t.Fatalf("%q %+v", got, l)
	}
	if _, l := FixIcon("Merge", r); l.Action != ActionAlreadyCorrect {
		t.Fatalf("%+v", l)
	}
}

func TestBadgeOnlyWhenEmpty(t *testing.T) {
	r := BadgeRule{"/ocr-text-v2", "OCR"}
	if got, l := FixBadge("", r); got != "OCR" || l.Action != ActionUpdated {
		t.Fatalf("%q %+v", got, l)
	}
	if got, l := FixBadge("Beta", r); got != "Beta" || l.Action != ActionSkipped {
		t.Fatalf("%q %+v", got, l)
	}
	if _, l := FixBadge("OCR", r); l.Action != ActionAlreadyCorrect {
		t.Fatalf("%+v", l)
	}
}

func TestDefaultSpecIsWellFormed(t *testing.T) {
	sp := DefaultSpec()
	for _, r := range sp.Text {
		if r.New == "" || len(r.Old) == 0 || NormalizeWS(r.Old[0]) == NormalizeWS(r.New) {
			t.Fatalf("bad rule %+v", r)
		}
		if !IsJSONColumn(r.Column) && len(r.New) > 0 && strings.Contains(r.New, "entirely editable") {
			t.Fatalf("new text still carries a risky phrase: %+v", r)
		}
	}
	for _, r := range IconRules() {
		if r.Icon == "" || r.Icon == "FileText" {
			t.Fatalf("bad icon rule %+v", r)
		}
	}
	for _, b := range BadgeRules() {
		if len([]rune(b.Badge)) > 24 {
			t.Fatalf("badge too long: %+v", b)
		}
	}
	if len(generatedDescriptionRules) != 25 || len(generatedV2Rules) != 13 || len(IconRules()) != 37 {
		t.Fatalf("unexpected rule counts %d %d %d", len(generatedDescriptionRules), len(generatedV2Rules), len(IconRules()))
	}
}
