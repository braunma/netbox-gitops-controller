# 15c — Bulk reads into one read store (D10, D11)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D10, D11, size budget · Takes in the former 15d (caches merged)

## Problem
A converged full run reads almost everything one object or one parent at a
time. Requests of a converged `--full` run per endpoint and filter, measured
with `make bench` (`tests/e2e/bench.sh`), the request log split by path:

Large dataset (`DATASET=1:30`: 397 devices, 436 modules, 891 interface
IPs, 30 VMs; 3,948 objects), 5e740dd: converged full **2,601 requests,
395.6 s** (`main`: 3,403 / 588.4 s); change-based 33 / 3.7 s; initial
12,693 / 2,390.6 s.

| requests | read | grows with |
|---:|---|---|
| 907 | `ipam/ip-addresses?address=` | interface IPs |
| 436 | `dcim/modules?device_id&module_bay_id` | modules |
| 436 | `dcim/module-bays?device_id&name` | modules |
| 394 | `dcim/interfaces?device_id` | devices |
| 150 | `dcim/front-ports?device_id&name` | patch panel ports |
| 34 | `dcim/device-roles?slug` (roles are listed whole) | devices |
| 32 | `virtualization/clusters?name` (clusters are listed whole) | devices, VMs |
| 30 | `virtualization/virtual-machines?id` | VMs |
| 16 | `virtualization/interfaces?virtual_machine_id` | VMs |
| 166 | everything else (chunked listings, templates, sites, VLANs, …) | mostly fixed |

The first five rows are 2,323 of 2,601 requests (89 %).

Small dataset (`DATASET=1`, 5e740dd, 206 requests, 23.2 s), the same
pattern at small size: 16 × `ip-addresses?address=`, 12 × `interfaces?device_id=`,
11 × `modules?device_id&module_bay_id`, 11 × `module-bays?device_id&name`,
8 × `device-types?slug` after a listing of all device types, 7 ×
`device-roles?slug` after a listing of all roles (4 × the same slug),
5 × `clusters?name` after a listing of all clusters, 6 × `vlans?id`,
10 × `vlan-groups?site_id`, 8 × `device-bay-templates?device_type_id`,
5 × `front-ports?device_id&name`, 3 × `device-bays/{id}/`.

There are two kinds of waste:
1. **Per-parent and per-object reads** where one listing over many parents
   would do (`device_id=1&device_id=2&…`, as `powerbulk.go` and the cable
   phase already do in chunks).
2. **Lookups of objects the run has already listed** (roles, types,
   clusters, VLANs by ID). They miss because the run keeps four stores that
   do not know each other: `CacheManager` (slug → ID, `cache.go`), the
   `componentIndex` snapshots (`PreloadComponents`, `PreloadAddresses`,
   `PreloadDevices`, `KeepAddresses`, `KeepObjects`, `components.go`), the
   reference table (`references.go`) and the per-phase match results.

## Target
- **One read store in the client** (D10). It holds what a listing returned,
  per endpoint and per *scope* (the filter it was listed with: all objects,
  the managed ones, the children of a set of parents). `Filter` answers
  from it when the filter can be answered from a complete scope, and goes to
  NetBox otherwise. `CacheManager`, the `componentIndex` snapshots and their
  `Preload*`/`Keep*` entry points are replaced by it, not wrapped. The
  reference table stays (it is a record of what the run declared, not a
  cache) but reads from the store.
- **Bulk listings, in chunks** (D11). Before a phase works on its objects,
  it lists in chunks of parent IDs what the phase will look up per object:
  - device phase: interfaces, front and rear ports, console and power ports,
    module bays, modules, device bays, and the IP addresses on the devices
    (`ip-addresses?device_id=…`), for every matched device of the phase;
  - virtualization phase: VM interfaces and the IP addresses on the VMs
    (`virtual_machine_id=…`);
  - device types: the templates per endpoint for every declared type
    (`device_type_id=…`), module types likewise (`module_type_id=…`).
  The chunk size and the way chunks are built are those of `powerbulk.go`;
  `powerbulk.go` and the chunked cable listing move onto the same helper.
