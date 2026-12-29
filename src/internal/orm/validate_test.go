package orm

import (
	"strings"
	"testing"
)

// f1Env builds a small catalog exercising every F1 feature.
func f1Env(t *testing.T) *Env {
	t.Helper()
	mod := Addon("f1", nil,
		Define("f1.tag").Description("Tag").Order("name").Fields(
			Str("name").Required().String("Tag Name"),
			Bool("active").Default(true),
		).Unique("name"),
		Define("f1.project").Fields(
			Str("name").Required(),
			Bool("active").Default(true),
		),
		Define("f1.task").Order("id desc").Fields(
			Str("name").Required(),
			Ref("project_id", "f1.project"), // optional, no ondelete -> set null default
			Many2Many("tag_ids", "f1.tag"),
			PickL("state", Opt("open", "Open"), Opt("on_hold", "On Hold")).Required().Default("open"),
			Bool("active").Default(true),
		),
		Define("f1.line").Fields(
			Ref("task_id", "f1.task").Required().OnDelete("cascade"),
			Str("name").Required(),
			Bool("active").Default(true),
		),
		Define("f1.holder").Fields(
			Str("name").Required(),
			Ref("task_req_id", "f1.task").Required(), // required, no ondelete -> restrict default
			Ref("task_opt_id", "f1.task"),            // optional, no ondelete -> set null default
		),
		Define("f1.category").Fields(
			Str("name").Required(),
			Ref("parent_id", "f1.category").OnDelete("cascade"),
		),
		Define("f1.pair").Fields(
			Str("a"),
			Str("b"),
		).UniqueOn("a", "b"),
	)
	reg, err := LoadRegistry(map[string]*Module{"f1": mod}, []string{"f1"})
	if err != nil {
		t.Fatal(err)
	}
	return NewEnvironment(reg)
}

func mustCreateF1(t *testing.T, env *Env, model string, vals Attrs) int {
	t.Helper()
	id, err := env.Create(model, vals)
	if err != nil {
		t.Fatalf("create %s %v: %v", model, vals, err)
	}
	if err := env.Flush(); err != nil {
		t.Fatalf("flush after create %s: %v", model, err)
	}
	return id
}

func TestF1RequiredValidation(t *testing.T) {
	env := f1Env(t)
	// Missing required char.
	if _, err := env.Create("f1.task", Attrs{}); err == nil || !strings.Contains(err.Error(), "is required") {
		t.Fatalf("missing required name: err=%v", err)
	}
	// Empty string counts as missing.
	if _, err := env.Create("f1.task", Attrs{"name": ""}); err == nil {
		t.Fatal("empty required name accepted")
	}
	// Default fills required selection.
	id := mustCreateF1(t, env, "f1.task", Attrs{"name": "T"})
	if got := env.Read("f1.task", id, "state"); got != "open" {
		t.Fatalf("state default = %v, want open", got)
	}
	// Writing "" to a required field fails and leaves the record intact.
	if err := env.Write("f1.task", []int{id}, Attrs{"name": ""}); err == nil {
		t.Fatal("write clearing required name accepted")
	}
	if got := env.Read("f1.task", id, "name"); got != "T" {
		t.Fatalf("name after rejected write = %v, want T", got)
	}
}

func TestF1SelectionValidation(t *testing.T) {
	env := f1Env(t)
	if _, err := env.Create("f1.task", Attrs{"name": "T", "state": "bogus"}); err == nil ||
		!strings.Contains(err.Error(), "invalid selection value") {
		t.Fatalf("bad selection create: err=%v", err)
	}
	id := mustCreateF1(t, env, "f1.task", Attrs{"name": "T", "state": "on_hold"})
	// Multi-field write with one bad field writes nothing.
	if err := env.Write("f1.task", []int{id}, Attrs{"name": "T2", "state": "bogus"}); err == nil {
		t.Fatal("bad selection write accepted")
	}
	if got := env.Read("f1.task", id, "name"); got != "T" {
		t.Fatalf("name after rejected write = %v, want T (atomic)", got)
	}
	// Labels canonicalized.
	opts := selectionOptions(env.Reg.Models["f1.task"].Fields["state"])
	if len(opts) != 2 || opts[1].Value != "on_hold" || opts[1].Label != "On Hold" {
		t.Fatalf("selection options = %+v", opts)
	}
}

