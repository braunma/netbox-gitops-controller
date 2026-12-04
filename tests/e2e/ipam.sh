#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# IPAM end to end, against a real NetBox: every IPAM kind the controller
# manages — RIRs, route targets, VRF targets, aggregates, prefixes, ASNs, IP
# ranges, addresses on no interface, dual-stack interface addresses, and the
# services of devices and VMs — through the whole lifecycle:
#
#   1. a first sync creates it all, with the references resolved in one run;
#   2. a second full sync has nothing to do, and drift detection agrees;
#   3. a rename keeps the object's ID and the references to it;
#   4. a change-based sync applies an edit and leaves the rest alone;
#   5. drift made by hand stays through a change-based sync and is reverted
#      by --full;
#   6. a removal is only listed by a change-based --prune, survives a
#      `--only devices` prune (the VM phase did not run), and is deleted by a
#      full --prune;
#   7. objects without the gitops tag survive every prune;
#   8. `export` writes those objects so that merging them only adds the tag.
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
git_() { git -C "${DIR}" -c user.name=e2e -c user.email=e2e@example.com "$@"; }
commit() { git_ add -A && git_ commit -q -m "$1"; }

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
VERSION="$(api status/ | python3 -c 'import json,sys; print(json.load(sys.stdin)["netbox-version"])')"
echo "==> NetBox ${VERSION}"
NEW_SERVICES="$(python3 -c 'import sys; m,n=map(int,sys.argv[1].split(".")[:2]); print(int((m,n)>=(4,3)))' "${VERSION}")"
wipe

# ---------------------------------------------------------------------------
echo "==> unmanaged objects (no gitops tag), and the IPAM role a range uses"
HAND_RIR="$(post ipam/rirs '{"name":"Hand RIR","slug":"hand-rir"}' | created_id)"
HAND_RT="$(post ipam/route-targets '{"name":"65099:9"}' | created_id)"
HAND_AGG="$(post ipam/aggregates "{\"prefix\":\"192.0.2.0/24\",\"rir\":${HAND_RIR}}" | created_id)"
HAND_ASN="$(post ipam/asns "{\"asn\":65099,\"rir\":${HAND_RIR}}" | created_id)"
HAND_RANGE="$(post ipam/ip-ranges '{"start_address":"198.51.100.10/24","end_address":"198.51.100.20/24"}' | created_id)"
HAND_IP="$(post ipam/ip-addresses '{"address":"198.51.100.99/24","role":"vip"}' | created_id)"
POOLS="$(id_of "ipam/roles/?slug=pools")"
[ -z "${POOLS}" ] && POOLS="$(post ipam/roles '{"name":"Pools","slug":"pools"}' | created_id)"
for v in HAND_RIR HAND_RT HAND_AGG HAND_ASN HAND_RANGE HAND_IP POOLS; do
  [ -n "${!v}" ] || { echo "seeding ${v} failed"; exit 1; }
done
ok "seeded" "rir ${HAND_RIR}, rt ${HAND_RT}, aggregate ${HAND_AGG}, asn ${HAND_ASN}, range ${HAND_RANGE}, ip ${HAND_IP}"

# ---------------------------------------------------------------------------
mkdir -p "${DIR}"/definitions/{sites,roles,device_types,rirs,route_targets,vrfs,vlans,prefixes,aggregates,asns,ip_ranges,ip_addresses} \
         "${DIR}"/inventory/hardware/active "${DIR}"/inventory/virtual/prod
