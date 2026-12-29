# F7 study — assets/build + ops hardening (detailed)

_Study date: 2026-12-28. **Status: implemented 2026-12-29** — decisions
taken were pre-generation, trim approved, `scripts/check.sh` +
`src/tests/contract`, Chromium installed user-locally
(`~/opt/kisbook-chrome`). Full gate green (`ALL CHECKS PASSED`).
Discovered during implementation: sub-bundles are not
standalone-compilable (genassets prebuilds top-level bundles, skips
sub-bundles); a pre-existing panic in libsass failure logging was fixed;
server binary verified free of libsass-worker strings. Scope: Phase F7 of [`FRAMEWORK_PLAN.md`](FRAMEWORK_PLAN.md)
only. **F3 (security), F4 (compute/perf), F5 (web/RPC), F6 (platform
services) are deferred** by decision — this study does not depend on them
except where noted. All measurements are from the current tree at
`777cfb6` + uncommitted F1/F2 work. This document is a study + recommended
plan, not yet a commitment; open decisions are marked ◆._

## Current state (measured)

### SCSS pipeline today
- CSS bundles are generated **at boot** by concatenating all SCSS in
  bundle order and compiling with **libsass via a Python subprocess**
  (`internal/assets/assets.go`: `libsassPythonPath` searches upward from
  cwd/source file for `venv/odoo-core/bin/python`, then `python3`;
  `compileSCSS` runs an embedded Python worker script over stdin/stdout,
  120 s timeout).
- @import resolution needs **on-disk** static dirs (`realRoots` via
  `NewProviderWithDirs` + `DefaultRealDirs`, which locate trees relative
  to the *source file* — a dev-tree-only deployment assumption).
- Fallback when no compiler: precompiled `bootstrap.css` inserted once +
  **all other SCSS silently skipped** (e.g. the entire backend theme
  styling disappears; only font-awesome plain CSS remains patchy).
- Boot cost (fresh): `web.assets_web.css` ~0.91 s, `web.assets_web_print.css`
  ~0.83 s, JS bundles ~1.7 s + ~1.7 s (from boot logs). Provider also
  walks all 2,178 embedded files at startup.

### Embedded static footprint
- `web/static`: **49 MB, 2,178 files** (binary embeds all of it via
  `go:embed all:static`); `base/static`: 2.7 MB.
- Breakdown: `tests/` 8.5 MB/383 files, `lib/` 16 MB/588, `fonts/` 16 MB/138,
  `src/` 8.3 MB/1,013, `img/` 0.7 MB/56.
- `tests/` is **not referenced** by `bundles.go`, `webroutes`, or any
  runtime JS/CSS (`grep lib/qunit|static/tests` in `src/`+bundles: 0 hits;
  `lib/qunit` itself: 0 referencing files in `web/static/src`).
  `lib/pdfjs` (7.7 MB), `hoot`, `zxing-library`, `Chart`, `fullcalendar`,
  `owl`, `luxon` **are** runtime-referenced by path string from JS and
  must stay. `lib/ace` (1.0 MB) shows 0 static refs — verify in browser
  before touching (editor widget may construct paths dynamically).

### Verification today
- **88 Go test functions / 22 files**, all green at F2. `webroutes` tests
  are in-memory `httptest`; store tests use scratch DB `kisbook_test_backend`
  and **skip silently** when PG/Redis are unavailable
  (`store_test.go`, `redis_store_test.go`) — a skip can mask a broken env.
- **No CI** (no `.github/`), **no Makefile/scripts**, **no contract
  fixtures**, **no headless-browser script in-repo** (prior Chromium
  checks were ad-hoc and not persisted; no chromium binary exists on
  this machine today). The Python-reference comparison (:8069 vs :8070)
  has never been automated.

