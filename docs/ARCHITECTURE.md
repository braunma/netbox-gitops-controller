# Architecture

This file records the architecture decisions for the controller and the plan
that follows from them. It is the reference every change is reviewed against.
The work orders for each step live in [`docs/plan/`](plan/).

## Problem

The controller does not converge reliably, and every fix adds code.

The cause is how an object is found in NetBox. `client.Apply(lookup, payload)`
filters NetBox by fields of the object, such as name + site, VID + site or
start + end address, takes `existing[0]` without comment, or creates the object
when nothing matches. When one of those fields changes in the YAML, the filter
misses and a second object is created. Every type has been patched separately:

| PR | Type | Patch |
|---|---|---|
| #111 | VLAN | find a VLAN by its group when its site changed |
| #114 | device | `deviceLookupAcrossSites` |
| #120 | device / cluster | cluster moves to its devices' site |
| #121 | VM | VM moves to another cluster |
| #122 | IP range | IP range whose addresses changed |

Each new type or field can reintroduce the bug.

## Decisions

### D1 — Identity is a fixed key, matched against the managed objects

Every reconciled type follows the same three steps:

1. **Read**: list the objects of the type that carry the `gitops` tag, once per
   run.
2. **Match**: before the first write of the phase, assign each declared object
   a NetBox ID or "new". The key contains only fields that identify the object,
   never fields that place it (site, cluster, tenant, VRF, group).
3. **Apply**: create or update by that ID.

Two managed objects with the same key are an error before anything is
written. A declared object that matches nothing is looked up once more with
the old filter, so untagged objects (made by hand) are adopted as before.

Matching lives in one place, `pkg/reconciler/match.go`. A type contributes only
its key function and its fallback filter.

### D2 — Rollout one type at a time

Each type is a separate step with its own merge request, so a failure stays
small and can be reverted. Every step has the same acceptance tests: a second
run makes 0 changes, and an object that moves to another scope is updated,
not created twice.

### D3 — The full sync becomes the only sync

The change-based sync (`scope.go`, `pkg/changeset`, the sync state in NetBox)
exists because the full sync was slow. Once every type reads its managed
objects in bulk (D1), the full sync is fast enough and the change-based sync
is removed. Until then the two coexist, and nothing in D1 may depend on the
change-based sync.

### D4 — Feature freeze

No new commands, flags or object types until D1 and D3 are done. Bug fixes
in the core are allowed if they do not add a new per-type special case.

### D5 — Peripheral commands are reviewed after the core

`psu`, `rackpower`, `rack_defaults`, `rackdraw`, `scan`, `collect`, `drift`,
`tidy`, `export` are each kept, moved out or removed after D3. Commands that
write to NetBox outside the sync (`scan`) are the first candidates.

## Plan

| Step | Content | Status |
|---|---|---|
| 1 | [Devices: fixed key, `match.go`](plan/01-device-identity.md) | done |
| 2 | [VMs on `match.go`; remove the patch from #121](plan/02-vm-identity.md) | in progress |
| 3 | VLANs on `match.go`: key includes site or group (VID 100 at two sites is two VLANs); remove the patch from #111 | open |
| 4 | IP ranges, prefixes, IP addresses: decide the key (name has none) | open |
| 5 | Every other type: duplicate check, no more `existing[0]` | open |
| 6 | Remove the change-based sync (D3) | open |
| 7 | Review the peripheral commands (D5) | open |

Each step gets its work order when the previous one is approved, so it can
use what the previous step showed. All steps land on one branch, which must
stay mergeable into `main` after every step (see the merge gate in
[`plan/README.md`](plan/README.md)).

VMs and VLANs were planned as one step. They are split because a VLAN's key
cannot be its name alone: the site or VLAN group is part of what a VLAN is,
whereas a VM's cluster is only where it runs.