cat > "${DIR}/definitions/sites/sites.yaml" <<'YAML'
- { name: "IPAM Lab", slug: "ipam-lab" }
YAML
cat > "${DIR}/definitions/roles/roles.yaml" <<'YAML'
- { name: "Server", slug: "server", color: "2196f3", vm_role: true }
YAML
cat > "${DIR}/definitions/device_types/box.yaml" <<'YAML'
- { manufacturer: "Acme", model: "Box", slug: "acme-box", u_height: 1 }
YAML
cat > "${DIR}/definitions/rirs/rirs.yaml" <<'YAML'
- { name: "RFC 1918", slug: "rfc1918x", is_private: true }
- { name: "RFC 3849", slug: "rfc3849", is_private: true, description: "documentation space" }
YAML
cat > "${DIR}/definitions/route_targets/rts.yaml" <<'YAML'
- { name: "65066:1" }
- { name: "65066:2", description: "to be removed" }
YAML
cat > "${DIR}/definitions/vrfs/vrfs.yaml" <<'YAML'
- name: "Lab"
  rd: "65066:1"
  import_targets: ["65066:1"]
  export_targets: ["65066:1", "65066:2"]
YAML
cat > "${DIR}/definitions/prefixes/prefixes.yaml" <<'YAML'
- { prefix: "10.66.0.0/24", site: "ipam-lab", vrf: "Lab", vlan: "lab", role: "pools" }
- { prefix: "2001:db8:66::/64", site: "ipam-lab", vrf: "Lab" }
YAML
cat > "${DIR}/definitions/vlans/vlans.yaml" <<'YAML'
- { name: "lab", vid: 66, site: "ipam-lab", role: "pools" }
YAML
cat > "${DIR}/definitions/aggregates/aggregates.yaml" <<'YAML'
- { prefix: "10.0.0.0/8", rir: "rfc1918x", date_added: "2024-01-15" }
- { prefix: "2001:db8::/32", rir: "rfc3849" }
YAML
cat > "${DIR}/definitions/asns/asns.yaml" <<'YAML'
- { asn: 4200000066, rir: "rfc1918x", sites: ["ipam-lab"] }
- { asn: 4200000067, rir: "rfc3849" }
YAML
cat > "${DIR}/definitions/ip_ranges/ranges.yaml" <<'YAML'
- { start_address: "10.66.0.100/24", end_address: "10.66.0.150/24", role: "pools", mark_utilized: true }
- { start_address: "10.66.0.160/24", end_address: "10.66.0.170/24", description: "to be removed" }
YAML
cat > "${DIR}/definitions/ip_addresses/vips.yaml" <<'YAML'
- { address: "10.66.0.10/24", role: "vip", dns_name: "vip.lab.example.com" }
- { address: "10.66.0.250/24", status: "reserved", description: "to be removed" }
YAML
cat > "${DIR}/inventory/hardware/active/servers.yaml" <<'YAML'
- name: "ipam-srv-01"
  site: "ipam-lab"
  role: "server"
  device_type: "acme-box"
  interfaces:
    - name: "eth0"
      type: "1000base-t"
      address_role: "primary"
      ips:
        - "10.66.0.5/24"
        - { address: "2001:db8:66::5/64", dns_name: "srv.lab.example.com" }
    - name: "lo0"
      type: "virtual"
      ips:
        - { address: "10.66.0.255/32", role: "loopback" }
  services:
    - { name: "ssh", protocol: "tcp", ports: [22], ip_addresses: ["10.66.0.5/24"] }
    - { name: "https", protocol: "tcp", ports: [443, 8443] }
YAML
cat > "${DIR}/inventory/virtual/prod/vms.yaml" <<'YAML'
- name: "ipam-vm-01"
  site: "ipam-lab"
  role: "server"
  interfaces:
    - name: "eth0"
      address_role: "primary"
      ips:
        - "10.66.0.21/24"
        - "2001:db8:66::21/64"
  services:
    - { name: "dns", protocol: "udp", ports: [53] }
YAML
git -C "${DIR}" init -q
commit "initial"

# ---------------------------------------------------------------------------
echo "==> 1. first sync"
"${BIN}" --data-dir "${DIR}" --full --dry-run >"${WORK}/plan0.log" 2>&1 || fail "a dry run on an empty NetBox succeeds" "see plan0.log"
is "a dry run created nothing" "$(count 'ipam/rirs/?tag=gitops')" "0"
sync first --prune || { fail "first sync" "exit $?"; tail -20 "${WORK}/first.log"; }
expect "first sync succeeded" first 'created'

