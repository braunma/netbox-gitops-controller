#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Walk the collect path end to end, on the repository's own sample data.
#
# Unlike its neighbours this needs no NetBox and no credentials, because the
# claim it checks is precisely that collect never touches one: everything on
# this path ends at a changed file in a working copy. It is the demonstration
# docs/INGEST.md describes, run rather than written down.
#
# It asserts what the design rests on:
#
#   1. a Proxmox guest absent from the YAML appears as generated, appliable
#      YAML, and re-running an unchanged collect changes nothing at all;
#   2. declaring a discovered guest yourself takes it back out again;
#   3. a DNS source run after Proxmox names the addresses Proxmox reported,
#      and only those the repository declares.
#
#   E2E_KEEP   set to 1 to leave the work directory in place for inspection
#   E2E_WORK   where the binary, dataset and logs are written
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${REPO_ROOT}"

WORK="${E2E_WORK:-$(mktemp -d)}"
BIN="${WORK}/netbox-gitops"
DATA="${WORK}/data"
FAILURES=0

fail() { printf '  ✗ %-46s %s\n' "$1" "${2:-}"; FAILURES=$((FAILURES+1)); }
ok()   { printf '  ✓ %-46s %s\n' "$1" "${2:-}"; }

# contains <label> <file> <needle>
contains() {
  if grep -qF -- "$3" "$2"; then ok "$1"; else fail "$1" "expected to find: $3"; fi
}

# absent <label> <file> <needle>
absent() {
  if grep -qF -- "$3" "$2"; then fail "$1" "did not expect to find: $3"; else ok "$1"; fi
}

cleanup() {
  if [ "${E2E_KEEP:-0}" = "1" ] || [ "${FAILURES}" -gt 0 ]; then
    printf '\nWork directory kept: %s\n' "${WORK}"
  else
    rm -rf "${WORK}"
  fi
}
trap cleanup EXIT

echo "Building..."
go build -o "${BIN}" ./cmd/netbox-gitops/ || { echo "build failed"; exit 1; }

# A throwaway copy of the committed sample data, so the repository is untouched.
cp -r example "${DATA}"
echo
echo "── 1. An undeclared VM becomes appliable YAML ───────────────"
# A fake Proxmox serving the three endpoints the collector reads, so `collect`
# runs for real rather than against a mock inside the test binary. Two guests:
# one the sample data declares (web-01) and one it has never heard of.
cat > "${WORK}/fake-pve.py" <<'PY'
import http.server, json, sys

DATA = {
    "/api2/json/version": {"version": "8.2.2", "release": "8.2"},
    "/api2/json/cluster/resources": [
        {"vmid": 101, "name": "web-01", "node": "pve-01", "type": "qemu",
         "status": "running", "maxcpu": 8, "maxmem": 17179869184, "maxdisk": 214748364800},
        {"vmid": 104, "name": "cache-01", "node": "pve-02", "type": "qemu",
         "status": "running", "maxcpu": 2, "maxmem": 4294967296, "maxdisk": 53687091200},
        {"vmid": 800, "name": "ubuntu-template", "node": "pve-01", "type": "qemu",
         "status": "stopped", "maxcpu": 2, "maxmem": 2147483648, "template": 1},
    ],
    "/api2/json/nodes/pve-01/qemu/101/config": {"cores": 8, "net0": "virtio=BC:24:11:00:00:01,bridge=vmbr0"},
    "/api2/json/nodes/pve-02/qemu/104/config": {"cores": 2, "net0": "virtio=BC:24:11:00:00:04,bridge=vmbr0"},
}

