#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# The managed tag end to end, against a real NetBox: every object of a managed
# device carries `gitops`, including the components NetBox creates untagged
# from the templates of its device and module types (power ports, power
# outlets, console ports, module bays, device bays, template interfaces), and
# the tag never makes a prune take one of them:
#
#   1. a first sync leaves no untagged object on a managed device;
#   2. a second full sync has nothing to do, and a full --prune deletes nothing;
#   3. a component that lost the tag (or predates it) gets it back, and keeps
#      the tags somebody added by hand;
#   4. a template interface dropped from the device YAML survives a prune,
#      tagged or not;
#   5. a module removed from the YAML outside git is kept and reported (D13);
#      its bay stays;
#   6. a hand-made untagged interface survives every prune.
#
#   NETBOX_URL    base URL, e.g. http://127.0.0.1:8000
#   NETBOX_TOKEN  API token
#   E2E_KEEP      set to 1 to leave the work directory in place
#   E2E_WORK      where the binary, data and logs are written
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${REPO_ROOT}"

: "${NETBOX_URL:?NETBOX_URL must be set}"
source "${REPO_ROOT}/tests/e2e/guard.sh"
: "${NETBOX_TOKEN:?NETBOX_TOKEN must be set}"
WORK="${E2E_WORK:-$(mktemp -d)}"
BIN="${WORK}/netbox-gitops"
DIR="${WORK}/data"
FAILURES=0

fail() { printf '  ✗ %-52s %s\n' "$1" "${2:-}"; FAILURES=$((FAILURES+1)); }
ok()   { printf '  ✓ %-52s %s\n' "$1" "${2:-}"; }

auth_header() {
  case "${NETBOX_TOKEN}" in
    nbt_*) printf 'Authorization: Bearer %s' "${NETBOX_TOKEN}" ;;
    *)     printf 'Authorization: Token %s'  "${NETBOX_TOKEN}" ;;
  esac
}
api() { curl -sS --noproxy '*' -H "$(auth_header)" "${NETBOX_URL}/api/$1"; }
post() { curl -sS --noproxy '*' -X POST -H "$(auth_header)" -H 'Content-Type: application/json' -d "$2" "${NETBOX_URL}/api/$1/"; }
patch() { curl -sS --noproxy '*' -X PATCH -H "$(auth_header)" -H 'Content-Type: application/json' -d "$2" "${NETBOX_URL}/api/$1/" >/dev/null; }
del() { curl -sS --noproxy '*' -X DELETE -H "$(auth_header)" "${NETBOX_URL}/api/$1/" >/dev/null; }

# q <endpoint?query> <python expression over r, the result list> -> its value
q() {
  api "$1" | python3 -c '
import json, sys
r = json.load(sys.stdin)["results"]
print(eval(sys.argv[1]))' "$2"
}
count() { q "$1" 'len(r)'; }
id_of() { q "$1" 'r[0]["id"] if len(r) == 1 else ""'; }
created_id() { python3 -c 'import json,sys; print(json.load(sys.stdin).get("id",""))'; }

# is <label> <actual> <expected>
is() { if [ "$2" = "$3" ]; then ok "$1" "$2"; else fail "$1" "got '$2', want '$3'"; fi; }

sync() { local log="$1"; shift; "${BIN}" --data-dir "${DIR}" "$@" >"${WORK}/${log}.log" 2>&1; }
summary() { grep -oE '[0-9]+ created, [0-9]+ updated, [0-9]+ deleted, [0-9]+ unchanged' "${WORK}/$1.log" | tail -1; }
expect() { if grep -qE -- "$3" "${WORK}/$2.log"; then ok "$1"; else fail "$1" "no /$3/ in $2.log"; fi; }

converged() { # converged <label>
  sync "conv-$1" --full
  local s; s="$(summary "conv-$1")"
  if echo "${s}" | grep -qE '^0 created, 0 updated, 0 deleted'; then ok "$1: a full sync has nothing to do" "${s}"
  else fail "$1: a full sync has nothing to do" "${s}"; grep -E '(Creating|Updating) ' "${WORK}/conv-$1.log" | head -5; fi
  "${BIN}" --data-dir "${DIR}" --full --dry-run --detailed-exitcode >/dev/null 2>&1
  local rc=$?
  [ "${rc}" = "0" ] && ok "$1: drift check agrees" || fail "$1: drift check agrees" "exit ${rc}"
}