VRF="$(id_of 'ipam/vrfs/?name=Lab')"
RT1="$(id_of 'ipam/route-targets/?name=65066:1')"
RT2="$(id_of 'ipam/route-targets/?name=65066:2')"
RIR="$(id_of 'ipam/rirs/?slug=rfc1918x')"
is "VRF imports 65066:1" "$(q 'ipam/vrfs/?name=Lab' '[t["name"] for t in r[0]["import_targets"]]')" "['65066:1']"
is "VRF exports both targets" "$(q 'ipam/vrfs/?name=Lab' 'sorted(t["name"] for t in r[0]["export_targets"])')" "['65066:1', '65066:2']"
is "aggregate allocated from its RIR" "$(q 'ipam/aggregates/?prefix=10.0.0.0/8' 'r[0]["rir"]["slug"]+" "+r[0]["date_added"]')" "rfc1918x 2024-01-15"
is "ASN with its site" "$(q 'ipam/asns/?asn=4200000066' 'r[0]["rir"]["slug"]+" "+",".join(s["slug"] for s in r[0]["sites"])')" "rfc1918x ipam-lab"
is "range: role, VRF from its prefix" "$(q 'ipam/ip-ranges/?start_address=10.66.0.100/24' 'r[0]["role"]["slug"]+" "+r[0]["vrf"]["name"]+" "+str(r[0]["mark_utilized"])')" "pools Lab True"
is "VIP: role, name, VRF from its prefix" "$(q 'ipam/ip-addresses/?address=10.66.0.10/24' 'r[0]["role"]["value"]+" "+r[0]["dns_name"]+" "+r[0]["vrf"]["name"]+" "+str(r[0]["assigned_object_id"])')" "vip vip.lab.example.com Lab None"
is "prefix role (an IPAM role, by ID)" "$(q 'ipam/prefixes/?prefix=10.66.0.0/24' 'r[0]["role"]["slug"]+" "+r[0]["vlan"]["name"]')" "pools lab"
is "VLAN role" "$(q 'ipam/vlans/?vid=66' 'r[0]["role"]["slug"]')" "pools"
is "reservation" "$(q 'ipam/ip-addresses/?address=10.66.0.250/24' 'r[0]["status"]["value"]')" "reserved"
is "loopback role on an interface address" "$(q 'ipam/ip-addresses/?address=10.66.0.255/32' 'r[0]["role"]["value"]')" "loopback"

DEV="$(id_of 'dcim/devices/?name=ipam-srv-01')"
VM="$(id_of 'virtualization/virtual-machines/?name=ipam-vm-01')"
V4="$(id_of 'ipam/ip-addresses/?address=10.66.0.5/24')"
V6="$(id_of 'ipam/ip-addresses/?address=2001:db8:66::5/64')"
is "device primary_ip4 is the first IPv4" "$(q "dcim/devices/?id=${DEV}" 'r[0]["primary_ip4"]["id"]')" "${V4}"
is "device primary_ip6 is the IPv6" "$(q "dcim/devices/?id=${DEV}" 'r[0]["primary_ip6"]["id"]')" "${V6}"
is "loopback is not primary" "$(q "dcim/devices/?id=${DEV}" 'r[0]["primary_ip4"]["address"]')" "10.66.0.5/24"
is "VM has both addresses on eth0" "$(count "ipam/ip-addresses/?virtual_machine_id=${VM}")" "2"
is "VM primary_ip6 set" "$(q "virtualization/virtual-machines/?id=${VM}" 'r[0]["primary_ip6"]["address"]')" "2001:db8:66::21/64"
if [ "${NEW_SERVICES}" = "1" ]; then
  is "ssh hangs off the device (parent_object)" "$(q 'ipam/services/?name=ssh' 'r[0]["parent_object_type"]+" "+str(r[0]["parent_object_id"])')" "dcim.device ${DEV}"
  is "dns hangs off the VM (parent_object)" "$(q 'ipam/services/?name=dns' 'r[0]["parent_object_type"]+" "+str(r[0]["parent_object_id"])')" "virtualization.virtualmachine ${VM}"
