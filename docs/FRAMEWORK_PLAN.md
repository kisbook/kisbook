# Kisbook — framework plan: what's still missing

_Generated 2026-12-28 from an audit of the framework layer
(`src/internal/orm|store|webroutes|session|assets|config`, `src/cmd/server`,
framework models in `src/internal/addons/base`) against Odoo 19's server
framework. Companion documents: [`GAP.md`](GAP.md) (module-authoring gaps,
verified file-by-file against Python `simple_task`), [`develop.md`](develop.md)
(what exists today), `../TODO.md` (task list), `../PLAN.md` (project report)._

**Locked exclusions are not todos** (see `../AGENTS.md`): single database per
server, no Python `eval` anywhere (server-action/cron code, stored
domain/context expressions), reboot to change the module set.

> **Status:** Phases **F1 and F2 are done** (2026-12-28) — the gap table
> below and the F2 section's original text are the pre-implementation
> snapshot; per-phase ✅ notes record what landed and its deviations.
> F3–F6 remain open (deferred 2026-12-28); F7 done 2026-12-29.

## What's missing, by layer

| Layer | Missing |
|---|---|
| **Registry / model metadata** | `_order`, `_description`, `_rec_name` have no representation in `ModelDef`. Delegation inheritance (`_inherits`) and the transient/concrete model distinction are absent. |
| **Engine semantics** | `ondelete` (cascade/set null/restrict) — `Env.Unlink` deletes the row and orphans referencing records. `active` archiving is not filtered by search. `required` and selection values are not validated server-side. UNIQUE/SQL constraints do not exist. `_parent_store` is not maintained (`parent_path` declared, never populated). Non-stored computes, **related fields**, and **compute inverses** are absent (builder hardcodes `store:true`; the engine always writes computed values back). |
| **Store / performance** ⚠️ | `Env.SearchDomain` iterates `AllIDs(model)`, and `AllIDs` loads **every row's full JSON** via `Store.All` just to obtain ids — every search is a full-table fetch plus Go-side filtering, with no limit/offset pushdown and no JSON indexes beyond `(model)`. `OrderIDs` re-resolves values per comparison. `Rec.Follow`/`Rec.Rel` hit the store per hop (no prefetch/record cache), giving N+1 in nested `web_read`. This is the largest threat to the high-concurrency goal once data grows beyond demo size. |
| **Security / authz** | No `res.groups` model, no `ir.model.access` checks, no `ir.rule` record rules, no `sudo()`/`check_access()`/`has_group()` for module authors (the `has_group` RPC is an `admin`-login stub). `session_info` returns empty `currencies`/`user_settings`. Any authenticated user currently has full CRUD on every model. |
| **Module system / data lifecycle** | `Manifest` has no `data`/`demo` lists and no version/category/application metadata. There is no generic XML/CSV data loader (hand-written `Seed()` per addon; natural-key skip instead of xmlid upsert, so data edits do not apply on reboot); no `noupdate`. `cmd/server/main.go` hardcodes the addon import, install list, and `Seed` call. No lifecycle hooks, `auto_install`, or module-state transitions. Xmlid loose ends: orphan cleanup on unlink, DB unique index on `(module, name)`, xmlids for Go-seeded metadata records, and **import by external ID** (`load`/`_load_records`) are unimplemented (export exists). |
| **Web / RPC completeness** | No import endpoints. No binary attachments (`/web/content` missing; `/web/image` serves a placeholder PNG). `action/load` handles `ir.actions.act_window` only (no `act_url`/`act_client` dispatch; no report/server actions). Stored action `domain`/`context` are rejected unless empty. Onchange has no registration builder, fakes new-record id `0`, and always returns empty domain/warning. `fields_get` always sends `domain: []` and never emits field `domain`/`context`/`groups`/`help`. `copy` ignores `copy=False`. A custom `name_get` is not consulted by serialization paths. |
| **Platform services** | No realtime bus/websocket, no cron workers, no mail/templates, no PDF reports (server-side QWeb subset + rendering), no HTTP controller registry for addons, no per-addon asset contribution (bundles are a hardcoded transcription of the `web` module). |
| **Assets / build** ⚠️ | SCSS compilation shells out to libsass **via the Python reference venv** (`internal/assets` searches upward for `venv/odoo-core/bin/python`) — a runtime dependency on the Python tree Kisbook replaces, with a bootstrap-CSS fallback. The copied web static tree (~49 MB) is untrimmed. |
| **Ops / verification** | No persistent regression harness in-repo (API contract tests vs the Python :8069 reference and headless-browser smoke checks exist only as ad-hoc probes — `../PLAN.md` §3.6). `kisbook_schema_version` exists as a marker but there is no migration story if the store schema evolves. Phase-7 acceptance gates in `../TODO.md` remain unchecked. |

