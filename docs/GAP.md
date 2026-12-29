# Kisbook — module-development gap analysis

_Generated from a comparison of the Odoo 19.0 developer documentation
(<https://www.odoo.com/documentation/19.0/developer.html>) against the
Python `simple_task` reference (`odoo19_clean/addons/simple_task/`) and the
Go port (`src/addons/simple_task/`, `src/internal/orm/`,
`src/internal/webroutes/`, `src/cmd/server/main.go`) at commit `777cfb6`
plus the then-uncommitted working tree. Line references are to that tree;
prefer the symbol names if lines have drifted._

**Scope:** gaps that block *writing business modules* in Kisbook today.
Deferred post-MVP items from `TODO.md` (realtime bus, cron workers,
import-by-external-id) are included only where they block module authoring.
For what *does* work, see [`develop.md`](develop.md). Locked design
exclusions (single database, no Python `eval`, reboot to change modules —
`AGENTS.md`) are listed separately in §8 so they are not counted as defects.

> **Status update — Phase F2 implemented (2026-12-28, see
> [`FRAMEWORK_PLAN.md`](FRAMEWORK_PLAN.md)):** generic manifest-driven
> XML/CSV data loader with xmlid upsert-on-change + `noupdate`,
> discovery-driven install list and boot seeding (handwritten wiring in
> `main.go` and the bespoke `simple_task/views.go` seeder deleted),
> xmlid hygiene (orphan cleanup on unlink, best-effort PG unique index,
> stable xmlids for `SeedMetadata` records), import-by-xmlid
> (`Env.UpsertByXMLID` + `POST /web/import/load_records`). Demo files
> still load every boot (gating deferred). `<template>` data needs an
> `ir.template` model (F6); `<asset>` data is an explicit error until
> F5. See the F1 note below for the earlier fixes.
>
> **Status update — Phase F1 implemented (2026-12-28, see
> [`FRAMEWORK_PLAN.md`](FRAMEWORK_PLAN.md)):** `ondelete` semantics
> (locked default: optional→set null, required→restrict), server-side
> `required`/selection validation, `active` search filtering
> (RPC `active_test=false`), engine-level UNIQUE constraints, `_order`
> default + `_description`, `String()`/`Help()` builders, selection
> labels (`PickL`/`Opt`, canonical `[]SelectionOption`) are **fixed**.
> Sections below are kept as the pre-F1 analysis; F2+ items remain open.
> Still open from F1's neighborhood: `_parent_store` maintenance,
> non-stored/related/inverse computes (F4), env-dependent defaults
> (`env.user`, company currency), context `default_<field>`.

## Summary

| Pri | Item | § |
|---|---|---|
| P0 | No security platform: no `res.groups`, no ACL checks, no record rules, no `sudo()`/`check_access()` | §5 |
| P0 | No `ondelete` semantics — `Unlink` orphans referencing records | §3 |
| P0 | No manifest-driven data loading; seeding is hand-written Go per addon and never updates existing records | §4 |
| P0 | Addon wiring hardcoded in `cmd/server/main.go` (import + install list + `Seed` call) | §4 |
| P1 | Model metadata lost: `_order`, `_description`, `string=` labels, selection labels, `index` | §3 |
| P1 | Env-dependent defaults dropped (`env.user`, company currency); context `default_<field>` ignored | §3 |
| P1 | `_parent_store` not maintained (`parent_path` declared, never populated) | §3 |
| P1 | No non-stored computes, related fields, or compute inverses in the builder | §3, §6 |
| P1 | `active` archiving not honored by search; `required` not validated server-side | §3 |
| P1 | No SQL/UNIQUE constraints | §6 |
| P2 | Dropped artifacts: security CSV, QWeb PDF report, binary attachment storage/serving | §2 |
| P2 | No per-addon assets, HTTP controllers, reports, behaviour mixins (`mail.thread`…), CSV data loader, i18n `.po`, field types `html`/`json`/`reference`/`properties` | §4, §6, §7 |

---

## 1. Method

The developer docs page is an index. The features a module author is
expected to use come from: *Server framework 101* Ch.1–15 (architecture,
models/fields, security intro, views, relations, computes/onchanges,
actions, constraints, inheritance), *Define module data*, *Restrict access
to data*, *Mixins*, *Build PDF Reports*, *Write importable modules*, and
the ORM / Data Files / Actions / Manifests reference. Each feature below
was checked against (a) what Python `simple_task` actually uses and
(b) what the Go framework actually implements (reading the code, not the
README).

`simple_task` itself is a good probe: its views (`views/simple_task_views.xml`,
423 lines) and demo data (`data/demo_data.xml`, 136 lines) ported
**byte-identical**, and its five models ported with small losses (§3). The
gaps are therefore mostly in the platform *around* a module, not in the
module content.

## 2. Artifacts dropped outright

| Python artifact | Go status |
|---|---|
| `security/ir.model.access.csv` — 5 ACL rows (`base.group_user`, full CRUD on all five models) | Not ported. No `security/` directory exists, and there is no ACL engine to consume the file (§5). |
| `report/simple_task_report.xml` — QWeb template (`t-call`, `t-foreach`, `t-field`) + `ir.actions.report` (`qweb-pdf`) | Not ported. The Go codebase has no `ir.actions.report` model handling, no server-side QWeb rendering, no PDF generation. |
| `photo`, `document` — `fields.Binary(attachment=True)` (image widget, attachment download) | Declared as bare `Binary("photo")`/`Binary("document")` stubs; `simple_task.go` comments *"Binary attachments storage is deferred"*. `/web/image` serves a placeholder PNG (`webroutes/misc.go`); there is no `/web/content` route and no attachment store. |

## 3. Model-definition semantics silently dropped

The builder DSL in `src/addons/simple_task/simple_task.go` drops the
following Python declarations. "Framework" means no Go declaration can
express it today; "module" means the framework could express it but the
port doesn't.

| Python declaration | Status | Evidence |
|---|---|---|
| `_order` (`complete_name`, `name`, `id desc`, `id`) | **Framework.** `ModelDef` has no order field (`orm/registry.go`, `ModelDef{Name, Inherit, Fields, Methods, Constrains}`). `Env.OrderIDs` exists for explicit `order=` kwargs in search, but there is no per-model default, so default listing order diverges from Python. | `registry.go` `type ModelDef`; `domain.go` `OrderIDs` |
| `_description` and field `string=` labels ("Responsible", "Assignee", "Color Index", "Full Name", "Estimate (hours)"…) | **Framework (builder).** No `String()`/`Help()` builder methods. `fields_get` honors a `string` attr if set via `Attrs(...)` (`webroutes/callkw.go` `fieldsGet`), falling back to camel-splitting the field name (`fieldTitle`). `simple_task` sets none. | `orm/field_builder.go`; `callkw.go` `fieldsGet`/`fieldTitle` |
| Selection labels `[("on_hold", "On Hold")]` | **Framework (builder).** `Pick(...)` takes values only; `selectionPairs` emits `[value, value]`, so the UI shows `on_hold`. (Pairs work if set via raw `Attrs`.) | `field_builder.go` `Pick`; `callkw.go` `selectionPairs` |
| `ondelete=` (`cascade` on category.parent and line.task; `set null` on task.project) | **Framework, correctness.** No `ondelete` handling anywhere in `orm/`. `Env.Unlink` (`recompute.go`) deletes the row and queues recomputes — referencing many2one values are left dangling and one2many children orphaned. The one `ondelete` in the tree (`ir.exports.line.export_id` in `base`) is set but never read. | `recompute.go` `Unlink`; grep `ondelete` in `src/internal` |
| `index=True` (parent_id, parent_path, project_id, task_id) | **Module/framework.** Not recorded. Mostly moot under generic JSONB storage, but the metadata is not even preserved for `fields_get`/introspection. | — |
| `default=lambda self: self.env.user` (`user_id` on project and task) | **Module.** The framework supports callable defaults — `orm.DefaultFn func(e *Env) any` (`sequences.go`), applied in `Create` (`recompute.go`) and `default_get` (`callkw.go`). The port declares bare `Ref("user_id", ...)` with no default, and there are no ready-made helpers (current user / company currency). | `simple_task.go`; `sequences.go` `DefaultFn` |
| `default=lambda self: self.env.company.currency_id.id` (line `currency_id`) | **Module**, same as above: dropped. | `simple_task.go` |
| Context defaults (`default_<field>` in context) | **Framework.** `default_get` only reads field `default` attrs; context values are ignored. | `callkw.go` `defaultGet` |
| `_parent_store = True` + `parent_path` maintenance (category) | **Framework.** `parent_path` is declared (`Str("parent_path")`) but never populated — its declaration is the only occurrence in the Go tree. `complete_name` works only because the Go compute walks the parent chain manually via `Rec.Follow` (the code comment admits the workaround). Ordering by `complete_name`, `child_of` domains over `parent_path`, and category reparenting all diverge. | `simple_task.go` `completeName`; grep `parent_path` |
| `store=False`-style computes (Python `task_count` is a non-stored compute) | **Framework (builder).** `Computed()` hardcodes `"store": true` (`field_builder.go`). The recompute engine always writes computed values back to the record (`recompute.go` `recompute`), so even a hand-set `store:false` would only change `fields_get` advertising (`store`/`groupable`/`sortable`), not storage behavior. | `field_builder.go` `Computed`; `recompute.go` |
| Related fields, compute inverses (docs: *Write importable modules*) | **Framework.** No `related` attr handling anywhere; no inverse-compute contract. `inverse` exists only as the one2many inverse-field name. | grep `related` in `src/internal/orm` |
| `active` archiving semantics | **Framework.** `active` is a plain boolean field. `SearchDomain` never filters inactive records (the only `active` checks are for view records and login). Archived tasks/projects still appear in lists. | `domain.go` `SearchDomain`; grep `active` |
| Server-side `required` validation | **Framework.** `required` is advertised in `fields_get`, but `Env.Create` never checks it — API/RPC creates may omit required fields; only the web client enforces it. | `recompute.go` `Create`; `callkw.go` `fieldsGet` |
| `currency_field=` on `Monetary` | **Metadata only.** Set via `Attrs("currency_field", "currency_id")` in `simple_task` (matching Python), but nothing in `orm/` or `webroutes/` reads it. Monetary formatting/currency handling is whatever the stock client does with the raw number. | grep `currency_field` |
| `attachment=True` on Binary | See §2. | `simple_task.go` |

What *did* port faithfully: field types, `required` flags, literal
defaults (`default=0`, `default="planning"`, …), `selection_add` merge,
partial field redefinition, the three computes (`complete_name`,
`task_count`, `subtotal`) including cross-record `parent_id.complete_name`
dependency, and `Monetary`+`currency_field` declaration shape.

## 4. Manifest, lifecycle, and data loading

Docs reference: *Define module data*, Data Files reference.

### 4.1 Manifest

Python `__manifest__.py` declares `name`, `version`, `summary`,
`category`, `depends`, `data` (ordered file list), `installable`,
`auto_install`, `application`, `license`. Go `manifest.json` is decoded
into `orm.Manifest{Name, Depends, Modules, Package}` — the last two are
Kisbook-specific (Go factory names / informational package path). There is
no `data`/`demo` file list, no version/category/application metadata, and
the `package` field is explicitly informational: factories come from
code registration (`init()` → `RegisterModule`), never from disk.

### 4.2 No generic data loader

Odoo loads every file in the manifest `data` list, in order, at
install/upgrade (XML and CSV). Kisbook has no equivalent:

- `simple_task` seeding is a hand-written Go program (`addons/simple_task/views.go`):
  a bespoke XML tree parser, a natural-key (`name`/`login`) idempotency
  shortcut, and a **restricted eval-literal parser** (lists/tuples, dicts
  with string keys, numbers, strings, `ref('…')` only — deliberately not
  Python evaluation). Views/demo paths are hardcoded constants.
- **Re-running does not update changed data.** When the natural key already
  exists, `seedRecord` returns the existing id without writing the new
  field values. Editing `simple_task_views.xml` and rebooting does nothing;
  you must wipe/recreate records. Odoo upserts by xmlid on upgrade.
  (Xmlid *registration* itself exists — `RegisterXMLID` upserts
  `(module, name) → (model, res_id)` in `ir.model.data` (`orm/xmlid.go`),
  and seeding registers seed ids — but the loader doesn't use xmlids to
  decide updates, and there is no `noupdate` flag: `xmlid.go` documents
  this as a deliberate simplification.)
- **No CSV data loader.** The canonical Odoo use (access rights, long
  simple lists) cannot be expressed as data files.
- **No `<function>`, `search=`, or general `eval=`** in data files
  (e.g. relative dates like `datetime.now().year+1` in demo data). The
  supported subset is: `<record>` with literal/`ref`/restricted-`eval`
  fields, `<menuitem>`, x2many eval commands `4`/`6` (many2many) and `0`
  (one2many create) — all inside `simple_task`'s private parser; `base`
  metadata is seeded by other hand-written Go (`webroutes/seed.go`).
- **No master/demo split.** Demo data is seeded at every boot; there is no
  equivalent of manifest `demo` vs `data` or `--with-demo`.

### 4.3 Installation is hardcoded

`cmd/server/main.go` wires addons in three places:

1. the import (`"kisbook/addons/simple_task"`),
2. the install list — `LoadRegistry(discovered, []string{"base", "simple_task"})`,
3. the seeding call — `simpletask.Seed(newEnv())`.

`DiscoverModulesFromRoots` does scan `./addons` and `./internal/addons`
for `manifest.json`, but *which* modules are installed and *how* their
data is seeded is compiled into `main`. Adding a third addon means
editing `main.go` in all three places. There is no `-i`/`-u` lifecycle,
no module-state transitions (`ir.module.module` exists as a model in
`base` but nothing drives `state`/`latest_version` through
install/upgrade), no `auto_install` resolution, and no lifecycle hooks
(no `post_init_hook`/`pre_init_hook`/uninstall equivalents anywhere in
the tree).

### 4.4 Suggested fix slices

1. Add `data`/`demo` file lists to `Manifest` + a generic loader in
   `orm` (record/menuitem/template/asset tags, CSV for flat records,
   xmlid upsert semantics, `noupdate` attribute) — generalizing the
   parser that currently lives in `simple_task/views.go`.
2. Give `Module` an optional `Seed func(*Env) error` (or data files, once
   1 lands) and drive both install list and seeding from discovery
   instead of `main.go` literals.

## 5. Security platform: absent

Docs reference: *Restrict access to data*, Security reference. This is the
largest single gap (already deferred in `TODO.md`).

- **No `res.groups` model.** `base` defines only `res.users`,
  `res.company`, `res.currency`, `ir.model`, `ir.model.data`,
  `ir.module.module`, `ir.ui.view`, `ir.ui.menu`, `ir.actions.act_window`,
  `ir.actions.client`, `ir.exports`, `ir.exports.line`, and
  `change.password.own`. Groups therefore cannot be declared in data,
  implied, or assigned.
- **No ACL enforcement.** Nothing checks `ir.model.access`
  perm_create/perm_read/perm_write/perm_unlink. `call_kw` dispatch goes
  straight to the engine; any authenticated user has full CRUD on every
  model (the README states this plainly). Default-deny semantics, menu
  visibility by group, and field-level `groups=` visibility do not exist.
- **No record rules.** No `ir.rule` model; `domain_force` is never applied
  in search/read/write/unlink. (Odoo's stored-domain evaluation collides
  with the no-eval rule — a Go implementation needs static/literal
  domains, which is feasible; see §8.)
- **No author-facing security API.** No `Env.Sudo()`, `CheckAccess()`, or
  `HasGroup()`. `Env` carries only `UID` (for audit stamps). The
  `has_group` RPC is a stub: it returns `login == "admin"`
  (`webroutes/callkw.go`), with a comment acknowledging ACLs are deferred.
- **No multi-company machinery.** `company_id` exists only on
  `res.users`. No company-dependent fields, no multi-company record rules
  (the single-database constraint in §8 makes the DB-level part moot, but
  the rule/field machinery is still missing).

## 6. Incomplete within existing features

- **Onchange (docs Ch.8).** The `onchange` RPC exists and dispatches to a
  method named `onchange_<field>` if one is registered (`webroutes/callkw.go`
  `onchange`), but: there is no builder/decorator to register one (authors
  must know the naming convention and hand-write a `Methods` entry);
  new-record onchanges are faked with `ids = [0]`; the response `domain`
  and `warning` are always empty maps. Neither `simple_task` version uses
  onchange, so the path is effectively untested by the battle-test module.
- **SQL constraints (docs Ch.10).** Python-style constraints work
  (`Check()` builder → queued `@api.constrains`, run after computes settle,
  failure rolls back the request transaction). SQL constraints
  (`_sql_constraints` UNIQUE/CHECK) do not exist: no unique enforcement
  anywhere except the xmlid helper's own upsert by `(module, name)`.
- **Compute performance / record cache (ORM reference: prefetching).**
  The builder's `Computed()` wraps a per-record `Rec` function in a loop
  over the batch (`field_builder.go`). `Rec.Follow`/`Rec.Rel` hit the
  store per hop — no prefetching, so `completeName`'s parent-chain walk is
  O(depth) store reads per record. Known Phase-5 TODO (batch relation
  loading / N+1 in nested `web_read`).
- **`fields_get` fidelity.** It always emits `"domain": []` and never emits
  field `domain`/`context` attrs, `groups=` visibility, or `help` text
  (help is hardcoded `""`). Numeric fields get `aggregator: "sum"`;
  `groupable`/`sortable` default to stored-ness. Modules cannot declare
  client-honored field domains today.
- **`copy` semantics.** `rpcCopy` copies all non-computed fields verbatim
  (plus `" (copy)"` name suffix): ignores `copy=False`, copies binary
  references as-is, and does not deep-copy one2many lines with Odoo's
  default-data rules.
- **Transient models.** There is no transient/concrete distinction:
  `change.password.own` is a plain `ModelDef` whose records persist like
  any model's (no vacuum/auto-expiry). Wizard-style modules work, but
  accumulate rows and cannot rely on transient lifetime semantics.
- **Delegation inheritance (`_inherits`).** Extension (`_inherit` same
  model) and prototype mixins (copy fields+methods underneath) work.
  Delegation — holding a parent many2one and proxying its fields — has no
  representation in `ModelDef`.
- **Display names.** `Env.DisplayName` is "the `name` field, else
  `model,id`" (`orm/relational.go`). There is no `_rec_name` equivalent,
  and a custom `name_get` method, if registered, is not consulted by
  `web_read`/`name_search` serialization paths.

## 7. What a module cannot ship yet

| Capability (docs) | Status |
|---|---|
| Custom JS/CSS assets; custom field widgets (Ch.11, JS how-tos) | Asset bundles are a hardcoded transcription of the `web` module (`internal/assets/bundles.go`). There is no way for an addon to contribute files to `web.assets_backend` (no `<asset>` data handling, no scanning of addon `static/` directories). A module cannot ship a custom widget or client action. |
| HTTP controllers (*Write importable modules*, Web Controllers ref) | All routes are hardcoded in `webroutes/server.go`. There is no registry for modules to add routes. |
| PDF/QWeb reports (Ch.14, *Build PDF Reports*) | Absent — see §2. No `ir.actions.report` handling in `action/load` (act_window only), no template rendering server-side. |
| Behaviour mixins — `mail.thread`, activities, rating… (*Mixins* tutorial) | None exist in `base`. `FieldBuilder.Tracked()` sets a `tracking` attr that **nothing reads** (grep: only the setter in `field_builder.go`). No chatter/`message_post`/activity machinery for a module to inherit. |
| Cron / scheduled actions (Actions ref) | Absent (deferred post-MVP in `TODO.md`). Note Go-function crons would *not* violate the no-eval rule; only Python-code crons would (§8). |
| i18n (`.po` files, *Translating Modules*) | No per-module translation loading found in the tree; field labels are untranslatable name-derived strings (§3). The `/web/webclient/translations` endpoint serves the web client's own bundle. |
| Field types `html`, `json`, `reference`, `properties`, `many2one_reference` (ORM ref) | Absent from builders and verbose constructors. Present: `char`, `text`, `integer`, `float`, `boolean`, `date`, `datetime`, `selection`, `many2one`, `one2many`, `many2many`, `binary`, `image`, `monetary`. |
| Module author test framework (*Safeguard your code with unit tests*) | No `TransactionCase`/`HttpCase`/savepoint equivalents — authors write raw Go tests against `Env`. (Fairness note: `simple_task_test.go` covering computes + seed idempotency is *more* than the Python original, which ships no tests.) |
| Server actions, automation rules bound to Python code | Explicit error by design — see §8. |

## 8. By-design exclusions (locked constraints, not defects)

Per `AGENTS.md` / `PLAN.md`, the following are deliberate and should not be
"fixed" without a prior discussion:

- **No Python `eval`/`exec` anywhere.** Consequences: server actions with
  `code` fields, stored domain/context expressions in actions (only
  `""`/`[]`/`{}` accepted; anything else is an explicit error in
  `webroutes/actions.go`), cron `code`, QWeb server-side evaluation,
  general `eval=` in data files, `<function>` data tags calling Python.
  The Go replacements are static composition (xpath view inheritance,
  restricted literal data eval) and Go functions.
- **No runtime module management.** Modules are compiled into the binary
  and composed once at boot by `LoadRegistry`; reboot to change the set.
  (The *hardcoded* wiring in `main.go` on top of that is **not** by
  design — see §4.3.)
- **Single database per server.** The Go server owns its database
  (`kisbook_backend`) and never shares the Python reference DB. Multi-DB
  deployments are out of scope.
- **Generic JSONB storage** (`kisbook_records(model,id,data)`) instead of
  one SQL table per model. This is why `index=True` and SQL constraints
  have no direct meaning today (§3, §6) — implementing them means
  *recording* the intent in metadata and enforcing it in the engine/store,
  not necessarily creating SQL indexes.

## 9. Suggested order of attack

1. **`ondelete` in `Unlink`** (§3) — small, correctness-critical; also
   record `index` intent if cheap.
2. **Manifest-driven data loading + xmlid upsert** (§4) — generalize
   `simple_task/views.go`'s parser into `orm`/`webroutes`, add `data`/`demo`
   lists and CSV; then remove the three hardcoded wirings in `main.go`.
3. **Security platform** (§5) — `res.groups` in `base`, ACL checks in the
   RPC layer, record rules with static domains, `Env` security helpers.
   Largest item; gates any multi-user deployment.
4. **Model metadata parity** (§3) — `_order`, `_description`/`String()`/
   `Help()` builders, selection labels, `parent_path` maintenance,
   `active` filtering, server-side `required` validation, env-default
   helpers (`DefaultCurrentUser`, company currency), context defaults in
   `default_get`.
5. **Compute completeness** (§6) — non-stored computes, related fields,
   inverse computes, batch/prefetch loading.
6. **Platform breadth** (§7, §2) — attachment store + `/web/content`,
   minimal QWeb report rendering, per-addon assets, controller registry,
   `mail.thread` mixin with real tracking consumption, missing field types.
