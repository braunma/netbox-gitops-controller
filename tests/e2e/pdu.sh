#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# The power chain through PDUs end to end, against a real NetBox, starting
# where the rack_defaults job starts: YAML that says nothing about power.
#
#   1. `rackpower --write` proposes it all: the rack's feeds, the PDUs on
#      the feeds in turn, every server behind the PDUs, and a draw;
#   2. a sync builds it: each PDU's inlet on its feed, each PSU on a free
#      outlet of its PDU, and the inlet without the rating NetBox copied
#      from the device type, so NetBox adds up what is plugged in;
#   3. the rack's utilisation is what NetBox computes from that (asserted
#      when NETBOX_MANAGE can run NetBox's manage.py);
#   4. a second sync has nothing to do, and drift detection agrees;
#   5. a server on the feeds moves behind the PDUs when its YAML says so;
#   6. an outlet added to the PDU's device type reaches the PDUs, and a
#      server whose power block is removed comes off its outlets at once;
#   7. a full --prune with the power declarations removed in a commit takes
#      the cables and feeds away.
#
#   NETBOX_URL     base URL, e.g. http://127.0.0.1:8000
#   NETBOX_TOKEN   API token
#   NETBOX_MANAGE  optional: a command that runs NetBox's manage.py, e.g.
#                  "/opt/netbox/venv/bin/python /opt/netbox/netbox/manage.py"
#   E2E_KEEP       set to 1 to leave the work directory in place
#   E2E_WORK       where the binary, data and logs are written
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

fail() { printf '  ✗ %-60s %s\n' "$1" "${2:-}"; FAILURES=$((FAILURES+1)); }
ok()   { printf '  ✓ %-60s %s\n' "$1" "${2:-}"; }

auth_header() {
  case "${NETBOX_TOKEN}" in
    nbt_*) printf 'Authorization: Bearer %s' "${NETBOX_TOKEN}" ;;
    *)     printf 'Authorization: Token %s'  "${NETBOX_TOKEN}" ;;
  esac
}
api() { curl -sS --noproxy '*' -H "$(auth_header)" "${NETBOX_URL}/api/$1"; }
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
  else fail "$1: a full sync has nothing to do" "${s}"; grep -E '(Creating|Updating|cabled|cleared|power feed) ' "${WORK}/conv-$1.log" | head -5; fi
  "${BIN}" --data-dir "${DIR}" --full --dry-run --detailed-exitcode >/dev/null 2>&1
  local rc=$?
  [ "${rc}" = "0" ] && ok "$1: drift check agrees" || fail "$1: drift check agrees" "exit ${rc}"
}

# outlets -> "device/port@pdu:outlet ..." for every power port on a PDU outlet, sorted
outlets() {
  q 'dcim/power-ports/?site=pdu-lab&limit=1000' '" ".join(sorted(
    p["device"]["name"] + "/" + p["name"] + "@" + p["link_peers"][0]["device"]["name"] + ":" + p["link_peers"][0]["name"]
    for p in r if p.get("link_peers_type") == "dcim.poweroutlet"))'
}
feed_ports() { # feed_ports <feed name> -> "device/port ...", sorted
  q "dcim/power-feeds/?name=$1" '" ".join(sorted(p["device"]["name"] + "/" + p["name"] for p in (r[0]["link_peers"] if r else [])))'
}

