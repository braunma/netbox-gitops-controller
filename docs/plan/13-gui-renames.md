# 13 — Key edits in the GUI: secondary identities for devices, VMs, VLANs (G-GUI-1)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D8, D12 (rule 2) · Matrix: [08](08-classification.md)

## Problem
A device or VM renamed in the NetBox GUI, or a VLAN whose VID was changed
there, no longer matches its key: the next sync creates it a second time and
the edited object stays (and is pruned with its interfaces, IPs and cables).
The same happens when the YAML renames without `rename_from`.

## Target
Extend the existing `fallbackUnclaimed` hooks of `matchDevices`, `matchVMs`
and `matchVLANs` (no new mechanism). After key and `rename_from` missed, take
exactly one **unclaimed managed** object with the same secondary identity,
tried in this order and only with fields the YAML declares:

- device: `asset_tag`; else `serial`; else site + rack + position + face —
  the position match is refused when the candidate's device type differs
  from the declared one, or when candidate and declaration both carry a
  serial or asset tag and they differ (a swapped device is a new device);
- VM: the `vmid` custom field within its cluster;
- VLAN: name within its group (or site without a group).

One candidate → update it back to the YAML (name/VID included; D12 "YAML
wins"), logged as "renamed in NetBox, reverted". More than one → error
before any write (G1). None → today's path (adoption, then create).
`drift` must report such a pair as a rename of the existing object, not as
create + delete (check `pkg/drift`, `recreated()`; add a test there).

## Rules
- Everything `main` can do stays. A run where every key hits makes no
  additional request (the candidates come from the listing `matchObjects`
  already has).
- Do not edit `CHANGELOG.md`. Existing tests unchanged. No real NetBox.

## Done when
- [x] Merge gate: `make check`, `make coverage`, `make build`
- [x] Tests per kind: renamed in GUI → reverted, not created; renamed in
      YAML without `rename_from` → updated; two candidates → error, no write;
      device in the same slot with another device type or serial → created,
      not taken; secondary field not declared → today's behaviour; drift
      reports the rename; converged run → no extra request; second run → 0
      changes
- [x] Report filled in

## Open questions

_(implementer; each is what the code does now, for the architect to confirm
or change)_

- Q1 — **Order of the device identities.** "asset_tag; else serial; else
  slot" is read as: try each identity the YAML declares in that order, and
  the first one that finds a candidate decides. A declared asset tag that
  matches no unclaimed managed device falls through to the serial, then to
  the slot. A tier that finds two candidates is an error; it does not fall
  through.
- Q2 — **Safety checks per tier.** The order names them only for the slot.
  Implemented: a hit by asset tag is taken as it is (NetBox keeps the asset
  tag unique, so a create under it would fail anyway); a hit by serial is
  refused when both sides carry an asset tag and they differ; a hit by slot
  is refused when the device type differs, or when both sides carry a serial
  or an asset tag and they differ. The device type is not checked for a hit
  by asset tag or serial.
- Q3 — **A refused slot candidate** is named in a warning ("… in its slot
  is not taken for it: its device type is not c9300, so it is another
  device") and the declared device is created, as before this step. NetBox
  then refuses the create because the slot is taken, as it did before; the
  order does not ask for more.
- Q4 — **VM without a cluster** has no secondary identity (the vmid is
  unique only within a cluster). A VM renamed in the GUI and moved to
  another cluster in the YAML in the same run is not found; it is created
  again, as before.
- Q5 — **VLAN scope.** A VLAN declared in a group takes only a candidate in
  that group; one declared without a group takes only a candidate without a
  group at its site. A VLAN that gains a group in the YAML while its VID was
  changed in the GUI is therefore not found by name (the live lookup by VID
  of step 03 still runs and misses); it is created again.
- Q6 — **A managed VLAN the live lookup adopts** (step 03, a VLAN that gains
  a group) is not recorded in the secondary match, so a later declaration of
  the same name in the same group could take it a second time by name. That
  needs two declarations of one name in one group, which NetBox refuses and
  the lint reports; not guarded further.
- Q7 — **`make bench`** was not run (no NetBox here, per the order). The
  converged-run tests pin the request count instead (see Report).

## Report

Worktree started at e8ee235; fast-forwarded to 323144c
(`claude/gallant-sagan-363p8o`) before any change.

**What changed**

- `pkg/reconciler/match.go`: `secondaryMatch`, the shared part of a
  `fallbackUnclaimed` hook for D12 rule 2. `pick` takes the one hit, and
  fails before any write on several hits, or on an object an earlier
  declaration already took ("devices sw-01 (by serial S-1) and sw-02 (by
  serial S-1) both identify …"). It reads nothing from NetBox: the
  candidates are the unclaimed managed objects `matchObjects` already has.
  `customFieldInt` reads the `vmid` custom field. `matchObjects` itself is
  unchanged.
- `pkg/reconciler/devices.go`: `matchDevices` uses `fallbackUnclaimed`
  instead of `fallback`: first `renamedDevice` (asset tag, serial, slot with
  the D12 safety rule), then, when it finds nothing, the old
  `unmanagedDeviceAtSite` lookup (adoption, then create). Helpers
  `objectPosition`, `choiceValue`.
- `pkg/reconciler/virtualization.go`: `matchVMs` likewise, with `renamedVM`
  (vmid within the declared cluster), then `unmanagedVM`.
- `pkg/reconciler/network.go`: `matchVLANs` likewise, with `renamedVLAN`
  (name within the group, or within the site without a group), then
  `unmanagedVLAN`.
- Each kind logs a hit as "… is called X in NetBox (found by its serial
  S-1): renamed in NetBox, reverted" (VLAN: "… has VID 299 in NetBox, not
  200 …"); the update itself is the ordinary `Apply` by ID, so the name or
  VID is set back with the rest of the payload.
- `pkg/drift`: no code change needed. `evaluateObject` takes the
  declaration from the plan record's `Subject`, which the sync now sets on
  an update of the existing object; `recreated()` only handles deleted
  objects and no longer sees a create for the pair. New
  `pkg/drift/gui_rename_test.go`: a GUI-renamed device and a GUI-changed
  VID, with the plan the sync now makes (one update by ID), give exactly one
  `Changed` finding on `name` / `vid` under the declared identity, at stake,
  and the device rename is written back.

**Behaviour kept**: key, `rename_from`, duplicate errors,
`checkUnmanagedRenames`, adoption of untagged objects, undeclared report,
dry-run. With every key hitting, `fallbackUnclaimed` is never called. All
existing tests pass unchanged. One visible difference: a managed VLAN the
step-03 live lookup adopts is now counted as claimed by `matchObjects`
itself (fallbackUnclaimed marks it); the undeclared report already left it
out, so the output is the same.

**Tests** (`pkg/reconciler/gui_rename_test.go`), per "Done when":

| Item | Device | VM | VLAN |
|---|---|---|---|
| renamed in GUI → reverted, not created | `TestGUIRenamedDeviceIsReverted` (asset tag, serial, slot, slot+serial) | `TestGUIRenamedVMIsReverted` | `TestGUIChangedVIDIsReverted` (site, group) |
| renamed in YAML without `rename_from` → updated | `TestDeviceRenamedInYAMLWithoutRenameFromIsUpdated` | `TestVMRenamedInYAMLWithoutRenameFromIsUpdated` | `TestVLANVIDChangedInYAMLWithoutRenameFromIsUpdated` |
| two candidates → error, no write | `TestDeviceSecondaryIdentityOfTwoDevicesStopsTheRun` (two candidates; two declarations) | `TestVMSecondaryIdentityOfTwoVMsStopsTheRun` | `TestVLANSecondaryIdentityOfTwoVLANsStopsTheRun` |
| same slot, other type / serial / asset tag → created | `TestDeviceInTheSlotThatIsAnotherDeviceIsNotTaken` | – | – |
| secondary field not declared → as before | `TestDeviceWithoutSecondaryFieldsIsCreatedAsBefore` | `TestVMWithoutSecondaryMatchIsCreatedAsBefore` (no vmid; other cluster) | `TestVLANOfTheNameElsewhereIsNotTaken` |
| drift reports the rename (plan = update by ID) | `TestDevicePlanForAGUIRenameIsAnUpdate` + drift test | `TestVMPlanForAGUIRenameIsAnUpdate` | `TestVLANPlanForAGUIVIDChangeIsAnUpdate` + drift test |
| converged run → no extra request | `TestDeviceConvergedRunWithSecondaryFieldsMakesNoExtraRequest` (same request count with and without serial/asset tag) | `TestVMConvergedRunWithVMIDMakesNoExtraRequest` | `TestVLANConvergedRunMakesNoExtraRequest` (tag listing + by-ID only) |
| second run → 0 changes | in each "reverted" test (`secondRunIsQuiet`) | same | same |

**Merge gate**: `make check` passes (gofmt, vet, SPDX, tests with `-race`,
ingest, yamlcheck); `make coverage` passes (total 76.0%, minimum 65%);
`make build` passes. Not run: `make e2e`, `tests/e2e/drift.sh`, `make bench`
(no NetBox, per the order).

**Deviations**: none from the order's scope. `CHANGELOG.md` not touched.

## Review

Architect, after a21f2db:

- Target met through the existing `fallbackUnclaimed` hooks; `secondaryMatch`
  reads nothing from NetBox, so a converged run costs no request. Drift
  needed no change and now has a test for the GUI rename. Gate rerun:
  `make check` ✓, `make coverage` 76.0 % ✓, `make build` ✓.
- Open questions:
  - Q1, Q2 (order and checks per tier): accepted. An asset tag is unique in
    NetBox; a serial is refused when the asset tags differ; the slot gets the
    full check.
  - Q3 (refused slot candidate → create, which NetBox refuses because the
    slot is occupied): accepted. That is today's behaviour; the warning
    explains it.
  - Q4, Q5: accepted as documented limits; `drift` reports such a pair.
  - Q6: accepted (NetBox and the lint prevent it).
  - Q7: `make bench` is run by the architect.
- Outstanding before "approved": `make e2e`, `tests/e2e/drift.sh`, `make bench`
  against a real NetBox, together with 09–12.
- Approved after the hold point on fad7159: `make e2e` (run, rename,
  changed, repo-data, ipam, tags, power, pdu), `tests/e2e/drift.sh` and
  `make bench` (small dataset: converged full 206 requests / 27.1 s, `main`
  230 / 31.4 s; change-based 35 / 4.7 s, `main` 38 / 4.6 s) all passed.