class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        # Proxmox filters the resource list with ?type=vm; key on the path.
        self.path = self.path.split("?", 1)[0]
        if self.path not in DATA:
            self.send_error(404)
            return
        body = json.dumps({"data": DATA[self.path]}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass

# An optional second argument is a JSON file whose paths replace or extend the
# ones above, so a later section can serve a different cluster.
if len(sys.argv) > 2:
    DATA.update(json.load(open(sys.argv[2])))

http.server.HTTPServer(("127.0.0.1", int(sys.argv[1])), Handler).serve_forever()
PY

PVE_PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')
python3 "${WORK}/fake-pve.py" "${PVE_PORT}" & PVE_PID=$!
trap 'kill "${PVE_PID}" 2>/dev/null; cleanup' EXIT
for _ in $(seq 1 50); do
  curl -sS --noproxy '*' "http://127.0.0.1:${PVE_PORT}/api2/json/version" >/dev/null 2>&1 && break
  sleep 0.1
done

cat > "${DATA}/collectors.yaml" <<YAML
sources:
  - name: pve-prod
    type: proxmox
    url: http://127.0.0.1:${PVE_PORT}
    token_env: PROXMOX_TOKEN
    cluster: berlin-prod-cluster
YAML

PROXMOX_TOKEN="root@pam!e2e=unused" NO_PROXY='*' no_proxy='*' \
  "${BIN}" collect --data-dir "${DATA}" --detailed-exitcode > "${WORK}/collect.log" 2>&1
[ $? -eq 2 ] && ok "collect reports what it found" || fail "collect reports what it found" "see ${WORK}/collect.log"

GENERATED="${DATA}/inventory/discovered/virtual/pve-prod/berlin-prod-cluster.yaml"
if [ -f "${GENERATED}" ]; then ok "a generated VM file was written" "${GENERATED#${DATA}/}"; else fail "a generated VM file was written"; fi
contains "the undeclared guest is in it"       "${GENERATED}" 'name: "cache-01"'
contains "with the facts the scan reported"    "${GENERATED}" "vmid: 104"
contains "and its NIC"                         "${GENERATED}" 'mac_address: "BC:24:11:00:00:04"'
contains "it says it was generated"            "${GENERATED}" "# Generated by"
absent  "the declared guest is not duplicated" "${GENERATED}" "web-01"
absent  "a template is not documented as a VM" "${GENERATED}" "ubuntu-template"

# The declared guest's facts went into the hand-written file instead.
contains "the declared guest's facts went to its own file" \
  "${DATA}/inventory/virtual/prod/web-01.yaml" "vcpus: 8"

# yamlcheck accepts the generated file: it is meant to be appliable as it is.
go run ./cmd/yamlcheck "${DATA}" > "${WORK}/yamlcheck-generated.log" 2>&1
if [ $? -eq 0 ]; then ok "yamlcheck accepts the generated VM file"; else fail "yamlcheck accepts the generated VM file" "see ${WORK}/yamlcheck-generated.log"; fi

# A second collect of the same cluster is byte-identical.
cp "${GENERATED}" "${WORK}/generated.first"
PROXMOX_TOKEN="root@pam!e2e=unused" NO_PROXY='*' no_proxy='*' \
  "${BIN}" collect --data-dir "${DATA}" --detailed-exitcode > "${WORK}/collect2.log" 2>&1
[ $? -eq 0 ] && ok "a second collect has nothing to do" || fail "a second collect has nothing to do" "expected exit 0"
if cmp -s "${GENERATED}" "${WORK}/generated.first"; then ok "the generated file is byte-stable"; else fail "the generated file is byte-stable"; fi

kill "${PVE_PID}" 2>/dev/null
trap cleanup EXIT
rm "${DATA}/collectors.yaml"

echo
echo "── 2. Adopting a discovered VM removes it from the file ────"
mkdir -p "${DATA}/inventory/virtual/prod"
cat > "${DATA}/inventory/virtual/prod/cache-01.yaml" <<'YAML'
# Adopted from the generated file by declaring it here. The generated file is
# deliberately left untouched: the next run is what removes the block from it.
- name: "cache-01"
  cluster: "berlin-prod-cluster"
  role_slug: "vm"
  vcpus: 2
YAML
python3 "${WORK}/fake-pve.py" "${PVE_PORT}" & PVE_PID=$!
trap 'kill "${PVE_PID}" 2>/dev/null; cleanup' EXIT
for _ in $(seq 1 50); do
  curl -sS --noproxy '*' "http://127.0.0.1:${PVE_PORT}/api2/json/version" >/dev/null 2>&1 && break
  sleep 0.1
done
cat > "${DATA}/collectors.yaml" <<YAML
sources:
  - name: pve-prod
    type: proxmox
    url: http://127.0.0.1:${PVE_PORT}
    token_env: PROXMOX_TOKEN
    cluster: berlin-prod-cluster
YAML
PROXMOX_TOKEN="root@pam!e2e=unused" NO_PROXY='*' no_proxy='*' \
  "${BIN}" collect --data-dir "${DATA}" --detailed-exitcode > "${WORK}/adopt.log" 2>&1
[ $? -eq 2 ] && ok "the adoption is reported as a change" || fail "the adoption is reported as a change" "see ${WORK}/adopt.log"
contains "the summary names it an adoption" "${WORK}/adopt.log" "Adopted:"
# cache-01 was the only guest in the generated file, so the file goes away.
if [ -f "${GENERATED}" ]; then
  absent "the adopted guest left the generated file" "${GENERATED}" 'name: "cache-01"'
else
  ok "the emptied generated file was removed"
fi
contains "the operator's own declaration survived" "${DATA}/inventory/virtual/prod/cache-01.yaml" 'role_slug: "vm"'
go run ./cmd/yamlcheck "${DATA}" > "${WORK}/yamlcheck-adopted.log" 2>&1
if [ $? -eq 0 ]; then ok "yamlcheck still passes after the adoption"; else fail "yamlcheck still passes after the adoption" "see ${WORK}/yamlcheck-adopted.log"; fi
# And it stays adopted.
PROXMOX_TOKEN="root@pam!e2e=unused" NO_PROXY='*' no_proxy='*' \
  "${BIN}" collect --data-dir "${DATA}" --detailed-exitcode > "${WORK}/adopt2.log" 2>&1
[ $? -eq 0 ] && ok "a further run has nothing to do" || fail "a further run has nothing to do" "expected exit 0"
kill "${PVE_PID}" 2>/dev/null
trap cleanup EXIT
rm -f "${DATA}/collectors.yaml"

echo
echo "── 3. DNS names land on what Proxmox found, in one run ─────"
# The cluster gains a container with a static address. The DNS source comes
# after Proxmox in the configuration, so it sees the file Proxmox just wrote
# and names the new guest's address in the same run.
cat > "${WORK}/pve-dns.json" <<'JSON'
{
  "/api2/json/cluster/resources": [
    {"vmid": 101, "name": "web-01", "node": "pve-01", "type": "qemu",
     "status": "running", "maxcpu": 8, "maxmem": 17179869184, "maxdisk": 214748364800},
    {"vmid": 104, "name": "cache-01", "node": "pve-02", "type": "qemu",
     "status": "running", "maxcpu": 2, "maxmem": 4294967296, "maxdisk": 53687091200},
    {"vmid": 105, "name": "app-01", "node": "pve-02", "type": "lxc",
     "status": "running", "maxcpu": 2, "maxmem": 2147483648, "maxdisk": 10737418240}
  ],
  "/api2/json/nodes/pve-02/lxc/105/config": {
    "cores": 2, "net0": "name=eth0,bridge=vmbr0,hwaddr=BC:24:11:00:00:05,ip=10.0.100.55/24"
  }
}
JSON
cat > "${WORK}/zones.yml" <<'YAML'
zones:
  - name: berlin.example.com
    records:
      - { name: app-01,  type: A,     value: 10.0.100.55 }
      - { name: web-01,  type: A,     value: 10.0.100.21 }   # already in web-01.yaml
      - { name: www,     type: CNAME, value: web-01 }        # no address, ignored
      - { name: printer, type: A,     value: 10.0.100.99 }   # declared nowhere
YAML
python3 "${WORK}/fake-pve.py" "${PVE_PORT}" "${WORK}/pve-dns.json" & PVE_PID=$!
trap 'kill "${PVE_PID}" 2>/dev/null; cleanup' EXIT
for _ in $(seq 1 50); do
  curl -sS --noproxy '*' "http://127.0.0.1:${PVE_PORT}/api2/json/version" >/dev/null 2>&1 && break
  sleep 0.1
done
cat > "${DATA}/collectors.yaml" <<YAML
sources:
  - name: pve-prod
    type: proxmox
    url: http://127.0.0.1:${PVE_PORT}
    token_env: PROXMOX_TOKEN
    cluster: berlin-prod-cluster
  - name: dns-ansible
    type: dns
    path: ${WORK}/zones.yml
YAML
cp "${DATA}/inventory/virtual/prod/web-01.yaml" "${WORK}/web-01.before"
PROXMOX_TOKEN="root@pam!e2e=unused" NO_PROXY='*' no_proxy='*' \
  "${BIN}" collect --data-dir "${DATA}" --detailed-exitcode > "${WORK}/collect-dns.log" 2>&1
[ $? -eq 2 ] && ok "proxmox and dns run as one collect" || fail "proxmox and dns run as one collect" "see ${WORK}/collect-dns.log"
contains "the new guest was generated"         "${GENERATED}" 'name: "app-01"'
contains "with the address Proxmox reported"   "${GENERATED}" 'address: "10.0.100.55/24"'
contains "and the name DNS gives it"           "${GENERATED}" 'dns_name: "app-01.berlin.example.com"'
if cmp -s "${DATA}/inventory/virtual/prod/web-01.yaml" "${WORK}/web-01.before"; then
  ok "a name the YAML already has is left alone"
else
  fail "a name the YAML already has is left alone" "web-01.yaml changed"
fi
contains "an address declared nowhere is reported" "${WORK}/collect-dns.log" "10.0.100.99 (printer.berlin.example.com)"
absent  "and is not created"                   "${GENERATED}" "10.0.100.99"
go run ./cmd/yamlcheck "${DATA}" > "${WORK}/yamlcheck-dns.log" 2>&1
if [ $? -eq 0 ]; then ok "yamlcheck accepts the named file"; else fail "yamlcheck accepts the named file" "see ${WORK}/yamlcheck-dns.log"; fi
PROXMOX_TOKEN="root@pam!e2e=unused" NO_PROXY='*' no_proxy='*' \
  "${BIN}" collect --data-dir "${DATA}" --detailed-exitcode > "${WORK}/collect-dns2.log" 2>&1
[ $? -eq 0 ] && ok "a second run has nothing to do" || fail "a second run has nothing to do" "see ${WORK}/collect-dns2.log"
kill "${PVE_PID}" 2>/dev/null
trap cleanup EXIT
rm -f "${DATA}/collectors.yaml"

echo
if [ "${FAILURES}" -eq 0 ]; then
  echo "✅ ingest: everything asserted holds"
  exit 0
fi
echo "❌ ingest: ${FAILURES} assertion(s) failed"
exit 1