cleanup() {
  if [ "${E2E_KEEP:-0}" = "1" ]; then echo "work directory kept: ${WORK}"; else rm -rf "${WORK}"; fi
}
trap cleanup EXIT

wipe() {
  # D13: --prune deletes only what a commit removed and cannot wipe; delete
  # what carries the managed tag through the API instead.
  python3 tests/e2e/export_fixture.py wipe-managed >"${WORK}/wipe.log" 2>&1 || true
  local tag; tag="$(id_of "extras/tags/?slug=gitops-state")"
  [ -n "${tag}" ] && del "extras/tags/${tag}"
}

echo "==> building"
go build -o "${BIN}" ./cmd/netbox-gitops/ || { echo "build failed"; exit 1; }
wipe

# untagged <endpoint> -> "<total>/<without the managed tag>" on the lab's devices
untagged() { echo "$(count "dcim/$1/?site=tag-lab&limit=0")/$(count "dcim/$1/?site=tag-lab&tag__n=gitops&limit=0")"; }
KINDS="devices interfaces modules module-bays device-bays power-ports power-outlets console-ports console-server-ports"
all_tagged() { # all_tagged <label>
  local k r
  for k in ${KINDS}; do
    r="$(untagged "${k}")"
    case "${r}" in
      0/*) fail "$1: ${k} exist" "none found" ;;
      */0) ok "$1: every ${k} object is tagged" "${r%/*}" ;;
      *)   fail "$1: every ${k} object is tagged" "${r#*/} of ${r%/*} untagged" ;;
    esac
  done
}
totals() { local k; for k in ${KINDS}; do printf '%s=%s ' "${k}" "$(count "dcim/${k}/?site=tag-lab&limit=0")"; done; }

# ---------------------------------------------------------------------------
mkdir -p "${DIR}"/definitions/{sites,roles,device_types,module_types} "${DIR}"/inventory/hardware/active
cat > "${DIR}/definitions/sites/sites.yaml" <<'YAML'
- { name: "Tag Lab", slug: "tag-lab" }
YAML
cat > "${DIR}/definitions/roles/roles.yaml" <<'YAML'
- { name: "Server", slug: "server", color: "2196f3" }
YAML
cat > "${DIR}/definitions/device_types/types.yaml" <<'YAML'
- manufacturer: "Acme"
  model: "Tag Server"
  slug: "tag-server"
  u_height: 1
  interfaces:
    - { name: "eth0", type: "1000base-t" }
    - { name: "eth1", type: "1000base-t" }
  console_ports:
    - { name: "con0", type: "rj-45" }
  power_ports:
    - { name: "PSU1", type: "iec-60320-c14", maximum_draw: 800 }
  module_bays:
    - { name: "PSU-2", position: "2" }
- manufacturer: "Acme"
  model: "Tag PDU"
  slug: "tag-pdu"
  u_height: 0
  power_ports:
    - { name: "in", type: "iec-60309-3p-n-e-6h" }
  power_outlets:
    - { name: "out1", type: "iec-60320-c13", power_port: "in" }
    - { name: "out2", type: "iec-60320-c13", power_port: "in" }
  console_server_ports:
    - { name: "ser1", type: "rj-45" }
- manufacturer: "Acme"
  model: "Tag Chassis"
  slug: "tag-chassis"
  subdevice_role: "parent"
  u_height: 2
  device_bays:
    - { name: "bay1" }
    - { name: "bay2" }
YAML
cat > "${DIR}/definitions/module_types/psu.yaml" <<'YAML'
- manufacturer: "Acme"
  model: "Tag PSU"
  slug: "tag-psu"
  power_ports:
    - { name: "PSU2", type: "iec-60320-c14", maximum_draw: 800 }
YAML
devices() { # devices <interfaces block> <modules block>
  cat > "${DIR}/inventory/hardware/active/devices.yaml" <<YAML
- name: "tag-srv-01"
  site: "tag-lab"
  role: "server"
  device_type: "tag-server"
$1$2
- name: "tag-pdu-01"
  site: "tag-lab"
  role: "server"
  device_type: "tag-pdu"
- name: "tag-chassis-01"
  site: "tag-lab"
  role: "server"
  device_type: "tag-chassis"
YAML
}
ETH0='  interfaces:
    - { name: "eth0", description: "declared" }
'
PSU='  modules:
    - { name: "PSU-2", module_type: "tag-psu" }
'
devices "${ETH0}" "${PSU}"