### Schema evolution today
- `InitSchema` runs idempotent `CREATE ... IF NOT EXISTS` DDL
  (records/counters/sequences/version-marker + model index + best-effort
  xmlid unique expression index from F2), then inserts
  `kisbook_schema_version` row `1` **once** (`ON CONFLICT DO NOTHING`).
  The stored version is **never read back**; there is no migration
  runner, no upgrade path for altered DDL, and no data-backfill mechanism
  for JSONB shape changes (field renames/type changes in module code
  would silently orphan old keys in `kisbook_records.data`).

---

## Workstream 1 — Remove the Python-venv SCSS dependency ◆

### Options considered

| Option | Summary | Verdict |
|---|---|---|
| **A. Build-time pre-generation (recommended)** | A dev-only tool (`cmd/genassets` or `go generate`) runs the *existing* libsass pipeline once, writing compiled CSS bundles into `internal/assets/generated/` (embedded). Runtime serves prebuilt CSS; `compileSCSS`, `libsassPythonPath`, `realRoots`/`NewProviderWithDirs`/`DefaultRealDirs` are deleted. | ✅ **Recommended.** Zero runtime deps, binary becomes self-contained (works from any cwd, no source tree), boot loses ~2 s of CSS generation. Cost: SCSS edits require a regen step (script + CI diff-check below); ~3–4 MB generated CSS committed. |
| B. Embed Dart Sass (godartsass) | Ship a Dart Sass binary per arch via embed/build download; compile at boot in pure Go process. | ❌ ~10 MB+/arch binary, cross-compile matrix, Dart-vs-libsass dialect risk (Odoo/Bootstrap SCSS was authored for libsass; deprecated `/` division etc.), boot compile cost remains. |
| C. Keep libsass worker, ship python+libsass | Bundle interpreter+lib with the server. | ❌ Fragile, large, and keeps the exact dependency F7 exists to remove. Fallback today already proves degradation is silent and severe. |
| D. Write/adopt a pure-Go SCSS subset compiler | Implement variables/mixins/@import/@extend enough for Bootstrap+Odoo themes. | ❌ Person-months, correctness risk on 8.3 MB of shipped SCSS. |

### Recommended design (A)
1. `cmd/genassets`: builds `assets.NewProviderWithDirs` (dev tree), calls
   `BundleCSS` for **every** bundle in `defaultBundles` that has CSS
   (enumerate via `BundleKinds`), writes `internal/assets/generated/<bundle>.css`
   + `<bundle>.css.json` manifest (source-file list + sha256 per file).
   Run manually / pre-commit; libsass via venv is acceptable *dev-only*.
2. Runtime `Provider`: CSS generation first checks the embedded
   `generated/` FS by bundle name; on miss, log a clear error and fall
   back to today's bootstrap-only behavior for that bundle (devs who
   edited SCSS without regen get a loud log, not silent wrong CSS —
   include the regen command in the message).
3. Delete `compileSCSS`/`libsassPythonPath`/`realRoots` from the runtime
   path once step 2 is proven (keep them only inside the gen tool's
   build — simplest: gen tool lives in `cmd/` and imports a retained
   compile helper; or keep `compileSCSS` unexported-but-used-by-tool via
   an exported `CompileCSSForGeneration` wrapper. Decide during F7.1
   implementation; the invariant is: **server binary never execs Python**).
4. `main.go` boot loop: stop pregenerating the two CSS bundles (JS still
   generated at boot ~3.4 s total; pre-generating JS too is a possible
   follow-up, not required here — the JS transpiler is pure Go).
5. Fresh-clone/no-venv gate: build binary in a tree without `venv/`,
   run from a different cwd, assert `/health` + CSS bundle contains a
   backend-theme marker (e.g. a selector only present in compiled SCSS,
   not in the bootstrap fallback).

◆ **Decision needed:** A (recommended) vs B. A is the only option with no
new runtime dependency and no dialect risk.

## Workstream 2 — Trim copied web static

Safe now (evidence above):
- [ ] Delete `web/static/tests/` (383 files, 8.5 MB) and `lib/qunit/`
  (0.2 MB). Recoverable anytime from `odoo19_clean` source. Re-run
  `TestRealBundlesGenerate` + live smoke after.
