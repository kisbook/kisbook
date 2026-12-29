package simpletask

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"kisbook/internal/addons/base"
	"kisbook/internal/orm"
)

// loadManifestData mirrors the server boot path (F2): read this addon's
// manifest.json and load its Data+Demo files through the generic loader.
func loadManifestData(t *testing.T, env *orm.Env) {
	t.Helper()
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var man orm.Manifest
	if err := json.Unmarshal(raw, &man); err != nil {
		t.Fatal(err)
	}
	for _, rel := range append(append([]string{}, man.Data...), man.Demo...) {
		content, err := os.ReadFile(filepath.Join(".", rel))
		if err != nil {
			t.Fatal(err)
		}
		if err := orm.LoadDataFile(env, man.Name, rel, content); err != nil {
			t.Fatalf("load %s: %v", rel, err)
		}
	}
}

func testEnv(t *testing.T) *orm.Env {
	t.Helper()
	reg, err := orm.LoadRegistry(map[string]*orm.Module{
		"base": base.Module(), "simple_task": Module(),
	}, []string{"base", "simple_task"})
	if err != nil {
		t.Fatal(err)
	}
	return orm.NewEnvironment(reg)
}

func TestComputes(t *testing.T) {
	env := testEnv(t)
	work, err := env.Create("simple.category", orm.Attrs{"name": "Work"})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := env.Create("simple.category", orm.Attrs{"name": "Development", "parent_id": work})
	if err != nil {
		t.Fatal(err)
	}
	front, err := env.Create("simple.category", orm.Attrs{"name": "Frontend", "parent_id": dev})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := env.Read("simple.category", front, "complete_name"); got != "Work / Development / Frontend" {
		t.Fatalf("complete_name = %v", got)
	}

	proj, err := env.Create("simple.project", orm.Attrs{"name": "P1"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := env.Create("simple.task", orm.Attrs{"name": "T1", "project_id": proj})
	if err != nil {
		t.Fatal(err)
	}
	line, err := env.Create("simple.task.line", orm.Attrs{
		"task_id": task, "name": "L1", "qty": 2.0, "price_unit": 150.0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := env.Read("simple.project", proj, "task_count"); got != 1 {
		t.Fatalf("task_count = %v, want 1", got)
	}
	if got := env.Read("simple.task.line", line, "subtotal"); got != 300.0 {
		t.Fatalf("subtotal = %v, want 300", got)
	}
	if got := env.Read("simple.task", task, "priority"); got != "normal" {
		t.Fatalf("priority default = %v, want normal", got)
	}
}

func TestSeedIdempotent(t *testing.T) {
	env := testEnv(t)
	// Demo refs point at base.user_admin (seeded by the server as login admin).
	if _, err := env.Create("res.users", orm.Attrs{"login": "admin", "name": "Administrator"}); err != nil {
		t.Fatal(err)
	}
	counts := func() map[string]int {
		out := map[string]int{}
		for _, model := range []string{
			"ir.ui.view", "ir.actions.act_window", "ir.ui.menu",
			"simple.project", "simple.tag", "simple.category", "simple.task", "simple.task.line",
		} {
			out[model] = len(env.Store.All(model))
		}
		return out
	}
	loadManifestData(t, env)
	first := counts()
	want := map[string]int{
		"ir.ui.view": 17, "ir.actions.act_window": 4, "ir.ui.menu": 4,
		"simple.project": 3, "simple.tag": 5, "simple.category": 5,
		"simple.task": 6, "simple.task.line": 2,
	}
	for model, w := range want {
		if first[model] != w {
			t.Fatalf("after seed %s = %d, want %d (all: %v)", model, first[model], w, first)
		}
	}
	loadManifestData(t, env)
	second := counts()
	for model, w := range want {
		if second[model] != w {
			t.Fatalf("after second seed %s = %d, want %d (not idempotent)", model, second[model], w)
		}
	}
	// Demo computes landed: task with lines has subtotals, category chain names.
	ids := env.Search("simple.category", "name", "Frontend")
	if len(ids) != 1 || env.Read("simple.category", ids[0], "complete_name") != "Work / Development / Frontend" {
		t.Fatalf("seeded category complete_name wrong: ids=%v", ids)
	}
	lines := env.AllIDs("simple.task.line")
	total := 0.0
	for _, id := range lines {
		total += orm.ToFloat(env.Read("simple.task.line", id, "subtotal"))
	}
	if total != 600.0 {
		t.Fatalf("seeded line subtotals sum = %v, want 600", total)
	}
	// XML seed ids are registered as real xmlids.
	model, pid, ok := env.XMLIDLookup("simple_task.project_website")
	if !ok || model != "simple.project" {
		t.Fatalf("simple_task.project_website lookup = %q,%d,%v", model, pid, ok)
	}
	if got := env.Read("simple.project", pid, "name"); got != "Website Relaunch" {
		t.Fatalf("simple_task.project_website name = %v", got)
	}
	// EnsureXMLID prefers the registered seed xmlid over a synthetic one.
	if xid, ok := env.EnsureXMLID("simple.project", pid); !ok || xid != "simple_task.project_website" {
		t.Fatalf("EnsureXMLID(project) = %q,%v", xid, ok)
	}
}