func TestF1UniqueConstraints(t *testing.T) {
	env := f1Env(t)
	mustCreateF1(t, env, "f1.tag", Attrs{"name": "red"})
	if _, err := env.Create("f1.tag", Attrs{"name": "red"}); err == nil ||
		!strings.Contains(err.Error(), "unique") {
		t.Fatalf("duplicate tag name: err=%v", err)
	}
	// Self-update with unchanged value is fine.
	redID := env.Search("f1.tag", "name", "red")[0]
	if err := env.Write("f1.tag", []int{redID}, Attrs{"name": "red"}); err != nil {
		t.Fatalf("self-update rejected: %v", err)
	}
	// Write colliding with another record fails.
	blueID := mustCreateF1(t, env, "f1.tag", Attrs{"name": "blue"})
	if err := env.Write("f1.tag", []int{blueID}, Attrs{"name": "red"}); err == nil {
		t.Fatal("write into duplicate accepted")
	}
	// Archived records still block duplicates (SQL parity), with hint.
	if err := env.Write("f1.tag", []int{redID}, Attrs{"active": false}); err != nil {
		t.Fatalf("archive red: %v", err)
	}
	if _, err := env.Create("f1.tag", Attrs{"name": "red"}); err == nil ||
		!strings.Contains(err.Error(), "archived") {
		t.Fatalf("duplicate of archived: err=%v, want archived hint", err)
	}
	// Composite uniqueness: same a different b is fine; empty fields skip.
	mustCreateF1(t, env, "f1.pair", Attrs{"a": "x", "b": "y"})
	mustCreateF1(t, env, "f1.pair", Attrs{"a": "x", "b": "z"})
	if _, err := env.Create("f1.pair", Attrs{"a": "x", "b": "y"}); err == nil {
		t.Fatal("composite duplicate accepted")
	}
	mustCreateF1(t, env, "f1.pair", Attrs{"a": "x"})
	mustCreateF1(t, env, "f1.pair", Attrs{"a": "x"}) // empty b -> constraint skipped
}