- [ ] Re-check `Provider` walk list shrinks accordingly (file-set used
  for CSS `url()` rewriting).

Verify-before-trim (browser-gated, one at a time):
- [ ] `lib/ace` (editor widget path construction) — test the code-editor
  field widget in a browser before removing.
- [ ] Any `lib/*` with zero `lib/<name>` string refs in `src/` after a
  deeper sweep (dynamic path construction is the risk).

Keep regardless: `fonts/`, `img/`, `src/`, runtime-referenced `lib/*`
(pdfjs, hoot(-dom), zxing, Chart, fullcalendar, owl, luxon, bootstrap —
bootstrap SCSS sources are needed by the gen tool only; after WS1 the
*dist* CSS is still the no-compiler fallback, so keep `lib/bootstrap/dist`).

Expected saving: **~8.7 MB / ~17%** of the web embed immediately,
binary 49 MB → ~40 MB before WS1's generated CSS (~3–4 MB) nets back in.

## Workstream 3 — Regression harness in-repo

Three layers, incremental (each useful alone):

### L1 — Make existing tests trustworthy (small)
- [ ] Integration-tagged runs: PG/Redis-dependent tests currently
  `t.Skip` silently. Add `-tags integration` gating (or an env/flag in
  test helpers) so plain `go test ./...` stays fast/offline, while
  `make check` (below) runs them non-skipping. Report skip count in
  test output summary.
- [ ] `scripts/check.sh` (no Makefile in repo today): `gofmt -l` (scoped
  to touched trees — note `internal/config/config.go` is unformatted in
  HEAD), `go vet ./...`, `go test ./...`, integration variant, contract
  layer (L2), smoke (L3, skip-if-no-chromium with loud warning).

### L2 — API contract comparison vs Python reference
- [ ] New `src/tests/contract/` Go test package (build tag `contract`):
  live-compares Kisbook (:8070 or scratch instance it boots itself on an
  ephemeral port/DB) against Python `odoo19_clean` (:8069) when both
  are reachable; skips with a clear reason otherwise (dev-only layer,
  never a false green in CI-less runs).
  - Flows (shape/key assertions, not byte equality — ids/csrf/timestamps
    differ): login handshake + `get_session_info` key set; `load_menus`
    tree shape; `get_views` for `res.users` + `simple.task` (view modes
    present, arch parses); `fields_get` for both models (types, required,
    selection pairs); CRUD round-trip on a scratch model pair
    (create→search_read→write→unlink) asserting field presence/types;
    `web_read_group` on `simple.task` by `state`.
  - Kisbook side boots its own scratch DB (`kisbook_contract_test`) so the
    dev DB is never mutated; Python side is read-only probes against
    the existing `odoo19_clean` DB (no writes there).
- [ ] Keep normalization explicit: strip `session_id`, csrf, ids
  (map by natural key), `__last_update`, dates.

### L3 — Headless-browser smoke (persisted script)
- [ ] `scripts/smoke.sh`: requires a chromium binary (configurable path
  var, default search list) + running Kisbook (scratch DB suggested).
  Flow: login page loads (no `odoo is not defined`), login as admin,
  open `/odoo`, wait for app mount, capture console errors via
  `--headless --dump-dom --virtual-time-budget=15000` + JS error hook
  page param if needed; assert key DOM markers (navbar, app menu,
  Tasks list renders rows); exit non-zero on JS errors.
  ⚠️ No chromium exists on this machine today — L3 includes an
  "install/point-to chromium" precondition step; if unavailable the
  script fails loudly (not silently skips) when invoked directly, and
  `check.sh` warns-and-skips.
- [ ] Alternative considered: `chromedp` Go dependency — richer console
  capture, but adds a dependency + still needs a chrome binary.
  Script-first is the zero-dependency recommendation; revisit if the
  script proves flaky.