## Ordering rationale

Framework-first, incremental (per `AGENTS.md`), each phase gated by tests
plus a browser/API check on `simple_task` before moving on. Two dependencies
force the sequence:

1. **Security data needs the generic loader** — groups/ACL/record-rule data
   is declared in XML/CSV data files (F3 after F2).
2. **Performance work lands before `sale`** — the first real business module
   must not be built on a full-table-scan search path (F4 before `sale`).

F6 slices are independent of each other; F7 is parallelizable with any phase.

---

## Phase F1 — Engine correctness

Small, correctness-critical, no dependencies.

> ✅ **Done 2026-12-28** with locked decisions: ondelete default
> optional→`set null` / required→`restrict`; archived records included
> only via Odoo context `active_test=false` (`Env.IncludeArchived`);
> UNIQUE includes archived records (SQL parity). Gate evidence:
> `src/internal/orm/validate_test.go` (required/selection/unique/active/
> order/ondelete), `webroutes/f1_test.go`, live RPC gate on a scratch DB
> (labels, default orders, set-null, cascade, archive) — all passing.
> Deviations from this section's original text as implemented: UNIQUE
> is `[]UniqueConstraint{Fields}` enforced engine-level (not `[][]string`
> per-store); error type is `UserError` with constraint name in message.

- [x] **`ondelete` in `Env.Unlink`**: scan the composed registry for referencing many2one fields; apply `cascade` (recursive unlink), `set null` (clear referencing values), `restrict` (error → transaction rollback) before deleting. Default when unset: **optional → `set null`, required → `restrict`** (locked decision, documented in `develop.md` §4).
- [x] **Server-side validation** in `Create`/`Write`: `required` fields must be non-empty (after defaults; computed exempt); selection values must belong to the declared selection.
- [x] **`active` filtering**: `SearchDomain` excludes `active=false` records unless `Env.IncludeArchived` (RPC context `active_test=false`); direct read by id unaffected.
- [x] **UNIQUE constraints**: `ModelDef.Unique []UniqueConstraint` enforced engine-level in both stores, archived records included (SQL parity), empty fields skip.
- [x] **Model metadata parity (cheap wins)**: `ModelDef.Order` applied by search when no explicit `order=` kwarg; `ModelDef.Description`; builder `String()`/`Help()`; `PickL` with `(value, label)` pairs via canonical `[]SelectionOption`.
- [x] **Gate:** new engine tests (unlink cascade/set-null/restrict, required, active, unique, order) + `simple_task` ported to use `_order`/labels/`ondelete` and passing; full `go test ./...` green; live RPC gate on scratch DB passed.

## Phase F2 — Data lifecycle

Unblocks everything authoring-related; prerequisite for F3.

> ✅ **Done 2026-12-28.** Deviations from the original text, as
> implemented: `<template>` loads only when an `ir.template` model is
> registered (explicit error today — mail is F6) and `<asset>` is an
> explicit error until per-addon assets (F5); demo files load every
> boot (gating decision still open, prior behavior preserved); the
> `simple_task` security CSV itself lands with F3 (it needs the
> `ir.model.access` model + model xmlids that F3 introduces — the CSV
> loader is tested generically). Evidence: `src/internal/orm/data_loader_test.go`,
> `webroutes/import_test.go`, live fresh-DB + reboot gate (counts stable).

- [x] **Generic data loader** in the framework (`internal/orm/data_loader.go`, generalized from the former `simple_task/views.go` parser, which was deleted): `<record>`, `<menuitem>`, `<template>` (errors without `ir.template`), `<asset>` (explicit error until F5); **xmlid upsert-on-change** (create-or-write by `(module, name)`, one2many creates not replayed on update); `noupdate="1"` support.
- [x] **CSV loader** for flat records (`:id`/`/id` reference suffixes, filename = model convention) — required for security files.
- [x] **`Manifest.Data` / `Manifest.Demo`** file lists, loaded in order at boot from the addon's discovery `Dir` (demo gating per open decision 2 — currently always load, as before).
- [x] **Discovery-driven boot**: install list = all discovered modules; seeding via `loadManifestData` in `cmd/server/main.go` — hardcoded install list and `simpletask.Seed(...)` call removed (Go import for `init()` registration stays, as designed).
- [x] **Xmlid hygiene**: best-effort PG unique expression index on `(module, name)` for `ir.model.data` rows; orphan-row cleanup in `Env.Unlink`; stable xmlids for Go-seeded metadata records (`SeedMetadata`: `base.module_<name>`, `base.action_res_users`, `base.menu_settings`, `base.menu_users`, view xmlids).
- [x] **Import by external ID**: `Env.UpsertByXMLID` engine API plus `POST /web/import/load_records` endpoint (the OWL CSV import wizard remains unimplemented).
- [x] **Gate:** `simple_task` seeded purely from manifest-listed files (bespoke `Seed` parser deleted); reload updates changed values in place (loader test + fresh-DB/reboot live gate, counts stable); security CSV loading lands with F3 (loader tested generically).

