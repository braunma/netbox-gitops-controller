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

- [x] Merge gate: `make check`, `make coverage` and `make build` pass; the branch is not behind `main`
- [x] Existing IP range tests (from #122, in `ipam_reconcile_test.go` or wherever they live) pass **unchanged**
- [x] New tests (fake NetBox)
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
- [x] `CHANGELOG.md`: short note
- [x] Report section filled in

## Open questions

_(implementer)_

- **One declared range overlapping two unmatched managed ranges (item 4,
  Flow 2a "More than one → error").** Not implemented as an error: the
  existing #122 test `TestReconcileIPRangesDoesNotMoveOtherRanges/two
  candidates` (`ip_range_move_test.go`) declares exactly this case and
  expects no error and a third range created. It must pass unchanged, so
  the behaviour stays as #122 left it: nothing is moved, the range is looked
  up by its addresses (fallback b) and, finding nothing, created; real
  NetBox refuses that create. Needs the architect's decision (see
  Deviations); the change is small: in `matchIPRanges`' fallback, return an
  error when `len(hits) > 1` instead of falling through to the lookup.
- **Untagged overlapping range (item 6): not moved, no error before the
  write.** The order prefers an error before any write; that is not
  possible either: `TestReconcileIPRangesDoesNotMoveOtherRanges/unmanaged`
  declares a range overlapping an untagged one and expects no error and two
  ranges. So the untagged range is left alone and the declared range is
  created, which real NetBox refuses ("Defined addresses overlap"), the
  same as before this step. Detecting it before the write would also cost a
  listing of every range of the VRF (untagged ones are not in the `tag=`
  listing), which item 3 of the required details rules out per range.
- **`matchObjects` change.** A new optional field `fallbackUnclaimed func(T,
  []client.Object) (int, error)`, used instead of `fallback` when set. It
  gets the managed objects no current or previous key claimed (computed
  once, the same list for every call), and an ID it returns is marked
  claimed, so a moved range is not reported undeclared. The `fallback`
  signature is unchanged because `match_test.go` passes a
  `func(matchDecl) (int, error)` to it; devices, VMs and VLANs do not set
  the new field and take the unchanged path.
- **"Claimed only once" is checked in the range fallback**, not in
  `matchObjects`: the fallback remembers, per unclaimed managed range, the
  first declared range that overlaps it; a second one is the error of
  rule 1 (both declared ranges and the managed one named). It counts every
  overlap, also of a declared range that overlaps several and moves none.
- **Key normalisation.** The key is `global` or `vrf:<id>`, then
  `<start>-<end>` as addresses without the mask, written by `netip` (so the
  case of an IPv6 address does not matter); a value that does not parse is
  used as written. A changed mask with the same addresses therefore matches
  by key and is an update.
- **`matchKind.name`** (optional, nil = the name field): ranges have no
  name, so the operator texts (duplicates, undeclared, rule 1 error) render
  `<start>-<end>`. Device, VM and VLAN texts are unchanged.
- **Plan label.** A matched range is applied by `{"id": N}`, and
  `recordLabel` falls back to `name` in the payload, which a range has not:
  the plan names it `id=<N>` instead of `end_address=<end>`. A moved range
  was already named so since #122. Not changed: it needs a change to
  `pkg/client` for one type; noted in the CHANGELOG.
- **Listing count (item 8).** The ranges are listed once (`tag=`); `Apply`
  still reads each matched range by `id=` (as for VMs and VLANs), so a
  converged run makes 1 + N range requests instead of 2N. The test counts
  listings and by-ID reads apart; for that the fake records each list
  query (`listQueries`, new helper in `fakenetbox_test.go`).
- **Resolution before the match**, as for VMs and VLANs: the VRF of every
  range is resolved first (warnings come before the match). A range whose
  VRF does not resolve is skipped and has no key, so its managed
  counterpart can appear in the undeclared info line of a full run; nothing
  is deleted. The role is still resolved in the apply loop.
- **Fallback b for a range with no single overlap** asks
  `start_address + end_address + vrf_id` as today; two untagged ranges
  there are an error (`fallbackID`), as for the other types.

## Report

_(implementer)_

### What changed

- `pkg/reconciler/match.go`: `matchInput.fallbackUnclaimed` (see Open
  questions) and its branch in `matchObjects`; `matchKind.name`, used by
  `describe`. Nothing else in `matchObjects` changed.
- `pkg/reconciler/network.go`: `ReconcileIPRanges` is now resolve VRFs →
  `matchIPRanges` → apply, by ID for matched ranges, by
  `start + end + vrf_id` for new ones. New `rangePlacement` (`vrfKey`,
  `planned`), `rangeName`, `rangeKey`, `rangeAddr`, `rangeObjectVRF`,
  `rangeObjectKey`, `rangeObjectName`, `rangesOverlap`, `rangeKind`,
  `matchIPRanges`, `managedIPRanges`. Removed `rangeLookupByOverlap` and
  its `declared` map.
- `pkg/reconciler/fakenetbox_test.go`: records the query of each list
  request (`listQueries`); nothing existing changed.
- `pkg/reconciler/match_test.go`: new `TestMatchObjectsFallbackUnclaimed`
  (existing tests untouched).
- New `pkg/reconciler/ip_range_match_test.go`.
- `CHANGELOG.md`: IP range entry under the VLAN entry.
- No change in `cmd/`: ranges run on the `NetworkReconciler`, whose
  `ReportUndeclared` is already set from `scope.reportsUndeclared()`
  (`false` in `drift`) since step 03.

### Done when → tests (`pkg/reconciler/ip_range_match_test.go`)

1. `TestIPRangeMatchEndAddressChangedIsOneUpdate` (one PATCH of the range,
   move line in the log)
2. `TestIPRangeMatchSameAddressesInTwoVRFs` (no POST, each description on
   its own range); also `TestIPRangeMatchOverlapStaysInItsVRF`
3. `TestIPRangeMatchTwoDeclaredRangesOverlappingOneStopTheRun` (0
   mutations, both declared ranges and the managed ID named)
4. `TestIPRangeMatchOneDeclaredRangeOverlappingTwoStopsTheRun` (added in
   round 1; see Round 1 fixes)
5. `TestIPRangeMatchAdoptsUntaggedRangeWithDeclaredAddresses`
6. `TestIPRangeMatchDoesNotMoveUntaggedOverlappingRange` (the create is
   sent, the untagged range untouched; see Open questions)
7. `TestIPRangeMatchSecondRunRecordsNoChanges` (move, adoption, same
   addresses in another VRF, create; second run 0 mutations, only
   `unchanged` records)
8. `TestIPRangeMatchListsTheRangesOnce` (5 ranges: 1 listing, 5 reads by ID)
9. `TestIPRangeMatchReportsUndeclaredRangesOnlyWhenAsked` (report=false/true,
   no DELETE); also `TestIPRangeMatchMovedRangeIsNotUndeclared`

Rules: duplicates → `TestIPRangeMatchTwoManagedRangesWithOneKeyStopTheRun`;
`--dry-run` with a planned VRF → `TestIPRangeMatchPlannedVRFIsNew` (one
create planned, only the listing requested).

Existing tests pass unchanged: `ip_range_move_test.go` (both #122 tests,
all subtests), `ipam_reconcile_test.go`, `export_roundtrip_test.go`, and all
device, VM, VLAN and `match_test.go` tests.

### Gate

`make check` exit 0 (gofmt, vet, SPDX, tests with `-race`, ingest path,
yamlcheck "Model validation passed"). `make coverage` exit 0: total 75.1 %
(minimum 65 %). `make build` exit 0. Branch not behind `origin/main`
(0 commits).

### Deviations

- **Done-when item 4 and Flow 2a ("More than one → error") are not
  implemented.** They contradict the existing test
  `TestReconcileIPRangesDoesNotMoveOtherRanges/two candidates`, which the
  order requires to pass unchanged and which expects that case to succeed
  without moving anything. I kept the existing test green and the #122
  behaviour; the architect decides whether that subtest is to change (then
  the error is a three-line change in the fallback of `matchIPRanges`).
  *Resolved in round 1: implemented, see Round 1 fixes.*
- Item 6 is the "create fails as NetBox would" option, forced by the
  `unmanaged` subtest of the same existing test.
- No existing test changed in round 0; in round 1 only the authorised
  `two candidates` expectation.

### Round 1 fixes

- **R1** — `pkg/reconciler/network.go`, fallback in `matchIPRanges`: a
  declared range that overlaps more than one unclaimed managed range of its
  VRF is now an error, returned from the match before the first range write.
  It names the declared range and every candidate (addresses, ID, VRF) and
  says "Delete or shrink in NetBox the ranges that are not meant". The doc
  comment of `matchIPRanges` says so.
- Test, Done-when item 4: new
  `TestIPRangeMatchOneDeclaredRangeOverlappingTwoStopsTheRun` (two
  candidates in VRF Prod plus a second declared range that would be
  created: error with both IDs, 0 mutations).
- `TestReconcileIPRangesDoesNotMoveOtherRanges/two candidates`
  (`ip_range_move_test.go`), as authorised: its expectation is now the error
  (both candidate IDs named) with 0 mutations and the 2 seeded ranges left.
  For that the table got a `wantErr` field (false for the other two
  subtests, whose expectations are unchanged) and the loop checks it; the
  test's doc comment is updated to match.
- `CHANGELOG.md`: the IP range entry names the new error.
- Gate: `make check` exit 0, `make coverage` exit 0 (total 75.1 %, minimum
  65 %), `make build` exit 0; branch not behind `origin/main`.

## Review

### Round 1 — commit 5fc3aff

Reviewed against the order, D1 and D6. The fallback hook got one optional
field (`fallbackUnclaimed`) instead of a range special case in the apply path,
which is what D6 asks for; devices, VMs and VLANs do not set it. The ranges are
listed once per run. `rangeLookupByOverlap` is gone.

Open questions, decided:

1. **Changed: two overlap candidates are an error.** The #122 subtest
   `TestReconcileIPRangesDoesNotMoveOtherRanges/two candidates` records a
   behaviour that only passes because the fake NetBox does not enforce
   NetBox's overlap rule; against a real NetBox the create fails in the middle
   of the run. An error before the first range write is strictly better. The
   architect authorises changing **only that subtest's expectation**: the run
   returns an error naming the declared range and both candidate IDs, and
   nothing is written. The error tells the operator to delete or shrink the
   ranges that are not meant. Implement the `len(hits) > 1` error and tick
   Done-when item 4.
2. Accepted: an untagged overlapping range stays as today (NetBox refuses the
   create). Detecting it would cost a listing of all ranges per VRF; not worth
   it for a case that already fails loudly.
3. Accepted.
4. Accepted: a changed mask with the same addresses is an update.
5. Deferred to step 5: the plan label for objects without a `name` is fixed
   centrally in `pkg/client`, together with the create path.
6. Accepted.
7. Accepted.

**Changes requested:** R1 = decision 1 above. Nothing else.

### Round 2 — commit abd75c0

R1 done as decided. Only the authorised expectation of
`TestReconcileIPRangesDoesNotMoveOtherRanges/two candidates` changed (plus a
`wantErr` field that stays false for the other subtests). Gate verified by the
architect: lint, coverage 75.1 %, ingest, yamlcheck, build; not behind `main`.

**Approved.** Step 04 is done.