func TestF1ActiveFiltering(t *testing.T) {
	env := f1Env(t)
	a := mustCreateF1(t, env, "f1.task", Attrs{"name": "A"})
	b := mustCreateF1(t, env, "f1.task", Attrs{"name": "B"})
	if err := env.Write("f1.task", []int{b}, Attrs{"active": false}); err != nil {
		t.Fatal(err)
	}
	ids, err := env.SearchDomain("f1.task", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != a {
		t.Fatalf("search should hide archived: %v", ids)
	}
	// Direct read by id still sees the archived record.
	if got := env.Read("f1.task", b, "name"); got != "B" {
		t.Fatalf("read archived by id = %v, want B", got)
	}
	env.IncludeArchived = true
	ids, err = env.SearchDomain("f1.task", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 {
		t.Fatalf("IncludeArchived search = %v, want both", ids)
	}
}

func TestF1OrderDefaultAndLoadValidation(t *testing.T) {
	env := f1Env(t)
	mustCreateF1(t, env, "f1.tag", Attrs{"name": "bravo"})
	mustCreateF1(t, env, "f1.tag", Attrs{"name": "alpha"})
	mustCreateF1(t, env, "f1.tag", Attrs{"name": "charlie"})
	ids := env.AllIDs("f1.tag")
	env.OrderIDs("f1.tag", ids, "") // model default: name asc
	got := []string{}
	for _, id := range ids {
		got = append(got, env.Read("f1.tag", id, "name").(string))
	}
	if strings.Join(got, ",") != "alpha,bravo,charlie" {
		t.Fatalf("default order = %v", got)
	}
	env.OrderIDs("f1.tag", ids, "name desc") // explicit overrides
	if env.Read("f1.tag", ids[0], "name") != "charlie" {
		t.Fatalf("explicit desc first = %v, want charlie", env.Read("f1.tag", ids[0], "name"))
	}
	// Bad metadata fails at load.
	badOnDelete := Addon("bad", nil, Define("bad.m").Fields(Ref("p_id", "bad.m").OnDelete("explode")))
	if _, err := LoadRegistry(map[string]*Module{"bad": badOnDelete}, []string{"bad"}); err == nil ||
		!strings.Contains(err.Error(), "ondelete") {
		t.Fatalf("bad ondelete load: err=%v", err)
	}
	badUnique := Addon("bad", nil, Define("bad.m").Fields(Str("x")).Unique("nope"))
	if _, err := LoadRegistry(map[string]*Module{"bad": badUnique}, []string{"bad"}); err == nil ||
		!strings.Contains(err.Error(), "unique") {
		t.Fatalf("bad unique load: err=%v", err)
	}
	badOrder := Addon("bad", nil, Define("bad.m").Order("nope desc").Fields(Str("x")))
	if _, err := LoadRegistry(map[string]*Module{"bad": badOrder}, []string{"bad"}); err == nil ||
		!strings.Contains(err.Error(), "_order") {
		t.Fatalf("bad order load: err=%v", err)
	}
}

func TestF1OnDeleteCascadeAndSetNull(t *testing.T) {
	env := f1Env(t)
	proj := mustCreateF1(t, env, "f1.project", Attrs{"name": "P"})
	task := mustCreateF1(t, env, "f1.task", Attrs{"name": "T", "project_id": proj})
	line := mustCreateF1(t, env, "f1.line", Attrs{"name": "L", "task_id": task})

	// Deleting the project set-nulls task.project_id (explicit default:
	// optional -> set null), project gone, task remains.
	if err := env.Unlink("f1.project", []int{proj}); err != nil {
		t.Fatalf("unlink project: %v", err)
	}
	if err := env.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, ok := env.Store.Get("f1.project", proj); ok {
		t.Fatal("project still exists")
	}
	if v := env.Read("f1.task", task, "project_id"); v != nil && v != false {
		t.Fatalf("task.project_id after project delete = %v, want unset", v)
	}
	_ = line

	// Deleting the task cascades its lines (explicit cascade).
	if err := env.Unlink("f1.task", []int{task}); err != nil {
		t.Fatalf("unlink task: %v", err)
	}
	if err := env.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, ok := env.Store.Get("f1.line", line); ok {
		t.Fatal("line survived task cascade")
	}
}

func TestF1OnDeleteRestrictDefaults(t *testing.T) {
	env := f1Env(t)
	task := mustCreateF1(t, env, "f1.task", Attrs{"name": "T"})
	holder := mustCreateF1(t, env, "f1.holder", Attrs{"name": "H", "task_req_id": task})

	// Required reference without ondelete -> restrict default.
	if err := env.Unlink("f1.task", []int{task}); err == nil ||
		!strings.Contains(err.Error(), "referenced by") {
		t.Fatalf("restrict-default unlink: err=%v", err)
	}
	if _, ok := env.Store.Get("f1.task", task); !ok {
		t.Fatal("task deleted despite restrict")
	}
	// Optional reference without ondelete -> set null default.
	task2 := mustCreateF1(t, env, "f1.task", Attrs{"name": "T2"})
	if err := env.Write("f1.holder", []int{holder}, Attrs{"task_opt_id": task2}); err != nil {
		t.Fatal(err)
	}
	if err := env.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := env.Unlink("f1.task", []int{task2}); err != nil {
		t.Fatalf("unlink optional-referenced task: %v", err)
	}
	if err := env.Flush(); err != nil {
		t.Fatal(err)
	}
	if v := env.Read("f1.holder", holder, "task_opt_id"); v != nil && v != false {
		t.Fatalf("holder.task_opt_id = %v, want unset", v)
	}
}

func TestF1OnDeleteSubtreeCascade(t *testing.T) {
	env := f1Env(t)
	root := mustCreateF1(t, env, "f1.category", Attrs{"name": "root"})
	child := mustCreateF1(t, env, "f1.category", Attrs{"name": "child", "parent_id": root})
	grand := mustCreateF1(t, env, "f1.category", Attrs{"name": "grand", "parent_id": child})
	other := mustCreateF1(t, env, "f1.category", Attrs{"name": "other"})
	if err := env.Unlink("f1.category", []int{root}); err != nil {
		t.Fatalf("unlink root: %v", err)
	}
	if err := env.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{root, child, grand} {
		if _, ok := env.Store.Get("f1.category", id); ok {
			t.Fatalf("category #%d survived subtree cascade", id)
		}
	}
	if _, ok := env.Store.Get("f1.category", other); !ok {
		t.Fatal("unrelated category was deleted")
	}
}

func TestF1OnDeleteM2MCleanup(t *testing.T) {
	env := f1Env(t)
	tag1 := mustCreateF1(t, env, "f1.tag", Attrs{"name": "t1"})
	tag2 := mustCreateF1(t, env, "f1.tag", Attrs{"name": "t2"})
	task := mustCreateF1(t, env, "f1.task", Attrs{"name": "T", "tag_ids": []any{tag1, tag2}})
	if err := env.Unlink("f1.tag", []int{tag1}); err != nil {
		t.Fatalf("unlink tag: %v", err)
	}
	if err := env.Flush(); err != nil {
		t.Fatal(err)
	}
	got := NormalizeIDs(env.Read("f1.task", task, "tag_ids"))
	if len(got) != 1 || got[0] != tag2 {
		t.Fatalf("tag_ids after tag delete = %v, want [%d]", got, tag2)
	}
}

func TestF1SelectionAddLabelsMerge(t *testing.T) {
	base := &Module{Name: "b1", Models: []ModelDef{{
		Name:   "m.m",
		Fields: []FieldDef{{Name: "kind", Type: "selection", Attrs: Attrs{"selection": []string{"a"}}}},
	}}}
	ext := Addon("b2", []string{"b1"},
		Extend("m.m").Fields(
			PickL("kind", Opt("b", "Bee")), // full redefinition via builder FieldDef
		))
	// selection_add with labels through verbose attrs:
	ext2 := &Module{Name: "b3", Depends: []string{"b2"}, Models: []ModelDef{{
		Inherit: []string{"m.m"},
		Fields: []FieldDef{{Name: "kind", Attrs: Attrs{
			"selection_add": []SelectionOption{Opt("c", "Cee")},
		}}},
	}}}
	reg, err := LoadRegistry(map[string]*Module{"b1": base, "b2": ext, "b3": ext2}, []string{"b3"})
	if err != nil {
		t.Fatal(err)
	}
	opts := selectionOptions(reg.Models["m.m"].Fields["kind"])
	if len(opts) != 2 || opts[0].Value != "b" || opts[0].Label != "Bee" || opts[1].Value != "c" || opts[1].Label != "Cee" {
		t.Fatalf("merged options = %+v", opts)
	}
}
