# 03 — VLANs: match by a composite key

Branch: `claude/gallant-sagan-363p8o` · Decision: D1 in [`../ARCHITECTURE.md`](../ARCHITECTURE.md)
Builds on: [01](01-device-identity.md), [02](02-vm-identity.md) (`pkg/reconciler/match.go`)

## Context

A VLAN is looked up by `site_id + vid`, or by `group_id + vid` when its group
already holds it (`pkg/reconciler/network.go`, `ReconcileVLANs` →
`vlanLookupInGroup` → `ensure`). `vlanLookupInGroup` is the patch from #111.

Unlike a device or a VM, a VLAN has no name that identifies it: VID 100 at
two sites is two VLANs, and VLAN names repeat. What identifies a VLAN is its
VID **within its scope**, and NetBox enforces this only for a group
(`group + vid` is unique).

## Decision: the key

- VLAN declared with a group → key `group:<group id>/<vid>`.
- VLAN declared without a group → key `site:<site id>/<vid>`.
- A NetBox VLAN's key is built the same way from its own group or site.
- Previous key (`rename_from`, which holds the previous VID) = same scope,
  previous VID.

So a VLAN in a group is found wherever its site is (the #111 case), and a VLAN
without a group stays bound to its site: moving it to another site is a new
VLAN, which is what it is.

A VLAN that **gains** a group (managed under `site:…`, declared with a group)
does not match by key; the fallback (today's `site_id + vid` filter) finds it,
and the update sets the group. That keeps today's behaviour without a special
case.

## Flow in `ReconcileVLANs`

1. **Read**: list the VLANs with the managed tag once.
2. **Match**: before the first VLAN write. Key and previous key as above.
3. **Apply**: by ID for matched VLANs; keep the `register` closure (cache
   seeding for prefixes) exactly as it is.

## Matching rules

As in 01 and 02, with these differences:

- Duplicates name the scope and VID ("two managed VLANs 100 in group X").
- The plan label stays readable: `recordLabel` falls back to the name in the
  payload; check that the plan shows `name=<vlan name>` and that the
  CHANGELOG says so if the label changes from today's.
- A VLAN whose site or group does not resolve is skipped as today.
- Undeclared report: only with `reportsUndeclared()`. VLANs run in the
  network phase; pass the flag the same way as for devices and VMs.

## Required details

1. Remove `vlanLookupInGroup`.
2. `rename_from` on a VLAN keeps meaning "previous VID"; no YAML change.
3. If the key builder needs the group's ID before the VLAN is written, use
   the cache lookup that `ReconcileVLANs` does today (site-scoped group first,
   then global).

## Not in this step

IP ranges, prefixes, IP addresses, VLAN groups themselves, the change-based
sync, `--prune`.

## Done when

- [x] Merge gate: `make check`, `make coverage` and `make build` pass; the branch is not behind `main`
- [x] Existing VLAN tests (`network_reconcile_test.go` and the test added by #111) pass **unchanged**
- [x] New tests (fake NetBox):
  1. VLAN in a group whose site changed → one update (the #111 case)
  2. same VID at two sites, no group → two VLANs, both matched, no duplicate error
  3. two managed VLANs with the same group and VID → error before any VLAN write
  4. VLAN that gains a group → found by the fallback, updated, not created twice
  5. `rename_from` (previous VID) → updated, not created
  6. untagged VLAN at the declared site and VID → adopted
  7. second run → 0 changes
  8. restricted / change-based run → no undeclared report
- [x] `CHANGELOG.md`: short note
- [x] Report section filled in

## Open questions

_(implementer)_

- **Fallback in the group first.** The order names today's `site_id + vid`
  filter as the fallback. The existing #111 test
  (`TestReconcileVLANsFindsVLANInGroupAtOtherSite`, which must pass
  unchanged) seeds an **untagged** VLAN in the group at another site, so the
  key match cannot find it. The fallback therefore asks `group_id + vid`
  first for a VLAN declared with a group (that is the VLAN's own key, unique
  in NetBox), then `site_id + vid`. This is what `vlanLookupInGroup` did, now
  inside the fallback; the function itself is removed.
- **Fallback skips other declarations' VLANs.** The fallback can find a
  managed VLAN (the "gains a group" case needs exactly that). A managed VLAN
  whose key another declared VLAN has is left out of the fallback's result,
  so two declarations are never given one VLAN. Several remaining VLANs are
  an error (`fallbackID`), as for devices and VMs.
- **Adopted managed VLANs are not "undeclared".** `matchObjects` claims only
  key and `rename_from` matches. A managed VLAN found by the fallback (one
  that gains a group) is removed from the undeclared report in `matchVLANs`;
  `matchObjects` is unchanged.
- **Lookup for a new VLAN stays `site_id + vid`** (today's create lookup and
  plan label). Known edge, unchanged from today: a VLAN declared without a
  group whose VID exists at its site only in a group that another
  declaration matched is new for the match, but `Apply` re-filters
  `site_id + vid` and would update that grouped VLAN, as it did before this
  step. Not touched because it needs a lookup that excludes grouped VLANs
  (`group_id=null`), whose NetBox support I did not verify.
- **A VLAN whose group does not resolve** keeps today's behaviour: a warning,
  the VLAN is written without a group, and its key is `site:<id>/<vid>`. The
  order says "skipped as today"; today only an unresolved site skips it.
- **A VLAN whose site does not resolve** has no key (it is skipped as today,
  `MarkReconcileIncomplete` through `resolveRef`). Unlike a skipped VM it
  cannot claim its managed counterpart, since the key needs the site (or the
  site-scoped group). In a full run that counterpart can show up in the
  undeclared info line; nothing is deleted.
- **Untagged previous VID** (`rename_from` naming only an untagged VLAN)
  stops the run before the first VLAN write, as for devices and VMs. Looked
  up in the key's scope (`group_id` or `site_id`, plus the old VID). For this
  `checkUnmanagedRenames` got a sibling `checkUnmanagedPrevious` taking the
  lookup; `checkUnmanagedRenames` now calls it with `name=<prev>`, behaviour
  and messages unchanged.
- **`rename_from` normalised** to a number (`"0201"` → `201`) when it is one,
  so it compares with NetBox's VID.
- **Resolution before the match**, as for VMs: site and group warnings come
  before the match. The role is still resolved per VLAN in the apply loop; a
  VLAN skipped for its role takes part in the match (claims its
  counterpart) but is not written.
- **`drift`** passes `reportUndeclared=false` to `runNetwork` (a small closure
  in its phase list), as it does for devices and VMs.

## Report

_(implementer)_

### What changed

- `pkg/reconciler/match.go`: `matchKind` gets `keyNoun` (`""` = "name") and
  `keyText` (renders a duplicate's key from its object; nil = raw key), with
  `noun()`. `duplicatesError` and `fallbackID` use them; for devices and VMs
  the texts are word for word as before. New `checkUnmanagedPrevious`
  (takes the previous-key lookup); `checkUnmanagedRenames` delegates to it.
  `matchObjects` unchanged.
- `pkg/reconciler/network.go`: `NetworkReconciler` gets `reportUndeclared` /
  `ReportUndeclared`. `ReconcileVLANs` is now: resolve placements →
  `matchVLANs` → apply, by ID for matched VLANs, by `site_id + vid` for new
  ones, no `rename_from` passed to `ensure`; the `register` closure is
  unchanged. New `vlanPlacement` (`key`, `lookup`), `vlanObjectKey`,
  `vlanVID`, `resolveVLANPlacement`, `vlanKind`, `matchVLANs`,
  `managedVLANs`, `unmanagedVLAN`. Removed `vlanLookupInGroup`.
- `cmd/netbox-gitops/main.go`: `runNetwork` takes `reportUndeclared`, passed
  `scope.reportsUndeclared()`. `cmd/netbox-gitops/drift.go`: passes `false`.
- `CHANGELOG.md`: VLAN entry under the VM entry, including the plan label
  change (`name=<vlan name>` instead of `site_id=` / `group_id=` for a
  matched VLAN; new VLANs keep `site_id=`).
- New `pkg/reconciler/vlan_match_test.go`.

### Done when → tests (`pkg/reconciler/vlan_match_test.go`)

1. `TestVLANMatchMovesVLANInGroupWithOneUpdate` (one PATCH, site moved)
2. `TestVLANMatchSameVIDAtTwoSites` (both matched, 0 mutations, no
   undeclared line)
3. `TestVLANMatchTwoManagedVLANsInOneGroupStopTheRun` (0 mutations; error
   names "VID 100 in group fabric" and both IDs with group and site)
4. `TestVLANMatchVLANThatGainsAGroup` (one PATCH sets the group, not
   reported undeclared, second run 0 mutations)
5. `TestVLANMatchRenameFrom` (subtests `group=`, `group=fabric`; one PATCH
   each); also `TestVLANMatchRenameFromUnmanagedVLANStopsTheRun`
6. `TestVLANMatchAdoptsUntaggedVLANAtDeclaredSite` (adopted and tagged; the
   untagged VLAN at the other site untouched, new one created)
7. `TestVLANMatchSecondRunRecordsNoChanges` (rename, move in group, adoption,
   gains group, create; second run: 0 mutations, only `unchanged` records)
8. `TestVLANMatchReportsUndeclaredVLANsOnlyWhenAsked` (report=false/true, no
   DELETE)

Plan label: `TestVLANMatchPlanNamesTheVLAN` (dry run: one update,
`name=mgmt`).

Existing tests pass unchanged: `network_reconcile_test.go` (incl. the #111
test `TestReconcileVLANsFindsVLANInGroupAtOtherSite` and
`TestReconcileVLANsAddsGroupToVLANAtSite`), `rename_test.go`
(`TestRenameVLANByVID`), the tenant, prune, export and IPAM tests, and all
device and VM match tests.

### Gate

`make check` exit 0 (gofmt, vet, SPDX, tests with `-race`, ingest path,
yamlcheck "Model validation passed"). `make coverage` exit 0: total 75.1 %
(minimum 65 %). `make build` exit 0. Branch not behind `origin/main`
(0 commits).

### Deviations

- The fallback asks `group_id + vid` before `site_id + vid` for a VLAN with a
  group (see Open questions); needed for the unchanged #111 test.
- No existing test changed.

## Review

### Round 1 — commit e90cfc6

Reviewed against the order, D1 and D6. The composite key works on
`matchObjects` unchanged; `matchKind` grew two optional fields and the device
and VM messages are unchanged. `vlanLookupInGroup` is gone. Gate verified by
the architect: lint, coverage 75.0 % (bar 65 %), ingest, yamlcheck, build; not
behind `main`.

Deviation accepted: the fallback asks `group_id + vid` before `site_id + vid`
for a grouped VLAN. The #111 test requires it, and it is still the fallback
hook, not a special case in the apply path.

Open questions, decided: 1, 2, 3, 5, 6, 7, 8, 9, 10 accepted as written.

4 is accepted for this step but names a defect that is not VLAN-specific:
a declared object the match classifies as **new** still goes through
`Apply`'s own lookup, which can land on an object another declaration owns
(`existing[0]`). The match has already run the fallback, so that second
lookup has no job left. This becomes part of step 5: after the match, "new"
means create, with no second lookup.

**Approved.** Step 03 is done.
