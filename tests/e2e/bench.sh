#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Benchmark: what a sync costs in requests and wall time (work order 06, D11).
#
# For one binary and one generated dataset, against a real NetBox, it runs:
#
#   1 initial            --full into a NetBox holding none of the dataset
#   2 converged full     --full on a NetBox that already matches
#   3 converged dry-run  --dry-run --full on the same
#   4 one change         one device's serial changed in a git commit,
#                        default (change-based) run
#   5 one change, full   the same kind of change in a further commit, --full
#
# (A device declares no description, so the change is to its serial, the field
# changed.sh edits as well.)
#
# and prints one table: requests (the controller's own count), the requests
# split into list GETs, single GETs (a path ending in an ID), writes
# (POST/PUT/PATCH/DELETE) and other (OPTIONS ...), wall seconds, and the run's
# summary line. The split is read from NetBox's request log, so it works for
# any binary; without a readable log those columns show "-". Each run's log
# and its slice of the request log (<run>.requests) stay in BENCH_WORK.
#
#   NETBOX_URL         base URL, e.g. http://127.0.0.1:8000
#   NETBOX_TOKEN       API token (v1 or v2)
#   BIN                the controller binary to measure (default: build this
#                      checkout into the work directory)
#   DATASET            "SEED" or "SEED:SCALE" for tests/e2e/gen.py (default
#                      "1", the size run.sh uses; "1:30" is ~400 devices), or
#                      the path of a data directory with definitions/ and
#                      inventory/
#   NETBOX_ACCESS_LOG  NetBox's request log, one line per request with
#                      "METHOD /path HTTP/x" in it (default: the runserver log
#                      provision-local.sh writes, /tmp/netbox-e2e.log)
#   BENCH_WORK         where the repository and the logs go (default: mktemp)
#   BENCH_KEEP         1 leaves the dataset in NetBox and the work directory
#
# Isolation is that of run.sh: before and after, every gitops-managed object
# is deleted through the API (export_fixture.py wipe-managed) and the sync state tag is
# deleted, so the initial run starts from nothing this controller manages.
# WARNING: this creates and prunes objects. Never point it at production.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${REPO_ROOT}"

: "${NETBOX_URL:?NETBOX_URL must be set}"
source "${REPO_ROOT}/tests/e2e/guard.sh"
: "${NETBOX_TOKEN:?NETBOX_TOKEN must be set}"
DATASET="${DATASET:-1}"
ACCESS_LOG="${NETBOX_ACCESS_LOG:-/tmp/netbox-e2e.log}"
WORK="${BENCH_WORK:-$(mktemp -d)}"
DIR="${WORK}/repo"
FAILURES=0
mkdir -p "${WORK}"

auth_header() {
  case "${NETBOX_TOKEN}" in
    nbt_*) printf 'Authorization: Bearer %s' "${NETBOX_TOKEN}" ;;
    *)     printf 'Authorization: Token %s'  "${NETBOX_TOKEN}" ;;
  esac
}
api() { curl -sS --noproxy '*' -H "$(auth_header)" "${NETBOX_URL}/api/$1"; }
field() { api "$1" | python3 -c '
import json,sys
r = json.load(sys.stdin)["results"]
print(r[0].get(sys.argv[1], "") if len(r) == 1 else "")' "$2"; }

if [ -z "${BIN:-}" ]; then
  BIN="${WORK}/netbox-gitops"
  echo "==> building ${BIN}" >&2
  go build -o "${BIN}" ./cmd/netbox-gitops/ || { echo "build failed" >&2; exit 1; }
fi
BIN="$(cd "$(dirname "${BIN}")" && pwd)/$(basename "${BIN}")"

wipe() {
  # D13: --prune deletes only what a commit removed and cannot wipe; delete
  # what carries the managed tag through the API instead.
  python3 tests/e2e/export_fixture.py wipe-managed >"${WORK}/wipe.log" 2>&1 || true
  # Tags are never pruned: the sync state of an earlier run would otherwise
  # make the initial run of this one change-based.
  local tag
  tag="$(field "extras/tags/?slug=gitops-state" id)"
  [ -n "${tag}" ] && curl -sS --noproxy '*' -X DELETE -H "$(auth_header)" \
    "${NETBOX_URL}/api/extras/tags/${tag}/" >/dev/null
  return 0
}

# The dataset, as a git repository of its own.
rm -rf "${DIR}"
if [ -d "${DATASET}" ]; then
  mkdir -p "${DIR}" && cp -r "${DATASET}/definitions" "${DATASET}/inventory" "${DIR}/"
else
  seed="${DATASET%%:*}"; scale=1
  [ "${seed}" != "${DATASET}" ] && scale="${DATASET#*:}"
  python3 tests/e2e/gen.py "${DIR}" "${seed}" "${scale}" >"${WORK}/gen.json" || { echo "gen.py failed" >&2; exit 1; }
fi
git_() { git -C "${DIR}" -c user.name=bench -c user.email=bench@example.com "$@"; }
git -C "${DIR}" init -q && git_ add -A && git_ commit -q -m "dataset"

# The device whose serial runs 4 and 5 change: the first one declared in
# the first inventory file (gen.py writes "name" first).
DEVFILE="$(find "${DIR}/inventory/hardware" -name '*.yaml' | sort | head -1)"
DEVICE="$(grep -m1 -oE '^- name: .*' "${DEVFILE}" | sed -E 's/^- name: //; s/^["'\'']//; s/["'\'']$//')"
[ -n "${DEVICE}" ] || { echo "no device found in ${DEVFILE}" >&2; exit 1; }

