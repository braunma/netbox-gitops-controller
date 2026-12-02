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

- [ ] Merge gate: `make check` and `make build` pass; the branch is not behind `main`
- [ ] `vm_cluster_move_test.go` and `virtualization_reconcile_test.go` pass **unchanged**
- [ ] New tests (fake NetBox):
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
- [ ] `CHANGELOG.md`: short note under the entry of 01
- [ ] Report section filled in

## Open questions

## Report

## Review
