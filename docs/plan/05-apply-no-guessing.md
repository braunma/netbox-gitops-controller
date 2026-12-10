# 05 — `Apply` never guesses: ambiguity is an error, "new" means create

Branch: `claude/gallant-sagan-363p8o` · Decisions: D1, D6 in [`../ARCHITECTURE.md`](../ARCHITECTURE.md)
Builds on: 01–04

## Context

Steps 01–04 put the four types that move (devices, VMs, VLANs, IP ranges) on
`matchObjects`. About 45 other call sites still go through
`client.Apply(lookup, payload)` (`pkg/client/client.go`), directly or through
`ensure` (`pkg/reconciler/ensure.go`): sites, roles, tags, tenants, platforms,
racks, VRFs, RIRs, aggregates, ASNs, route targets, prefixes, IP addresses,
clusters, device and module types, all component templates, interfaces, ports,
modules, MACs, power panels and feeds.

`Apply` has two silent guesses left:

1. **Several objects match the lookup → it takes `existing[0]`.** Which one
   NetBox lists first decides what is updated.
2. **A matched type's "new" object is looked up again.** The match has already
   run the type's fallback; `Apply`'s own lookup can then land on an object
   another declaration owns (step 03, open question 4).

Those other types do not need `matchObjects`: their keys hold no placement
field (D6), so they do not move. They only need the guesses removed.

## Changes

1. **Ambiguity is an error.** When the lookup returns more than one object,
   `Apply` returns an error that names the endpoint, the lookup (with
   `recordLabel`) and every matching ID, and writes nothing for that object.
   This applies to every caller. No caller may rely on `existing[0]`; if one
   does, give it a narrower lookup instead.
2. **"New" means create.** Add a client method that creates without a lookup
   and records exactly like `Apply`'s create branch (log line, recorder
   record, `markSeen`, the component-index bookkeeping, managed tag
   injection). Use it in `reconcileDevice`, `ReconcileVMs`, `ReconcileVLANs`
   and `ReconcileIPRanges` for objects the match classified as new. The
   matched ones keep `Apply` with `{"id": …}`.
   For `--dry-run` the create must plan exactly what `Apply` planned.
3. **Shared create/record path.** `Apply`'s create branch and the new method
   share one internal function; no duplicated recording code.
4. **Plan label for objects without a name.** `recordLabel` falls back to
   `id=<N>` for a lookup by ID when the payload has no `name` (IP ranges,
   step 04 open question 5). Let the caller give the label for a lookup by ID
   (e.g. an optional label argument on the by-ID path) so a matched range
   reads `start_address=<start>` or `<start>-<end>` in the plan, log and
   recorder. Devices, VMs and VLANs keep `name=<name>`.

## Rules

- No new per-type code. If a caller needs a change to satisfy (1), it is a
  narrower lookup at that caller, documented in the report.
- Existing tests that seed two matching objects and expect `existing[0]`
  behaviour: do not edit them; list them in the report. The architect decides.
- The dry-run plan of the example data (`./netbox-gitops --dry-run --data-dir
  example` cannot run here without NetBox; use the recorder tests instead) must
  not change for unambiguous data.

## Not in this step

`matchObjects` for further types, undeclared reports for further types,
`--prune`, the change-based sync, performance work.

## Done when

- [x] Merge gate: `make check`, `make coverage` and `make build` pass; the branch is not behind `main`
- [x] All existing tests pass unchanged (or are listed in the report, see Rules)
- [x] New tests:
  1. `Apply` with two matching objects → error naming both IDs, no write
  2. same through `ensure` for one simple type (e.g. a prefix declared twice in NetBox in one VRF)
  3. a device the match classified as new is created without a lookup request
     (fake counts requests), also in `--dry-run`
  4. the step 03 edge case: an ungrouped VLAN whose VID exists at its site only
     in a group another declaration owns → created, the grouped VLAN untouched
  5. the create path records the same plan entry as before (label, fields)
  6. a matched IP range is labelled by its addresses, not `id=<N>`, in the
     recorder and in the update log line
- [x] `CHANGELOG.md`: short note (ambiguous lookups now stop the run)
- [x] Report section filled in

## Open questions

_(implementer)_