# ---------------------------------------------------------------------------
echo "==> 1. first sync"
sync apply1 --full || { fail "first sync" "exit $?"; tail -20 "${WORK}/apply1.log"; }
all_tagged "first sync"

echo "==> 2. converged, and a prune deletes nothing"
converged "after the first sync"
BEFORE="$(totals)"
sync prune1 --full --prune
is "full --prune deletes nothing" "$(summary prune1 | grep -oE '[0-9]+ deleted')" "0 deleted"
is "no object is gone" "$(totals)" "${BEFORE}"

# ---------------------------------------------------------------------------
echo "==> 3. a component without the tag gets it back, hand-made tags stay"
HAND_TAG="$(post extras/tags '{"name":"Hand Made","slug":"hand-made"}' | created_id)"
SRV="$(id_of 'dcim/devices/?name=tag-srv-01')"
PSU1="$(id_of "dcim/power-ports/?device_id=${SRV}&name=PSU1")"
PSU2="$(id_of "dcim/power-ports/?device_id=${SRV}&name=PSU2")"
ETH1="$(id_of "dcim/interfaces/?device_id=${SRV}&name=eth1")"
BAY="$(id_of "dcim/module-bays/?device_id=${SRV}&name=PSU-2")"
OUT1="$(id_of 'dcim/power-outlets/?device=tag-pdu-01&name=out1')"
patch "dcim/power-ports/${PSU1}" "{\"tags\":[${HAND_TAG}]}"
for o in "power-ports/${PSU2}" "interfaces/${ETH1}" "module-bays/${BAY}" "power-outlets/${OUT1}"; do
  patch "dcim/${o}" '{"tags":[]}'
done
is "five components lost the tag" "$(for k in power-ports interfaces module-bays power-outlets; do untagged "$k"; done | tr '\n' ' ')" "3/2 2/1 1/1 2/1 "
sync dry3 --full --dry-run
is "the plan counts the five" "$(grep -oE '[0-9]+ to update' "${WORK}/dry3.log" | tail -1)" "5 to update"
sync apply3 --full
all_tagged "after re-tagging"
is "the hand-made tag is kept" "$(q "dcim/power-ports/?id=${PSU1}" 'sorted(t["slug"] for t in r[0]["tags"])')" "['gitops', 'hand-made']"
converged "after re-tagging"

# ---------------------------------------------------------------------------
echo "==> 4. a template interface dropped from the YAML survives a prune"
HAND_IF="$(post dcim/interfaces "{\"device\":${SRV},\"name\":\"hand0\",\"type\":\"virtual\"}" | created_id)"
devices "" "${PSU}"
sync prune4 --full --prune
is "eth0 is still there, tagged" "$(count "dcim/interfaces/?device_id=${SRV}&name=eth0&tag=gitops")" "1"
is "eth1 is still there, tagged" "$(count "dcim/interfaces/?device_id=${SRV}&name=eth1&tag=gitops")" "1"
is "the hand-made interface survives" "$(count "dcim/interfaces/?id=${HAND_IF}")" "1"
is "the hand-made interface stays untagged" "$(count "dcim/interfaces/?id=${HAND_IF}&tag=gitops")" "0"

# ---------------------------------------------------------------------------
echo "==> 5. a module removed from the YAML outside git is kept (D13), its bay stays"
devices "" ""
sync prune5 --full --prune
is "the module stays" "$(count "dcim/modules/?device_id=${SRV}")" "1"
expect "the run says why" prune5 'not deleted: modules .*not removed by a commit'
is "the bay stays, tagged" "$(count "dcim/module-bays/?device_id=${SRV}&tag=gitops")" "1"
is "the PDU keeps its outlets" "$(count 'dcim/power-outlets/?device=tag-pdu-01&tag=gitops')" "2"
is "the chassis keeps its bays" "$(count 'dcim/device-bays/?device=tag-chassis-01&tag=gitops')" "2"
sync prune5b --full --prune
is "a second prune deletes nothing" "$(summary prune5b | grep -oE '[0-9]+ deleted')" "0 deleted"

# ---------------------------------------------------------------------------
echo "==> cleanup"
wipe
del "extras/tags/${HAND_TAG}"
is "wipe cleared the devices" "$(count 'dcim/devices/?name__isw=tag-')" "0"

echo
if [ "${FAILURES}" -eq 0 ]; then echo "✅ tags: everything asserted holds"; exit 0; fi
echo "❌ tags: ${FAILURES} assertion(s) failed"
exit 1
