# 01 — Devices: match by a fixed key

Branch: `claude/gallant-sagan-363p8o` · Decision: D1 in [`../ARCHITECTURE.md`](../ARCHITECTURE.md)

## Context

A device is looked up today by `name + site_id`
(`pkg/reconciler/devices.go`, `reconcileDevice` → `RenamedLookup` →
`client.Apply`). `Apply` silently takes `existing[0]` or creates. When the site
changes, the filter misses; this was patched with `deviceLookupAcrossSites`.
This step builds the central mechanism, for `dcim/devices` only.

Already there, use it:

- `Apply` accepts a lookup `{"id": …}` (`deviceLookupAcrossSites` uses it).
- The lint rule `duplicate-device` keeps device names unique in the repository.
- `PreloadDevices` / `componentIndex.putGlobal` (`pkg/client/components.go`) is
  the snapshot mechanism. Do not build a second one.
- The fake NetBox (`pkg/reconciler/fakenetbox_test.go`) supports `?tag=<slug>`.

## Flow in `ReconcileDevices`

1. **Read**: always (regardless of `devicePreloadMinimum`) list the devices
   with the managed tag (`tag=<managed tag slug>`, paginated). The existing
   speed-up (all devices from 10 on) stays as it is.
2. **Match**: complete before the first write of the device phase. Each
   declared device gets a NetBox ID or "new". Key = name.
3. **Apply**: as today, in the order of `sortDevicesByDependency`, but `Apply`
   by ID for matched devices. Interfaces, IPs, modules, cables, power stay as
   they are.

## Matching rules

- The key contains no changeable field: no site, cluster or tenant.
- **rename_from**: if the new name exists among the managed devices, that is
  the match and `rename_from` is ignored (log a warning if the old name exists
  too, as `RenameLookup` does today). Otherwise match by the old name, across
  all sites. Rename and site move in the same run is one update.
  Keep today's safety rule: if the old name only exists **untagged**, it is an
  error ("not managed by this tool"), never an adoption.
- **Duplicates**: two managed devices with the same key are an error before the
  first write of the device phase. List **all** duplicates at once; for each:
  name, IDs, sites, and the fix ("delete one in NetBox or remove its gitops
  tag").
- **Fallback only for "new"**: one live lookup with today's filter
  `name + site_id`. A device found this way that is untagged is adopted (gets
  the tag, as today). Untagged devices of the same name at another site stay
  untouched and a new device is created, as today.
- **Managed but not declared**: report only (one info line per device, or a
  summary), never delete. Report only in a full sync without restriction:
  not in a change-based sync, not when `restricted()` is true
  (`--site/--device/--vm/--only`). The caller in
  `cmd/netbox-gitops/main.go` tells the reconciler whether the run is complete
  (e.g. `SetComplete(scope.Full && !restricted())`). Deleting stays with
  `--prune`.
- `--dry-run` and a real run use the same matching. The plan goes through the
  existing recorder.

## Required details

1. **Plan shows the name, not the ID.** `formatLookup`
   (`pkg/client/client.go`) would print `id=42` for an ID lookup. The plan
   output, `--dry-run` and the MR report must keep showing `name=<device>`.
   Give `Apply` a way to carry the display name for an ID lookup (e.g. a
   separate method or an option); the recorder's `Object` stays `name=<device>`.
2. **ID lookup without an extra request.** `lookupGlobal`
   (`pkg/client/components.go`) answers only name and name + site. Extend the
   global snapshot to answer `{"id": X}` as well, with the same safety rules: an
   object this run has written is not answered (it was `forget`-ed). Without a
   snapshot, the lookup goes to NetBox as before. A full sync that changes
   nothing must not make more requests than today; prove it in a test (the
   fake counts list requests: `listCount`).
3. **Matching code** in `pkg/reconciler/match.go`, minimal: input = declared
   objects, managed objects, key function, optional previous key
   (`rename_from`), fallback filter. Result per object: ID or new, plus the list
   of duplicates and of undeclared managed objects. No further abstraction until
   a second type needs it.
4. **Remove** `deviceLookupAcrossSites`.

## Not in this step

Other types, custom field `gitops_id`, `key:` in the YAML, ordering between
types (e.g. device before cluster), reworking components / cables / primary IP,
changes to `--prune`, changes to the change-based sync.

## Done when

- [ ] `go build ./...`, `go vet ./...`, `go test ./...` pass
- [ ] `device_site_move_test.go`, `devices_reconcile_test.go`,
      `devices_order_test.go` pass **unchanged**
- [ ] New tests (fake NetBox):
  1. two managed devices with the same name → error, no write in the device
     phase, message contains both IDs and sites
  2. untagged device at the declared site → found by the fallback and adopted,
     not created twice
  3. untagged device of the same name at another site → untouched, a new device
     is created
  4. `rename_from` → renamed, not created
  5. `rename_from` + site move in the same run → one update
  6. `rename_from`, old and new name both managed → new name wins, nothing
     renamed
  7. `rename_from` whose old name exists only untagged → error
  8. second run → 0 changes in the recorder
  9. small run (< `devicePreloadMinimum`) finds a moved device
  10. full sync that changes nothing → no more list/GET requests than before
  11. change-based / restricted run → no orphan report; full run → report, no
      DELETE
  12. plan / recorder shows `name=<device>` for a matched device
- [ ] `CHANGELOG.md`: short note, including the adoption of untagged devices
      and the new duplicate error
- [ ] Report section below filled in

## Open questions

_(implementer: write anything the order does not settle here)_

## Report

_(implementer)_

## Review

_(architect)_
