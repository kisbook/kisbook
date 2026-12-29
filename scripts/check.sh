#!/usr/bin/env bash
# Kisbook full check gate (F7.1/F7.5/F7.6):
#   gofmt -> go vet -> go test -> integration (PG/Redis, non-skipping)
#   -> genassets freshness -> contract comparison (if servers up)
#   -> headless smoke (if chromium available)
#
# Optional layers warn-and-skip by default; set CHECK_STRICT=1 to make
# unavailable layers fail the gate instead.
#
# Env knobs:
#   CHECK_STRICT=1            skips become failures
#   KISBOOK_BASE_URL            smoke target (default http://127.0.0.1:8070)
#   KISBOOK_CONTRACT_KISBOOK      contract Kisbook base (default http://127.0.0.1:8070)
#   KISBOOK_CONTRACT_PYTHON     contract Python base (default http://127.0.0.1:8069)
#   CHROMIUM_BIN              chromium/headless-shell binary path
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SRC="$ROOT/src"
cd "$SRC"

STRICT="${CHECK_STRICT:-0}"
FAILED=0

step() { printf '\n==> %s\n' "$*"; }
warn_skip() {
  printf 'WARN: %s\n' "$*"
  if [ "$STRICT" = "1" ]; then
    printf 'STRICT: treating skip as failure\n'
    FAILED=1
  fi
}
run() {
  step "$1"; shift
  if ! "$@"; then
    printf 'FAILED: %s\n' "$*"
    FAILED=1
  fi
}

step "gofmt"
UNFORMATTED="$(gofmt -l cmd internal addons tests 2>/dev/null)"
if [ -n "$UNFORMATTED" ]; then
  printf 'unformatted:\n%s\n' "$UNFORMATTED"
  FAILED=1
else
  echo "ok"
fi

run "go vet" go vet ./...

run "go test (unit + in-memory)" go test ./...

step "integration tests (PostgreSQL + Redis required)"
if KISBOOK_REQUIRE_INTEGRATION=1 go test ./internal/store/ ./internal/session/ -count=1; then
  echo ok
else
  printf 'FAILED: integration tests (is PostgreSQL on 127.0.0.1:5432 and Redis on 127.0.0.1:6379 up?)\n'
  FAILED=1
fi

step "genassets freshness (SCSS prebuilt bundles)"
if [ -x "$ROOT/venv/odoo-core/bin/python" ] || python3 -c 'import sass' 2>/dev/null; then
  run "genassets -check" go run ./cmd/genassets -check
else
  warn_skip "no libsass python found; skipping genassets -check (install reference venv or python3+libsass, then: go run ./cmd/genassets)"
fi

step "contract comparison (Kisbook vs Python reference)"
if curl -fsS -m 3 "${KISBOOK_CONTRACT_KISBOOK:-http://127.0.0.1:8070}/web/login" >/dev/null 2>&1 &&
   curl -fsS -m 3 "${KISBOOK_CONTRACT_PYTHON:-http://127.0.0.1:8069}/web/login" >/dev/null 2>&1; then
  run "contract tests" go test -tags contract ./tests/contract/ -count=1 -v \
    -contract.kisbook="${KISBOOK_CONTRACT_KISBOOK:-http://127.0.0.1:8070}" \
    -contract.python="${KISBOOK_CONTRACT_PYTHON:-http://127.0.0.1:8069}"
else
  warn_skip "contract servers not both reachable (Kisbook :8070 + Python :8069/web/login); skipping"
fi

step "headless smoke"
"$ROOT/scripts/smoke.sh"
SMOKE_RC=$?
if [ "$SMOKE_RC" = "0" ]; then
  echo ok
elif [ "$SMOKE_RC" = "2" ]; then
  warn_skip "smoke skipped (no chromium; see docs/F7_STUDY.md F7.6)"
else
  printf 'FAILED: smoke (see scripts/smoke.sh output)\n'
  FAILED=1
fi

printf '\n'
if [ "$FAILED" != "0" ]; then
  echo "CHECK FAILED"
  exit 1
fi
echo "ALL CHECKS PASSED"
