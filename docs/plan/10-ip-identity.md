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
- [x] Merge gate: `make check`, `make coverage`, `make build`
- [x] New tests: mask change → update; VRF change → update (YAML and GUI);
      primary IP moved to another device → one update, primary set on the
      new device; two candidates in other VRFs → error, no write; untagged
      address adopted; unresolved VRF → skipped, endpoint incomplete, prefix
      too; second run → 0 changes
- [x] Report filled in

## Open questions

_(implementer)_

1. **Which "unclaimed" addresses may be the predecessor of a VRF change.**
   The order says "exactly one unclaimed managed address with the same host
   in another VRF". Each of the three phases matches only its own
   declarations, so for one phase every address declared by another phase
   (or by a device or VM outside a `--device`/`--site`/change-based run) is
   unclaimed. Taken literally, a new gateway `10.0.0.1` in VRF C on one
   device would take over the `10.0.0.1` in VRF A of another device (one
   candidate), or stop the run (two candidates, the usual multi-tenant
   gateway case). Implemented instead: the candidate must also sit where the
   declared address goes, i.e. on an interface of the same (matched) device
   or VM; for an address on no interface, on no interface. A VRF change in
   the YAML or in the GUI keeps the assignment, so both are found; a VRF
   change and a move to another device in one edit create a new address.
   "More than one → error" counts only those candidates. Needs the
   architect's confirmation; the alternative is a dataset-wide record of
   declared address keys passed to every phase (not possible as it stands
   in a narrowed or `--only` run, which loads only some phases).
2. **Reads (D11).** A single `tag=gitops` listing of every managed address
   per phase was not used: it would make a change-based sync with two
   addresses list every managed address, and the existing tests
   `TestReconcileFewIPAddressesAreLookedUpOneByOne` (one lookup each) and
   `TestReconcileIPAddressesListsEachTableOnce` (one listing per table)
   pin today's cost. The match reads instead, per declared address, its
   routing table where `PreloadAddresses` loaded it (≥ 10 declared
   addresses in it), else one lookup of the host address (no mask, every
   VRF, memoised per host). A declared address that its preloaded table
   does not hold under its key gets one host lookup in every VRF (only on
   a change). Applying a matched address by ID is answered from what the
   match read (`client.KeepAddresses`, and `PreloadAddresses` now answers
   `{"id": N}` too), so a converged run costs what it did before. Is
   `KeepAddresses` (a scope in the existing component index, answering by
   ID only) acceptable under "no second mechanism"?
3. **No undeclared report for IP addresses.** `matchObjects` returns the
   unmatched managed addresses, but each phase reads only the hosts it
   declares and declares only a third of the addresses, so the list would
   be wrong; it is not logged.
4. **An address declared twice in one phase** (same key, e.g. the existing
   test that declares `10.0.0.99/24` twice) is one address: the second
   declaration is applied by the ID the first one got. Two declarations
   with *different* keys that resolve to one NetBox address (only possible
   with an interface address without a VRF next to one with a VRF) are an
   error before any write.
5. **OOB IP.** Only `primary_ip4`/`primary_ip6` are released before a
   move; the tool does not manage a device's `oob_ip`, and a move of an
   address NetBox holds as some device's OOB IP is not handled.
6. **`fakenetbox_test.go` changed.** The fake now matches an `address`
   filter without a mask against the host part, as NetBox does. No test
   was changed; the fake is shared test infrastructure (step 04 extended
   it too).

## Report

_(implementer)_

### What changed

- **One identity for the three write sites** (`pkg/reconciler/ip_match.go`,
  new): key = `vrf:<id>` or `global` + `/` + host address without the mask
  (netip-normalised, as `rangeAddr`). `matchIPAddresses` runs once per phase
  before the first address write: in `ReconcileIPAddresses` (network), in
  `ReconcileDevices` right after `matchDevices`, and in `ReconcileVMs` right
  after `matchVMs`. It uses `matchObjects` with `fallbackUnclaimed` (the
  step-04 hook), `ipKind` (a `matchKind`) for every operator text, and
  `duplicatesError` for two managed addresses with one key.
- **Fallback order** as the order says: (1) the one unclaimed managed address
  with the same host in another VRF on the same device/VM (see Open
  question 1) is the predecessor and is moved (`⟳ Moving IP address …` in the
  log); more than one → error before any write; (2) an untagged address with
  the key (any mask) is adopted; else new.
- **"No VRF"**: on interface addresses it keeps its meaning (every VRF): the
  one managed address with the host is it, whatever its VRF; two → error;
  none → an untagged one in any VRF is adopted. On standalone addresses it
  stays the global table. Prefixes keep looking up without `vrf_id`.
- **Mask and assignment are payload**: a matched address is written with
  `ApplyByID` (label = declared address), a new one with `CreateNew` and
  today's lookup (`address` with mask + `vrf_id` as before), so drift's
  `recreated()` still sees the create lookup.
