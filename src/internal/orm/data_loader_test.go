package orm

import (
	"strings"
	"testing"
)

func loaderEnv(t *testing.T) *Env {
	t.Helper()
	mod := Addon("dlmod", nil,
		Define("ir.model.data").Fields(
			Str("module").Default(""),
			Str("name").Required(),
			Str("model").Required(),
			Whole("res_id").Required(),
			Str("complete_name"),
		),
		Define("ir.ui.view").Fields(
			Str("name").Required(),
			Str("model").Required(),
			LongTextBuilder("arch_base"),
		),
		Define("ir.ui.menu").Fields(
			Str("name").Required(),
			Ref("parent_id", "ir.ui.menu"),
			Str("action"),
			Whole("sequence").Default(10),
			Str("web_icon"),
		),
		Define("ir.actions.act_window").Fields(
			Str("name").Required(),
			Str("res_model").Required(),
		),
		Define("dl.project").Fields(
			Str("name").Required(),
		),
		Define("dl.tag").Fields(
			Str("name").Required(),
			Whole("color").Default(0),
		),
		Define("dl.task").Fields(
			Str("name").Required(),
			Ref("project_id", "dl.project"),
			Many2Many("tag_ids", "dl.tag"),
			Many("line_ids", "dl.line", "task_id"),
		),
		Define("dl.line").Fields(
			Ref("task_id", "dl.task").Required().OnDelete("cascade"),
			Str("name").Required(),
			Number("qty").Default(1.0),
		),
	)
	reg, err := LoadRegistry(map[string]*Module{"dlmod": mod}, []string{"dlmod"})
	if err != nil {
		t.Fatal(err)
	}
	return NewEnvironment(reg)
}

const loaderXMLv1 = `<odoo>
  <record id="proj1" model="dl.project">
    <field name="name">Alpha</field>
  </record>
  <record id="tag1" model="dl.tag">
    <field name="name">red</field><field name="color">3</field>
  </record>
  <record id="tag2" model="dl.tag">
    <field name="name">blue</field><field name="color">5</field>
  </record>
  <record id="task1" model="dl.task">
    <field name="name">First</field>
    <field name="project_id" ref="proj1"/>
    <field name="tag_ids" eval="[(4, ref('tag1')), (4, ref('tag2'))]"/>
    <field name="line_ids" eval="[(0, 0, {'name': 'L1', 'qty': 2.0})]"/>
  </record>
  <record id="act1" model="ir.actions.act_window">
    <field name="name">Tasks</field>
    <field name="res_model">dl.task</field>
  </record>
  <menuitem id="menu_root" name="Root"/>
  <menuitem id="menu_tasks" name="Tasks" parent="menu_root" action="act1" sequence="7"/>
  <record id="view1" model="ir.ui.view">
    <field name="name">dl.task.list</field>
    <field name="model">dl.task</field>
    <field name="arch" type="xml"><list><field name="name"/></list></field>
  </record>
</odoo>`

func TestLoadXMLCreateUpsertNoupdate(t *testing.T) {
	env := loaderEnv(t)
	if err := LoadDataFile(env, "dlmod", "data/data.xml", []byte(loaderXMLv1)); err != nil {
		t.Fatal(err)
	}
	// Created + xmlids registered + refs wired.
	_, pid, ok := env.XMLIDLookup("dlmod.proj1")
	if !ok {
		t.Fatal("dlmod.proj1 not registered")
	}
	_, tid, ok := env.XMLIDLookup("dlmod.task1")
	if !ok {
		t.Fatal("dlmod.task1 not registered")
	}
	if got := env.Read("dl.task", tid, "project_id"); ToInt64(got) != int64(pid) {
		t.Fatalf("task.project_id = %v, want %d", got, pid)
	}
	tags := NormalizeIDs(env.Read("dl.task", tid, "tag_ids"))
	if len(tags) != 2 {
		t.Fatalf("task.tag_ids = %v, want 2 tags", tags)
	}
	lines := env.Search("dl.line", "task_id", tid)
	if len(lines) != 1 {
		t.Fatalf("task lines = %v, want 1", lines)
	}
	// Arch landed in arch_base.
	_, vid, _ := env.XMLIDLookup("dlmod.view1")
	if arch := env.Read("ir.ui.view", vid, "arch_base"); arch == nil || !strings.Contains(arch.(string), "<list>") {
		t.Fatalf("arch_base = %v, want <list>...", arch)
	}
	// Menu wired.
	_, mid, ok := env.XMLIDLookup("dlmod.menu_tasks")
	if !ok {
		t.Fatal("menu xmlid missing")
	}
	if act := env.Read("ir.ui.menu", mid, "action"); act == nil || !strings.HasPrefix(act.(string), "ir.actions.act_window,") {
		t.Fatalf("menu action = %v", act)
	}

	// Reload with changed values: same ids (upsert), o2m not duplicated.
	v2 := strings.Replace(loaderXMLv1, "<field name=\"name\">Alpha</field>", "<field name=\"name\">Alpha2</field>", 1)
	v2 = strings.Replace(v2, "<field name=\"name\">First</field>", "<field name=\"name\">First2</field>", 1)
	if err := LoadDataFile(env, "dlmod", "data/data.xml", []byte(v2)); err != nil {
		t.Fatal(err)
	}
	_, pid2, _ := env.XMLIDLookup("dlmod.proj1")
	if pid2 != pid {
		t.Fatalf("proj id changed on reload: %d != %d", pid2, pid)
	}
	if got := env.Read("dl.project", pid, "name"); got != "Alpha2" {
		t.Fatalf("project name after upsert = %v, want Alpha2", got)
	}
	if got := env.Read("dl.task", tid, "name"); got != "First2" {
		t.Fatalf("task name after upsert = %v, want First2", got)
	}
	if lines := env.Search("dl.line", "task_id", tid); len(lines) != 1 {
		t.Fatalf("lines after reload = %v, want still 1 (no replay)", lines)
	}
	if n := len(env.Store.All("dl.project")); n != 1 {
		t.Fatalf("projects = %d, want 1", n)
	}

	// noupdate: changed values are skipped for existing records.
	v3 := strings.Replace(v2, "Alpha2", "Alpha3", 1)
	nu := strings.Replace(v3, "<odoo>", `<odoo noupdate="1">`, 1)
	if err := LoadDataFile(env, "dlmod", "data/data.xml", []byte(nu)); err != nil {
		t.Fatal(err)
	}
	if got := env.Read("dl.project", pid, "name"); got != "Alpha2" {
		t.Fatalf("noupdate must skip: name = %v, want Alpha2", got)
	}
}