## Phase F3 — Security platform

Needs F2 (groups/ACL/rule data files). Largest phase; gates multi-user use.

- [ ] **Models in `base`**: `res.groups` (implied groups, user membership), `ir.model.access`, `ir.rule`.
- [ ] **ACL enforcement** in the RPC/dispatch layer: `perm_create/read/write/unlink` per model and user groups, default-deny; admin-as-superuser shortcut preserved explicitly.
- [ ] **Record rules**: static literal domains only — parse the stored domain string as a domain AST (never eval); applied in search/read/write/unlink; global + group-rule union semantics per Odoo.
- [ ] **Author API**: `Env.HasGroup(xid)`, `Env.CheckAccess(model, ids, op)`, `Env.Sudo()` (explicit env copy with bypass flag — code-only, never data-triggerable).
- [ ] **Wire the stubs**: real `has_group` RPC; group-filtered `load_menus`; `fields_get` honors `groups=` field visibility; populate `session_info.currencies` and `user_settings`.
- **Gate:** two-user test on `simple_task` mirroring the docs' estate example — agent cannot unlink, manager can; a record rule hides other users' tasks; browser check that menus differ per user.

## Phase F4 — Compute completeness + performance

Must land before the `sale` business module.

- [ ] **Non-stored computes**: builder variant (e.g. `ComputedStored(fn, false, depends...)`); engine computes on read for `store:false` fields instead of writing back (`fields_get` already advertises `store`/`groupable`/`sortable` correctly).
- [ ] **Related fields**: `related="a.b.c"` attribute implemented as a compute over the path, with write-through for stored relations where Odoo allows it.
- [ ] **Compute inverses**: optional inverse method in the computed-field declaration.
- [ ] **`_parent_store` maintenance**: `ModelDef.ParentStore bool` — framework maintains `parent_path` on create/write/unlink/reparent.
- [ ] **Store performance**:
  - `AllIDs` without loading row bodies (key-only query).
  - `SearchDomain` pushdown, first cut: equality/`in` leaves via JSONB `data->` queries, expression/GIN indexes on hot paths, limit/offset applied before loading records.
  - Batch relation loading in `web_read` (one `All(comodel)` per level instead of per-record `Follow`) — closes the known N+1.
  - Prefetch-lite: per-`Env` record cache for `Rec` reads within a request/flush.
- **Gate:** large-seed test (e.g. 10k tasks) asserting `search_read` with nested lines does not degenerate into N+1 loads (count store reads in test); `simple_task` categories carry populated `parent_path`; `task_count` can be declared non-stored.

## Phase F5 — Web/RPC completeness

- [ ] **Onchange hardening**: builder registration (`OnChange(field, fn)`), real `domain`/`warning` responses, proper new-record semantics.
- [ ] **`fields_get` fidelity**: emit field `domain`/`context` attrs, `help` text, `groups=` visibility data.
- [ ] **`copy` semantics**: honor `copy=False`; one2many lines copied with Odoo's default-data rules.
- [ ] **`_rec_name` / `name_get`**: `ModelDef.RecName` honored by `DisplayName`, `name_get`, `name_search`, and serialization.
- [ ] **Binary attachments**: attachment store (`ir.attachment`-style model; storage backend per open decision 3), `/web/content` route, real `/web/image` serving from Binary/Image fields; `simple_task.photo`/`document` round-trip (upload → download).
- [ ] **Action types**: `act_url` and `act_client` dispatch in `action/load`; literal-JSON `domain`/`context` support on `act_window` (static parse — still no eval).
- [ ] **Extensibility contracts**: HTTP controller registry (a `Module` may register routes); per-addon assets (scan addon `static/` directories; `<asset>` data tag or manifest assets key extending `web.assets_backend`).
- **Gate:** browser checklist — photo upload/download on the Task form, onchange-driven field update, custom button method, addon JS widget loads.

## Phase F6 — Platform services (independent slices, any order)

