# Developing modules for Kisbook

_A tutorial and reference for writing addons, modeled on the Odoo 19
developer documentation ("Server framework 101" + reference). It describes
only what the current Go implementation actually does. Where Odoo has a
feature Kisbook does not (yet), the chapter says so and links to
[`GAP.md`](GAP.md) — that document is the authoritative gap list._

**Conventions**

- Kisbook replaces Odoo's Python runtime and ORM with Go, keeping the stock
  OWL web client, QWeb views/menus, and RPC contracts unchanged.
- Modules are **Go packages compiled into the binary**, composed into a
  registry once at boot (`LoadRegistry`). There is no runtime
  install/uninstall: **reboot the server to change the module set** and to
  pick up model or data changes.
- No Python is evaluated anywhere — not in server actions, stored
  domains/contexts, cron code, QWeb, or data-file `eval` (see
  [`GAP.md` §8](GAP.md#8-by-design-exclusions-locked-constraints-not-defects)).
- The running example is the battle-tested `simple_task` addon
  (`src/addons/simple_task/`), compared throughout with its Python
  original (`odoo19_clean/addons/simple_task/`). All snippets below are
  copied or lightly trimmed from real code in this repository.

**Status markers** at the head of each chapter: ✅ Implemented ·
⚠️ Partial (works, with listed limits) · ❌ Not implemented (see `GAP.md`).

---

## 1. Architecture overview ✅

```
Browser (stock OWL web client, QWeb views/menus)
   │  JSON-RPC: call_kw / call_button / get_views / load_menus / sessions
   ▼
cmd/server ── boot: config → ensure DB → schema → DiscoverModules
             → LoadRegistry → seed admin/metadata/addon data
             → pre-generate asset bundles → HTTP :8070
   ├── internal/webroutes   login/sessions, RPC dispatch, views/menus/actions
   ├── internal/orm         registry + engine (this document's main subject)
   ├── internal/store       PostgreSQL JSONB store (orm.Store)
   ├── internal/session     Redis-backed sessions
   ├── internal/assets      JS/SCSS/XML bundler for the web client
   ├── internal/auth        pbkdf2 password hashing
   └── internal/config      console.conf layering (CLI > file > defaults)
addons/<name>/             business modules (Go packages + XML data)
internal/addons/base/      framework module: res.users/company/currency, ir.*
internal/addons/web/       copied Odoo 19 web static assets
```

Records live generically as JSONB in `kisbook_records(model, id, data)`
behind the `orm.Store` interface — there is no SQL table per model, so a
model's schema is exactly its composed registry definition. Each
`call_kw`/`call_button` runs in one PostgreSQL transaction.

## 2. Creating a new application ✅

An addon is a directory with a `manifest.json` and a Go package whose
`init()` registers a module factory:

```
addons/myapp/
├── manifest.json      # name/depends/modules/package + data/demo file lists
├── common.go          # package clause + init() registration
├── myapp.go           # Module() — model definitions
├── views/myapp_views.xml
└── data/demo_data.xml
```

`src/addons/simple_task/manifest.json`:

```json
{ "name": "simple_task", "depends": ["base"],
  "modules": ["simple_task"], "package": "kisbook/addons/simple_task",
  "data": ["views/simple_task_views.xml"], "demo": ["data/demo_data.xml"] }
```

`manifest.json` decodes into `orm.Manifest{Name, Depends, Modules, Package,
Data, Demo, Version, ...}` plus a discovery-filled `Dir` (the addon's
on-disk directory) (`internal/orm/module_registry.go`). `Modules` lists
the factory names to instantiate; `Package` is informational only —
factories are found in code, never loaded from disk. Data files are read
from `Dir` at boot (§8):

```go
// src/addons/simple_task/common.go (trimmed)
package simpletask

import "kisbook/internal/orm"

func init() {
    orm.RegisterModule("simple_task", Module)
}
```

At boot, `orm.DiscoverModulesFromRoots([]string{"./addons", "./internal/addons"})`
reads every `manifest.json`, instantiates the registered factories, and
`LoadRegistry` topologically sorts `Depends`, composes all model
definitions, and validates `@depends` paths (bad paths and dependency
cycles fail **at boot**, not at runtime).

> ✅ **Boot is discovery-driven (F2):** every module found under
> `./addons` + `./internal/addons` is installed, and its manifest
> `data`/`demo` files are loaded in dependency order. The one remaining
> `main.go` touch for a new addon is the Go **import** that triggers its
> `init()` registration (e.g. `_ "kisbook/addons/myapp"`) — unavoidable in
> Go, since factories are code, not disk-loaded. See §8.

## 3. Models and basic fields ✅

### 3.1 Two equivalent declaration styles

Modules declare **runtime metadata**: partial field definitions and method
layers that `LoadRegistry` composes in dependency order — the same
composition semantics as Odoo's `_inherit`, expressed as Go values.

**Builder DSL** (used by `simple_task`):

```go
// src/addons/simple_task/simple_task.go (extract)
func Module() *orm.Module {
    return Addon("simple_task", []string{"base"},
        Define("simple.tag").Fields(
            Str("name").Required(),
            Whole("color").Default(0),
        ),
    )
}
```

**Verbose literals** (used by the framework `base` module,
`src/internal/addons/base/base.go`):

```go
{Name: "res.currency", Fields: []orm.FieldDef{
    {Name: "name", Type: "char", Attrs: orm.Attrs{"required": true}},
    {Name: "symbol", Type: "char"},
    {Name: "active", Type: "boolean", Attrs: orm.Attrs{"default": true}},
}},
```

Both produce the same `ModelDef`/`FieldDef` metadata. Core types
(`internal/orm/registry.go`):

```go
type Module   struct { Name string; Depends []string; Models []ModelDef }
type ModelDef struct {
    Name    string              // _name ("" = pure extension of Inherit[0])
    Inherit []string            // _inherit: same-model extension or mixins
    Fields  []FieldDef
    Methods map[string]Method   // method layers, composed oldest-first
    Constrains []Constraint     // @api.constrains declarations
}
type FieldDef struct {
    Name  string
    Type  string   // "" on redefinition = keep existing type
    Attrs Attrs    // map[string]any; only attributes actually set are present
}
type Method func(c *Call, args ...any) (any, error)
```

Field definitions are **partial**: a later module redefining a field only
overrides the attributes it sets. `selection_add` appends to `selection`
instead of replacing it (handled specially in `mergeFieldDefinition`).

### 3.2 Field types

| Odoo type | Builder | Verbose constructor (`orm/field.go`) |
|---|---|---|
| Char | `Str(name)` | `Char(name, attrs)` |
| Text | `LongTextBuilder(name)` | `LongText(name, attrs)` |
| Integer | `Whole(name)` | `Integer(name, attrs)` |
| Float | `Number(name)` | `Float(name, attrs)` |
| Boolean | `Bool(name)` | `Boolean(name, attrs)` |
| Date | `Day(name)` | `Date(name, attrs)` |
| Datetime | `Time(name)` | `Datetime(name, attrs)` |
| Selection | `Pick(name, "v1", …)` / `PickL(name, Opt("v","Label"))` | `Selection(name, []string{…}, attrs)` / `SelectionPairs(name, []SelectionOption, attrs)` |
| Many2one | `Ref(name, comodel)` | `Many2one(name, comodel, attrs)` |
| One2many | `Many(name, comodel, inverse)` | `One2many(name, comodel, inverse, attrs)` |
| Many2many | `Many2Many(name, comodel)` | — (builder only) |
| Binary | `Binary(name)` | — (builder only) |
| Image | `Image(name)` | — (builder only) |
| Monetary | `Monetary(name)` | — (builder only) |

❌ Not available: `html`, `json`, `reference`, `properties`,
`many2one_reference` ([`GAP.md` §7](GAP.md#7-what-a-module-cannot-ship-yet)).

⚠️ `Binary`/`Image` fields can be declared and stored as JSON values, but
there is no attachment store or `/web/content` serving yet — the web
client gets placeholder images. See [`GAP.md` §2](GAP.md#2-artifacts-dropped-outright).

### 3.3 Common attributes

Attributes live in the free-form `Attrs` map. **Only the keys below are
actually read by the engine or the web layer** (traced in code); anything
else you set is preserved metadata that nothing consumes today.

| Attr | Builder / how to set | Effect when read |
|---|---|---|
| `required` | `.Required()` | Advertised in `fields_get` and **validated server-side**: `Create` rejects missing/empty values after defaults are applied; `Write` rejects clearing a required field (computed fields exempt). Empty means `nil`/`""`/`false` (numeric `0` counts as present). |
| `default` | `.Default(v)` or `.Attrs("default", v)` | Applied by `Create` for omitted fields, and returned by `default_get`. A `orm.DefaultFn` value is called with the `Env` at creation time. |
| `compute` + `depends` | `.Computed(fn, "a", "b.c")` or `orm.Computed(method, deps...)` | Marks a computed field; `depends` paths are validated at load and compiled into recompute triggers. |
| `store` | `.Computed(...)` sets `true` | Reported in `fields_get`; drives `groupable`/`sortable` defaults. ⚠️ The recompute engine always writes computed values back, so `store:false` currently changes advertising only. |
| `selection` / `selection_add` | `Pick(...)` (labels = values) or `PickL(name, Opt("v","Label"), …)` | Canonicalized at load to `[]orm.SelectionOption`; `fields_get` emits `[[value, label], …]`. Values are validated server-side on create/write (`invalid selection value`). `selection_add` appends options. |
| `comodel`, `inverse` | `Ref`/`Many`/`Many2one`/`One2many` | Relational resolution, `web_read` serialization, one2many inverse triggers. |
| `string` | `.String("My Label")` or `.Attrs("string", …)` | Overrides the `fields_get` label. Default label is the field name title-cased (`fieldTitle`: `date_start` → "Date Start"). |
| `help` | `.Help("long text")` | `fields_get` help tooltip text. |
| `ondelete` | `.OnDelete("cascade"\|"set null"\|"restrict"\|"no action")` on many2one | Referential action when the target record is unlinked (§4). Invalid values fail at load. |
| `readonly` | `.Attrs("readonly", true)` | Advertised in `fields_get`. |
| `currency_field` | `.Attrs("currency_field", "currency_id")` on `Monetary` | ⚠️ Set by `simple_task` (as in Python) but **read by nothing** today. |
| `aggregator`, `groupable`, `sortable` | raw attrs | `fields_get` overrides; numeric fields default to `aggregator: "sum"`, `groupable`/`sortable` default to stored-ness. |
| `exportable`, `default_export_compatible` | raw attrs | Read by the export (`/web/export/*`) field listing. |

Set-but-ignored today (do not rely on them): `tracking` (see §10),
`index`, field-level `domain`/`context`/`groups` (never emitted by
`fields_get` — it always sends `"domain": []`).

### 3.4 Automatic fields

Every model implicitly gets Odoo's audit fields (`addAuditFields` in
`registry.go`): `create_uid`/`write_uid` (many2one `res.users`) and
`create_date`/`write_date` (datetime). `Create` stamps dates always and
uids when `Env.UID != 0`; `Write` restamps `write_date`/`write_uid`.
`id` is allocated by the store (`Store.NextID`).

### 3.5 Model-level options

✅ `_order` and `_description` are supported: `ModelDef.Order` /
`.Order("name desc")` (applied by searches with no explicit `order=`;
validated at load) and `ModelDef.Description` / `.Description("...")` on
the composed model. ❌ Still missing: `_rec_name` and `_parent_store`
maintenance — compute hierarchy names explicitly (see `completeName` in
`simple_task`, §5). Details: [`GAP.md` §3](GAP.md#3-model-definition-semantics-silently-dropped).

## 4. Relations between models ⚠️

`simple_task` exercises all three relational types:

```go
Ref("project_id", "simple.project")                    // many2one
Many2Many("tag_ids", "simple.tag")                     // many2many
Many("line_ids", "simple.task.line", "task_id")        // one2many via inverse
Ref("currency_id", "res.currency")
```

Rules that follow Odoo semantics:

- **x2many commands 0–6** are supported everywhere x2many values are
  written (RPC `create`/`write`, `web_save`): 0 create, 1 update,
  2 unlink+delete, 3 unlink, 4 link, 5 clear, 6 replace
  (`splitVals` + `applyRelOps`/`applyM2M`/`applyO2M` in
  `internal/webroutes/callkw.go`).
- **Inverse propagation:** writing a child's inverse many2one (e.g.
  `line.task_id`) marks computes on *both* the old and the new parent —
  `Write` marks before and after the mutation.
- **Reading:** many2one serializes as `[id, display_name]` or `false`;
  one2many/many2many as id lists (`Env.FieldValue`, `orm/relational.go`).
  Display name = the record's `name` field, else `"<model>,<id>"`
  (`Env.DisplayName`) — there is no `_rec_name` customization.

> ✅ **`ondelete` is honored by `Env.Unlink`** (Phase F1): declare it
> with `.OnDelete("cascade"|"set null"|"restrict"|"no action")` (or the
> raw attr). Cascade walks the whole referencing closure (cycle-safe,
> so self-referential subtrees work); restrict aborts before anything
> is deleted; many2many lists pointing at deleted records are cleaned.
> **Locked default when unset:** optional fields → `set null`, required
> fields → `restrict` (a deliberate, documented deviation from Odoo's
> flat default, chosen so required references are never silently nulled).

Environment helpers for relations: `Rec.Follow(field)` (many2one hop) and
`Rec.Rel(field)` (one2many collection) — see §5.2. ⚠️ Both hit the store
per record (no prefetching yet).

## 5. Computed fields and onchanges ⚠️

### 5.1 Computed fields ✅

```go
// src/addons/simple_task/simple_task.go (extract)
Monetary("subtotal").Computed(subtotal, "qty", "price_unit").
    Attrs("currency_field", "currency_id")

func subtotal(r Rec) any { return r.Num("qty") * r.Num("price_unit") }
```

- `Computed(fn, depends...)` registers a compute method named
  `_compute_<field>` and sets `compute`/`store:true`/`depends` attrs.
  The verbose equivalent is a `Methods` entry plus
  `orm.Computed("_compute_x", ...)` attrs (`orm/field.go`).
- The compute function receives a per-record `Rec`; the framework batches
  the call over all dirty ids behind the scenes. The method must return
  `map[int]any` (id → value) internally — the builder wrapper does this
  for you; hand-written compute methods must too (`recompute.go` errors
  otherwise).
- **Dependencies are validated at load:** every dotted path in `depends`
  is resolved against the composed models in `buildDependencyTriggers`;
  typos and missing comodels fail boot. A one2many hop also triggers when
  the child's inverse field is written/created/deleted.
- **Ranked, batched, cascading recompute:** `Flush()` drains pending
  computes in topological rank order (cycles rejected at load in
  `ranking.go`), recomputing dependents only when a value actually
  changed, then runs queued constraints. `Create` enqueues all computed
  fields for the new record; `Write`/`Unlink` enqueue affected records.
- Cross-record example — `simple.category.complete_name` depends on
  `parent_id.complete_name`. Python relies on rank-ordered recomputation
  of the parent first. The Go port instead walks the chain explicitly,
  which is correct regardless of batch state:

```go
func completeName(r Rec) any {
    var parts []string
    seen := map[int]bool{}
    for cur := r; cur.ID != 0 && !seen[cur.ID]; cur = cur.Follow("parent_id") {
        seen[cur.ID] = true
        parts = append([]string{cur.Str("name")}, parts...)
    }
    return strings.Join(parts, " / ")
}
```

❌ Not available: non-stored computes (builder hardcodes stored; engine
always persists), **related fields**, **compute inverses**
([`GAP.md` §3/§6](GAP.md#3-model-definition-semantics-silently-dropped)).

### 5.2 The `Rec` record API

Per-record programming model for computes and builder methods
(`internal/orm/record.go`). All reads go through the store:

| Method | Meaning |
|---|---|
| `Get(field) any` | Raw stored value |
| `Str(field) string` / `Num(field) float64` / `Int(field) int` / `Bool(field) bool` | Typed reads with zero-value fallback |
| `Set(Attrs) error` | Write values to this record (queues recomputes/constraints; flush later) |
| `Label() string` | `name` field, else `"<model>#<id>"` |
| `Rel(field) []Rec` | Records connected through a one2many field |
| `Follow(field) Rec` | Record referenced by a many2one field (zero `Rec` when unset) |
| `orm.Sum(records, field) float64` | Sum a numeric field over records |
| `orm.CountIf(records, keep) int` | Count records matching a predicate |

Access the environment via `r.Env` (`Create`, `Write`, `Search`,
`SearchDomain`, `Read`, `Flush`, … — §12).

### 5.3 Onchanges ⚠️

The `onchange` RPC is dispatched in `callkw.go`: it echoes the submitted
onchange fields, then — if a method named **`onchange_<field_name>`**
exists on the model — invokes it with the submitted values and merges an
`Attrs`/`map[string]any` result into the response. There is no decorator
or builder for registering onchanges; the naming convention is the whole
contract. New-record onchanges run against a synthetic id `0`.
Response `domain`/`warning` are always empty. `simple_task` uses no
onchanges, so treat this path as lightly exercised
([`GAP.md` §6](GAP.md#6-incomplete-within-existing-features)).

## 6. Constraints and business methods ✅

### 6.1 Constraints

Python-style `@api.constrains` are declared with the `Check` builder or
raw `Constrains` entries on `ModelDef`:

```go
// builder style
Define("simple.task.line").Fields(...).Check(
    func(r Rec) error {
        if r.Num("qty") < 0 { return orm.NewUserError("Quantity must be >= 0") }
        return nil
    }, "qty")

// verbose style (base module): Constrains: []orm.Constraint{
//     {Fields: []string{"new_password", "confirm_password"},
//      Method: "_check_password_confirmation"}}
```

Constraints watching a written field are queued on `Create`/`Write`,
and run at the end of `Flush` — after computes settle, so constraints on
stored computed fields see final values. A constraint error aborts the
flush; at the RPC layer the surrounding transaction rolls back.
`orm.NewUserError(format, args...)` builds the user-facing error type
(mirroring Odoo's `UserError`/`ValidationError`).

✅ UNIQUE constraints exist (Phase F1): declare with
`ModelDef.Unique: []UniqueConstraint{{Fields: []string{"name"}}}` or
builder `.Unique("name")` / `.UniqueOn("a","b")`. Enforced by the engine
in `Create`/`Write` with SQL semantics — archived (`active=false`)
records still block duplicates, empty fields skip the check (NULLs
distinct). ⚠️ Engine-level scan only (no DB index guarantee under
concurrent transactions yet). CHECK-style SQL constraints still do not
exist — use `Check` above ([`GAP.md` §6](GAP.md#6-incomplete-within-existing-features)).

### 6.2 Methods: layers and `Super()`

Every method name maps to an ordered chain of layers (oldest module
first). A layer is `func(c *Call, args ...any) (any, error)`; call
`c.InvokeSuper(args...)` to delegate to the next-older layer — the
equivalent of Python's `super()`. Dispatch from Go code is
`env.Invoke(model, ids, method, args...)`; from the web client, any
registered method is reachable via `call_kw`/`call_button` (§12).

Builder sugar (`internal/orm/model_builder.go`):

| Builder | Effect |
|---|---|
| `Action(name, func(Rec) error)` | Register a record-wise action method (returns `true` on success) |
| `Transition(name, to, from...)` | State-machine helper: errors with `UserError` unless the `state` field is in `from`, then writes `state = to` |
| `Before(name, func(Rec) error)` | Wrap an existing method: run per-record before it (falls back to `InvokeSuper` when no inner layer exists) |
| `After(name, func(Rec) error)` | Wrap an existing method: run it, then the per-record function on success |
| `Check(fn, fields...)` | Register a constraint (above) |

For anything else, write the `Methods` map directly — e.g. `base`'s
`change.password.own` wizard and `res.users` preference methods are
plain `Methods` entries (`internal/addons/base/base.go`).

`Call` context (`orm/registry.go`): `Env`, `Model`, `IDs`;
`c.FieldValue(field)`/`c.Get(field)` read the first record's field;
`c.InvokeSuper(args...)` delegates.

## 7. Views, actions, and menus ✅

Views and actions are **stock Odoo XML** — `simple_task`'s
`views/simple_task_views.xml` is the Python file unchanged (list, form,
search, kanban, calendar, pivot, graph views; 4 `act_window` actions;
menu items). What the framework does with it:

- **Seeding:** view/action/menu records are installed at boot from the
  addon's manifest `data` files via the generic loader (§8); the
  framework `base` metadata (admin, Users action/menus/views) is seeded
  in Go in `webroutes/seed.go` with stable `base.*` xmlids.
  `ir.ui.view.arch` content is stored in the model's `arch_base` field.
- **`get_views`** composes the ancestor chain plus descendant xpath
  extensions in priority order (or an explicit view's chain, falling back
  to a generated arch). Supported xpath subset: `//tag`,
  `//tag[@attr='v']`, `/a/b/tag` steps, `[n]` predicates; positions
  `append`, `prepend`, `before`, `after`, `replace`, `attributes`
  (`internal/webroutes/views.go`).
- **Actions:** `/web/action/load` handles **`ir.actions.act_window`
  only**. `domain`/`context` stored on the action are accepted only when
  empty (`""`, `"[]"`, `"{}"`) — non-empty Python expressions return an
  explicit error (by design, [`GAP.md` §8](GAP.md#8-by-design-exclusions-locked-constraints-not-defects)).
  `ir.actions.client` records exist in `base` for the preferences flow;
  `act_url`/`act_server`/`act_report` are not generically loadable.
- **Menus** come from `ir.ui.menu` records via `load_menus`. There is no
  group-based menu filtering yet (§9).

Widgets, stat buttons, and view attributes (`<field name="x" widget="…"
options="…"/>`) are client-side OWL behavior and work as in Odoo —
provided the referenced methods/fields exist server-side.

❌ Modules cannot yet add their own JS/CSS (custom widgets, client
actions): bundles are hardcoded from the `web` module
([`GAP.md` §7](GAP.md#7-what-a-module-cannot-ship-yet)).

## 8. Module data ✅

At boot, after the registry loads, the server loads each installed
module's manifest `data` files, then its `demo` files, in listed order
(`loadManifestData` in `cmd/server/main.go`, via
`orm.LoadDataFile` in `internal/orm/data_loader.go`). Both lists load
every boot today (demo gating is a deferred decision — see
[`FRAMEWORK_PLAN.md`](FRAMEWORK_PLAN.md)); rebooting is how data changes
apply, consistent with the no-dynamic-features rule.

### 8.1 XML data files

Supported elements: `<odoo>` and `<data>` wrappers, `<record>`,
`<menuitem>`, `<template>`. `noupdate="1"` on `<odoo>` or `<data>`
means: create records that don't exist yet, skip those that do.

- **Upsert by xmlid:** a `<record id="x">` in module `m` owns xmlid
  `m.x`. First boot creates it and registers the xmlid; later boots
  **update written fields in place** (same id) — edit the XML, reboot,
  done. Records without an `id` are always created.
- **Field values:** literal text (converted by field type), `ref="xmlid"`
  (bare ids resolve in-file, then in the module namespace, then as full
  xmlids), view `arch` (stored into `arch_base`), and a **restricted
  `eval` grammar** — lists/tuples, dicts with string keys, numbers,
  strings, `True`/`False`, and `ref('…')` calls only. No operators,
  names, or arbitrary calls (deliberately not Python evaluation).
  X2many eval commands: many2many `0` (create+link), `4` (link),
  `6` (replace); one2many `0` (create via inverse), `4` (link). On
  **update**, one2many creates are not replayed (they would duplicate
  children); many2many links merge, `6` replaces.
- `<menuitem id name parent action sequence web_icon/>` upserts
  `ir.ui.menu` the same way; `action` resolves to the target record and
  is stored as `"<model>,<id>"`.
- `<template>` requires an `ir.template` model (mail phase, F6) —
  currently an explicit error. `<asset>` and `<function>` tags are
  explicit errors too (per-addon assets are F5; dynamic code execution
  is by design excluded).

### 8.2 CSV data files

Odoo convention: **the filename is the model**
(`security/ir.model.access.csv` → `ir.model.access`,
`data/dl.tag.csv` → `dl.tag`). Header is `id` plus field columns;
`:id`/`/id` suffixed columns resolve external ids. Values convert by
field type; empty cells leave the field untouched. Rows upsert by
xmlid like XML records. (Refs like `model_simple_task` need `ir.model`
rows + model xmlids — those arrive with the F3 security work; the
loader itself is model-agnostic.)

### 8.3 External IDs and import

Xmlids live in `ir.model.data` (`module`, `name`, `model`, `res_id`,
`complete_name`), unique on `(module, name)` — enforced by
`RegisterXMLID`'s upsert logic plus a best-effort PG unique expression
index at schema init. Deleting a record cleans up its xmlid rows
(orphan cleanup in `Env.Unlink`). Go-seeded framework records get
stable ids too (`base.action_res_users`, `base.view_users_tree`,
`base.module_<name>`, … in `webroutes/seed.go`).

Lookups: `env.XMLIDLookup("mod.name")`, `env.EnsureXMLID(model, id)`
(creates a `__export__.*` xmlid when missing, used by export).
`env.RegisterXMLID(module, name, model, id)` upserts a binding.

**Import by external id:** `env.UpsertByXMLID("mod.name", model, vals)`
creates-or-updates by xmlid (also exposed over HTTP as
`POST /web/import/load_records` with JSON-RPC params
`{"records": [{"xmlid", "model", "values"}, …]}`, one transaction,
returns `{"ids": {xmlid: id}}`). The OWL CSV import wizard
(`/web/import/upload` + commit) is not implemented.

## 9. Security — current state ❌

> ⚠️ **Read this before shipping a module.** There is **no ACL or
> record-rule enforcement today.** Any authenticated user can call any
> method on any model. Do not rely on menus, groups, or view visibility
> for security. Full picture: [`GAP.md` §5](GAP.md#5-security-platform-absent).

What exists:

- **Sessions/login:** pbkdf2 password hashing (`internal/auth`), Redis-backed
  sessions with sid rotation and CSRF, password-fingerprint invalidation.
  Session endpoints: `/web/session/authenticate|get_session_info|destroy|logout`
  (Odoo 19 shapes).
- **Entry points:** `GET /` (bare root, `handleRoot` catch-all in
  `webroutes/server.go`) delegates to the web-client handler — 303 to
  `/web/login` when unauthenticated, app shell when authenticated (same
  as `/web` and `/odoo`). Unmatched paths still return 404.
- **`has_group` RPC:** stub — returns true iff the user's login is
  `admin`. There is no `res.groups` model to declare groups in.
- **Field hiding:** `password` on `res.users` is excluded from
  `fields_get`/serialization by name; `active=false` users cannot log in.

Not available: `ir.model.access` checks, `ir.rule` record rules,
`sudo()`/`check_access()` for module code, multi-company rules, group
filtering of menus/views.

## 10. Inheritance and mixins ⚠️

Odoo's three inheritance mechanisms map onto Kisbook as follows:

| Odoo | Kisbook | Status |
|---|---|---|
| Extension `_inherit = "existing.model"` (add fields/methods) | `ModelDef{Name: "", Inherit: ["existing.model"]}` or builder `Extend("existing.model")` | ✅ |
| Prototype inheritance `_name = "new.model"; _inherit = ["mixin"]` (fields+methods copied underneath) | `Define("new.model").Mixin("mixin", …)` — parent fields/methods are copied under the new model's layers (`inheritMixin`) | ✅ |
| Classical Python inheritance (subclassing a model class) | N/A — method layer chains with `InvokeSuper` (§6.2) are the mechanism | ✅ (by design) |
| Delegation `_inherits = {"parent.model": "parent_id"}` | No representation in `ModelDef` | ❌ |

Field-level composition across modules (from `LoadRegistry`):

- **Partial redefinition:** setting only some attrs on an existing field
  overrides just those (`mergeFieldDefinition`); empty `Type` keeps the
  existing type.
- **`selection_add`** appends values instead of replacing the selection.
- **Unknown-field safety:** creating/writing a field the composed model
  doesn't have is an error, so typos in dependent modules surface early.

Available framework mixins today: **none with behavior.** In particular
there is no `mail.thread` (hence no chatter, tracking pipeline, or
activities): `Tracked()` sets a `tracking` attr that nothing reads.
Transient (wizard) models are plain models — `base`'s
`change.password.own` works as a normal model whose records persist;
there is no transient lifetime/vacuum semantics
([`GAP.md` §6/§7](GAP.md#6-incomplete-within-existing-features)).

## 11. Interacting with other modules ✅

- **Dependencies:** `Module.Depends` is topologically sorted at boot;
  cycles and unknown modules are boot errors. Install order = dependency
  order, so extensions always compose on top of the models they extend.
- **Available `base` models** (`src/internal/addons/base/base.go`):
  `res.users` (login, name, lang, tz + stored-computed `tz_offset`,
  company, active, avatar/image fields, email, phone, signature),
  `res.company` (name, currency ref), `res.currency` (name, symbol,
  active), `ir.model`, `ir.model.data`, `ir.module.module`,
  `ir.ui.view`, `ir.ui.menu`, `ir.actions.act_window`,
  `ir.actions.client`, `ir.exports`/`ir.exports.line`, plus the
  `change.password.own` wizard and `res.users` preference methods
  (`action_get`, `preference_save`, `preference_change_password`).
  Contacts/partners (`res.partner`) are deliberately **not** in `base` —
  they belong to a future addon, as does `sale`.
- **Cross-module references in Go code:** use `env.XMLIDLookup` for
  data-defined records, `env.Search`/`env.SearchDomain` for queries,
  and cross-model computes via dotted `@depends` paths
  (e.g. `"parent_id.complete_name"`) — validated at load.
- **Cross-module references in XML data:** `ref="base.user_admin"` style
  xmlids resolve through the xmlid registry / seed refs (§8).

## 12. RPC surface relevant to module authors ✅

All traffic goes through `call_kw` (and its path-style variant) plus
`call_button`, dispatched in `internal/webroutes/callkw.go`. Each call
runs in one transaction: commit on success, rollback on error — including
constraint failures during `Flush`.

Methods dispatched by name (anything else falls through to a registered
model method, invoked with the remaining args):

`search`, `search_count`, `search_read`, `read`, `create`, `write`,
`unlink`, `fields_get`, `name_get`, `name_search`, `default_get`,
`onchange`, `get_views`, `load_menus`, `copy`, `web_search_read`,
`web_read`, `web_save`, `web_save_multi`, `web_name_search`,
`name_create`, `web_read_group`, `formatted_read_group`,
`formatted_read_grouping_sets`, `has_group` (stub, §9).

Domain syntax: prefix operators `& | !` (implicit AND across leaves) and
leaf operators `=`, `!=`, `<`, `<=`, `>`, `>=`, `in`, `not in`, `like`,
`=like`, `ilike`, `=ilike`, `not like`, `not ilike`, `child_of`,
`parent_of`; dotted field paths traverse many2one/one2many
(`env.SearchDomain`, `orm/domain.go`). Evaluation is fetch-and-filter in
Go over the JSONB store — correct, but not SQL-pushed-down.

`fields_get` notes for authors: `string` defaults to the title-cased
field name (§3.3); `selection` is normalized to `[value, label]` pairs;
`domain` is always `[]`; numeric fields report `aggregator: "sum"`.
Searches exclude archived (`active=false`) records by default; pass
RPC context `{"active_test": false}` (or set `Env.IncludeArchived` in
Go) to include them — direct `read` by id always works.
`default_get` returns field defaults (calling `DefaultFn` values) — it
does **not** honor context `default_<field>` entries
([`GAP.md` §3](GAP.md#3-model-definition-semantics-silently-dropped)).
`copy` duplicates non-computed fields with a `" (copy)"` name suffix
(ignoring `copy=False`).

Registering a custom method is just adding it to the model's `Methods`
map (§6.2); the web client can then call it by name via `call_button`
with record ids as context. Return an `Attrs` dict/`true` from
button-style actions, mirroring Odoo action dicts where needed —
`act_window_close` handling is built into the dispatch layer.

## 13. Testing your module ✅

There is no Odoo-style `TransactionCase`. Module tests are ordinary Go
tests: build a registry from `base` + your module, run against the
in-memory store, assert on the engine:

```go
// src/addons/simple_task/simple_task_test.go (trimmed)
func testEnv(t *testing.T) *orm.Env {
    reg, err := orm.LoadRegistry(map[string]*orm.Module{
        "base": base.Module(), "simple_task": Module(),
    }, []string{"base", "simple_task"})
    if err != nil { t.Fatal(err) }
    return orm.NewEnvironment(reg)
}

func TestComputes(t *testing.T) {
    env := testEnv(t)
    proj, err := env.Create("simple.project", orm.Attrs{"name": "P1"})
    // ... create task/lines ...
    if err := env.Flush(); err != nil { t.Fatal(err) }
    if got := env.Read("simple.project", proj, "task_count"); got != 1 {
        t.Fatalf("task_count = %v, want 1", got)
    }
}
```

`simple_task_test.go` also covers seed idempotency (seed twice, counts
unchanged; xmlids resolve). Store/session integration tests run against
local PostgreSQL/Redis. Run everything with `go test ./...` in `src/`;
keep `go vet ./...` clean.

## 14. Appendix: API reference

### 14.1 Field builders (`orm/field_builder.go`)

Constructors: `Str`, `LongTextBuilder`, `Number`, `Whole`, `Bool`, `Day`,
`Time`, `Pick`, `PickL`, `Ref`, `Many`, `Many2Many`, `Binary`, `Image`,
`Monetary`. Chainable modifiers: `Required()`, `Tracked()` (⚠️ metadata
only), `String(label)`, `Help(text)`, `OnDelete(action)`, `Default(v)`,
`Attrs(pairs...)`, `Computed(fn func(Rec) any, depends...)`. Selection
options are `orm.SelectionOption` values built with `Opt(value, label)`.

Verbose constructors (`orm/field.go`): `Char`, `Float`, `Integer`,
`LongText`, `Boolean`, `Date`, `Datetime`, `Selection`,
`SelectionPairs`, `Many2one`, `One2many`, plus
`Computed(method string, depends ...string) Attrs` and the generic
merge helper `With(attrs, pairs...)`.

### 14.2 Model builders (`orm/model_builder.go`)

`Define(name)`, `Extend(name)`, `Mixin(names...)`, `Fields(...)`,
`Description(s)`, `Order(s)`, `Unique(field)` / `UniqueOn(fields...)`,
`Action(name, fn)`, `Transition(name, to, from...)`, `Before(name, fn)`,
`After(name, fn)`, `Check(fn, fields...)`, and module assembly via
`Addon(name, depends, builders...)`. (`Check` auto-names its method
`_check_<n>` from a package counter.)

### 14.3 Environment (`orm.Env`, `orm/registry.go` + siblings)

Construction: `NewEnvironment(reg)` (in-memory store),
`NewEnvironmentWithStore(reg, store)`. Fields: `Reg`, `Store`, `UID`
(current user id for audit stamps; 0 = system), `IncludeArchived`
(false = searches hide `active=false` records; RPC context
`active_test=false` sets it).

| Method | Purpose |
|---|---|
| `Create(model, Attrs) (int, error)` | Insert with defaults/`DefaultFn`, audit stamps; validates required/selection/UNIQUE before insert; queues computes+constraints |
| `Write(model, ids, Attrs) error` | Update fields; validates before any write; marks dependents before+after; queues constraints |
| `Unlink(model, ids) error` | Delete with `ondelete` closure (§4: cascade/set null/restrict, m2m cleanup); queues dependent recomputes |
| `Flush() error` | Drain ranked recomputes (cascade on change), then constraints |
| `Search(model, field, val) []int` | Equality lookup, ascending ids (store-level; includes archived) |
| `SearchDomain(model, domain) ([]int, error)` | Full domain evaluation (§12 operators); excludes archived unless `IncludeArchived` |
| `OrderIDs(model, ids, order string)` | Sort ids by an Odoo order string (`"name desc, id"`) in place; empty order falls back to the model's `_order` |
| `Read(model, id, field) any` | One field value (`nil` when absent) |
| `AllIDs(model) []int` | All ids of a model, ascending |
| `FieldValue(model, id, field) (any, error)` | API-visible value (m2o → `[id, name]`/`false`; x2many → ids) |
| `DisplayName(model, id) string` | `name` field, else `"<model>,<id>"` |
| `Invoke(model, ids, method, args...) (any, error)` | Method-layer dispatch (`call_kw` equivalent) |
| `SeedRecord(model, id, Attrs)` | Direct store insert (tests/fixtures; bypasses engine) |
| `NextSeq(code) int` | Next value of a named business sequence (store-backed) |
| `XMLIDLookup(xmlid) (model string, resID int, ok bool)` | Resolve `"module.name"` |
| `RegisterXMLID(module, name, model, resID) error` | Upsert an external id |
| `EnsureXMLID(model, resID) (string, bool)` | Existing xmlid, or create `__export__.*` |
| `UpsertByXMLID(xmlid, model, vals) (int, error)` | Create-or-update by external id (§8.3) |
| `LoadDataFile(env, module, path, content)` (package func) | Load one XML/CSV data file with xmlid upsert + flush (§8) |

Also: `orm.Clock() string` (current UTC timestamp),
`orm.DefaultFn func(e *Env) any`, `orm.NewUserError(format, args...)`.

### 14.4 Call and Rec

`Call{Env, Model, IDs}`: `FieldValue(field)`/`Get(field)` (first record),
`InvokeSuper(args...)`.

`Rec{Env, Model, ID}`: `Get`, `Str`, `Num`, `Int`, `Bool`, `Set`,
`Label`, `Rel`, `Follow`; package helpers `Sum`, `CountIf` (§5.2).

### 14.5 Store interface (`orm/store.go`)

```go
type Store interface {
    Get(model string, id int) (Attrs, bool)
    Put(model string, id int, vals Attrs) error
    Delete(model string, id int) error
    Search(model, field string, val any) []int
    All(model string) map[int]Attrs
    NextID(model string) (int, error)
    NextSeq(code string) (int, error)
}
```

Implementations: in-memory (`orm.NewMemoryStore`, tests) and PostgreSQL
JSONB (`internal/store`; each RPC runs in one transaction).

### 14.6 Registry introspection

`Registry.Dump(model) string`, `PrintModel`, `PrintTriggers`,
`RankedFields(prefix)`, `Model.FieldOrder`, `Model.MethodChain(method)`,
`Model.Constraints()` — handy in tests and boot diagnostics.

## 15. Not yet — and by design

- **Not yet (planned gaps):** ACLs/record rules (F3), related/
  inverse/non-stored computes and `_parent_store` parity (F4),
  attachments (F5), reports/cron/bus/mail mixins (F6) — see
  [`FRAMEWORK_PLAN.md`](FRAMEWORK_PLAN.md) for the phased plan and
  [`GAP.md`](GAP.md) for the full gap list with priorities. (Manifest
  data loading, `_order`/labels, and `ondelete` landed in F1–F2.)
- **By design (locked, `AGENTS.md`):** single database; no dynamic
  module loading (reboot to change the set); no Python evaluation
  anywhere — server-action code, stored domain/context, cron code, and
  QWeb evaluation return explicit errors instead of being executed.
  Discuss before changing any of these.

---

_Last verified against the tree at commit `777cfb6` plus the uncommitted
F1/F2 changes (2026-12-28). If a snippet here and the code disagree, the
code wins — please fix the doc._
