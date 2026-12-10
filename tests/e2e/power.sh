#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Rack power end to end, against a real NetBox: the power panel and feeds of
# a rack's `power:` block and the cables from the devices' power ports to
# them.
#
#   1. a first sync creates one panel, the feeds sized to the declared watts,
#      and one cable per feed that ends on every power port it supplies;
#   2. a second full sync has nothing to do, and drift detection agrees;
#   3. a device whose feeds are turned around has its ports moved, and the
#      others stay;
#   4. a port cabled to a PDU outlet by hand is left where it is;
#   5. with the power blocks removed in a commit, a full --prune deletes the
#      feeds, the panel and their cables.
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

fail() { printf '  ✗ %-58s %s\n' "$1" "${2:-}"; FAILURES=$((FAILURES+1)); }
ok()   { printf '  ✓ %-58s %s\n' "$1" "${2:-}"; }

auth_header() {
  case "${NETBOX_TOKEN}" in
    nbt_*) printf 'Authorization: Bearer %s' "${NETBOX_TOKEN}" ;;
    *)     printf 'Authorization: Token %s'  "${NETBOX_TOKEN}" ;;
  esac
}
api() { curl -sS --noproxy '*' -H "$(auth_header)" "${NETBOX_URL}/api/$1"; }
post() { curl -sS --noproxy '*' -X POST -H "$(auth_header)" -H 'Content-Type: application/json' -d "$2" "${NETBOX_URL}/api/$1/"; }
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
is() { if [ "$2" = "$3" ]; then ok "$1" "$2"; else fail "$1" "got '$2', want '$3'"; fi; }

# D13: a prune deletes what a commit removed, so the data directory is a git
# repository and every sync runs on a commit of what it holds.
commit_data() {
  git -C "${DIR}" init -q 2>/dev/null
  git -C "${DIR}" add -A
  git -C "${DIR}" -c user.name=e2e -c user.email=e2e@example.invalid -c commit.gpgsign=false \
    commit -q --allow-empty -m "$1" >/dev/null
}
sync() { local log="$1"; shift; commit_data "${log}"; "${BIN}" --data-dir "${DIR}" "$@" >"${WORK}/${log}.log" 2>&1; }
summary() { grep -oE '[0-9]+ created, [0-9]+ updated, [0-9]+ deleted, [0-9]+ unchanged' "${WORK}/$1.log" | tail -1; }

converged() { # converged <label>
  sync "conv-$1" --full
  local s; s="$(summary "conv-$1")"
  if echo "${s}" | grep -qE '^0 created, 0 updated, 0 deleted'; then ok "$1: a full sync has nothing to do" "${s}"
  else fail "$1: a full sync has nothing to do" "${s}"; grep -E '(Creating|Updating|power feed) ' "${WORK}/conv-$1.log" | head -5; fi
  "${BIN}" --data-dir "${DIR}" --full --dry-run --detailed-exitcode >/dev/null 2>&1
  local rc=$?
  [ "${rc}" = "0" ] && ok "$1: drift check agrees" || fail "$1: drift check agrees" "exit ${rc}"
}

