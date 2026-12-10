# SPDX-License-Identifier: Apache-2.0
# Sourced by every e2e script that writes to NetBox, right after NETBOX_URL is
# checked. These scripts create, prune and delete every gitops-tagged object,
# so a mistyped NETBOX_URL must not reach a production NetBox: they run only
# against a NetBox on this machine (127.0.0.1, localhost, ::1) unless
# E2E_ALLOW_REMOTE_NETBOX=yes says the remote one is disposable (the GitLab
# e2e job's service container, for example). Exits 2 before any request.

e2e_netbox_host() {
  local rest="${1#*://}"   # drop the scheme
  rest="${rest%%/*}"       # drop the path
  rest="${rest%%\?*}"      # and a query without a path
  rest="${rest##*@}"       # drop user:password@
  case "${rest}" in
    \[*\]*) rest="${rest#\[}"; rest="${rest%%\]*}" ;;  # [::1]:8000 -> ::1
    *:*:*) ;;                                           # bare IPv6, no port
    *) rest="${rest%%:*}" ;;                            # host:port -> host
  esac
  printf '%s' "${rest}" | tr '[:upper:]' '[:lower:]'
}

e2e_guard_netbox() {
  local host
  host="$(e2e_netbox_host "${NETBOX_URL:-}")"
  case "${host}" in
    127.0.0.1|localhost|::1) return 0 ;;
  esac
  if [ "${E2E_ALLOW_REMOTE_NETBOX:-}" = "yes" ]; then
    echo "==> E2E_ALLOW_REMOTE_NETBOX=yes: running against ${host}" >&2
    return 0
  fi
  echo "error: NETBOX_URL points at '${host:-?}', which is not this machine." >&2
  echo "       This script creates and deletes every gitops-tagged object in that NetBox." >&2
  echo "       It runs only against 127.0.0.1, localhost or ::1; for a disposable remote" >&2
  echo "       NetBox, set E2E_ALLOW_REMOTE_NETBOX=yes." >&2
  exit 2
}

e2e_guard_netbox
