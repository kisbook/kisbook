// Package simpletask is the Go port of the Python simple_task addon
// (odoo19_clean/addons/simple_task), written in the orm-kisbook builder
// DSL style: models are Define/Fields builders over per-record Rec
// functions (see addons/todo in orm-kisbook), composed into a Module by
// Addon and registered for manifest discovery in common.go. Views/data
// remain XML files seeded at boot (views.go).
package simpletask

import (
	"strings"

	"kisbook/internal/orm"
)

// Module returns the simple_task addon definition.
func Module() *orm.Module {
	return Addon("simple_task", []string{"base"},

		Define("simple.category").Description("Simple Category").Order("complete_name").Fields(
			Str("name").Required(),
			Str("complete_name").String("Full Name").Computed(completeName, "name", "parent_id.complete_name"),
			Ref("parent_id", "simple.category").String("Parent Category").OnDelete("cascade"),
			Str("parent_path"),
			Many("child_ids", "simple.category", "parent_id").String("Subcategories"),
		),

		Define("simple.project").Description("Simple Project").Order("name").Fields(
			Str("name").Required(),
			Whole("color").String("Color Index").Default(0),
			Ref("user_id", "res.users").String("Responsible"),
			PickL("state",
				Opt("planning", "Planning"), Opt("ongoing", "Ongoing"),
				Opt("on_hold", "On Hold"), Opt("done", "Done")).Required().Default("planning"),
			Day("date_start").String("Start Date"),
			Day("date_deadline").String("Deadline"),
			Many("task_ids", "simple.task", "project_id").String("Tasks"),
			Whole("task_count").String("Task Count").Computed(taskCount, "task_ids"),
			Bool("active").Default(true),
		),

		Define("simple.tag").Description("Simple Tag").Order("name").Fields(
			Str("name").Required(),
			Whole("color").String("Color Index").Default(0),
		),

		Define("simple.task").Description("Simple Task").Order("id desc").Fields(
			Str("name").Required(),
			LongTextBuilder("description"),
			PickL("priority",
				Opt("low", "Low"), Opt("normal", "Normal"), Opt("high", "High")).Required().Default("normal"),
			Bool("done").Default(false),
			Day("deadline"),
			Ref("user_id", "res.users").String("Assignee"),
			Bool("active").Default(true),
			Ref("project_id", "simple.project").String("Project").OnDelete("set null"),
			Many2Many("tag_ids", "simple.tag").String("Tags"),
			Many("line_ids", "simple.task.line", "task_id").String("Lines"),
			PickL("kanban_state",
				Opt("normal", "Normal"), Opt("blocked", "Blocked"), Opt("done", "Done")).Required().Default("normal"),
			Time("planned_start").String("Planned Start"),
			Time("planned_end").String("Planned End"),
			Number("estimate").String("Estimate (hours)"),
			Whole("color").String("Color Index").Default(0),
			// Binary attachments storage is deferred; fields exist so
			// views/specs referencing them resolve.
			Binary("photo").String("Photo"),
			Binary("document").String("Document"),
			Str("document_filename").String("Document Filename"),
		),

		Define("simple.task.line").Description("Simple Task Line").Order("id").Fields(
			Ref("task_id", "simple.task").String("Task").Required().OnDelete("cascade"),
			Str("name").Required(),
			Number("qty").String("Quantity").Default(1.0),
			Number("price_unit").String("Unit Price").Default(0.0),
			Ref("currency_id", "res.currency").String("Currency"),
			Monetary("subtotal").String("Subtotal").Computed(subtotal, "qty", "price_unit").
				Attrs("currency_field", "currency_id"),
		),
	)
}

// completeName walks the parent chain by name, so it is correct
// regardless of whether parents in the same batch have been recomputed
// yet.
func completeName(r Rec) any {
	var parts []string
	seen := map[int]bool{}
	for cur := r; cur.ID != 0 && !seen[cur.ID]; cur = cur.Follow("parent_id") {
		seen[cur.ID] = true
		parts = append([]string{cur.Str("name")}, parts...)
	}
	return strings.Join(parts, " / ")
}

// taskCount returns the number of tasks linked to a project.
func taskCount(r Rec) any { return len(r.Rel("task_ids")) }

// subtotal multiplies quantity by unit price.
func subtotal(r Rec) any { return r.Num("qty") * r.Num("price_unit") }