- [ ] **Reports**: minimal server-side QWeb subset (`t-field`, `t-foreach`, `t-if`, `t-call` as used by `simple_task_report.xml`) rendering HTML, then PDF (backend per decision below); `ir.actions.report` handling in `action/load`.
- [ ] **Cron**: Go-function registry only (no `code` eval — by design), `ir.cron` model (schedule, enable, nextcall), PostgreSQL advisory-lock workers so concurrent workers never double-execute.
- [ ] **Realtime bus**: websocket/longpoll endpoint + publish API for modules.
- [ ] **Mail**: `mail.thread` mixin in `base` (`message_post`, and finally *consuming* the `tracking` attribute that `Tracked()` sets today), `mail.activity` basics, template rendering in Go (`ir.template` subset).
- [ ] **i18n**: per-module `.po` loading; translatable field labels (the `string` attribute resolved through the translation table in `fields_get`).
- **Gate per slice:** one demo consumer — e.g. a cron job closing stale tasks; the Task report printing from the form; a chatter post appearing on task creation.

## Phase F7 — Assets/build + ops hardening (parallelizable)

> **2026-12-29: F7 done** (F3–F6 deferred by decision). Detailed study
> and measurements: [`F7_STUDY.md`](F7_STUDY.md). Decisions taken:
> build-time CSS pre-generation; trim `tests/`+`lib/qunit/` approved
> (`lib/ace` kept pending browser verification); harness home
> `scripts/check.sh` + `src/tests/contract`; Chromium installed
> user-locally (`~/opt/kisbook-chrome`, Chrome-for-Testing headless shell).
> Implementation discoveries: sub-bundles (`web._assets_*`) are not
> standalone-compilable — genassets prebuilds top-level bundles only
> and skips the rest (runtime fallback preserved for synthetic/partial
> bundles); a pre-existing panic in the libsass failure-logging slice
> was fixed en route. Full gate green: `scripts/check.sh` →
> `ALL CHECKS PASSED` (fmt, vet, unit, integration-required, genassets
> freshness, live contract vs Python :8069, headless smoke).

- [x] **Remove the Python-venv SCSS dependency**: build-time pre-generation via `cmd/genassets` (embedded `internal/assets/generated/*.css` + manifest; `-check` freshness mode wired into `check.sh`). Server binary verified free of libsass-worker strings (compiler path unreachable from `cmd/server`, stripped by linker); server boots embedded-only from any cwd.
- [x] **Trim copied web static**: deleted `web/static/tests/` (383 files) + `lib/qunit/` — 49 MB → 40 MB, binary 81 MB → 73 MB (incl. generated CSS). `lib/ace` retained pending browser verification (recorded in study).
- [x] **Regression harness in-repo**: `scripts/check.sh` (fmt/vet/unit/integration-required/genassets-freshness/contract/smoke), build-tagged live contract tests in `src/tests/contract/` (Kisbook vs Python reference, read-only Python side, caught real shape bugs in `get_views`/`load_menus` calls during bring-up), `scripts/smoke.sh` headless-Chromium smoke.
- [x] **Store schema evolution**: `kisbook_migrations` runner in `internal/store` (advisory-locked, baseline v1 retrofits legacy DBs, fail-fast on newer-than-binary DBs, JSONB rewrite helper for future backfills); policy documented in `migrations.go`.
- [x] **Gate:** fresh-clone-style boot verified (embedded-only provider, no venv needed at runtime; binary strings check), harness green via `scripts/check.sh` run (ALL CHECKS PASSED, 2026-12-29).

---

## Open decisions (needed before the indicated phases)

1. **Record-rule and action domains** (F3/F5): accept *literal domain JSON only*? (Recommended — fits the no-eval rule; stored domains are parsed as ASTs, never evaluated.)
2. **Demo data gating** (F2): seed always (today), only on fresh database creation, or behind a config key in `console.conf`?
3. **Attachment storage** (F5): bytes in PostgreSQL (`bytea`/JSONB) vs filesystem filestore directory?
4. **SCSS strategy** (F7): pure-Go compiler (new dependency, possible fidelity gaps vs libsass) vs build-time pre-generation (no runtime Python, but CSS changes need a rebuild step)?
5. **Cron/bus scope** (F6): in MVP+ scope, or firmly deferred until after `sale`?

## Explicitly out of scope

- Multi-database support (single database per server is locked).
- Python-evaluated features: server actions with `code`, cron `code`, stored
  Python domain/context expressions, QWeb server evaluation, automation
  rules bound to Python. Go-function equivalents are the sanctioned path
  (see F5/F6).
- Runtime module install/uninstall (reboot to change the set is locked);
  F2 removes the *hardcoded* wiring, not the reboot model.
