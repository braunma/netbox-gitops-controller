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

- [ ] Merge gate: `make check`, `make coverage` and `make build` pass; the branch is not behind `main`
- [ ] Existing VLAN tests (`network_reconcile_test.go` and the test added by #111) pass **unchanged**
- [ ] New tests (fake NetBox):
  1. VLAN in a group whose site changed → one update (the #111 case)
  2. same VID at two sites, no group → two VLANs, both matched, no duplicate error
  3. two managed VLANs with the same group and VID → error before any VLAN write
  4. VLAN that gains a group → found by the fallback, updated, not created twice
  5. `rename_from` (previous VID) → updated, not created
  6. untagged VLAN at the declared site and VID → adopted
  7. second run → 0 changes
  8. restricted / change-based run → no undeclared report
- [ ] `CHANGELOG.md`: short note
- [ ] Report section filled in

## Open questions

## Report

## Review
