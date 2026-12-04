#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# `netbox-gitops tidy` against a real NetBox.
#
# The claim of tidy is that it changes which file an object is in and nothing
# else. Its own check compares what the loader reads before and after; this
# asks NetBox: a repository in the old export layout (imported*.yaml, written
# by a build from before the layout change) is adopted, tidied, and synced
# again, and that sync must have nothing to do and leave every field of every
# object as it was.
#
# Datasets: the hand-made instance of export.sh; random inventories from
# gen.py (chassis, patch panels, modules, VMs); and a volume run of servers at
# four sites.
#
# Only for a THROWAWAY instance: it refuses to start unless NetBox is empty,
# and it deletes every object between datasets and at the end.
#
#   NETBOX_URL, NETBOX_TOKEN
#   E2E_OLD_BIN     a netbox-gitops binary that still writes imported*.yaml;
#                   default: built from E2E_OLD_REV
#   E2E_OLD_REV     the commit to build it from; default 0c3f257
#   E2E_TIDY_SEEDS  gen.py seeds; default "1 2 3"
#   E2E_TIDY_SCALE  servers per site for the volume run; default 20, 0 skips it
#   E2E_KEEP=1      keep the work directory and the objects of a failing run
#   E2E_WORK        where binaries, data and logs go
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${REPO_ROOT}"

: "${NETBOX_URL:?NETBOX_URL must be set}"
source "${REPO_ROOT}/tests/e2e/guard.sh"
: "${NETBOX_TOKEN:?NETBOX_TOKEN must be set}"
WORK="${E2E_WORK:-$(mktemp -d)}"
BIN="${WORK}/netbox-gitops"
OLD="${E2E_OLD_BIN:-${WORK}/netbox-gitops-old}"
FIX="python3 tests/e2e/export_fixture.py"
SEEDS="${E2E_TIDY_SEEDS-1 2 3}"
SCALE="${E2E_TIDY_SCALE:-20}"
FAILURES=0

fail() { printf '  ✗ %-52s %s\n' "$1" "$2"; FAILURES=$((FAILURES+1)); }
ok()   { printf '  ✓ %-52s %s\n' "$1" "${2:-}"; }

mkdir -p "${WORK}"
go build -o "${BIN}" ./cmd/netbox-gitops/ || exit 1
if [ -z "${E2E_OLD_BIN:-}" ]; then
  rm -rf "${WORK}/old-src" && mkdir -p "${WORK}/old-src"
  git archive "${E2E_OLD_REV:-0c3f257}" | tar -x -C "${WORK}/old-src" || exit 1
  (cd "${WORK}/old-src" && go build -o "${OLD}" ./cmd/netbox-gitops/) || exit 1
fi

python3 -c 'import sys; sys.path.insert(0, "tests/e2e"); import export_fixture as f; f.require_empty()' || exit 1
export E2E_EXPORT_OWNS_INSTANCE=1
cleanup() {
  if [ "${E2E_KEEP:-}" = "1" ]; then echo ">>> kept: ${WORK}"; return; fi
  ${FIX} cleanup >/dev/null
  rm -rf "${WORK}"
}
trap cleanup EXIT