1. **Label of a matched range: `<start>-<end>`** (as declared, e.g.
   `10.0.0.10/24-10.0.0.50/24`), not `start_address=<start>`. It names the
   range completely, and it is the text the match already uses for ranges in
   its operator messages (`rangeName`, `rangeKind.name`). A new range keeps
   its old label (`end_address=<end>`, the first key of its lookup).
2. **Client API.** `CreateNew(app, endpoint, lookup, payload)` creates
   without a request before the POST; `lookup` is only the label and the
   record's `Lookup`, exactly what `Apply`'s create would have recorded.
   `ApplyByID(app, endpoint, id, label, payload)` is `Apply` with
   `{"id": id}` and an optional label (`""` = `recordLabel` as before).
   `ensureSpec` gets `matched` (the match decided this object), `id` and
   `label`: `matched && id > 0` → `ApplyByID`; `matched && id == 0` →
   `CreateNew` (no `RenamedLookup`, the match settled `rename_from`); else
   `Apply` as before. Devices do not go through `ensure`; `reconcileDevice`
   calls `Apply` with `{"id"}` or `CreateNew` itself, and keeps
   `name=<name>`.
3. **One label for log line and record on the create path.** Before,
   `Apply`'s create logged `recordLabel(lookup, payload)` but recorded
   `formatLookup(lookup)`. Those differ only for a lookup by ID, i.e. a
   matched object NetBox no longer has when it is applied (deleted between
   the match and the write); its create record now reads `name=<name>`
   instead of `id=<N>`, like its log line. Every other plan is unchanged
   (`TestApplyRecordsCreate`, `TestCreateNewRecordsWhatApplyCreateRecorded`).