func ToInt64(v any) int64 {
	n, _ := ToInt(v)
	return int64(n)
}

func TestLoadCSV(t *testing.T) {
	env := loaderEnv(t)
	if err := LoadDataFile(env, "dlmod", "data/data.xml", []byte(loaderXMLv1)); err != nil {
		t.Fatal(err)
	}
	csvData := "id,name,color\ntag1,crimson,9\ntag3,green,1\n"
	if err := LoadDataFile(env, "dlmod", "data/dl.tag.csv", []byte(csvData)); err != nil {
		t.Fatal(err)
	}
	_, id1, _ := env.XMLIDLookup("dlmod.tag1")
	if got := env.Read("dl.tag", id1, "name"); got != "crimson" {
		t.Fatalf("tag1 name after csv upsert = %v, want crimson", got)
	}
	if got := env.Read("dl.tag", id1, "color"); ToFloat(got) != 9 {
		t.Fatalf("tag1 color = %v, want 9", got)
	}
	_, id3, ok := env.XMLIDLookup("dlmod.tag3")
	if !ok || env.Read("dl.tag", id3, "name") != "green" {
		t.Fatalf("tag3 = %d ok=%v", id3, ok)
	}
	// :id reference column.
	taskCSV := "id,name,project_id:id\ntask9,Ninth,dlmod.proj1\n"
	if err := LoadDataFile(env, "dlmod", "data/dl.task.csv", []byte(taskCSV)); err != nil {
		t.Fatal(err)
	}
	_, t9, ok := env.XMLIDLookup("dlmod.task9")
	if !ok {
		t.Fatal("task9 xmlid missing")
	}
	_, pid, _ := env.XMLIDLookup("dlmod.proj1")
	if got := ToInt64(env.Read("dl.task", t9, "project_id")); got != int64(pid) {
		t.Fatalf("task9.project_id = %v, want %d", got, pid)
	}
}

func TestLoadTemplateUnsupportedAndXMLIDOrphanCleanup(t *testing.T) {
	env := loaderEnv(t)
	tpl := `<odoo><template id="t1"><div>hi</div></template></odoo>`
	if err := LoadDataFile(env, "dlmod", "views/tpl.xml", []byte(tpl)); err == nil ||
		!strings.Contains(err.Error(), "ir.template") {
		t.Fatalf("template without model: err=%v", err)
	}
	// Orphan cleanup: deleting the project removes its xmlid row.
	if err := LoadDataFile(env, "dlmod", "data/data.xml", []byte(loaderXMLv1)); err != nil {
		t.Fatal(err)
	}
	_, pid, _ := env.XMLIDLookup("dlmod.proj1")
	if err := env.Unlink("dl.project", []int{pid}); err != nil {
		t.Fatal(err)
	}
	if err := env.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := env.XMLIDLookup("dlmod.proj1"); ok {
		t.Fatal("xmlid survived target deletion (orphan cleanup failed)")
	}
}

func TestUpsertByXMLID(t *testing.T) {
	env := loaderEnv(t)
	id, err := env.UpsertByXMLID("api.thing1", "dl.project", Attrs{"name": "One"})
	if err != nil {
		t.Fatal(err)
	}
	id2, err := env.UpsertByXMLID("api.thing1", "dl.project", Attrs{"name": "Uno"})
	if err != nil {
		t.Fatal(err)
	}
	if id != id2 {
		t.Fatalf("upsert ids differ: %d vs %d", id, id2)
	}
	if got := env.Read("dl.project", id, "name"); got != "Uno" {
		t.Fatalf("name = %v, want Uno", got)
	}
	if _, err := env.UpsertByXMLID("nodot", "dl.project", Attrs{"name": "X"}); err == nil {
		t.Fatal("invalid xmlid accepted")
	}
	if _, err := env.UpsertByXMLID("api.thing1", "dl.tag", Attrs{"name": "X"}); err == nil {
		t.Fatal("model mismatch accepted")
	}
}