# tidied <name>: NetBox holds a dataset by hand; adopt it in the old layout,
# tidy, and prove that nothing but file names changed.
tidied() {
  local name="$1" w="${WORK}/$1" rc
  local data="${w}/data"
  rm -rf "${data}" && mkdir -p "${data}"

  "${OLD}" export --data-dir "${data}" >"${w}/old-export.log" 2>&1
  local imported
  imported="$(find "${data}" -name '*.yaml' | grep -c imported)"
  if [ "${imported}" -gt 0 ]; then ok "${name}: old layout exported" "${imported} imported file(s)"; else fail "${name}: old layout exported" "no imported file; is E2E_OLD_BIN old enough?"; return; fi
  if "${BIN}" --data-dir "${data}" --full --prune >"${w}/adopt.log" 2>&1; then ok "${name}: adopted"; else fail "${name}: adopted" "see ${w}/adopt.log"; return; fi

  # What the PSU and rack power jobs add to exported files, comments and all.
  "${BIN}" rackpower --data-dir "${data}" --watts 15000 --write >"${w}/rackpower.log" 2>&1
  if "${BIN}" --data-dir "${data}" --full --prune >"${w}/power-apply.log" 2>&1; then ok "${name}: rack power written and applied" "$(grep -c '✓' "${w}/rackpower.log") line(s)"; else fail "${name}: rack power written and applied" "see ${w}/power-apply.log"; return; fi
  ${FIX} snapshot "${w}/before.json" >/dev/null

  # A dry run says what would move and touches nothing.
  (cd "${data}" && find . -type f | sort | xargs sha256sum) >"${w}/files-before.txt"
  if "${BIN}" tidy --data-dir "${data}" --dry-run >"${w}/tidy-dry.log" 2>&1; then ok "${name}: tidy --dry-run"; else fail "${name}: tidy --dry-run" "$(tail -3 "${w}/tidy-dry.log" | tr '\n' ' ')"; return; fi
  (cd "${data}" && find . -type f | sort | xargs sha256sum) >"${w}/files-dry.txt"
  if cmp -s "${w}/files-before.txt" "${w}/files-dry.txt"; then ok "${name}: the dry run touched nothing"; else fail "${name}: the dry run touched nothing" "files differ"; fi

  if "${BIN}" tidy --data-dir "${data}" >"${w}/tidy.log" 2>&1; then
    ok "${name}: tidy" "$(grep -E '^Sorted' "${w}/tidy.log")"
  else
    fail "${name}: tidy" "$(tail -5 "${w}/tidy.log" | tr '\n' ' ')"; return
  fi
  local left
  left="$(find "${data}" | grep -c imported)"
  if [ "${left}" = "0" ]; then ok "${name}: no imported file or folder is left"; else fail "${name}: no imported file or folder is left" "${left} left: $(grep '⚠' "${w}/tidy.log" | head -3 | tr '\n' ' ')"; fi

  if go run ./cmd/yamlcheck "${data}/definitions" "${data}/inventory" >"${w}/yamlcheck.log" 2>&1; then ok "${name}: yamlcheck accepts the result"; else fail "${name}: yamlcheck accepts the result" "see ${w}/yamlcheck.log"; fi
  if "${BIN}" validate --data-dir "${data}" >"${w}/validate.log" 2>&1; then ok "${name}: validate accepts it against NetBox"; else fail "${name}: validate accepts it against NetBox" "see ${w}/validate.log"; fi

  "${BIN}" --data-dir "${data}" --dry-run --full --prune --detailed-exitcode >"${w}/plan.log" 2>&1
  rc=$?
  if [ "${rc}" = "0" ]; then ok "${name}: the plan after tidy is empty"; else fail "${name}: the plan after tidy is empty" "exit ${rc}: $(grep -E 'Plan:' "${w}/plan.log" | sed 's/.*Plan: //')"; fi
  if "${BIN}" --data-dir "${data}" --full --prune >"${w}/apply.log" 2>&1; then ok "${name}: apply" "$(grep -E 'Summary:' "${w}/apply.log" | sed 's/.*Summary: //')"; else fail "${name}: apply" "see ${w}/apply.log"; fi
  ${FIX} snapshot "${w}/after.json" >/dev/null
  if ${FIX} compare "${w}/before.json" "${w}/after.json" >"${w}/cmp.txt"; then
    ok "${name}: every field of every object is as before" "$(tail -1 "${w}/cmp.txt")"
  else
    fail "${name}: every field of every object is as before" "$(tail -1 "${w}/cmp.txt")"; head -20 "${w}/cmp.txt"
  fi

  "${BIN}" export --data-dir "${data}" --dry-run --detailed-exitcode >"${w}/reexport.log" 2>&1
  rc=$?
  if [ "${rc}" = "0" ]; then ok "${name}: an export finds nothing undeclared"; else fail "${name}: an export finds nothing undeclared" "exit ${rc}"; fi
  if "${BIN}" tidy --data-dir "${data}" 2>&1 | grep -q 'Nothing to tidy'; then ok "${name}: a second tidy has nothing to do"; else fail "${name}: a second tidy has nothing to do" ""; fi
}

echo ">>> hand-made instance"
mkdir -p "${WORK}/hand"
${FIX} seed >/dev/null || exit 1
tidied hand

for seed in ${SEEDS}; do
  echo ">>> variety: seed ${seed}"
  w="${WORK}/seed-${seed}"; mkdir -p "${w}"
  ${FIX} cleanup >/dev/null
  python3 tests/e2e/gen.py "${w}/gen" "${seed}" >"${w}/gen.json" || { fail "seed ${seed}: generate" ""; continue; }
  if ! "${BIN}" --data-dir "${w}/gen" >"${w}/seed-apply.log" 2>&1; then fail "seed ${seed}: build the instance" "see ${w}/seed-apply.log"; continue; fi
  if ! ${FIX} untag >"${w}/untag.txt" 2>&1; then fail "seed ${seed}: untag" "$(tail -1 "${w}/untag.txt")"; continue; fi
  tidied "seed-${seed}"
done

if [ "${SCALE}" -gt 0 ]; then
  echo ">>> volume: ${SCALE} servers per site, 4 sites"
  mkdir -p "${WORK}/scale"
  ${FIX} cleanup >/dev/null
  if ${FIX} seed-scale "${SCALE}" >"${WORK}/scale/seed.log" 2>&1; then tidied scale; else fail "scale: seeded" "$(tail -3 "${WORK}/scale/seed.log" | tr '\n' ' ')"; fi
fi

echo
if [ "${FAILURES}" -eq 0 ]; then
  echo "✅ tidy: everything asserted holds"
else
  echo "❌ tidy: ${FAILURES} assertion(s) failed (logs and objects kept: ${WORK})"
  E2E_KEEP=1
fi
exit $(( FAILURES > 0 ))