- **Global kinds are read once.** A kind that is already listed whole
  (roles, device types, platforms, clusters, cluster groups, tenant groups,
  manufacturers, VRFs, VLAN groups, sites) answers a lookup by slug, name or
  ID from that listing; no `?slug=` request after a full listing.
- What is *not* in the store is unchanged: an adoption lookup of an untagged
  object outside a listed scope, `rename_from` checks, and every write.

## Expected effect (to be confirmed by the bench)
- Large dataset, converged full: the five rows above become chunked
  listings, 8 chunks of 50 devices each, a few pages more for interfaces
  (about 50 requests instead of 2,323). The roles, clusters and VMs after
  their listing go to 0. Expected **≤ 400 requests** (from 2,601). Required:
  **≤ 600 requests**; the order is not done above that.
- Small dataset, converged full: expected about 120 (from 206); required
  ≤ 206.
- Time follows less clearly, because a page of 1,000 interfaces costs more
  than a lookup. Required: no row slower than on 5e740dd beyond the ±2 s
  noise of step 06; the Report gives the bench of both datasets.
- Change-based (33 / 35) must not change: it touches a handful of objects
  and must not list in bulk for all of them.
- This decides step 16: if the large converged full run stays far above the
  change-based run (minutes against seconds), the change-based sync stays
  and 16 is dropped.

## Line budget
- Production code ends at **≤ 44,833 lines** (−300 from 45,133): one store
  replaces four, and the per-object reads it makes unnecessary are deleted
  in the same step. Before and after in the Report, per file.
- Test code may grow by tests for the store and the bulk helper.

## The failure question
The store is the place where "not found" turns into a create, and "found"
into an update of the wrong object. Therefore:
- **Absence counts only in a complete scope.** A lookup the store answers
  with "none" must be one NetBox would answer with "none": the scope was
  listed with every page (a listing that stopped early, failed or was cut by
  a limit is not stored), and the filter is fully decided by the scope (a
  filter on a field the scope does not cover goes to NetBox). A test
  provokes a two-page listing and a failed second page.
- **Writes keep the store true.** Every create, update, rename and delete
  goes through the client and updates or invalidates the entry it touched,
  including the scopes it leaves or enters (an interface moved to another
  device, an address given another VRF). An entry the run cannot keep exact
  is dropped, so the next lookup reads NetBox. The rules of today's
  `stale` set (a name written by the run is not answered from a snapshot)
  are kept or made stricter, never looser.
- **Two matches stay an error.** A lookup that finds more than one object
  in the store raises the same ambiguity error as the live lookup today
  (step "Ambiguous lookups now stop the run").
- **Concurrency.** The store is safe under `-race`; the concurrent cache
  load (`cacheLoadConcurrency`) stays at most 4 requests at once.

## Rules
- **Existing tests unchanged**, assertions and messages included, with one
  exception: a test that pins a request count may be lowered to the new
  count. List each such test with old and new count in the Report; a count
  that goes *up* is a defect.
- **Nothing gets slower.** Every row of `make bench` (initial, converged
  full, dry run, change-based, one change full) makes at most as many
  requests as on 5e740dd, on both datasets (the architect runs the large one;
  it takes about 1.5 h). A bulk listing that is never
  used (for example, the change-based run touches one device) must not be
  made: list in bulk for the objects the phase will work on, not for all.
- Do not edit `CHANGELOG.md`. Do not use the NetBox at 127.0.0.1:8000; the
  architect runs `make e2e`, `drift.sh` and `make bench` on the result.
- Commit in this order, each green on its own: (1) the store with
  `CacheManager` and the snapshots ported onto it, no request change;
  (2) global kinds answered from their listing; (3) bulk listings per phase.
  A regression found later then points at one commit.

## Done when
- [ ] Merge gate: `make check`, `make coverage`, `make build`
- [ ] Line budget met; before/after per file in the Report
- [ ] Store tests: complete vs. incomplete scope, paging, failed page,
      write invalidation (create, update, rename, move between parents,
      delete), ambiguity, concurrent reads and writes
- [ ] `CacheManager`, `componentIndex`, `Preload*` and `Keep*` are gone
- [ ] Report: which lookups now come from the store, which still go to
      NetBox and why; request-count tests changed (old → new)

## Open questions

## Report

## Review