else
  is "ssh hangs off the device" "$(q 'ipam/services/?name=ssh' 'r[0]["device"]["id"]')" "${DEV}"
  is "dns hangs off the VM" "$(q 'ipam/services/?name=dns' 'r[0]["virtual_machine"]["id"]')" "${VM}"
fi
is "ssh listens on the device's IPv4 only" "$(q 'ipam/services/?name=ssh' '[a["id"] for a in r[0]["ipaddresses"]]')" "[${V4}]"
is "https has both ports" "$(q 'ipam/services/?name=https' 'r[0]["ports"]')" "[443, 8443]"

# ---------------------------------------------------------------------------
echo "==> 2. converged"
converged "after the first sync"
sync noop --prune --detailed-exitcode; rc=$?
is "an unchanged repository: change-based sync exits 0" "${rc}" "0"
expect "and selects nothing" noop 'Nothing declared was added or changed'

# ---------------------------------------------------------------------------
echo "==> 3. rename an RIR (rename_from)"
python3 - "${DIR}" <<'PY'
import pathlib, sys
d = pathlib.Path(sys.argv[1]) / "definitions"
for f in [d / "rirs/rirs.yaml", d / "aggregates/aggregates.yaml", d / "asns/asns.yaml"]:
    s = f.read_text()
    if f.name == "rirs.yaml":
        s = s.replace('slug: "rfc1918x"', 'slug: "rfc1918", rename_from: "rfc1918x"')
    else:
        s = s.replace('"rfc1918x"', '"rfc1918"')
    f.write_text(s)
PY
commit "rename the RIR"
sync rename || fail "rename sync" "exit $?"
is "the RIR kept its ID under the new slug" "$(id_of 'ipam/rirs/?slug=rfc1918')" "${RIR}"
is "the old slug is gone" "$(count 'ipam/rirs/?slug=rfc1918x')" "0"
is "the aggregate still points at it" "$(q 'ipam/aggregates/?prefix=10.0.0.0/8' 'r[0]["rir"]["id"]')" "${RIR}"
sed -i 's/, rename_from: "rfc1918x"//' "${DIR}/definitions/rirs/rirs.yaml"
commit "drop rename_from"
converged "after the rename"

# ---------------------------------------------------------------------------
echo "==> 4. a change-based sync applies an edit"
VIP="$(id_of 'ipam/ip-addresses/?address=10.66.0.10/24')"
sed -i 's/role: "vip", dns_name/role: "anycast", dns_name/' "${DIR}/definitions/ip_addresses/vips.yaml"
cat >> "${DIR}/definitions/route_targets/rts.yaml" <<'YAML'
- { name: "65066:3" }
YAML
sed -i 's/import_targets: \["65066:1"\]/import_targets: ["65066:1", "65066:3"]/' "${DIR}/definitions/vrfs/vrfs.yaml"
commit "anycast VIP, a third route target"
sync plan-edit --dry-run
expect "the plan names the VIP, in its VRF" plan-edit 'IP address Lab/10.66.0.10/24: changed: role'
expect "and the new route target" plan-edit 'route target 65066:3: new'
expect "and skips the devices" plan-edit 'Skipping phase .*devices'
sync edit || fail "change-based sync" "exit $?"
is "the VIP is anycast now, same object" "$(q "ipam/ip-addresses/?id=${VIP}" 'r[0]["role"]["value"]')" "anycast"
is "the VRF imports the new target" "$(q 'ipam/vrfs/?name=Lab' 'sorted(t["name"] for t in r[0]["import_targets"])')" "['65066:1', '65066:3']"
converged "after the edit"

