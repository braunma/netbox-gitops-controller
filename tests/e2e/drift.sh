#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Drift detection, against a real NetBox with two accounts: one applies the
# YAML (the controller), the other edits NetBox the way a person does in the
# UI. See drift.py for what is asserted.
#
#   NETBOX_URL           base URL, e.g. http://netbox:8080
#   NETBOX_TOKEN         API token of an account that may create users
#                        (the controller's; v1 or v2)
#   NETBOX_PERSON_TOKEN  optional: token of a second account to edit with.
#                        Unset, the script creates the account itself.
#   E2E_KEEP             set to 1 to leave the work directory in place
#   E2E_WORK             where the binary, the repository and the logs go
#
# It prunes every gitops-tagged object and deletes devices, VMs, addresses,
# prefixes, VLANs, racks and sites: point it at a NetBox made for tests.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${REPO_ROOT}"

: "${NETBOX_URL:?NETBOX_URL must be set}"
source "${REPO_ROOT}/tests/e2e/guard.sh"
: "${NETBOX_TOKEN:?NETBOX_TOKEN must be set}"
export E2E_WORK="${E2E_WORK:-$(mktemp -d)}"
export E2E_BIN="${E2E_WORK}/netbox-gitops"
export E2E_SRC="${REPO_ROOT}"

echo "==> building"
go build -o "${E2E_BIN}" ./cmd/netbox-gitops/ || { echo "build failed"; exit 1; }

python3 -u tests/e2e/drift.py
STATUS=$?

if [ "${E2E_KEEP:-}" = "1" ]; then
  echo "work directory kept: ${E2E_WORK}"
else
  rm -rf "${E2E_WORK}"
fi
exit "${STATUS}"