set_serial() {
  python3 - "${DEVFILE}" "${DEVICE}" "$1" <<'PY'
import re, sys
path, name, text = sys.argv[1:]
lines = open(path).read().split("\n")
for i, line in enumerate(lines):
    if re.match(r"^- name: ['\"]?" + re.escape(name) + r"['\"]?$", line):
        # replace the device's serial, or add one after its name
        j = i + 1
        while j < len(lines) and lines[j].startswith("  ") and not lines[j].startswith("  serial: "):
            j += 1
        if j < len(lines) and lines[j].startswith("  serial: "):
            lines[j] = "  serial: " + text
        else:
            lines.insert(i + 1, "  serial: " + text)
        break
open(path, "w").write("\n".join(lines))
PY
}

# measure <run> [flags...]: run the binary once, append a row.
ROWS=()
measure() {
  local run="$1"; shift
  local log="${WORK}/${run// /-}.log" reqs="${WORK}/${run// /-}.requests" before=0 t0 t1 rc
  [ -r "${ACCESS_LOG}" ] && before="$(wc -l <"${ACCESS_LOG}")"
  t0="$(date +%s.%N)"
  "${BIN}" --data-dir "${DIR}" "$@" >"${log}" 2>&1; rc=$?
  t1="$(date +%s.%N)"
  sleep 1 # let the server flush its last log lines
  local requests split summary scope
  requests="$(grep -oE 'NetBox API requests: [0-9]+' "${log}" | grep -oE '[0-9]+$' | tail -1)"
  split="-|-|-|-"
  if [ -r "${ACCESS_LOG}" ]; then
    tail -n +"$((before + 1))" "${ACCESS_LOG}" >"${reqs}"
    split="$(python3 -c '
import re, sys
n = {"list": 0, "single": 0, "write": 0, "other": 0}
for line in sys.stdin:
    m = re.search(r"\"([A-Z]+) (/api/\S*) HTTP/", line)
    if not m:
        continue
    method, path = m.group(1), m.group(2).split("?")[0]
    if method == "GET":
        n["single" if re.search(r"/\d+/?$", path) else "list"] += 1
    elif method in ("POST", "PUT", "PATCH", "DELETE"):
        n["write"] += 1
    else:
        n["other"] += 1
print("|".join(str(n[k]) for k in ("list", "single", "write", "other")))' <"${reqs}")"
  fi
  summary="$(grep -oE '[0-9]+ (created|to create), [0-9]+ (updated|to update), [0-9]+ (deleted|to delete), [0-9]+ unchanged' "${log}" | tail -1)"
  scope="$(grep -m1 -oE 'Scope: (full sync|changes since [0-9a-f]+)' "${log}")"
  [ "${rc}" -le 2 ] || { summary="exit ${rc}: $(grep -m1 -E '✗|Error:' "${log}")"; FAILURES=$((FAILURES+1)); }
  ROWS+=("${run}|${requests:--}|${split}|$(awk -v a="${t0}" -v b="${t1}" 'BEGIN{printf "%.1f", b-a}')|${summary} (${scope:-?})")
  echo "    ${ROWS[${#ROWS[@]}-1]}" >&2
}

NBVERSION="$(api status/ | python3 -c 'import json,sys; print(json.load(sys.stdin)["netbox-version"])' 2>/dev/null || echo unknown)"
echo "==> NetBox ${NBVERSION}, binary ${BIN}, dataset ${DATASET} ($(cat "${WORK}/gen.json" 2>/dev/null || echo "${DIR}"))" >&2
[ -r "${ACCESS_LOG}" ] || echo "==> no request log at ${ACCESS_LOG}: requests are not split" >&2
wipe

echo "==> 1 initial" >&2;           measure "1 initial" --full
echo "==> 2 converged full" >&2;    measure "2 converged full" --full
echo "==> 3 converged dry-run" >&2; measure "3 converged dry-run" --dry-run --full
set_serial BENCH-1 && git_ commit -qam "serial of ${DEVICE}"
echo "==> 4 one change" >&2;        measure "4 one change, change-based"
set_serial BENCH-2 && git_ commit -qam "serial of ${DEVICE} again"
echo "==> 5 one change, full" >&2;  measure "5 one change, full" --full

[ "$(field "dcim/devices/?name=${DEVICE}" serial)" = "BENCH-2" ] || {
  echo "==> the serial of ${DEVICE} did not reach NetBox" >&2; FAILURES=$((FAILURES+1)); }

if [ "${BENCH_KEEP:-0}" = "1" ]; then
  echo "==> kept: ${WORK}" >&2
else
  wipe
  [ -n "${BENCH_WORK:-}" ] || rm -rf "${WORK}"
fi

printf '| run | requests | list GET | single GET | writes | other | seconds | result |\n'
printf '|---|---:|---:|---:|---:|---:|---:|---|\n'
for row in "${ROWS[@]}"; do printf '| %s |\n' "${row//|/ | }"; done
if [ "${FAILURES}" -gt 0 ]; then echo "==> FAILED (${FAILURES})" >&2; exit 1; fi