# ---------------------------------------------------------------------------
echo "==> 5. drift"
patch "ipam/ip-addresses/${VIP}" '{"dns_name":"hacked.example.com"}'
patch "ipam/asns/$(id_of 'ipam/asns/?asn=4200000066')" '{"sites":[]}'
sync drift-cb
is "a change-based sync leaves drift alone" "$(q "ipam/ip-addresses/?id=${VIP}" 'r[0]["dns_name"]')" "hacked.example.com"
sync drift-full --full
is "--full reverts the VIP's name" "$(q "ipam/ip-addresses/?id=${VIP}" 'r[0]["dns_name"]')" "vip.lab.example.com"
is "--full restores the ASN's site" "$(q 'ipam/asns/?asn=4200000066' '[s["slug"] for s in r[0]["sites"]]')" "['ipam-lab']"

# ---------------------------------------------------------------------------
echo "==> 6. removals: listed, kept by --only devices, deleted by --full --prune"
python3 - "${DIR}" <<'PY'
import pathlib, sys
d = pathlib.Path(sys.argv[1])
def edit(rel, old, new):
    f = d / rel
    s = f.read_text()
    assert old in s, (rel, old)
    f.write_text(s.replace(old, new))
edit("definitions/route_targets/rts.yaml", '- { name: "65066:2", description: "to be removed" }\n', "")
edit("definitions/vrfs/vrfs.yaml", 'export_targets: ["65066:1", "65066:2"]', 'export_targets: ["65066:1"]')
edit("definitions/aggregates/aggregates.yaml", '- { prefix: "2001:db8::/32", rir: "rfc3849" }\n', "")
edit("definitions/asns/asns.yaml", '- { asn: 4200000067, rir: "rfc3849" }\n', "")
edit("definitions/ip_ranges/ranges.yaml", '- { start_address: "10.66.0.160/24", end_address: "10.66.0.170/24", description: "to be removed" }\n', "")
edit("definitions/ip_addresses/vips.yaml", '- { address: "10.66.0.250/24", status: "reserved", description: "to be removed" }\n', "")
edit("inventory/hardware/active/servers.yaml", '    - { name: "https", protocol: "tcp", ports: [443, 8443] }\n', "")
edit("inventory/virtual/prod/vms.yaml", '        - "2001:db8:66::21/64"\n', "")
edit("inventory/virtual/prod/vms.yaml", '  services:\n    - { name: "dns", protocol: "udp", ports: [53] }\n', "")
PY
commit "remove one of each"

present() { # present <label> <endpoint?query> <want count>
  is "$1" "$(count "$2")" "$3"
}
removed_all() { # removed_all <label> <want count>
  present "$1: route target 65066:2" 'ipam/route-targets/?name=65066:2' "$2"
  present "$1: aggregate 2001:db8::/32" 'ipam/aggregates/?prefix=2001:db8::/32' "$2"
  present "$1: ASN 4200000067" 'ipam/asns/?asn=4200000067' "$2"
  present "$1: range 10.66.0.160-170" 'ipam/ip-ranges/?start_address=10.66.0.160/24' "$2"
  present "$1: reservation 10.66.0.250" 'ipam/ip-addresses/?address=10.66.0.250/24' "$2"
  present "$1: https service" 'ipam/services/?name=https' "$2"
  present "$1: VM IPv6 address" 'ipam/ip-addresses/?address=2001:db8:66::21/64' "$2"
  present "$1: dns service" 'ipam/services/?name=dns' "$2"
}

sync cb-prune --prune
expect "a change-based --prune lists the removals" cb-prune 'No longer declared'
removed_all "change-based --prune keeps" 1

sync only-devices --only devices --full --prune
present "--only devices keeps the VM's address" 'ipam/ip-addresses/?address=2001:db8:66::21/64' 1
present "--only devices keeps the VM's service" 'ipam/services/?name=dns' 1
present "--only devices keeps the device's removed service" 'ipam/services/?name=https' 1

