# 02 — VMs: match by a fixed key

Branch: `claude/gallant-sagan-363p8o` · Decision: D1 in [`../ARCHITECTURE.md`](../ARCHITECTURE.md)
Builds on: [01](01-device-identity.md) (`pkg/reconciler/match.go`)

## Context

A clustered VM is looked up by `name + cluster_id`, an unclustered one by
`name` (`pkg/reconciler/virtualization.go`, `ReconcileVMs` → `ensure` →
`RenamedLookup` → `Apply`). When the cluster changes, the filter misses; this
was patched with `vmLookupAcrossClusters` (#121). Step 01 built
`matchObjects` for devices. This step puts VMs on it and so proves that
`match.go` serves a second type without a new special case.

Already there, use it:

- `matchObjects` / `matchInput` (`pkg/reconciler/match.go`) and the device
  usage in `matchDevices` (`pkg/reconciler/devices.go`) as the pattern.
- The lint rule `duplicate-vm` keeps VM names unique in the repository.
- `syncScope.reportsUndeclared()` (`cmd/netbox-gitops/scope.go`).
- `recordLabel` in `Apply` keeps the plan label `name=<vm>` for a lookup by ID.

## Flow in `ReconcileVMs`

1. **Read**: list the VMs with the managed tag once (`tag=<managed tag slug>`).
2. **Match**: before the first VM write, each declared VM gets a NetBox ID or
   "new". Key = name. Previous key = `rename_from`.
3. **Apply**: as today, but `Apply` by ID for matched VMs, without
   `RenamedLookup`. Interfaces, MACs, IPs, primary IP, services stay as they
   are.

## Matching rules

Same as 01, applied to VMs:

- Key = name; no cluster, site or tenant in the key.
- **rename_from**: new name managed → that is the match (warn if the old name is
  managed too). Otherwise the old name among managed VMs. Old name only
  untagged → error before the first VM write.
- **Duplicates**: two managed VMs with one key → error before the first VM
  write; list all, with IDs, clusters/sites and the fix.
- **Fallback only for "new"**: one live lookup with today's filter
  (`name + cluster_id`, or `name` for a VM without a cluster). An untagged VM
  found this way is adopted. Two untagged matches → error.
- **Undeclared managed VMs**: one info line, only when
  `reportsUndeclared()`; never delete.
- A VM whose cluster/site does not resolve is skipped as today
  (`MarkReconcileIncomplete`); it takes part in the match only so that its
  managed counterpart is not reported as undeclared.
- `--dry-run` uses the same match.

## Required details

1. If `matchObjects` or its device helpers (`describeDevices`, duplicate error,
   untagged-rename error) need to be shared, move the type-neutral part into
   `match.go` with a parameter for the label ("device", "VM") and the
   placement text (site / cluster). No interface hierarchy, no registry.
2. Remove `vmLookupAcrossClusters`.
3. `ensure` keeps working for every other type unchanged. If VMs need to skip
   `RenamedLookup`, do it with the smallest change to `ensureSpec`
   (e.g. a lookup that is already resolved), not a second helper.

## Not in this step

VLANs, IP ranges, prefixes, IP addresses, clusters, `AssignDeviceClusters`,
preloading VMs for speed, `--prune`, the change-based sync.

## Done when

- [x] Merge gate: `make check` and `make build` pass; the branch is not behind `main`
- [x] `vm_cluster_move_test.go` and `virtualization_reconcile_test.go` pass **unchanged**
- [x] New tests (fake NetBox):
  1. two managed VMs with one name → error, no VM write, message has both IDs
  2. untagged VM in the declared cluster → adopted, not created twice
  3. untagged VM of the same name in another cluster → untouched, new VM created
  4. managed VM moved to another cluster → one update
  5. `rename_from` → renamed; with a cluster move in the same run → one update
  6. `rename_from` with both names managed → new name wins, nothing renamed
  7. `rename_from` whose old name exists only untagged → error
  8. second run → 0 changes in the recorder
  9. restricted / change-based run → no undeclared report; full run → report, no DELETE
  10. plan shows `name=<vm>` for a matched VM
- [x] `CHANGELOG.md`: short note under the entry of 01
- [x] Report section filled in

## Open questions

_(implementer)_

- **Placement before the match.** The fallback needs the VM's cluster ID, so
  `ReconcileVMs` now resolves every VM's cluster and site first
  (`resolvePlacement`, reads only), then matches, then applies. The "Cluster
  / Site not found" warnings therefore come before the match, not next to
  each VM's write. Smallest way to give the fallback today's filter.
- **Skipped VMs in the match.** A VM whose cluster and site do not resolve
  is matched by key and `rename_from` (so its managed counterpart is not
  undeclared), but gets no fallback lookup and no untagged-`rename_from`
  check: it is not written, and before this step it never stopped the run.
  It still counts for the duplicate check: two managed VMs of its name stop
  the run. Chosen because `matchObjects` reports duplicates for every key it
  needs, and the duplicate is a NetBox problem either way.
- **Fallback for a VM without a cluster** filters by `name` alone, as
  today's lookup did, so an untagged VM of that name in any cluster is
  adopted (unchanged behaviour). Its "two untagged" error says "exist in
  NetBox".
- **Fallback for a cluster only planned in `--dry-run`** (cluster ID 0) does
  no lookup and returns "new", as `Apply` treats a `cluster_id=0` lookup.
- **No change to `ensureSpec`.** VMs pass no `renameField` / `renameFrom`;
  `RenamedLookup` then returns the lookup unchanged without a request. The
  match has already settled `rename_from`, so that is the "lookup that is
  already resolved" without a new field.
- **Shared helpers.** Moved into `match.go` as a small `matchKind` value
  (label, app/endpoint, placement func) with methods `describe`,
  `duplicatesError`, `fallbackID`, `logUndeclared`, plus generic
  `checkUnmanagedRenames` and the helpers `objectName`, `objectByID`,
  `objectNamed`, `nestedRef`. No interface. The device messages are
  unchanged word for word (device tests unchanged and green).
- **Managed VMs are listed with `tag=`** on every run (no VM snapshot exists;
  preloading VMs is out of scope). This adds one VM list request per VM
  phase; `vmLookupAcrossClusters` made one `name=` request per clustered VM,
  which is gone.
- `drift` calls `runVirtualization` with `reportUndeclared=false`, as it
  does for devices.

## Report

_(implementer)_

### What changed

- `pkg/reconciler/match.go`: new `matchKind` (label, app, endpoint,
  placement) with `describe`, `duplicatesError`, `fallbackID`,
  `logUndeclared`; generic `checkUnmanagedRenames`; helpers `objectName`,
  `objectByID`, `objectNamed`, `nestedRef`. `matchObjects` unchanged.
- `pkg/reconciler/devices.go`: `matchDevices`, `unmanagedDeviceAtSite` use
  `deviceKind`; removed `checkUnmanagedRenames` (method),
  `duplicateDevicesError`, `describeDevices`, `deviceName`, `deviceByID`,
  `managedDeviceNamed` (moved, type-neutral, into `match.go`). Messages
  unchanged.
- `pkg/reconciler/virtualization.go`: `VirtualizationReconciler` gets
  `reportUndeclared` / `ReportUndeclared`. `ReconcileVMs` is now: resolve
  placements → `matchVMs` → apply, by ID for matched VMs, by
  `name (+ cluster_id)` for new ones, with no `rename_from` passed to
  `ensure`. New `vmPlacement` (`skipped`, `lookup`), `resolvePlacement`,
  `vmKind`, `matchVMs`, `managedVMs`, `unmanagedVM`. Removed
  `vmLookupAcrossClusters`. Interfaces, MACs, IPs, primary IP and services
  untouched.
- `cmd/netbox-gitops/main.go`: `runVirtualization` takes
  `reportUndeclared` and passes `scope.reportsUndeclared()`;
  `cmd/netbox-gitops/drift.go` passes `false`.
- `CHANGELOG.md`: VM entry under the device entry of 01.
- New `pkg/reconciler/vm_match_test.go`.

### Done when → tests (`pkg/reconciler/vm_match_test.go`)

1. `TestVMMatchTwoManagedVMsOfOneNameStopTheRun` (both IDs and clusters,
   0 mutations)
2. `TestVMMatchAdoptsUntaggedVMInDeclaredCluster`; also
   `TestVMMatchTwoUntaggedVMsInDeclaredClusterStopTheRun` ("Two untagged
   matches → error")
3. `TestVMMatchLeavesUntaggedVMInOtherCluster`
4. `TestVMMatchMovesManagedVMWithOneUpdate` (one PATCH, move log line)
5. `TestVMMatchRenameFrom` (subtests `move=false`, `move=true`; one PATCH each)
6. `TestVMMatchRenameFromWithBothNamesManaged`
7. `TestVMMatchRenameFromUnmanagedVMStopsTheRun`
8. `TestVMMatchSecondRunRecordsNoChanges` (rename, adoption, create, move;
   second run: 0 mutations, only `unchanged` records)
9. `TestVMMatchReportsUndeclaredVMsOnlyWhenAsked` (report=false/true, no
   DELETE; a skipped VM's managed counterpart is not reported)
10. `TestVMMatchPlanNamesTheVM` (dry-run plan: one update, `name=web-01`,
    no `id=N` in the log)

`vm_cluster_move_test.go` and `virtualization_reconcile_test.go` pass
unchanged; so do all device tests (`device_match_test.go` etc.).

### Gate

`make check` exit 0: gofmt, vet, SPDX, schemagen check, `go test ./... -race`
all packages `ok` (total coverage 74.9%, gate 65%), ingest e2e ("everything
asserted holds"), yamlcheck ("Model validation passed"). `make build` exit 0.
Branch not behind `origin/main` (0 commits).

### Deviations

None from the order. No existing test changed.

## Review

### Round 1 — commit c6718fb

Reviewed against the order and D1. `matchObjects` is reused unchanged; the
type-neutral messages moved into a small `matchKind` value with no interface
or registry, and the device messages stayed word for word the same, which is
the evidence D1 asked for: a second type needed no new special case.
`vmLookupAcrossClusters` is gone. Gate verified by the architect, CI-equivalent:
`make lint`, `make coverage` (74.9 %, bar 65 %), ingest path, yamlcheck,
`make build`; not behind `main`.

Open questions, decided:

1. Placement warnings before the match: accepted; nothing is written before
   them.
2. A skipped VM still matched, counted for duplicates, no fallback: accepted.
3. A VM without a cluster adopts an untagged VM of its name anywhere: accepted
   for now, it is today's behaviour. Revisit with D5/step 5.
4. Dry-run with a planned cluster treats the VM as new: accepted.
5. No change to `ensureSpec`: accepted, smallest change.
6. `matchKind`: accepted.
7. One `tag=` listing per VM phase: accepted; a VM snapshot is not needed for
   correctness. Step 6 (full sync only) decides about preloading.
8. Drift passes `false`: accepted.

**Approved.** Step 02 is done.