**Gate for F7.3:** `scripts/check.sh` green end-to-end on a dev machine
with PG+Redis (+chromium for L3); contract layer demonstrably catches a
seeded regression (e.g. temporarily break a `fields_get` key → red).

## Workstream 4 — Store schema evolution

### Design
- [ ] `kisbook_migrations(version int PK, name text, applied_at timestamptz)`
  table becomes the source of truth; `kisbook_schema_version` marker kept
  for backward compat during transition (read max of both).
- [ ] Migration registry in `internal/store`: ordered
  `[]migration{Version, Name, Up func(ctx, tx) error}`; `InitSchema`
  after baseline DDL: take `pg_advisory_xact_lock` (serialize concurrent
  boots), read applied set, apply pending migrations each in its own
  transaction, record row. Fresh DB = baseline (v1 DDL as today) +
  all migrations (each written idempotently: `IF NOT EXISTS`, guarded
  `ALTER ... IF EXISTS`/existence checks).
- [ ] **Fail fast on newer DB:** if DB version > binary's max, boot
  errors clearly ("database schema vN newer than binary vM; upgrade
  binary or restore backup") instead of running against a future shape.
- [ ] Downgrades: none (documented: restore from backup). Each migration
  comments its rollback-by-restore note.
- [ ] JSONB backfill helper for future data-shape changes:
  `rewriteRecords(ctx, tx, model, transform func(model string, data Attrs) (Attrs, bool))`
  batched by id range inside the migration tx (or chunked commits for
  very large tables — start simple: single tx, revisit if tables grow).
- [ ] Anticipated first migrations (when their phases land, not now):
  F3 — indexes on hot JSON paths (e.g. `res.users(data->>'login')`),
  F4 — expression indexes for domain pushdown, F5 — attachments table
  if PG-bytea storage is chosen. Writing the runner now = empty
  migration list beyond v1 baseline.

### Tests
- [ ] Fresh DB boots at current version; pre-seeded v1 DB (table with a
  marker row) upgrades cleanly; second boot is a no-op (versions equal);
  binary-refuses-newer-DB test (insert fake v999 row → InitSchema errors);
  concurrent-boot test (two InitSchema racing on the advisory lock).

## Recommended sequencing within F7

| Step | Work | Why this order |
|---|---|---|
| F7.1 | WS3 L1 (`check.sh`, integration tagging) | Cheap safety net before touching assets/boot |
| F7.2 | WS1 option A (genassets + runtime removal) | Biggest portability win; needs the fresh-clone gate test |
| F7.3 | WS2 trim (`tests/`, `lib/qunit`) | Trivial once bundles are generated artifacts; verify with L1+L3 |
| F7.4 | WS4 migration runner (empty + tests) | Small, isolated, de-risks F3–F5 schema needs |
| F7.5 | WS3 L2 contract layer | Needs a stable boot (post-F7.2) to boot scratch instances reliably |
| F7.6 | WS3 L3 headless smoke | Needs chromium availability decision; can lag L2 |

## Decisions needed (◆)
1. **SCSS strategy:** A build-time pre-generation (recommended) vs
   B Dart Sass embed.
2. **Static trim:** approve deleting `tests/`+`lib/qunit/` now
   (recoverable from `odoo19_clean`), ace pending browser check.
3. **Harness home:** `scripts/check.sh` + `src/tests/contract` (Go,
   build-tagged) assumed; confirm no CI service is planned (none exists
   today — if GitHub Actions is intended, design `check.sh` to be its
   entry point).
4. **Chromium availability:** where will L3 run? (This machine: none
   found. Options: install chromium, point script at a developer
   machine, or accept L2-only gating for now.)

## Explicitly not in F7
F3 security, F4 compute/perf, F5 web completeness, F6 platform services —
all deferred by decision. F7 items are chosen to be safe and valuable
*without* them: prebuilt CSS, smaller binary, trustworthy gates, and a
migration runner ready for whenever F3+ lands schema changes.