sync only-network --only network --full --prune
present "--only network deletes the route target" 'ipam/route-targets/?name=65066:2' 0
present "--only network deletes the aggregate" 'ipam/aggregates/?prefix=2001:db8::/32' 0
present "--only network deletes the ASN" 'ipam/asns/?asn=4200000067' 0
present "--only network deletes the range" 'ipam/ip-ranges/?start_address=10.66.0.160/24' 0
present "--only network keeps the reservation (an IP address)" 'ipam/ip-addresses/?address=10.66.0.250/24' 1

sync full-prune --full --prune || fail "full prune" "exit $?"
removed_all "--full --prune deletes" 0
present "the VM's IPv4 stays" 'ipam/ip-addresses/?address=10.66.0.21/24' 1
present "the device's ssh stays" 'ipam/services/?name=ssh' 1
present "the RIR still used by the aggregate stays" 'ipam/rirs/?slug=rfc1918' 1
converged "after the removals"

# ---------------------------------------------------------------------------
echo "==> 7. unmanaged objects survived every prune"
present "hand-made RIR" "ipam/rirs/?id=${HAND_RIR}" 1
present "hand-made route target" "ipam/route-targets/?id=${HAND_RT}" 1
present "hand-made aggregate" "ipam/aggregates/?id=${HAND_AGG}" 1
present "hand-made ASN" "ipam/asns/?id=${HAND_ASN}" 1
present "hand-made range" "ipam/ip-ranges/?id=${HAND_RANGE}" 1
present "hand-made address" "ipam/ip-addresses/?id=${HAND_IP}" 1

# ---------------------------------------------------------------------------
echo "==> 8. export adopts the hand-made objects with nothing but the tag"
"${BIN}" --data-dir "${DIR}" export >"${WORK}/export.log" 2>&1 || fail "export" "exit $?"
for f in rirs route_targets aggregates asns ip_ranges ip_addresses; do
  # Into the file that declares the kind already, below what is there.
  file="$(grep -l 'Added by "netbox-gitops export"' "${DIR}/definitions/${f}"/*.yaml 2>/dev/null | head -1)"
  [ -n "${file}" ] && ok "export added to definitions/${f}" "$(basename "${file}")" || fail "export added to definitions/${f}" "no file was added to"
done
grep -q 'hand-rir' "${DIR}/definitions/rirs/"*.yaml && ok "the hand-made RIR is in it" || fail "the hand-made RIR is in it"
"${BIN}" --data-dir "${DIR}" --full --dry-run >"${WORK}/adopt-plan.log" 2>&1
others="$(grep -E '^\S*\s*│ ~ ' "${WORK}/adopt-plan.log" | grep -vE '~ tags:' | head -5)"
creates="$(grep -cE 'Creating ' "${WORK}/adopt-plan.log")"
[ -z "${others}" ] && ok "adopting changes no field but tags" || fail "adopting changes no field but tags" "${others}"
is "adopting creates nothing" "${creates}" "0"
commit "adopt the hand-made objects"
sync adopt --full || fail "adopt" "exit $?"
present "the hand-made RIR is managed now" "ipam/rirs/?id=${HAND_RIR}&tag=gitops" 1
present "the hand-made range is managed now" "ipam/ip-ranges/?id=${HAND_RANGE}&tag=gitops" 1
converged "after adopting"

# ---------------------------------------------------------------------------
echo "==> cleanup"
wipe
for ep in ipam/ip-addresses ipam/ip-ranges ipam/asns ipam/aggregates ipam/route-targets ipam/rirs ipam/services; do
  n="$(count "${ep}/?tag=gitops")"
  [ "${n}" = "0" ] || fail "wipe cleared ${ep}" "${n} left"
done
del "ipam/roles/${POOLS}"
ok "wiped"

echo
if [ "${FAILURES}" -eq 0 ]; then echo "✅ ipam: everything asserted holds"; exit 0; fi
echo "❌ ipam: ${FAILURES} assertion(s) failed"
exit 1
