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

- [x] `go build ./...`, `go vet ./...`, `go test ./...` pass
- [x] `device_site_move_test.go`, `devices_reconcile_test.go`,
      `devices_order_test.go` pass **unchanged**
- [x] New tests (fake NetBox):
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
- [x] `CHANGELOG.md`: short note, including the adoption of untagged devices
      and the new duplicate error
- [x] Report section below filled in

## Open questions

_(implementer: write anything the order does not settle here)_

- R1: when several devices' `rename_from` name untagged devices, the error
  lists all of them at once (one line each), like the duplicate error.
  Chosen as the smallest option consistent with "list all duplicates at
  once"; the old `RenameLookup` stopped at the first.
- R1: the check runs only for a device the match left "new" (no managed
  match under the new or old name, no fallback adoption). It looks the old
  name up across all sites (`FindComponent` with `{"name": old}`, answered
  from the snapshot in a large run, one request per such device otherwise).
  A device whose old name is held by a managed device that another
  declaration already claims is not an error (only untagged hits count).
- R3: the "Creating" log line uses `recordLabel` too; the create *record*
  keeps `formatLookup` as before (unchanged, out of scope; for a create the
  lookup is by name, so both read the same).

## Report

_(implementer)_

### Round 1 fixes

- **R1** — `pkg/reconciler/devices.go`: new `checkUnmanagedRenames`, called
  from `matchDevices` right after the duplicate check, before any write of the
  device phase. For each device the match left "new" whose `rename_from`
  differs from its name, it looks up the old name across all sites and fails
  if an untagged device holds it: "devices <name>: rename_from <old> matches
  an object that is not managed by this tool (no "gitops" tag: …) … Rename it
  in NetBox by hand, or declare it under its current name first so it is
  adopted". `CHANGELOG.md`: the sentence saying the run no longer stops is
  replaced. Test: `TestMatchRenameFromUnmanagedDeviceStopsTheRun`
  (`pkg/reconciler/device_match_test.go`, "Done when" item 7): error with the
  message and the device's ID and site, 0 mutations, still one device. Fails
  on 6837160.
- **R2** — `pkg/client/components.go`: new `PreloadedDevices()` returns the
  global device snapshot `PreloadDevices` took (no new snapshot mechanism).
  `managedDevices` (`pkg/reconciler/devices.go`) takes the managed devices
  from it with `HasManagedTag` when loaded, and lists with `tag=` only
  without a snapshot. Tests: `TestMatchLargeConvergedRunListsDevicesOnly` now
  expects 1 device listing (fails on 6837160 with 2);
  `TestMatchSmallRunFindsMovedDevice` unchanged and green.
- **R3** — `pkg/client/client.go` `Apply`: the "Creating" and "Updating" log
  lines use `recordLabel(lookup, payload)` instead of `formatLookup(lookup)`.
  Test: `TestMatchUpdateLogNamesTheDevice` (log has
  "Updating devices (ID: N): name=sw-01", no "id=N"; fails on 6837160).
- **R4** — `CHANGELOG.md`: the device entry now says that two untagged
  devices of the declared name at the declared site stop the run (before,
  the first one was taken). No code change.

Tests: `go build ./...`, `go vet ./...` clean; `go test ./...` all 19
packages with tests `ok`. Existing tests unchanged except the expected count
in `TestMatchLargeConvergedRunListsDevicesOnly` (2 → 1, as R2 asks) and its
comment.

## Review

### Round 1 — commit 6837160

The implementation came from a session outside this process, built from the
first draft of this order, so the Report section above is empty. It was
reviewed against the order as it stands.

Build, vet and `go test ./...` pass. The three existing device tests are
unchanged. `match.go` has the intended shape (key, previous key, fallback;
duplicates and undeclared as results), `deviceLookupAcrossSites` is gone, and
the undeclared report is limited to `scope.Full && !restricted()`.

Findings, to be fixed in this order:

- **R1 (must) — `rename_from` onto an untagged device creates a duplicate.**
  When the old name exists only untagged, the run now creates the device under
  its new name and leaves the old one. That is two NetBox objects for one
  physical box, the exact class of bug this step removes. Before, it was an
  error (`RenameLookup`: "matches an object that is not managed by this
  tool"). Restore the error, raised in the match before the first write.
  Add test 7 of "Done when". Fix the CHANGELOG line that says the opposite.
- **R2 (should) — one extra device listing per full sync.**
  `TestMatchLargeConvergedRunListsDevicesOnly` expects 2 listings
  (all devices, then the tagged ones); before this step it was 1. When
  `PreloadDevices` has loaded the snapshot, take the managed devices from it
  (filter by the managed tag client-side, as `hasManagedTag` does) instead of
  listing again. Only without a snapshot (small run) list with `tag=`. The test
  then expects 1 listing.
- **R3 (nit) — console still prints `id=42`.** `Apply` logs
  "Creating/Updating … : <formatLookup>" for a lookup by ID. Use the same
  label as the recorder (`recordLabel`) for those log lines.
- **R4 (nit) — new error not in the CHANGELOG.** The fallback now fails when
  two untagged devices of the declared name exist at the declared site
  (possible with different tenants); before, `existing[0]` was taken. The
  behaviour is right; mention it in the CHANGELOG entry.

Not a finding: duplicates are reported only for names the run needs. In a
change-based sync, duplicates of names outside the run go unreported. That is
acceptable for this step; step 4 adds the duplicate check for every type.

### Round 2 — commit e98723e

R1 to R4 are fixed as asked. Each new or changed test fails on 6837160 and
passes now. Merge gate verified by the architect: `make check` (gofmt, vet,
SPDX headers, tests with `-race`, coverage gate, ingest path, yamlcheck) and
`make build` pass; the branch is not behind `main`.

Open questions, decided:

- Listing every untagged `rename_from` hit at once: accepted, consistent with
  the duplicate error.
- Only untagged hits count for R1: accepted. A managed device under the old
  name that another declaration claims by its own name is that declaration's
  device; renaming it away would be wrong.
- Create record keeps `formatLookup`: accepted; a create is always looked up
  by name, so the label is the same.

**Approved.** Step 01 is done.
