package contentfix

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
)

// Columns scanned for guarded phrases. Pricing, ids, timestamps and capability
// columns are deliberately absent.
var phraseColumns = map[string][]string{
	ToolsTable: {"description", "seo_title", "seo_description", "intent", "faq_json", "features_json"},
	AboutTable: {"hero_tag", "hero_title", "hero_description", "stats_json", "section_title", "section_subtitle",
		"highlights_json", "studio_title", "studio_description", "studio_features_json", "canvas_title",
		"canvas_description", "canvas_features_json", "security_title", "security_description", "roadmap_title",
		"roadmap_description", "roadmap_json", "mission_title", "mission_description"},
	HomeTable: {"hero_badge_guest", "hero_badge_free", "hero_badge_plus", "hero_badge_pro", "hero_welcome_back",
		"hero_title_guest", "hero_title_plus", "hero_title_pro", "hero_subtitle_guest", "hero_subtitle_guest_bold",
		"auth_banner_pro_access", "auth_banner_free_usage", "auth_banner_free_action", "feature1_title",
		"feature1_description", "feature2_title", "feature2_description", "feature3_title", "feature3_description",
		"search_placeholder", "search_scope_suffix", "search_empty_title", "search_empty_description",
		"popular_tool_title", "popular_tool_description", "popular_tool_action", "category_organize_title",
		"category_organize_desc", "category_editing_title", "category_editing_desc", "category_convert_title",
		"category_convert_desc", "category_create_title", "category_create_desc", "category_security_title",
		"category_security_desc", "category_optimize_title", "category_optimize_desc", "category_studio_title",
		"category_studio_desc"},
	SubscribeTable: {"hero_badge", "hero_title", "hero_title_gradient", "hero_subtitle", "premium_section_title",
		"studio_title", "studio_description", "studio_bullet_points", "canvas_title", "canvas_description",
		"canvas_bullet_points", "speed_title", "speed_description", "speed_bullet_points", "free_title",
		"free_subtitle", "free_bullet_points", "plus_title", "plus_subtitle", "plus_bullet_points", "pro_title",
		"pro_subtitle", "pro_bullet_points", "trial_text", "security_title", "security_subtitle", "security_tags",
		"cta_guest_title", "cta_free_title", "cta_free_subtitle", "cta_plus_title", "cta_plus_subtitle",
		"cta_pro_title", "cta_pro_subtitle", "faqs_json"},
}

// Result is the outcome of a run.
type Result struct {
	Lines  []Line
	Totals map[string]int
	Notes  []string
}

func (r *Result) add(l ...Line) {
	for _, x := range l {
		r.Lines = append(r.Lines, x)
		r.Totals[x.Action]++
	}
}

// Run computes (and when apply is true, writes) the corrections inside a single
// transaction. Without apply nothing is written and no DDL is issued.
func Run(db *gorm.DB, spec Spec, apply bool) (*Result, error) {
	res := &Result{Totals: map[string]int{}}
	tx := db.Begin()
	if tx.Error != nil {
		return nil, tx.Error
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()

	hasBadge := tx.Migrator().HasColumn(ToolsTable, "badge")
	if !hasBadge {
		if apply {
			if err := tx.Exec(`ALTER TABLE dynamic_tool_items ADD COLUMN IF NOT EXISTS badge text`).Error; err != nil {
				return nil, fmt.Errorf("add badge column: %w", err)
			}
			res.Notes = append(res.Notes, "schema: added nullable column dynamic_tool_items.badge")
			hasBadge = true
		} else {
			res.Notes = append(res.Notes, "schema: dynamic_tool_items.badge does not exist yet; --apply will add it")
		}
	}

	for _, table := range []string{ToolsTable, AboutTable, HomeTable, SubscribeTable} {
		if !tx.Migrator().HasTable(table) {
			res.Notes = append(res.Notes, "table missing, skipped: "+table)
			continue
		}
		var rows []map[string]any
		if err := tx.Table(table).Order("id").Find(&rows).Error; err != nil {
			return nil, fmt.Errorf("read %s: %w", table, err)
		}
		titles := map[string]bool{}
		if table == ToolsTable {
			for _, row := range rows {
				titles[str(row["title"])] = true
			}
		}
		seen := map[string]bool{}
		for _, row := range rows {
			key := ""
			if table == ToolsTable {
				key = normalizeHref(str(row["href"]))
				seen[key] = true
			}
			updates := map[string]any{}
			cols := append([]string{}, phraseColumns[table]...)
			sort.Strings(cols)
			for _, col := range cols {
				cur, ok := row[col]
				if !ok || cur == nil {
					continue
				}
				newVal, lines := spec.FixText(table, key, col, str(cur))
				if col == "title" && table == ToolsTable {
					continue
				}
				res.add(lines...)
				if newVal != str(cur) {
					updates[col] = newVal
				}
			}
			if table == ToolsTable {
				// Titles are unique; check conflicts before changing one.
				if cur, ok := row["title"]; ok {
					newVal, lines := spec.FixText(table, key, "title", str(cur))
					for i := range lines {
						if lines[i].Action == ActionUpdated && titles[newVal] && newVal != str(cur) {
							lines[i].Action, lines[i].Note = ActionSkipped, "title already used by another tool, skipped"
							newVal = str(cur)
						}
					}
					res.add(lines...)
					if newVal != str(cur) {
						delete(titles, str(cur))
						titles[newVal] = true
						updates["title"] = newVal
					}
				}
				for _, r := range IconRules() {
					if r.Key == key {
						nv, l := FixIcon(str(row["icon_name"]), r)
						res.add(l)
						if l.Action == ActionUpdated {
							updates["icon_name"] = nv
						}
					}
				}
				for _, r := range BadgeRules() {
					if r.Key == key {
						nv, l := FixBadge(str(row["badge"]), r)
						res.add(l)
						if l.Action == ActionUpdated && hasBadge {
							updates["badge"] = nv
						}
					}
				}
			}
			if len(updates) == 0 || !apply {
				continue
			}
			updates["updated_at"] = time.Now()
			if err := tx.Table(table).Where("id = ?", row["id"]).Updates(updates).Error; err != nil {
				return nil, fmt.Errorf("update %s %s: %w", table, key, err)
			}
		}
		if table == ToolsTable {
			missing := map[string]bool{}
			for _, r := range IconRules() {
				if !seen[r.Key] {
					missing[r.Key] = true
				}
			}
			for _, r := range BadgeRules() {
				if !seen[r.Key] {
					missing[r.Key] = true
				}
			}
			for _, r := range spec.Text {
				if r.Table == ToolsTable && !seen[r.Key] {
					missing[r.Key] = true
				}
			}
			names := make([]string, 0, len(missing))
			for k := range missing {
				names = append(names, k)
			}
			sort.Strings(names)
			if len(names) > 0 {
				res.Notes = append(res.Notes, fmt.Sprintf("no database row for %d slug(s) with rules (rules not applied, rows never created): %s", len(names), strings.Join(names, ", ")))
			}
		}
	}

	if apply {
		if err := tx.Commit().Error; err != nil {
			return nil, fmt.Errorf("commit: %w", err)
		}
		committed = true
	}
	return res, nil
}

func str(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case []byte:
		return string(t)
	}
	return fmt.Sprint(v)
}

func normalizeHref(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	if !strings.HasPrefix(h, "/") {
		h = "/" + h
	}
	if len(h) > 1 {
		h = strings.TrimSuffix(h, "/")
	}
	return h
}
