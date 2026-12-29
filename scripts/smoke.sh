#!/usr/bin/env bash
# Headless-browser smoke test (F7.6).
#
#   ./scripts/smoke.sh
#
# Env:
#   KISBOOK_BASE_URL   default http://127.0.0.1:8070
#   CHROMIUM_BIN     explicit chromium/headless-shell binary path
#
# Exit codes: 0 = pass, 1 = smoke failure, 2 = no chromium found
# (scripts/check.sh treats 2 as warn-and-skip unless CHECK_STRICT=1).
#
# What it can and cannot do: headless --dump-dom renders the login
# page with real JS execution and captures fatal console errors.
# Driving the authenticated OWL app (form login + navigation) needs a
# CDP client; that depth is covered by the contract layer
# (src/tests/contract) instead. This script asserts:
#   1. login page renders with csrf form + branding
#   2. no fatal JS errors in the browser log during render
#   3. /odoo unauthenticated lands on the login form (redirect works)
set -uo pipefail

BASE="${KISBOOK_BASE_URL:-http://127.0.0.1:8070}"
CHROME=""
for cand in "${CHROMIUM_BIN:-}" \
            "$HOME/opt/kisbook-chrome/chrome-headless-shell-linux64/chrome-headless-shell" \
            "$(command -v chromium 2>/dev/null)" \
            "$(command -v chromium-browser 2>/dev/null)" \
            "$(command -v google-chrome 2>/dev/null)" \
            "$(command -v google-chrome-stable 2>/dev/null)"; do
  if [ -n "$cand" ] && [ -x "$cand" ]; then
    CHROME="$cand"
    break
  fi
done
if [ -z "$CHROME" ]; then
  echo "SKIP: no chromium found (install: see docs/F7_STUDY.md F7.6, or set CHROMIUM_BIN)"
  exit 2
fi
echo "chromium: $CHROME"
echo "target:   $BASE"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
FAIL=0

dump() { # dump <url> <out.html> <log>
  "$CHROME" --headless --no-sandbox --disable-gpu --hide-scrollbars \
    --virtual-time-budget=20000 --dump-dom "$1" >"$2" 2>"$3"
}

dump "$BASE/web/login" "$WORK/login.html" "$WORK/login.log"
if grep -q 'name="csrf_token"' "$WORK/login.html" && grep -qi 'login' "$WORK/login.html"; then
  echo "PASS login page renders with csrf form"
else
  echo "FAIL login page markers missing"
  FAIL=1
fi

if grep -Eiq 'Uncaught|is not defined|SyntaxError|Cannot read propert' "$WORK/login.log"; then
  echo "FAIL fatal JS errors in browser log:"
  grep -Ei 'Uncaught|is not defined|SyntaxError|Cannot read propert' "$WORK/login.log" | head -5
  FAIL=1
else
  echo "PASS no fatal JS errors on login page"
fi

dump "$BASE/" "$WORK/root.html" "$WORK/root.log"
if grep -q 'name="csrf_token"' "$WORK/root.html"; then
  echo "PASS / redirects to login form (no 404)"
else
  echo "FAIL / did not land on login form (root 404?)"
  FAIL=1
fi

dump "$BASE/odoo" "$WORK/app.html" "$WORK/app.log"
if grep -q 'name="csrf_token"' "$WORK/app.html"; then
  echo "PASS /odoo unauthenticated redirects to login form"
else
  echo "FAIL /odoo did not land on login form"
  FAIL=1
fi

if [ "$FAIL" != "0" ]; then
  echo "SMOKE FAILED"
  exit 1
fi
echo "SMOKE PASSED"