- **Primary IP moved**: before an interface address is reassigned to an
  interface of another device/VM, `releasePrimary` reads the old parent and
  clears `primary_ip4`/`primary_ip6` there if it points at the address
  (`client.Update`, so it is in the recorder and the dry-run plan). The new
  parent's primary is set afterwards by the existing `setPrimaryIP`/
  `setVMPrimaryIP`.
- **Unresolved VRF**: an IP address (any of the three sites) or a prefix
  whose VRF does not resolve is skipped with a warning and marks
  `ipam/ip-addresses` resp. `ipam/prefixes` incomplete; it is never looked
  up. Before, device/VM addresses and prefixes dropped the VRF silently and
  looked up unscoped. A prefix in a VRF only planned in a dry-run is planned
  as new (`vrf_id: 0`), no longer looked up unscoped.
- **Client** (`pkg/client/components.go`): `componentScope.byID`; the
  `{"id": N}` answer of the device snapshot is factored into `lookupID` and
  also used by address scopes flagged `byID`; `PreloadAddresses` sets it;
  new `PreloadedAddresses(vrf)` (the table as listed) and
  `KeepAddresses(objs)` (by-ID answers for what a match read).

### Files

- `pkg/reconciler/ip_match.go` (new), `pkg/reconciler/network.go`
  (`ReconcileIPAddresses`, `ReconcilePrefixes`), `pkg/reconciler/devices.go`
  (`matchAddresses`, `reconcileIPAddress`), `pkg/reconciler/virtualization.go`
  (`matchAddresses`, `reconcileVMIP`), `pkg/client/components.go`.
- Tests: `pkg/reconciler/ip_match_test.go` (new),
  `pkg/client/address_snapshot_test.go` (new), `pkg/reconciler/fakenetbox_test.go`
  (host-only `address` filter).

### Tests (fake NetBox)

`ip_match_test.go`: mask change → one PATCH (interface and standalone);
VRF change in the YAML → one PATCH (interface; standalone global → VRF);
VRF (and mask) changed in the GUI → one PATCH back (device and VM);
primary IP moved to another device → release PATCH on the old device before
the one address PATCH, primary set on the new device, the dry-run plan
records the release; the same for VMs; two candidates in other VRFs → error,
0 writes; an address of another device in another VRF is not taken; untagged
address (other mask) adopted, interface address without VRF adopted in any
VRF; interface address without VRF held managed in two VRFs → error, 0
writes; unresolved VRF on device/VM addresses and a prefix → skipped, never
looked up, prune of `ip-addresses`/`prefixes` deletes nothing; prefix in a
planned VRF → planned create, no lookup. Every test ends with a second run
of 0 changes. The new tests fail against the previous reconciler code
(except "another device is not taken", a guard). All existing tests pass
unchanged.

Gate: `make check` ok (gofmt, vet, SPDX, `-race` tests, ingest, yamlcheck),
`make coverage` total 75.5 % (minimum 65 %; reconciler 84.2 %, client
80.7 %), `make build` ok.

### Deviations

- Predecessor restricted to the same device/VM (or to no interface) — Open
  question 1.
- Managed addresses are not read with one `tag=` listing but per table/host
  — Open question 2.
- No undeclared report for IP addresses — Open question 3.
- Not verified against a real NetBox (`make e2e`, `drift.sh`): the order's
  instructions excluded the shared instance.

## Review

Architect, after c816e4f (merged with 09 without conflicts):

- Target met: one key (VRF or global, host) for the three write sites via
  `matchObjects`; writes through `ApplyByID`/`CreateNew`; primary released
  before a move (`client.Update`, so `--dry-run` only logs and records it);
  unresolved VRF skips and marks incomplete for addresses and prefixes.
  Gate rerun on the merged branch: `make check` ✓, `make coverage` 75.5 % ✓,
  `make build` ✓.
- Open questions:
  1. Predecessor restricted to the same matched device/VM (or no interface):
     **accepted**. It keeps G1 without a dataset-wide record; VRF change plus
     move in one edit creating a new address is acceptable and is revisited
     with D9 (step 14), which provides that record.
  2. Per-address host lookup when the table is not preloaded: accepted for
     now; G3 for addresses is part of step 15 and measured against step 06.
     `KeepAddresses` is a scope of the existing component index, not a second
     mechanism; D10 decides in step 15.
  3. No undeclared report for addresses: accepted until step 14.
  4. Accepted.
  5. OOB IP not released: accepted; the tool does not manage `oob_ip`.
  6. Host-only `address` filter in the fake: accepted, NetBox filters an
     address without a mask by host.
- If the reassign fails after the release, the old parent is left without a
  primary IP until the next run; the run fails visibly, so accepted.
- Outstanding before "approved": `make e2e` and `tests/e2e/drift.sh` against a
  real NetBox (together with 09).
- Approved after the hold point on fad7159: `make e2e` (run, rename,
  changed, repo-data, ipam, tags, power, pdu), `tests/e2e/drift.sh` and
  `make bench` (small dataset: converged full 206 requests / 27.1 s, `main`
  230 / 31.4 s; change-based 35 / 4.7 s, `main` 38 / 4.6 s) all passed.