# feed_ports <feed name> -> "device/port device/port ...", sorted
feed_ports() {
  q "dcim/power-feeds/?name=$1" '" ".join(sorted(p["device"]["name"] + "/" + p["name"] for p in (r[0]["link_peers"] if r else [])))'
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

mkdir -p "${DIR}/definitions/"{sites,roles,racks,device_types} "${DIR}/inventory/hardware/active"
cat > "${DIR}/definitions/sites/sites.yaml" <<'YAML'
- { name: "Power Lab", slug: "power-lab" }
YAML
cat > "${DIR}/definitions/roles/roles.yaml" <<'YAML'
- { name: "Power Server", slug: "power-server", color: "4caf50" }
- { name: "Power PDU", slug: "power-pdu", color: "ff9800" }
YAML
cat > "${DIR}/definitions/racks/racks.yaml" <<'YAML'
defaults:
  site: "power-lab"
  u_height: 42
  power: { panel: "power-lab", feeds: ["A", "B"], voltage: 230, watts: 15000 }
items:
  - { name: "pw-r01", slug: "pw-r01" }
  - { name: "pw-r02", slug: "pw-r02", power: { voltage: 400, phase: "three-phase", amperage: 32 } }
YAML
cat > "${DIR}/definitions/device_types/types.yaml" <<'YAML'
- model: "Power Server"
  slug: "power-srv"
  manufacturer: "Power Lab"
  u_height: 2
  power_ports:
    - { name: "PSU-1", type: "iec-60320-c14", maximum_draw: 1400, allocated_draw: 500 }
    - { name: "PSU-2", type: "iec-60320-c14", maximum_draw: 1400, allocated_draw: 500 }
- model: "Power PDU"
  slug: "power-pdu"
  manufacturer: "Power Lab"
  u_height: 0
  power_ports:
    - { name: "in", type: "iec-60309-3p-n-e-6h" }
  power_outlets:
    - { name: "out-1", type: "iec-60320-c13", power_port: "in" }
YAML
write_inventory() { # write_inventory <feeds of pw-srv-01>
  cat > "${DIR}/inventory/hardware/active/servers.yaml" <<YAML
defaults:
  site: "power-lab"
  role: "power-server"
  device_type: "power-srv"
  rack: "pw-r01"
  power: { feeds: ["A", "B"] }
devices:
  - { name: "pw-srv-01", position: 10, power: { feeds: $1 } }
  - { name: "pw-srv-02", position: 12, power: { allocated_draw: 900 } }
  - { name: "pw-srv-03", position: 10, rack: "pw-r02" }
  - { name: "pw-pdu-01", role: "power-pdu", device_type: "power-pdu", power: { feeds: ["A"] } }
YAML
}
write_inventory '["A", "B"]'

# ---------------------------------------------------------------------------
echo "==> first sync"
sync first --full || { fail "first sync" "exit $?"; tail -20 "${WORK}/first.log"; }
is "one power panel at the site" "$(count 'dcim/power-panels/?tag=gitops')" "1"
is "a feed per name and rack" "$(q 'dcim/power-feeds/?tag=gitops' '" ".join(sorted(f["name"] for f in r))')" "pw-r01-A pw-r01-B pw-r02-A pw-r02-B"
is "15000 W at 230 V is 65 A, nothing taken off" "$(q 'dcim/power-feeds/?name=pw-r01-A' '"%s A %s %%" % (r[0]["amperage"], r[0]["max_utilization"])')" "65 A 100 %"
is "the rack that differs: three phases, 32 A" "$(q 'dcim/power-feeds/?name=pw-r02-B' '"%s %s V %s A" % (r[0]["phase"]["value"], r[0]["voltage"], r[0]["amperage"])')" "three-phase 400 V 32 A"
is "feed A holds the first PSUs and the PDU" "$(feed_ports pw-r01-A)" "pw-pdu-01/in pw-srv-01/PSU-1 pw-srv-02/PSU-1"
is "feed B holds the second PSUs" "$(feed_ports pw-r01-B)" "pw-srv-01/PSU-2 pw-srv-02/PSU-2"
is "the other rack's server is on its own feeds" "$(feed_ports pw-r02-A) | $(feed_ports pw-r02-B)" "pw-srv-03/PSU-1 | pw-srv-03/PSU-2"
is "one cable per feed, managed" "$(count 'dcim/cables/?tag=gitops')" "4"
is "a device's own draw kept the feeds of defaults" "$(q 'dcim/power-ports/?device=pw-srv-02&name=PSU-1' '"%s W on %s" % (r[0]["allocated_draw"], r[0]["link_peers"][0]["name"])')" "900 W on pw-r01-A"
converged "after the first sync"

# ---------------------------------------------------------------------------
echo "==> a device turned around"
write_inventory '["B", "A"]'
sync turned --full || fail "sync after turning" "exit $?"
is "feed A: pw-srv-01 now with PSU-2" "$(feed_ports pw-r01-A)" "pw-pdu-01/in pw-srv-01/PSU-2 pw-srv-02/PSU-1"
is "feed B: pw-srv-01 now with PSU-1" "$(feed_ports pw-r01-B)" "pw-srv-01/PSU-1 pw-srv-02/PSU-2"
is "still one cable per feed" "$(count 'dcim/cables/?tag=gitops')" "4"
converged "after turning"

# ---------------------------------------------------------------------------
echo "==> a port somebody cabled to a PDU outlet"
PORT="$(id_of 'dcim/power-ports/?device=pw-srv-01&name=PSU-1')"
OUTLET="$(id_of 'dcim/power-outlets/?device=pw-pdu-01&name=out-1')"
FEED_B="$(id_of 'dcim/power-feeds/?name=pw-r01-B')"
OTHER="$(id_of 'dcim/power-ports/?device=pw-srv-02&name=PSU-2')"
CABLE_B="$(q 'dcim/power-feeds/?name=pw-r01-B' 'r[0]["cable"]["id"]')"
# Take the port off feed B by hand, then onto the outlet.
curl -sS --noproxy '*' -X PATCH -H "$(auth_header)" -H 'Content-Type: application/json' \
  -d "{\"a_terminations\":[{\"object_type\":\"dcim.powerfeed\",\"object_id\":${FEED_B}}],\"b_terminations\":[{\"object_type\":\"dcim.powerport\",\"object_id\":${OTHER}}]}" \
  "${NETBOX_URL}/api/dcim/cables/${CABLE_B}/" >/dev/null
HAND="$(post dcim/cables "{\"a_terminations\":[{\"object_type\":\"dcim.poweroutlet\",\"object_id\":${OUTLET}}],\"b_terminations\":[{\"object_type\":\"dcim.powerport\",\"object_id\":${PORT}}],\"status\":\"connected\"}" | created_id)"
[ -n "${HAND}" ] && ok "hand-made cable to the outlet" "id ${HAND}" || fail "hand-made cable to the outlet"
sync outlet --full || fail "sync with the outlet cable" "exit $?"
is "the port stays on the outlet" "$(q "dcim/power-ports/?id=${PORT}" 'r[0]["link_peers_type"]')" "dcim.poweroutlet"
is "feed B is left with the other server" "$(feed_ports pw-r01-B)" "pw-srv-02/PSU-2"
grep -q "is cabled to out-1, not to a power feed" "${WORK}/outlet.log" && ok "the sync says so" || fail "the sync says so" "no warning in outlet.log"
sync outlet-prune --full --prune || fail "prune with the outlet cable" "exit $?"
is "the hand-made cable survives a prune" "$(count "dcim/cables/?id=${HAND}")" "1"
del "dcim/cables/${HAND}"

# ---------------------------------------------------------------------------
echo "==> the power blocks removed"
sed -i '/power: { panel/d; s/, power: { voltage: 400, phase: "three-phase", amperage: 32 }//' "${DIR}/definitions/racks/racks.yaml"
sed -i '/^  power: { feeds/d; s/, power: { feeds: [^}]*}//' "${DIR}/inventory/hardware/active/servers.yaml"
sync removed --full --prune || { fail "sync after removing power" "exit $?"; tail -20 "${WORK}/removed.log"; }
is "feeds pruned" "$(count 'dcim/power-feeds/?tag=gitops')" "0"
is "panel pruned" "$(count 'dcim/power-panels/?tag=gitops')" "0"
is "their cables pruned" "$(count 'dcim/cables/?tag=gitops')" "0"
is "the racks stay" "$(count 'dcim/racks/?tag=gitops&site=power-lab')" "2"
converged "after removing power"

# ---------------------------------------------------------------------------
echo "==> cleanup"
wipe
for ep in dcim/power-feeds dcim/power-panels dcim/devices dcim/racks; do
  n="$(count "${ep}/?tag=gitops")"
  [ "${n}" = "0" ] || fail "wipe cleared ${ep}" "${n} left"
done
ok "wiped"

echo
if [ "${FAILURES}" -eq 0 ]; then echo "✅ power: everything asserted holds"; exit 0; fi
echo "❌ power: ${FAILURES} assertion(s) failed"
exit 1
