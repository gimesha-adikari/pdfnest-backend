// Package contentfix applies a reviewed set of public-copy corrections with
// compare-and-set semantics: a field changes only if it still holds a known old
// text, or contains one of a few guarded risky phrases. Admin hand-edits are
// therefore preserved. It never touches slugs, routes, ordering, pricing,
// billing, capability/policy fields or user data.
package contentfix

import (
	"bytes"
	"encoding/json"
	"strings"
)

const (
	ToolsTable     = "dynamic_tool_items"
	AboutTable     = "about_page_contents"
	HomeTable      = "home_page_contents"
	SubscribeTable = "subscribe_page_contents"
)

// Report actions.
const (
	ActionUpdated        = "updated"
	ActionSkipped        = "skipped"
	ActionAlreadyCorrect = "already-correct"
)

// TextRule replaces a known old text with New. Key is the tool slug (href) for
// the tools table and empty for the singleton site-content tables. For JSON
// columns the rule matches individual string values inside the JSON document.
type TextRule struct {
	Table, Key, Column string
	Old                []string
	New                string
}

// PhraseRule replaces a phrase inside one specific row/column (used where the
// plan quotes only part of the old text).
type PhraseRule struct {
	Table, Key, Column string
	Old, New           string
}

// IconRule sets iconName only when it is empty or the generic "FileText".
type IconRule struct{ Key, Icon string }

// BadgeRule sets badge only when it is currently empty.
type BadgeRule struct{ Key, Badge string }

// ElementRule replaces a whole JSON array element (compared structurally).
type ElementRule struct {
	Table, Column string
	Old, New      string // JSON objects
}

// Phrase is a guarded global replacement for risky wording whose containing
// field is not known in advance.
type Phrase struct{ Old, New string }

// Line is one report row.
type Line struct {
	Table, Key, Field, Old, New, Action, Note string
}

// NormalizeWS trims and collapses runs of whitespace.
func NormalizeWS(s string) string { return strings.Join(strings.Fields(s), " ") }

// IsJSONColumn reports whether a column holds a JSON document stored as text.
func IsJSONColumn(col string) bool { return strings.HasSuffix(col, "json") }

// Spec bundles every rule set the engine applies.
type Spec struct {
	Text     []TextRule
	Phrases  []PhraseRule
	Elements []ElementRule
	Global   []Phrase
}

