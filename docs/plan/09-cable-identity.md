# 09 — Cables keyed by typed terminations (G-CABLE)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D6, D8, D12 · Matrix: [08](08-classification.md)

## Problem
- `cableConnectsTo` (`pkg/reconciler/cables.go`) compares `object_id` without the
  object type: an interface and a front port with the same ID are confused.
- `findExistingCable` filters on legacy `termination_a_type/_id` and reads
  `termination_b_*`; NetBox ≥ 3.3 returns `a_terminations`/`b_terminations`
  (the README requires NetBox 3.6+). Only the unit-test fakes supply the old fields.
- Cables are read port by port (per-port GETs).

## Target
- Key of a cable = the unordered pair of sides, each side a set of
  `(object_type, object_id)`. Every comparison uses the type.
- Existing cables are read in bulk for the devices of the run (cables by
  `device_id`, batched like `powerLists`), not per port.
- A cable that blocks a declared connection is still replaced (documented
  behaviour), but only when it is identified by typed terminations.
- No legacy `termination_a/_b` reads remain.

## Rules
- The test fakes may be updated to return `a_terminations`/`b_terminations`
  as NetBox 3.6+ does, **without changing any assertion**. List each fake you
  change in the Report.
- No changes outside cable code except what the bulk read needs.
- Do not edit `CHANGELOG.md` (the architect writes it). Merge gate applies.

## Done when
- [x] Merge gate: `make check`, `make coverage`, `make build`
- [x] New tests: interface and front port with the same ID → no false match;
      cable between two ports already correct → 0 changes on a second run;
      blocking cable replaced only when typed ends match; converged run makes
      no per-port cable GET (count requests)
- [x] Report filled in

## Open questions
1. **Cables with more than one termination on a side.** The order defines the
   key as the pair of sides, each a *set*; the declared cable's sides are
   `{a}` and `{b}`. I implemented that literally: an existing cable whose A
   side is `{if10, if11}` is *not* the declared `if10 <-> if20`, so it blocks
   and is replaced (forced delete, as before). Such a cable can only be made
   by hand, since the YAML declares one port per link. If those cables should
   be claimed instead (match when `a` is on one side and `b` on the other),
   that is a one-line change in `cableJoins`.
2. **Per-cable reads that remain outside cable code.** `findPort` still looks
   up the peer device by name and the peer port by device + name for every
   pending cable (one device lookup + one port listing per cable). These are
   port reads, not cable reads, so they are out of this order's scope
   ("cable code only"); they belong to G-PERF (15).
3. **A read failure now stops the cable.** The old local/peer port check
   treated a failed read as "no cable" and went on to create. A failed
   per-port cable listing (only used when a port's device listing is not
   available) now returns an error for that cable (G1: no guessing). The
   bulk listing itself still degrades to per-port reads on failure, like
   `powerLists`.
4. `matchesEndpoint` is no longer used by production code; it is kept,
   reading typed terminations, because `TestMatchesEndpoint` pins it. It can
   be removed together with that test if the architect agrees.

## Report

### What changed
- **Typed identity** (`pkg/reconciler/cables.go`). A termination is a
  `cableTerm{objectType, objectID}` read from `a_terminations` /
  `b_terminations` (`cableSide`). `cableJoins` compares a cable's key (the
  unordered pair of sides, each a set of typed terminations) with the
  declared `{a}`/`{b}`. `cableConnectsTo` (ID-only),
  `findExistingCable` (legacy `termination_a_type/_id` filter and
  `termination_b_*` read) and `checkAndCleanLocalPort` /
  `checkAndCleanPeerPort` (port GET + cable GET per port) are gone. No
  `termination_a/_b` read remains in the package's production code.
- **Bulk read.** `CableReconciler.LoadCables(deviceIDs)` lists
  `dcim/cables?device_id=…`, 50 devices per request (`powerChunk`, as
  `powerLists`), and indexes every cable by each typed termination
  (`byTerm`). `cableOn(endpoint)` answers from that index; a device not yet
  loaded is loaded on demand (one listing per device); a port without a
  device ID (or whose device listing failed) is read on its own with the
  typed NetBox filter `interface_id` / `frontport_id` / `rearport_id`, and
  only a returned cable that names the typed termination counts. The index
  follows the run's own deletes (`forget`) and creates.
- **Flow of `ReconcileCable`.** Read the cable on A and on B. If either is
  the declared cable: claim, verify, update (as before; the former "correct
  cable on local/peer port" paths now also revert attribute drift because
  they go through the same verify/update). Otherwise each cable on A or B
  blocks, was found by its typed termination, and is deleted (forced, as
  documented; dry run records the planned delete), then the cable is created.
