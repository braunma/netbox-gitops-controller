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

### D6 — Natural keys, no `gitops_id`

Every type keeps its natural key: name for devices and VMs; group or site plus
VID for VLANs; VRF plus addresses for IP ranges; VRF plus prefix or address
for prefixes and IP addresses. No custom field is added to NetBox. A key may
contain a field only if NetBox itself treats it as part of the object's
identity (a VLAN's group, a range's VRF), never a field that places it (a
device's site, a VM's cluster).

When a natural key changes (a range's addresses), the predecessor is found
through the type's fallback in `matchObjects`, not through a special case in
the apply path.

**Attributes never enter a key or a lookup.** Tenant, role, status, platform,
tenant group, description, tags, custom fields, an IP's mask and assignment,
a device's rack and position are attributes: they change with an ordinary
update. Placement fields (site, cluster, location, rack) are not part of a
key either, except where NetBox itself scopes uniqueness by them (a VLAN
without a group, a rack within its site), and then the kind is Movable or
Special and says how a change of that field is found.

Renaming a referenced object (a tenant, a role, a site) is done on the object
itself with `rename_from` (slug or name); the objects that point at it carry
the new slug in the YAML and resolve it in the same run.

### D7 — No stored IDs: neither NetBox IDs in the YAML nor a `gitops_id`

Considered and rejected:

- **NetBox IDs in the YAML** bind the repository to one NetBox instance (a
  test instance, a reinstall or a restore has other IDs), force the tool to
  write IDs back into the YAML after every create, and make a `--dry-run`
  against an empty NetBox impossible.
- **An own ID per object** (custom field `gitops_id`) would spare
  `rename_from` and the overlap fallback for ranges, but natural keys are
  still needed to adopt objects made by hand, for `export` and for the
  fallback. It adds a second identity mechanism, a migration of every object
  and a generated value on every YAML entry, for edits that are rare.

Natural keys (D6) are the only identity. NetBox enforces most of them itself.

### D8 — Every kind is classified; each gets only the mechanism it needs

Every kind of object the tool writes is considered, but they are not all made
the same. Shared are the **guarantees**, not the code path:

- **G1 — No guessing.** A lookup that finds more than one object is an error
  before anything is written for it (step 05).
- **G2 — Stable identity.** An object is found by its natural key (D6), never
  by a field that only places it. A declared object whose key did not change
  is never created a second time.
- **G3 — Bulk reads.** A run that changes nothing reads each kind in a bounded
  number of listings, not one request per object (D11).
- **G4 — Safe prune.** Only managed objects the run knows to be undeclared are
  deleted (D9).

Each kind gets the lightest mechanism that gives these guarantees. The classes:

| Class | Identity | Mechanism | Examples (final list from step 7) |
|---|---|---|---|
| **Movable** | natural key without placement, but today's lookup holds a placement field or an attribute | `matchObjects` before the first write | devices, VMs, VLANs, IP ranges, IP addresses (interface and standalone) |
| **Global key** | slug or name NetBox keeps unique | `Apply` by that key, answered from a bulk read | sites, roles, tags, tenants, platforms, manufacturers, device/module types, RIRs, VRFs, route targets, cluster types/groups, custom fields |
| **Component** | name within its parent, unique in NetBox | per-parent bulk read, `Apply` by parent + name; template-created components adopted | interfaces, ports, bays, templates, power ports/outlets |
| **Special** | decided per kind | per kind, documented | cables, MACs, services, modules, racks, clusters, prefixes, power feeds |

A kind moves to **Movable** only when its lookup can miss an existing object
after a YAML edit. Nothing is put on `matchObjects` for uniformity's sake.

**IP addresses** are Movable. Their key is the host address plus the VRF; the
mask is an attribute (today's lookup holds the mask, so a changed mask
creates a second address). Moving to another interface, device or VM changes
only the assignment, which is payload; a primary IP is released on its old
device or VM before it is reassigned, because NetBox refuses to reassign a
primary IP. A changed VRF is found through the fallback, as for IP ranges:
the one unclaimed managed address with the same host in another VRF is the
predecessor; more than one is an error before any write.

### D9 — One record of what the run declared; prune and the report read it

There is one per-run record of the managed objects that are declared: every
apply marks its object, and the match marks the objects of declarations it
skipped (unresolved references) so they are not mistaken for orphans.
`--prune` deletes, per kind, managed objects outside that record, in reverse
dependency order, and only for kinds whose run covered every declaration. The
undeclared report of the Movable kinds reads the same record. There is no
second bookkeeping. The `Also` sweep for objects that can be nobody's
(unterminated cables) stays.

### D10 — Reads go through as few caches as possible

Done in 15c: one read store (`pkg/client/store.go`) replaced the reference
cache (`CacheManager`), the component index with its device and address
preloads, and the per-phase snapshots. Besides it there is the `seen` record
(D9), which is bookkeeping, not a cache.

### D11 — Performance budget

A full sync that changes nothing costs, per kind, one paginated listing (or
one per batch of parents for components), and no request per object. Each
step that touches reading is measured against the benchmark of step 06
(request count and wall time on a generated dataset against a real NetBox)
and must not be slower than the step before.

### D12 — Edits made in the NetBox GUI

People edit managed objects in the NetBox GUI; `drift` exists to find those
edits and take them into the YAML. The rules:

1. **The YAML wins.** A full sync reverts a GUI edit of a managed object's
   attributes, recreates a managed object deleted in the GUI, and adopts an
   object whose tag was removed (it is found again by its key).
2. **A GUI edit of a key field must not lead to a second object.** After the
   key misses, the kind's fallback looks for exactly one *unclaimed* managed
   object with the same **secondary identity**, and that one is updated back
   to the YAML. More than one candidate is an error before any write.
   Secondary identities (only fields NetBox keeps unique, or that pin an
   object physically, and only when the YAML declares them):
   - device: asset tag; else serial; else site + rack + position + face
   - VM: the `vmid` custom field within its cluster
   - VLAN: name within its group (or site without a group)
   - IP address: host address (another VRF or mask, see D8)
   - IP range: overlapping addresses (step 04)
   - slug-keyed kinds: the name, and the other way round (G-GK)
   Kinds without a secondary identity are created again; `drift` reports the
   pair as "renamed in NetBox" before anyone applies.
3. **`drift` and the sync decide alike.** `drift` plans a full sync
   (`planFullSync`) and reads its records, so every change to the match is a
   change to drift. Every step that touches identity is checked with
   `tests/e2e/drift.sh` as well as `make e2e`.

### D13 — Deleted only on a reviewed proposal

`--prune` deletes a managed object only when a person decided it in a merge
request. There are two ways an object is undeclared, and they are treated
differently:

1. **Removed by a commit.** The object was declared in the commit the last
   apply ran from and is not declared now (compared by key, D6). The merge
   request that removed it showed the delete in its plan; `--prune` deletes
   it as today. The last applied commit is kept in NetBox (the sync state the
   change-based sync already writes; the base is the commit of the last
   *pruning* run, `pruned=`, because a change-based run advances the commit
   without deleting; a state without `pruned=` falls back to `commit=`).
   Without either (first run), or with a base that is not an ancestor of
   HEAD (rewritten history), nothing falls into this group, so nothing is
   deleted.
2. **Never declared, or no longer found.** Made or renamed in the GUI, or not
   matched by the tool (a bug). The sync never deletes these. It reports
   them, and `drift --write` proposes a merge request that adds them to the
   YAML (rendered as `export` does). (A "probably renamed from X" hint was
   dropped in 14b: step 13 already reverts GUI renames by secondary
   identity, and a guessed hint is not worth its code.) The reviewer keeps them (adopted on merge) or moves them
   to a deletion list in the repository; the next apply deletes exactly what
   that list names, if it is still managed and undeclared.

So every delete was seen in a merge request, and a matching error costs a
proposal, not data. D13 uses the git comparison of the change-based sync to
decide deletes.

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
**Revised after 15c:** not done. A converged full run on 397 devices takes
34 s, a change-based run 3.7 s; removing the change-based sync would make a
one-change run ten times slower, against the requirement that nothing gets
slower. Both syncs stay (step 16 dropped).

### D4 — Feature freeze

No new commands, flags or object types until D1 is done and the fixes of
the full review (15e) are approved (D3 was dropped). Bug fixes
in the core are allowed if they do not add a new per-type special case.

### D5 — Peripheral commands are reviewed after the core

`psu`, `rackpower`, `rack_defaults`, `rackdraw`, `scan`, `collect`, `drift`,
`tidy`, `export` are each kept, moved out or removed after D3. Commands that
write to NetBox outside the sync (`scan`) are the first candidates.

## Plan

| Step | Content | Status |
|---|---|---|
| 1 | [Devices: fixed key, `match.go`](plan/01-device-identity.md) | done |
| 2 | [VMs on `match.go`; remove the patch from #121](plan/02-vm-identity.md) | done |
| 3 | [VLANs on `match.go`: key includes site or group; remove the patch from #111](plan/03-vlan-identity.md) | done |
| 4 | [IP ranges: key VRF + addresses, predecessor by overlap; remove the patch from #122](plan/04-ip-range-identity.md) | done |
| 5 | [`Apply` never guesses: ambiguous lookups are an error, "new" means create, labels for unnamed objects](plan/05-apply-no-guessing.md) | done |
| 6 | [Benchmark: request count and wall time of a full sync, `main` vs. this branch (D11)](plan/06-benchmark.md) | done |
| 7 | Inventory of every write path: kind, key, parent, rename, fallback, prune target (summarised in step 8) | done |
| 8 | [Classify every kind on both axes, YAML and GUI edits (D8, D12)](plan/08-classification.md) | done |
| 9 | [G-CABLE: cables keyed by typed terminations](plan/09-cable-identity.md) | done |
| 10 | [G-IP + G-PFX: IP addresses Movable, primary released before reassign; unresolved VRF skips](plan/10-ip-identity.md) | done |
| 11 | [G-GK: slug and name as each other's fallback for slug-keyed kinds; VLAN groups keyed by scope + slug](plan/11-global-keys.md) | done |
| 12 | [G-RACK: racks, power panels and feeds follow a rack's move and rename](plan/12-racks.md) | done |
| 13 | [G-GUI-1: secondary identities for devices, VMs, VLANs (D12)](plan/13-gui-renames.md) | done |
| 14 | [G-PRUNE: one record of what is declared (D9)](plan/14-prune-record.md) | done |
| 14b | [D13: delete only what a commit removed; propose the rest as a merge request (`drift`), deletion list; ≤ +600 lines](plan/14b-delete-on-review.md) | done (45,133 lines, +595) |
| 15a | [One match driver: per kind only key, lookups and messages (D1); dead code; ≤ 44,400 lines](plan/15a-one-match-driver.md) | done (44,538 lines, budget missed by 138) |
| 15c | [One read store filled by chunked bulk listings (D10, D11); takes in 15d; ≤ 44,833 lines; large converged full ≤ 600 requests (today 2,601)](plan/15c-bulk-reads.md) | done (44,871 lines, budget missed by 38; large converged full 135 requests / 34 s) |
| 16 | Remove the change-based sync (D3) — only if 15c brings a converged full run close to the change-based run (before 15c: 396 s vs. 3.7 s on the large dataset; `main` 588 s); otherwise it stays | dropped: after 15c 34 s vs. 3.7 s on the large dataset; removing it would make the one-change run ten times slower |
| 15e | [Fixes from the full review: IP without VRF, duplicate keys and swaps, half-connected cables, feed cables, gate hardening, parked files, store invalidation, kept objects in plan and exit code, `drift --write`, texts; ≤ +250 lines](plan/15e-review-fixes.md) | done (45,119 lines; initial run +9 requests from stricter invalidation, converged runs unchanged) |
| 17 | G-SCAN, G-PLAN, review of the peripheral commands (D5) | open |

Each step gets its work order when the previous one is approved, so it can
use what the previous step showed. Steps 6 and 7 are research and run in
parallel. All steps land on one branch, which must stay mergeable into `main`
after every step (see the merge gate in [`plan/README.md`](plan/README.md)).

VMs and VLANs were planned as one step. They are split because a VLAN's key
cannot be its name alone: the site or VLAN group is part of what a VLAN is,
whereas a VM's cluster is only where it runs.

## Open decisions (owner)

- **"No VRF" on prefixes and interface addresses.** Their lookup searches
  every VRF. Since step 05 an address held both globally and in a VRF stops
  the run instead of updating either. Making "no VRF" mean the global table
  (`vrf_id=null`, as IP ranges and `definitions/ip_addresses` already do)
  would be consistent with D6, but a prefix NetBox holds only in a VRF and the
  YAML declares without one would then be created again in the global table.

## Verification

Besides the merge gate, every approved step from 05 on has passed `make e2e`
(all eight suites) against a throwaway NetBox provisioned with
`tests/e2e/provision-local.sh`. From step 9 on, `tests/e2e/drift.sh` is part
of that check (D12).

**Size budget.** The goal is a tool that is more reliable *and* simpler.
After step 14 the production code (`pkg`, `cmd`, without tests) is 45,200
lines against 41,649 on `main` (+8.5 %): reliability went up, simplicity
went down. From now on every order states a line budget, and the branch must
end at or below `main`'s size (revised after 15c, see below). Step 15 is first of all a consolidation: one
write path in the client instead of `Apply`/`ApplyByID`/`CreateNew`/
`ApplyWith`, one snapshot helper instead of `KeepAddresses`/`KeepObjects`,
the per-kind match code reduced to key and fallback functions as D1 intended.
Step 16 removes the change-based sync (about 1,400 lines). Nothing is
deferred to a later step any more: a review may not accept "done in step 15"
as a reason. After the hold point the order is 15a, then 14b, then the
others. Before 15c gets an order, the requests of a converged full run are
counted per endpoint, and the order states what bulk reads can save; if
that is not enough, step 16 is dropped and the change-based sync stays.
Measured with
`git ls-tree` over `pkg` and `cmd`, non-test `.go` files.

**Hold point.** Steps 09–14 were implemented while the local NetBox was busy
with the benchmark, so they have passed only the merge gate. No order after
14 (including 14b) is issued until 09–14 have each passed `make e2e`, `tests/e2e/drift.sh`
and `make bench` against a real NetBox, step by step in order, so that a
failure points at one step.
Passed on fad7159 (09–14 together): all eight `make e2e` suites,
`tests/e2e/drift.sh` and `make bench` on the small dataset, every row at or
below `main` (converged full 206 requests / 27.1 s against 230 / 31.4 s).
The head was run first because a green head covers every step; the
step-by-step bisect was kept for a failure and was not needed.
Measuring for 15a showed that the growth is the per-kind glue around
`matchObjects` (about 1,100 lines in seven functions), not the client's write
paths, which already share one `apply`. The former 15a and 15b are therefore
one order: one match driver, per kind only what differs.
After 15a: 44,538 lines (−662), 2,889 above `main`; the request counts of
the benchmark are unchanged. After 14b: 45,133 lines (+595 for D13), 3,484
above `main`; 15c, 15d and 16 have to bring this back below `main`.
Sizing for 15c on 5e740dd, large dataset: a converged full run makes 2,601
requests (396 s), 2,323 of them per-object reads of addresses, modules,
module bays, interfaces and front ports; the four caches of the client do
not know each other. 15d (caches merged) is therefore part of 15c.
After 15c: 44,871 lines, 3,222 above `main`; large converged full run 135
requests / 34 s. Step 16 is dropped (the change-based run stays ten times
faster on one change), so its ~1,400 lines are not removed. The growth over
`main` is almost all in `pkg/reconciler` (+2,098: the match driver, IP and
rack matching, `network.go`, `ensure.go`), `pkg/client` (+607) and
`pkg/changeset` (+345, D13). Before step 17, the reconciler is measured
file by file against `main` and a consolidation order sized from it.
**Size goal revised.** Without step 16 the branch cannot reach `main`'s size
without dropping capabilities the owner asked for (identities, moves, D13).
The goal is now: no order grows the code without a budget, and the
consolidation after 15e states a target from the measurement.

**Full review of 880b246.** Five read-only reviews (store, deletion,
matching, parity with `main`, documentation) found data-loss paths, most of
them already in `main`, and a lost plan/exit-code signal; see
[15e](plan/15e-review-fixes.md). The merge request to `main` waits for 15e (approved on bd21d92).