// FixText applies the spec to one cell and returns the new value (equal to cur
// when nothing changes) and the report lines. Never returns invalid JSON for a
// JSON column: if the document cannot be parsed the cell is left untouched.
func (sp Spec) FixText(table, key, col, cur string) (string, []Line) {
	isJSON := IsJSONColumn(col)
	var lines []Line
	add := func(old, nw, action, note string) {
		lines = append(lines, Line{Table: table, Key: key, Field: col, Old: old, New: nw, Action: action, Note: note})
	}

	var doc any
	if isJSON {
		d := json.NewDecoder(strings.NewReader(cur))
		d.UseNumber()
		if err := d.Decode(&doc); err != nil || d.More() {
			if hasRule(sp, table, key, col) {
				add(cur, "", ActionSkipped, "existing value is not valid JSON, skipped")
			}
			return cur, lines
		}
	}
	work := cur
	changed := false

	// 1. Compare-and-set text rules.
	for _, r := range sp.Text {
		if r.Table != table || r.Column != col || (r.Key != "" && r.Key != key) {
			continue
		}
		switch {
		case !isJSON:
			n := NormalizeWS(work)
			switch {
			case n == NormalizeWS(r.New):
				add(r.New, r.New, ActionAlreadyCorrect, "")
			case containsNorm(r.Old, n):
				add(work, r.New, ActionUpdated, "")
				work, changed = r.New, true
			default:
				add(work, r.New, ActionSkipped, "differs from known old text, skipped")
			}
		default:
			cnt, done := 0, 0
			doc = mapStrings(doc, func(s string) (string, bool) {
				n := NormalizeWS(s)
				if n == NormalizeWS(r.New) {
					done++
					return s, false
				}
				if containsNorm(r.Old, n) {
					cnt++
					return r.New, true
				}
				return s, false
			})
			switch {
			case cnt > 0:
				add(r.Old[0], r.New, ActionUpdated, "")
				changed = true
			case done > 0:
				add(r.New, r.New, ActionAlreadyCorrect, "")
			default:
				add(r.Old[0], r.New, ActionSkipped, "differs from known old text, skipped")
			}
		}
	}

	// 2. Whole-element JSON rules.
	if isJSON {
		for _, r := range sp.Elements {
			if r.Table != table || r.Column != col {
				continue
			}
			arr, ok := doc.([]any)
			if !ok {
				continue
			}
			oldC, newC := canon(r.Old), canon(r.New)
			hitOld, hitNew := false, false
			for i, el := range arr {
				switch canonAny(el) {
				case oldC:
					var repl any
					_ = json.Unmarshal([]byte(r.New), &repl)
					arr[i], hitOld = repl, true
				case newC:
					hitNew = true
				}
			}
			switch {
			case hitOld:
				add(r.Old, r.New, ActionUpdated, "")
				changed = true
			case hitNew:
				add(r.New, r.New, ActionAlreadyCorrect, "")
			default:
				add(r.Old, r.New, ActionSkipped, "differs from known old text, skipped")
			}
		}
	}

	// 3. Row-scoped and global guarded phrases.
	apply := func(old, nw string, scoped bool) {
		if isJSON {
			hit := 0
			doc = mapStrings(doc, func(s string) (string, bool) {
				if strings.Contains(s, old) {
					hit++
					return strings.ReplaceAll(s, old, nw), true
				}
				return s, false
			})
			if hit > 0 {
				add(old, nw, ActionUpdated, "phrase replacement")
				changed = true
			}
			return
		}
		if strings.Contains(work, old) {
			work = strings.ReplaceAll(work, old, nw)
			add(old, nw, ActionUpdated, "phrase replacement")
			changed = true
		}
	}
	for _, p := range sp.Phrases {
		if p.Table == table && p.Column == col && p.Key == key {
			apply(p.Old, p.New, true)
		}
	}
	for _, p := range sp.Global {
		apply(p.Old, p.New, false)
	}

	if !changed {
		return cur, lines
	}
	if isJSON {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(doc); err != nil {
			return cur, append(lines, Line{Table: table, Key: key, Field: col, Action: ActionSkipped, Note: "re-encoding failed, skipped"})
		}
		out := strings.TrimRight(buf.String(), "\n")
		if !json.Valid([]byte(out)) {
			return cur, append(lines, Line{Table: table, Key: key, Field: col, Action: ActionSkipped, Note: "result is not valid JSON, skipped"})
		}
		return out, lines
	}
	return work, lines
}

func hasRule(sp Spec, table, key, col string) bool {
	for _, r := range sp.Text {
		if r.Table == table && r.Column == col && (r.Key == "" || r.Key == key) {
			return true
		}
	}
	for _, r := range sp.Elements {
		if r.Table == table && r.Column == col {
			return true
		}
	}
	return false
}

func containsNorm(olds []string, n string) bool {
	for _, o := range olds {
		if NormalizeWS(o) == n {
			return true
		}
	}
	return false
}

// mapStrings walks a decoded JSON value and rewrites string leaves.
func mapStrings(v any, f func(string) (string, bool)) any {
	switch t := v.(type) {
	case string:
		s, _ := f(t)
		return s
	case []any:
		for i := range t {
			t[i] = mapStrings(t[i], f)
		}
		return t
	case map[string]any:
		for k := range t {
			t[k] = mapStrings(t[k], f)
		}
		return t
	}
	return v
}

func canon(s string) string {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return s
	}
	return canonAny(v)
}

func canonAny(v any) string {
	b, _ := json.Marshal(v) // map keys are sorted, so this is canonical
	return string(b)
}

// FixIcon returns the new icon and a report line.
func FixIcon(cur string, r IconRule) (string, Line) {
	l := Line{Table: ToolsTable, Key: r.Key, Field: "icon_name", Old: cur, New: r.Icon}
	switch {
	case cur == r.Icon:
		l.Action = ActionAlreadyCorrect
		return cur, l
	case strings.TrimSpace(cur) == "" || cur == "FileText":
		l.Action = ActionUpdated
		return r.Icon, l
	}
	l.Action, l.Note = ActionSkipped, "differs from known old text, skipped"
	return cur, l
}

// FixBadge returns the new badge and a report line.
func FixBadge(cur string, r BadgeRule) (string, Line) {
	l := Line{Table: ToolsTable, Key: r.Key, Field: "badge", Old: cur, New: r.Badge}
	switch {
	case cur == r.Badge:
		l.Action = ActionAlreadyCorrect
		return cur, l
	case strings.TrimSpace(cur) == "":
		l.Action = ActionUpdated
		return r.Badge, l
	}
	l.Action, l.Note = ActionSkipped, "differs from known old text, skipped"
	return cur, l
}