- **Bulk read wiring** (`pkg/reconciler/devices.go`, only what the bulk read
  needs). `pendingCable` carries the source `deviceID`, `portInfo` the peer's
  `deviceID` (from `findPort`), `CableEndpoint` a `DeviceID`.
  `reconcilePendingCables` first resolves both ends of every pending cable,
  then calls `LoadCables` once for all their devices, then reconciles.
  Nothing is listed when there are no pending data cables (the power tests'
  listing counts are unchanged).

### Files
- `pkg/reconciler/cables.go`
- `pkg/reconciler/devices.go`
- `pkg/reconciler/cable_identity_test.go` (new)
- `pkg/reconciler/fakenetbox_test.go`, `cables_reconcile_test.go`,
  `cables_test.go` (fakes only, see below)

### Tests added (`cable_identity_test.go`)
- `TestCableJoinsComparesTypedTerminations`: same typed ends (both orders)
  match; an interface or rear port with the front port's ID does not; a side
  with two terminations is not the declared side.
- `TestReconcileCableInterfaceAndFrontPortWithSameIDDoNotMatch` (bulk and
  per-port): the cable on front port 10 is neither found nor deleted for
  interface 10; only the declared cable is created.
- `TestReconcileCableFrontPortCableIsNotTheInterfaceCable`: cable
  frontport 10 <-> interface 20 is not taken for interface 10 <-> interface 20
  (the old code skipped creation here); it occupies interface 20, so it is
  replaced.
- `TestReconcileCableReplacesBlockingCableOnlyWhenTypedEndsMatch`: a cable on
  rear port 20 does not block interface 20 (no delete); a cable on
  interface 20 does (DELETE then POST).
- `TestReconcileCableCorrectCableSecondRunChangesNothing`: interface 7 <->
  front port 7 with type/colour/length; second run (both directions) makes 0
  mutations.
- `TestReconcileDevicesConvergedRunReadsCablesInBulk`: 60 devices, 30 links,
  second `ReconcileDevices` run: 0 mutations, 0 cable GETs by ID, exactly 2
  cable listings, both by `device_id`, none by a port filter, and no port read
  by `id`.

### Fakes changed (no assertion changed)
- `fakenetbox_test.go`: cable listings honour NetBox's termination filters
  `device_id` (device nested in the termination's `object`, else the stored
  port's device), `interface_id`, `frontport_id`, `rearport_id`
  (`splitCableFilters`, `cableMatchesLocked`); GET-by-ID requests are counted
  per endpoint (`gets`, `getCount`) for the request-count test.
- `cables_reconcile_test.go`: the seeded cables of
  `TestReconcileCableIdempotentWhenCableExists`,
  `TestReconcileCableUpdatesMismatchedConfig` and
  `TestReconcileCableAdoptsUntaggedExistingCable` return
  `a_terminations`/`b_terminations` instead of `termination_a/_b_*`.
- `cables_test.go`: the four cable maps of `TestMatchesEndpoint` use
  `a_terminations`/`b_terminations` (the "nested ID" case nests the
  `object_id`); expected results unchanged.

### Gate output
- `make check`: exit 0 (gofmt, vet, SPDX, `go test -race` all packages ok,
  ingest, yamlcheck "Model validation passed").
- `make coverage`: total 75.2% (minimum 65%); `pkg/reconciler` 83.7%.
- `make build`: exit 0.

### Deviations
- None from the order's scope. The worktree started at `e8ee235` (behind the
  integration branch); it was fast-forwarded to `90d2bfb` before work began.
  `main` has no commits the branch lacks.

## Review

Architect, after 4838238:

- Scope and target met: typed ends everywhere, no legacy `termination_a/_b`
  reads, bulk read by `device_id` in chunks, blocking cable deleted only on a
  typed match. Fakes changed without changing an assertion. Gate rerun:
  `make check` ✓, `make coverage` 75.2 % ✓, `make build` ✓.
- Behaviour changes accepted: a correct cable is now verified, so a GUI edit
  of type/colour/length is reverted (D12); a failed read is an error (G1).
- Open questions:
  1. Multi-end cables: keep the literal key. A hand-made `{if10,if11}↔{if20}`
     is not the declared cable and is replaced, as any other blocking cable.
  2. Peer device/port reads per cable: moved to step 15 (G-PERF).
  3. Accepted (G1).
  4. `matchesEndpoint` and `TestMatchesEndpoint` are removed in step 15 with
     the other dead code, not now.
- Outstanding before "approved": `make e2e` and `tests/e2e/drift.sh` against a
  real NetBox, together with step 10 once the benchmark has released it.
- Approved after the hold point on fad7159: `make e2e` (run, rename,
  changed, repo-data, ipam, tags, power, pdu), `tests/e2e/drift.sh` and
  `make bench` (small dataset: converged full 206 requests / 27.1 s, `main`
  230 / 31.4 s; change-based 35 / 4.7 s, `main` 38 / 4.6 s) all passed.
