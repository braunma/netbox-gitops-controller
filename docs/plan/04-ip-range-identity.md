# 04 — IP ranges: match by VRF and addresses, move by overlap

Branch: `claude/gallant-sagan-363p8o` · Decisions: D1, D6 in [`../ARCHITECTURE.md`](../ARCHITECTURE.md)
Builds on: 01–03 (`pkg/reconciler/match.go`)

## Context

An IP range is looked up by `start_address + end_address + vrf_id`
(`pkg/reconciler/network.go`, `ReconcileIPRanges`). When its addresses change,
the lookup misses. NetBox refuses a range that overlaps another in the same
VRF, so creating the new range fails the whole sync. #122 patched this with
`rangeLookupByOverlap`: a managed, undeclared range of the same VRF that
overlaps the declared one is moved in place. It lists all ranges of the VRF
once **per declared range**.

## Decision (D6)

An IP range has no name. Its key is its natural identity:
`<vrf id or "global">/<start>-<end>`. The VRF is part of the key, because NetBox
scopes ranges per VRF (the same addresses in two VRFs are two ranges).

When the addresses change, the key changes; there is no `rename_from` for
ranges. The predecessor is found through the **fallback** of
`matchObjects`, which is the per-type hook built for this: among the managed
ranges of the same VRF that no declaration matched by key, exactly one that
overlaps the declared range is its predecessor. NetBox's own overlap rule is
the reason this is safe: such a range cannot coexist with the declared one.

## Flow in `ReconcileIPRanges`

1. **Read**: list the managed IP ranges once (`tag=`).
2. **Match**: before the first range write. Key as above. Fallback, in this
   order:
   a. a managed range of the same VRF, unmatched by key, that overlaps → the
      predecessor (moved in place). More than one → error before any write,
      naming them.
   b. otherwise one live lookup with today's filter (start + end + vrf_id)
      for an untagged range → adopted.
3. **Apply**: by ID for matched ranges.

## Rules

- A managed range can be claimed only once: by key first (as `matchObjects`
  already does), then by overlap. Two declared ranges overlapping the same
  unmatched managed range → error.
- Duplicates (two managed ranges with one key) → error before any write.
- Undeclared report only with `reportsUndeclared()`.
- `--dry-run`: a VRF only planned (ID 0) → the range is new, no request.

## Required details

1. Remove `rangeLookupByOverlap` and the `declared` map it needed.
2. The fallback needs "managed and not matched by key". If `matchObjects` does
   not expose that to the fallback, add the smallest change: e.g. pass the
   unclaimed managed objects to the fallback. Devices, VMs and VLANs must not
   change behaviour.
3. The range listing happens once per run, not per declared range.

## Not in this step

Prefixes and IP addresses (their keys, `prefix + vrf` and `address + vrf`, hold
no placement field; they get the generic duplicate check in step 5), VRFs,
the change-based sync, `--prune`.

## Done when

- [ ] Merge gate: `make check`, `make coverage` and `make build` pass; the branch is not behind `main`
- [ ] Existing IP range tests (from #122, in `ipam_reconcile_test.go` or wherever they live) pass **unchanged**
- [ ] New tests (fake NetBox):
  1. range whose end address changed → one update, no create
  2. same addresses in two VRFs → two ranges, both matched
  3. two declared ranges overlapping one unmatched managed range → error, no write
  4. one declared range overlapping two unmatched managed ranges → error, no write
  5. untagged range with the declared addresses → adopted
  6. untagged overlapping range → not moved; the create fails as NetBox would
     (or the run errors before writing; choose and document)
  7. second run → 0 changes
  8. a full sync with N ranges lists the ranges once (not N times)
  9. restricted / change-based run → no undeclared report
- [ ] `CHANGELOG.md`: short note
- [ ] Report section filled in

## Open questions

## Report

## Review
