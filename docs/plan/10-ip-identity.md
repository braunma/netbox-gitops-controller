# 10 — IP addresses Movable; unresolved VRFs skip (G-IP, G-PFX)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D6, D8 (IP paragraph), D12 · Matrix: [08](08-classification.md)

## Problem
Three call sites write `ipam/ip-addresses` with different lookups:
`network.go:ReconcileIPAddresses` (`vrf_id="null"` for global),
`devices.go:reconcileIPAddress` and `virtualization.go:reconcileVMIP` (no
`vrf_id` when no VRF; a VRF that does not resolve is **dropped silently**).
The lookup holds the mask, so a mask change creates a second address; a VRF
change creates a second address; a primary IP moved to another device/VM is
refused by NetBox. `ReconcilePrefixes` also drops an unresolved VRF silently.

## Target
- One identity for all three call sites: key = (VRF or global, **host
  address without mask**). Mask and assignment are attributes.
- Matched with `matchObjects` before the first address write of each phase,
  using the managed addresses read in bulk (reuse `PreloadAddresses`/the
  snapshot where it exists; no second mechanism).
- Fallback: exactly one *unclaimed* managed address with the same host in
  another VRF is the predecessor (VRF change, also from the GUI, D12); more
  than one → error before any write; then the live lookup for an untagged
  address (adoption).
- Moving a primary IP: release the primary on the old device/VM before the
  reassign; record it in the plan.
- An unresolved VRF on any IP address or prefix skips the object and marks the
  endpoint incomplete (as `scopeToVRF` does), never an unscoped lookup.
- "No VRF" keeps today's meaning for interface addresses and prefixes (owner
  decision pending); do not narrow to `vrf_id=null` there.

## Rules
- Do not edit `CHANGELOG.md`. Existing tests unchanged. Merge gate applies.

## Done when
- [ ] Merge gate: `make check`, `make coverage`, `make build`
- [ ] New tests: mask change → update; VRF change → update (YAML and GUI);
      primary IP moved to another device → one update, primary set on the
      new device; two candidates in other VRFs → error, no write; untagged
      address adopted; unresolved VRF → skipped, endpoint incomplete, prefix
      too; second run → 0 changes
- [ ] Report filled in

## Open questions
## Report
## Review
