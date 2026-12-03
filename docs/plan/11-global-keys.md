# 11 — Slug-keyed kinds: slug and name as each other's fallback (G-GK)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D6, D8, D12 · Matrix: [08](08-classification.md)

## Problem
Sites, tags, device/IPAM roles, platforms, tenants, tenant groups, cluster
types, cluster groups, RIRs, VLAN groups and device types are applied through
`ensure()` with `lookup = {"slug": …}` (`foundation.go`, `network.go`,
`virtualization.go`, `device_types.go`). NetBox keeps the **name** unique as
well (device types: manufacturer + model). When the slug changes without
`rename_from` — in the YAML or in the GUI — the slug lookup misses, the create
collides with the unique name and the run stops mid-way. VLAN groups are
looked up by slug only, although NetBox scopes them (scope + slug).

## Target
- One mechanism in `ensure()`: an optional **secondary lookup** in
  `ensureSpec`, tried only after the primary lookup and `rename_from` missed.
  Exactly one hit → update that object by ID (its slug is set back to the
  YAML, D12 "YAML wins"); more than one → error before any write (G1); none
  → create as today. Each kind only declares its secondary lookup:
  name for the slug kinds; manufacturer + model for device types; for VLAN
  groups the primary key becomes scope + slug and the secondary scope + name.
- A candidate found by the secondary lookup whose slug is declared by another
  entry of the same kind in this run is **not** taken (no swapping); error.
- The reverse case (name edited, slug unchanged) already updates; add a test.
- No extra request in a run where every primary lookup hits.

## Rules
- Do not edit `CHANGELOG.md`. Existing tests unchanged. Merge gate applies.
- Do not use the NetBox at 127.0.0.1:8000; unit tests only.

## Done when
- [ ] Merge gate: `make check`, `make coverage`, `make build`
- [ ] Tests per mechanism, plus one per kind that it is wired: slug changed in
      YAML → updated, not created; slug edited in GUI → reverted; name edited
      → reverted; two name hits → error, no write; candidate whose slug is
      declared elsewhere → error; VLAN group with the same slug in two scopes
      → two groups, no ambiguity; converged run → no additional request
      (count); second run → 0 changes
- [ ] Report filled in

## Open questions
## Report
## Review