4. **Prefix and interface addresses without a VRF are looked up in every
   VRF — not narrowed.** `ReconcilePrefixes` (`{"prefix": p}`) and the
   interface addresses of devices and VMs (`{"address": a}`) add `vrf_id`
   only when a VRF is declared. With the same prefix or address in the
   global table and in a VRF in NetBox, that lookup now stops the run where
   it used to update whichever came first (sometimes the VRF's object).
   The narrower lookup would be `vrf_id=null`, which `scopeToVRF` already
   uses for IP ranges and `definitions/ip_addresses`, and which is the key
   D6 names. I did not make it, because it changes the result for
   unambiguous data: a prefix the YAML declares without a VRF that NetBox
   holds only in a VRF is updated today and would be created in the global
   table then. Needs the architect's decision. No existing test and no
   example data hits the ambiguous case (example prefixes are unique).
5. **Where the ambiguity check sits.** In `apply`, after the lookup, so it
   covers answers from NetBox and from the preloaded component index alike;
   a lookup by ID cannot hit it. The error is returned before `markSeen`, so
   none of the matching objects is marked as reconciled.
6. **Out of scope, noted:** reference resolution (`resolveRef`,
   `resolveTenant`, `resolveTag`, `setPlatform`, `lookupClusterID`, ...)
   still takes `objs[0]` of a `Filter`, by slug or name. Those are not
   `Apply` and their lookups are unique keys in NetBox; left unchanged.

## Report

_(implementer)_

### What changed

- `pkg/client/client.go`:
  - `Apply` is now a wrapper of the internal `apply(app, endpoint, lookup,
    payload, label)`. When the lookup finds more than one object, `apply`
    returns `ambiguousError` (new): `<endpoint> <label>: N objects match the
    lookup <k=v ...> (IDs a, b), so it is not clear which one is meant;
    nothing was written for it. Delete the ones that are not meant in
    NetBox`. Nothing is written, recorded or marked seen.
  - New `ApplyByID(app, endpoint, id, label, payload)` (label for the by-ID
    path) and `CreateNew(app, endpoint, lookup, payload)` (create without a
    lookup).
  - Shared internals: `prepare` (managed tag, trim, debug line,
    `markReferenced`) and `createRecorded` (create log line, diff, `create`
    with the component-index bookkeeping, recorder record, `markSeen`). Both
    `apply` and `CreateNew` use them; no recording code is duplicated.
- `pkg/reconciler/ensure.go`: `ensureSpec.matched`, `id`, `label`; `ensure`
  picks `ApplyByID` / `CreateNew` / `Apply` (see Open questions 2).
- `pkg/reconciler/devices.go` (`reconcileDevice`): matched → `Apply`
  `{"id"}`, new → `CreateNew` with the old `name + site_id` lookup as label.
- `pkg/reconciler/virtualization.go` (`ReconcileVMs`),
  `pkg/reconciler/network.go` (`ReconcileVLANs`, `ReconcileIPRanges`): pass
  `matched: true, id: matched[i]` (ranges also `label: rangeName(r)`) with
  the old lookup, instead of swapping the lookup for `{"id"}`.
- No caller got a narrower lookup (see Open questions 4).
- `CHANGELOG.md`: new "Ambiguous lookups now stop the run" entry; the IP
  range entry now says how a matched range is named.
- New tests: `pkg/client/apply_no_guess_test.go`,
  `pkg/reconciler/apply_no_guess_test.go`.

### Done when → tests

1. `TestApplyAmbiguousLookupIsAnError` (client; error names `prefixes`, the
   lookup `prefix=10.0.0.0/24 vrf_id=4` and `IDs 3, 7`; no write, nothing
   recorded)
2. `TestEnsureStopsOnTwoPrefixesInOneVRF` (reconciler; a prefix twice in
   one VRF, 0 mutations, both IDs named)
3. `TestNewDeviceIsCreatedWithoutASecondLookup` (subtests `dryRun=false`,
   `dryRun=true`: the only device request by name is the match's fallback;
   one create planned, one POST resp. none). Also `TestCreateNewSendsNoLookup`
   (client: one request, the POST). Fails on the old code (two lookups).
4. `TestVLANWithoutGroupIsCreatedBesideGroupedVLANWithItsVID` (one POST of
   the ungrouped VLAN, the grouped VLAN untouched, second run 0 mutations).
   Fails on the old code (PATCH of the grouped VLAN).
5. `TestCreateNewRecordsWhatApplyCreateRecorded` (real and dry run: the
   `CreateNew` record equals `Apply`'s create record field by field, label
   `name=sw-01`, trimmed payload, same log line; no lookup in the dry run).
   Existing `TestApplyRecordsCreate` and `TestApplyDryRunCreatePath` pass
   unchanged.
6. `TestIPRangeMatchedRangeIsLabelledByItsAddresses` (recorder update
   `10.0.0.10/24-10.0.0.50/24`, log `Updating ip-ranges (ID: N):
   10.0.0.10/24-10.0.0.50/24`, no `id=N`); also `TestApplyByIDLabel`
   (client, with and without a label).

Existing tests: all pass unchanged. No existing test relied on
`existing[0]` with two matching objects, so none is listed.

### Gate

`make check` exit 0 (gofmt, vet, SPDX, tests with `-race`, ingest path,
yamlcheck "Model validation passed"). `make coverage` exit 0: total 75.2 %
(minimum 65 %). `make build` exit 0. Branch not behind `origin/main`
(0 commits).

### Deviations

- None from the order. The one behaviour change beyond it is Open
  question 3 (the record label of a by-ID create, which only happens when
  a matched object vanished before its write).

## Review

### Round 1 — commit 89e15e8

Reviewed against the order, D1 and D6. One shared create/record path
(`prepare`, `createRecorded`); `Apply`, `ApplyByID` and `CreateNew` sit on it.
An ambiguous lookup is an error that names every ID and writes nothing; no
existing test relied on `existing[0]`. Gate verified by the architect: lint,
coverage 75.2 %, ingest, yamlcheck, build; not behind `main`.

**End-to-end against a real NetBox** (v4.6.7, provisioned with
`tests/e2e/provision-local.sh`): all eight suites of `make e2e` pass on this
commit (run, rename, changed, repo-data, ipam, tags, power, pdu), as they do on
the state after step 04. This is the first check of steps 01–05 against
NetBox's own rules (overlap, uniqueness), which the fake does not enforce.

Open questions, decided:

1. `<start>-<end>` label for ranges: accepted.
2. `CreateNew`, `ApplyByID`, `ensureSpec` fields: accepted.
3. One label on the create path: accepted.
4. **Prefixes and interface addresses without a VRF** search every VRF; an
   address held both globally and in a VRF now stops the run. Accepted as the
   safe behaviour for now. Narrowing to `vrf_id=null` changes what existing
   YAML means, so it is an owner decision, recorded in `ARCHITECTURE.md` under
   "Open decisions".
5. Accepted.
6. Reference resolution (`resolveRef` & co.) taking the first slug/name hit:
   accepted as out of scope; slugs are unique in NetBox.

**Approved.** Step 05 is done.