# utilisation <rack name> -> the percentage NetBox shows on the rack's page
utilisation() {
  # shellcheck disable=SC2086 # NETBOX_MANAGE is a command with arguments
  ${NETBOX_MANAGE} shell -c "
from dcim.models import Rack
print(Rack.objects.get(name='$1').get_power_utilization())" 2>/dev/null | tail -1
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

mkdir -p "${DIR}/definitions/"{sites,roles,racks,device_types} "${DIR}/inventory/hardware/"{active,passive}
cat > "${DIR}/definitions/sites/sites.yaml" <<'YAML'
- { name: "PDU Lab", slug: "pdu-lab" }
YAML
cat > "${DIR}/definitions/roles/roles.yaml" <<'YAML'
- { name: "PDU Lab Server", slug: "pdu-lab-server", color: "4caf50" }
- { name: "PDU Lab PDU", slug: "pdu-lab-pdu", color: "ff9800" }
YAML
cat > "${DIR}/definitions/racks/racks.yaml" <<'YAML'
defaults:
  site: "pdu-lab"
  u_height: 42
items:
  - { name: "pdu-r01", slug: "pdu-r01" }
  - { name: "pdu-r02", slug: "pdu-r02" }
YAML
# The PDU's inlet carries a rating, as most library PDUs do: NetBox copies it
# onto the device, and the sync has to take it off again.
cat > "${DIR}/definitions/device_types/types.yaml" <<'YAML'
- model: "PDU Lab Server"
  slug: "pdu-lab-srv"
  manufacturer: "PDU Lab"
  u_height: 1
  power_ports:
    - { name: "PSU-1", type: "iec-60320-c14", maximum_draw: 800 }
    - { name: "PSU-2", type: "iec-60320-c14", maximum_draw: 800 }
- model: "PDU Lab PDU"
  slug: "pdu-lab-pdu"
  manufacturer: "PDU Lab"
  u_height: 0
  power_ports:
    - { name: "in", type: "iec-60309-p-n-e-6h", maximum_draw: 3680 }
  power_outlets:
    - { name: "out-1", type: "iec-60320-c13", power_port: "in" }
    - { name: "out-2", type: "iec-60320-c13", power_port: "in" }
    - { name: "out-10", type: "iec-60320-c13", power_port: "in" }
YAML
# No power: anywhere. The PDUs are filed as passive hardware, as the
# repository's layout has it.
cat > "${DIR}/inventory/hardware/passive/pdus.yaml" <<'YAML'
defaults:
  site: "pdu-lab"
  role: "pdu-lab-pdu"
  device_type: "pdu-lab-pdu"
  rack: "pdu-r01"
devices:
  - { name: "pdu-r01-a" }
  - { name: "pdu-r01-b" }
YAML
cat > "${DIR}/inventory/hardware/active/servers.yaml" <<'YAML'
defaults:
  site: "pdu-lab"
  role: "pdu-lab-server"
  device_type: "pdu-lab-srv"
  rack: "pdu-r01"
devices:
  - name: "pdu-srv-01"
    position: 10
  - name: "pdu-srv-02"
    position: 12
  - name: "pdu-srv-03"
    position: 10
    rack: "pdu-r02"
YAML

# ---------------------------------------------------------------------------
echo "==> rackpower --write proposes the chain"
"${BIN}" rackpower --data-dir "${DIR}" --amperage 32 --max-utilization 80 --draw-percent 50 --write \
  >"${WORK}/rackpower.log" 2>&1 || { fail "rackpower --write" "exit $?"; tail -20 "${WORK}/rackpower.log"; }
has() { grep -qF -- "$2" "$3" && ok "$1" || fail "$1" "no '$2' in $(basename "$3")"; }
has "the racks: 32 A, derated to 80 %" 'amperage: 32, max_utilization: 80' "${DIR}/definitions/racks/racks.yaml"
has "PDU A on feed A first" 'power: { feeds: ["A", "B"] }' "${DIR}/inventory/hardware/passive/pdus.yaml"
has "PDU B on feed B first" 'power: { feeds: ["B", "A"] }' "${DIR}/inventory/hardware/passive/pdus.yaml"
has "the servers of the rack behind its PDUs" 'power: { pdus: ["pdu-r01-a", "pdu-r01-b"]' "${DIR}/inventory/hardware/active/servers.yaml"
has "a draw for each server, half the PSU rating" 'allocated_draw: 400' "${DIR}/inventory/hardware/active/servers.yaml"
"${BIN}" rackpower --data-dir "${DIR}" --amperage 32 >"${WORK}/rackpower-again.log" 2>&1
has "a second rackpower has nothing to add" "Nothing to add" "${WORK}/rackpower-again.log"
go run ./cmd/yamlcheck "${DIR}" >"${WORK}/yamlcheck.log" 2>&1 \
  && ok "yamlcheck accepts what was written" || { fail "yamlcheck accepts what was written"; grep -E '❌|error' "${WORK}/yamlcheck.log" | head -5; }

# ---------------------------------------------------------------------------
echo "==> the sync builds it"
sync first --full || { fail "first sync" "exit $?"; tail -20 "${WORK}/first.log"; }
is "feeds: 32 A at 80 %" "$(q 'dcim/power-feeds/?name=pdu-r01-A' '"%s A %s %%" % (r[0]["amperage"], r[0]["max_utilization"])')" "32 A 80 %"
is "feed A holds PDU A's inlet" "$(feed_ports pdu-r01-A)" "pdu-r01-a/in"
is "feed B holds PDU B's inlet" "$(feed_ports pdu-r01-B)" "pdu-r01-b/in"
is "each PSU on a free outlet of its PDU, in turn" "$(outlets)" \
  "pdu-srv-01/PSU-1@pdu-r01-a:out-1 pdu-srv-01/PSU-2@pdu-r01-b:out-1 pdu-srv-02/PSU-1@pdu-r01-a:out-2 pdu-srv-02/PSU-2@pdu-r01-b:out-2"
is "the server in the rack without PDUs is on its feeds" "$(feed_ports pdu-r02-A) | $(feed_ports pdu-r02-B)" "pdu-srv-03/PSU-1 | pdu-srv-03/PSU-2"
is "the PDU inlets carry no draw" "$(q 'dcim/power-ports/?site=pdu-lab&name=in' '" ".join("%s/%s" % (p["maximum_draw"], p["allocated_draw"]) for p in r)')" "None/None None/None"
is "the PSUs carry the proposed draw" "$(q 'dcim/power-ports/?device=pdu-srv-01&name=PSU-1' '"%s of %s W" % (r[0]["allocated_draw"], r[0]["maximum_draw"])')" "400 of 800 W"
is "the cables are managed" "$(q 'dcim/cables/?site=pdu-lab' 'all(any(t["slug"] == "gitops" for t in c["tags"]) for c in r)')" "True"
# Each feed delivers 230 V × 32 A × 80 % = 5888 W. Behind each PDU are two
# PSUs at 400 W: 800 W per feed, 1600 W of 11776 W.
if [ -n "${NETBOX_MANAGE:-}" ]; then
  is "NetBox's rack utilisation counts what is behind the PDUs" "$(utilisation pdu-r01)" "13.6"
  # The other rack: one server straight on its feeds, 800 W of 11776 W.
  is "and the rack without PDUs its server on the feeds" "$(utilisation pdu-r02)" "6.8"
else
  echo "  - rack utilisation not asserted: set NETBOX_MANAGE to run NetBox's manage.py"
fi
converged "after the first sync"

# ---------------------------------------------------------------------------
echo "==> a server on the feeds moves behind the PDUs"
python3 - "${DIR}/inventory/hardware/active/servers.yaml" <<'PY'
import re, sys
p = sys.argv[1]
s = open(p).read()
# pdu-srv-03: into rack pdu-r01 at U14, and behind its PDUs instead of on feeds.
block = re.search(r'  - name: "pdu-srv-03"\n(?:    .*\n?)*', s).group(0)
new = re.sub(r'power: \{ feeds: \[[^]]*\]', 'power: { pdus: ["pdu-r01-a", "pdu-r01-b"]', block)
new = re.sub(r'    rack: "pdu-r0\d"\n', '', new)
new = re.sub(r'    position: \d+\n', '    position: 14\n', new)
open(p, 'w').write(s.replace(block, new))
PY
sync moved --full || { fail "sync after the move" "exit $?"; tail -20 "${WORK}/moved.log"; }
is "off the other rack's feeds" "$(feed_ports pdu-r02-A)$(feed_ports pdu-r02-B)" ""
is "onto the next free outlets" "$(outlets | tr ' ' '\n' | grep pdu-srv-03 | tr '\n' ' ' | sed 's/ $//')" \
  "pdu-srv-03/PSU-1@pdu-r01-a:out-10 pdu-srv-03/PSU-2@pdu-r01-b:out-10"
is "the others kept their outlets" "$(outlets | tr ' ' '\n' | grep -c ':out-[12]$')" "4"
converged "after the move"

# ---------------------------------------------------------------------------
echo "==> an outlet added to the PDU's type reaches the PDUs that exist"
sed -i 's/^    - { name: "out-10", \(.*\) }$/&\n    - { name: "out-11", \1 }/' "${DIR}/definitions/device_types/types.yaml"
sync outlet --full || { fail "sync after adding an outlet" "exit $?"; tail -20 "${WORK}/outlet.log"; }
is "both PDUs have out-11, fed from the inlet" \
  "$(q 'dcim/power-outlets/?site=pdu-lab&name=out-11' '" ".join(sorted(o["device"]["name"] + "<" + o["power_port"]["name"] for o in r))')" \
  "pdu-r01-a<in pdu-r01-b<in"
converged "after the new outlet"

# ---------------------------------------------------------------------------
echo "==> a server that leaves the PDUs frees its outlets, without --prune"
python3 - "${DIR}/inventory/hardware/active/servers.yaml" <<'PY'
import re, sys
p = sys.argv[1]
s = open(p).read()
block = re.search(r'  - name: "pdu-srv-03"\n(?:    .*\n?)*', s).group(0)
open(p, 'w').write(s.replace(block, re.sub(r'    power: \{[^}]*\}\n', '', block)))
PY
sync left --full || { fail "sync after the server left" "exit $?"; tail -20 "${WORK}/left.log"; }
is "pdu-srv-03 is off its outlets" "$(outlets | tr ' ' '\n' | grep -c pdu-srv-03)" "0"
is "the others kept theirs" "$(outlets | tr ' ' '\n' | grep -c ':out-[12]$')" "4"
converged "after the server left"

# ---------------------------------------------------------------------------
echo "==> the power declarations removed"
# A power block inside a one-line entry goes from the line; one on a line of
# its own goes with the line.
sed -i 's/, power: {[^}]*}//; /^ *power: {/d; /# Power/d' "${DIR}/definitions/racks/racks.yaml" \
  "${DIR}/inventory/hardware/passive/pdus.yaml" "${DIR}/inventory/hardware/active/servers.yaml"
sync removed --full --prune || { fail "sync after removing power" "exit $?"; tail -20 "${WORK}/removed.log"; }
is "the outlet cables pruned" "$(outlets)" ""
is "feeds and panel pruned" "$(count 'dcim/power-feeds/?site=pdu-lab')/$(count 'dcim/power-panels/?site=pdu-lab')" "0/0"
is "the devices stay" "$(count 'dcim/devices/?site=pdu-lab')" "5"

# ---------------------------------------------------------------------------
echo "==> cleanup"
wipe
# By name: the site is gone, and a filter on it is refused.
for ep in "dcim/power-feeds/?name__isw=pdu-r0" "dcim/power-panels/?name=pdu-lab" "dcim/devices/?name__isw=pdu-" "dcim/racks/?name__isw=pdu-r0"; do
  n="$(count "${ep}")"
  [ "${n}" = "0" ] || fail "wipe cleared ${ep%%/?*}" "${n} left"
done
ok "wiped"

echo
if [ "${FAILURES}" -eq 0 ]; then echo "✅ pdu: everything asserted holds"; exit 0; fi
echo "❌ pdu: ${FAILURES} assertion(s) failed"
exit 1
