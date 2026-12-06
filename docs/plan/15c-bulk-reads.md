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
- [x] Merge gate: `make check`, `make coverage`, `make build`
- [ ] Line budget met: 44,871 against 44,833, missed by 38 (accepted in the Review; ceiling 44,915 set there for step 4); before/after per file in the Report
- [x] Store tests: complete vs. incomplete scope, paging, failed page,
      write invalidation (create, update, rename, move between parents,
      delete), ambiguity, concurrent reads and writes
- [x] `CacheManager`, `componentIndex`, `Preload*` and `Keep*` are gone
- [x] Report: which lookups now come from the store, which still go to
      NetBox and why; request-count tests changed (old → new)

## Open questions

1. **Line budget** — decided in review: 44,915 accepted, the cable index
   stays; step 4 must not raise it. After step 4: 44,871. Original note:
   missed by 82 lines. Production code ends at 44,915
   (from 45,133: −218), not at ≤ 44,833. The store (770 lines) replaces
   `cache.go` + `components.go` (832) almost one for one, because it has
   to do more than both together (scopes, write rules, side effects, the
   name index). The remaining per-phase snapshot that could go is the
   cable phase's `byTerm` index (`cables.go`, ~85 lines). Folding it in
   would need the store to decide `cables?device_id=` (through the
   terminations' nested `object.device`) and `?interface_id=`. I did not
   do that: the test fakes may not carry that field, and the order says
   a request count that goes up is a defect. I also did not strip
   comments that hold the store's rules. To decide: accept 44,915, or
   move the cable index into the store as a follow-up.
2. **IP addresses** — decided in review: listed by host, not by device.
   Done in step 4 (see Report).
3. **`Cache()` keeps its name** and returns `*client.Store`. The order
   removes `CacheManager`. The reconcilers and their tests call
   `c.Cache().Register/GetGlobalID/…` in about 100 places, and the tests
   may not change. Renaming it is mechanical, but it would touch tests.
4. **Client tests of removed APIs.** `components_test.go` and
   `address_snapshot_test.go` tested `PreloadComponents`,
   `PreloadAddresses`, `KeepAddresses` and so on, which no longer exist.
   They were deleted, and what they asserted is ported to `store_test.go`
   (complete/incomplete scope, stale names, writes, side effects).
   `requests_test.go` changed only `NewCacheManager(c)` → `c.Cache()`;
   its assertions are unchanged.
5. **Commit 1 already lowers request counts.** "Store with the snapshots
   ported, no request change" could not hold exactly. One store means a
   by-ID lookup of an object a listing returned is answered from that
   listing, and a listing outlives the phase that took it (the release
   funcs are gone). Three pins went down in commit 1 (see Report). None
   went up.
6. **Reference kinds answer hits only.** A listing made by `LoadGlobal` or
   `LoadSite` answers what it holds. A miss (by slug, name, ID) still goes
   to NetBox, because these kinds resolve references to objects that
   someone may add in NetBox while the run is going (existing tests seed
   NetBox after `LoadGlobal` and expect to find them). All other scopes
   answer absence too.
7. **`LoadGlobal`/`LoadSite` always list again** when called, as the cache
   did; they do not skip a stored scope.
8. **The reference table (`references.go`) is unchanged.** The store reads
   it (it decides which kinds a delete invalidates), but the table itself
   does not read from the store. It records what the run declared and has
   nothing to look up.
9. **`Get` is not answered from the store.** Only `Filter` is. A `GET
   /{id}/` stays a request. `powerbulk.go`'s `cable` reads through
   `Filter(id)` first, so a cable read with others is not read again.
10. **rename_from checks and prune always read NetBox** (`filterLive`), as
    the order says. What they return is kept for lookups by ID, until the
    run writes the object.
11. **VM IP addresses** — as item 2, done in step 4.
12. **Dry runs keep the store as listed.** The write hook runs only for
    requests actually sent: a planned write changes nothing in NetBox, so
    nothing is invalidated.
13. **Permission refusals:** none that blocked the work. The worktree
    guard refused some compound shell commands that mention git; they were
    split up, nothing was worked around.

## Report

### Commits
- `13c8ba8` 15c (1/3): one read store replaces CacheManager and the
  component snapshots
- `09ccfd0` 15c (2/3): global kinds answer lookups from their listing
- `e42fcb1` 15c (3/3): bulk listings per phase, in chunks of 50
- `0338fa8` report and open questions
- `c47dfa4` 15c (4/4): IP addresses listed in host chunks (after review)
- this report update

### Lines (production code, `git ls-tree -r --name-only HEAD pkg cmd |
grep '\.go$' | grep -v _test.go | xargs cat | wc -l`)
**45,133 → 44,871 (−262)** after step 4 (44,915 after step 3; the review
accepted 44,915 as the ceiling, Open question 1). The table is base → HEAD.

| file | before | after | Δ |
|---|---:|---:|---:|
| pkg/client/cache.go | 380 | 0 | −380 |
| pkg/client/components.go | 452 | 0 | −452 |
| pkg/client/store.go | 0 | 770 | +770 |
| pkg/client/client.go | 1,350 | 1,359 | +9 |
| pkg/client/prune.go | 248 | 248 | 0 |
| pkg/client/rename.go | 176 | 176 | 0 |
| pkg/reconciler/powerbulk.go | 165 | 47 | −118 |
| pkg/reconciler/ensure.go | 514 | 478 | −36 |
| pkg/reconciler/power.go | 385 | 376 | −9 |
| pkg/reconciler/foundation.go | 467 | 458 | −9 |
| pkg/reconciler/ip_match.go | 449 | 433 | −16 |
| pkg/reconciler/racks.go | 320 | 315 | −5 |
| pkg/reconciler/virtualization.go | 808 | 803 | −5 |
| pkg/reconciler/cables.go | 631 | 630 | −1 |
| pkg/reconciler/devices.go | 2,061 | 2,045 | −16 |
| pkg/reconciler/network.go | 1,161 | 1,137 | −24 |
| pkg/reconciler/match.go | 597 | 597 | 0 |
| pkg/reconciler/rackpower.go | 551 | 551 | 0 |
| pkg/reconciler/pducables.go | 416 | 417 | +1 |
| pkg/reconciler/components.go | 24 | 32 | +8 |
| pkg/reconciler/device_types.go | 656 | 677 | +21 |

Tests: `store_test.go` +598 (new), `components_test.go` −558 and
`address_snapshot_test.go` −59 (removed APIs, Open question 4).

### What comes from the store
`Filter` (and `Apply`, which uses it) answers from the store when a complete
scope decides every filter of the lookup. The store decides these filters
exactly: `id`; `name`/`slug`/`model`; `address` (host, with or without mask,
in netip's spelling); `tag`/`tag__n`; and `<x>_id` for `device`,
`virtual_machine`, `module_bay`, `module`, `vrf`, `device_type`,
`module_type`, `rack`, plus `site_id` on devices, racks, VLANs, power panels
and VMs.
- **Device phase:** the interfaces, front/rear ports, module bays, modules
  and device bays of every matched device, and the device bay templates of
  their types, are listed in chunks of 50 devices (`loadDeviceComponents`).
  This covers `interfaces?device_id`, `module-bays?device_id&name`,
  `modules?device_id&module_bay_id`, `front-ports?device_id&name`,
  `device-bay-templates`.
  - A device created in the run is listed on its own once it exists.
  - Power ports and outlets come from the same helper, per reconciled
    device; console ports are tagged by `tagTemplateComponents` as before.
  - All devices (from 10 on) are listed as before, now into the store.
    The match takes the managed devices from that listing, and a device
    looked up by name or ID is answered there.
- **Virtualization:** the interfaces of every matched VM
  (`virtualization/interfaces?virtual_machine_id`, chunked). A VM read by
  ID after the match listing is answered from it.
- **Device and module types:** every template endpoint a declared type
  uses, chunked by `device_type_id` / `module_type_id`, for the types
  NetBox already holds. A type created in the run is listed on its own.
- **IP addresses (step 4), every phase (network, devices, VMs):** the
  address match looks each declared host up in every VRF
  (`ip-addresses?address=<host>`). From `addressPreloadMinimum` (10)
  distinct hosts in a phase on, the hosts are listed together, 50 per
  request (`address=a&address=b…`, host without mask, as the single lookup
  sends it). Each listing that returned every page is a complete scope for
  exactly that lookup, with every address of the host in every VRF, so the
  VRF decision sees the same objects as with the per-host lookup. Below 10
  hosts (the change-based run) they are looked up one by one as before.
  This replaces the per-VRF routing-table preload in network.go and
  devices.go, and the table-hit logic in ip_match.go.
  - A failed or cut chunk stores nothing, so its hosts are looked up one by
    one.
  - A write that gives an address another host marks both host scopes
    (old: member written to; new: grown, its host stale). A write that
    gives it another VRF marks the address written to. Either way the next
    lookup of those hosts goes to NetBox.
- **Global kinds:** device types, module types, roles, manufacturers,
  sites, VRFs, platforms, tenant groups, tenants, cluster types, cluster
  groups, clusters and tags are listed whole by `LoadGlobal`. Racks, VLANs
  and VLAN groups are listed per site by `LoadSite`. Their slug/name/ID
  lookups are answered from those listings; a miss goes to NetBox (Open
  question 6).
- **Everything else** a listing returned is answered by ID (VLANs, IP
  ranges, VMs and so on), until the run writes it. So is everything a live
  lookup returned.
- **Chunking:** powerbulk, the PDU cable read (`cables?id`), the power feed
  listing (`power-feeds?rack_id`), the cable phase (`cables?device_id`) and
  the template tagging all use `client.Chunks` (50) or `client.Load`.

### What still goes to NetBox, and why
- **IP addresses by host** in a phase with fewer than 10 hosts, or in a
  chunk whose listing failed.
- **Lookups the store cannot decide:** a filter on a field it does not
  compare (`vid`, `group_id`, `interface_id`, `q`, …), a value it does not
  reproduce, or a parent no listing covered (no match pairing, or a failed
  listing). Absence counts only in a complete scope.
- **What the run wrote:**
  - An object written since its listing.
  - A scope an object may have entered: it then answers only lookups by
    a name the run did not write.
  - A kind dropped by a write with an unknown effect: a bulk write, a
    write to an unlisted object without a name, a delete (with every kind
    that refers to it), a module install (that device's components), or
    cabling (both ends).
- **rename_from checks and prune** (`filterLive`, by the order).
- **Adoption lookups** of untagged objects outside a listed scope.
- **`Get`** by ID (Open question 9).
- **The cable phase's own index** (`byTerm`, Open question 1). It is
  filled by the chunked `cables?device_id` listing, as before.

### Request-count tests changed (all lowered, all in commit 1)
| test | old | new |
|---|---:|---:|
| `TestVLANConvergedRunMakesNoExtraRequest` (gui_rename_test.go): VLAN list requests | 3 | 1 |
| `TestIPRangeMatchListsTheRangesOnce` (ip_range_match_test.go): range reads by ID | n (one per range) | 0 |
| `TestReconcileIPAddressesListsEachTableOnce` (ipam_reconcile_test.go): dry-run address listings after a real run on the same client | 2 | 0 (the real run stays 2) |

| `TestReconcileIPAddressesListsEachTableOnce`, real run (step 4): address listings for 80 addresses (40 hosts in two VRFs) | 2 | 1 (one host chunk) |

No pin went up. Commits 2 and 3 changed no test. They add
`TestStoreAnswersGlobalKindsFromTheirListing` and
`TestStoreLoadListsInChunks`.
- Step 4 adds `TestStoreAnswersAddressesByHost` (one host in two VRFs,
  absent host), `TestStoreFailedHostChunkFallsBack` (failed second page,
  failed chunk) and `TestStoreAddressWritesKeepHostScopesTrue` (host moved,
  VRF changed). `TestReconcileFewIPAddressesAreLookedUpOneByOne` is
  unchanged and passes.
- **Test fake changes (infrastructure, no assertion):**
  - `pkg/reconciler/fakenetbox_test.go` `matchesFilters`: a repeated
    `address` filter without a mask matches any of its hosts, as NetBox
    does (before, only the first value was compared).
  - `pkg/client/store_test.go` `storeServer`: `address` matches the whole
    address or its host.

### Gate (on e42fcb1, and again on c47dfa4: all green, coverage 76.6 %)
- `make check`: passed. Lint, vet, SPDX, every package `ok` (pkg/client
  86.6 %, pkg/reconciler 85.2 %), e2e-ingest and model validation passed.
- `make coverage`: passed. `total: (statements) 76.6%`, minimum 65 %.
- `make build`: passed. `go build … -o netbox-gitops ./cmd/netbox-gitops/`.
- `go test -race ./pkg/client ./pkg/reconciler`: passed.
- Not run (order): `make e2e`, `drift.sh`, `make bench`. The bench numbers
  of both datasets are for the architect's run.

## Review

Sent back on 0338fa8 for open question 2: the per-host address lookups (907
of the remaining requests on the large dataset) were left, so the order could
not reach ≤ 600 requests. Decided: list addresses in chunks of hosts (the
multi-valued `address` filter matches a host in every VRF, the same question
the single lookup asks); one by one below `addressPreloadMinimum`. Line
budget: 44,915 accepted for steps 1–3, step 4 not to add; the cable index
stays. Done in c47dfa4.

**Approved on 1b59d98 (merge of a308d3e).** Merge gate green (coverage
76.6 %), 44,871 lines (−262; the original budget of 44,833 missed by 38,
accepted: the rest would have meant moving the cable index at a request
risk). Deleted client tests checked: each case of `components_test.go` and
`address_snapshot_test.go` (exact names, miss to NetBox, failed listing,
planned parent, rename, delete, failed write, by-ID until written) has a
counterpart in `store_test.go`; no other assertion changed.
Against a real NetBox: all eight `make e2e` suites, `tests/e2e/drift.sh`,
`make bench` on both datasets.

| run | small, 5e740dd | small, 15c | large, 5e740dd | large, 15c |
|---|---:|---:|---:|---:|
| initial | 673 / 87.9 s | 550 / 86.2 s | 12,693 / 2,390.6 s | 10,824 / 2,443.9 s |
| converged full | 206 / 23.2 s | **81 / 8.6 s** | 2,601 / 395.6 s | **135 / 34.4 s** |
| converged dry run | 204 | 79 | 2,599 | 133 |
| change-based | 35 / 3.2 s | 33 / 3.0 s | 33 / 3.7 s | 31 / 3.7 s |
| one change, full | 207 | 82 | 2,602 | 136 |

Every row makes fewer requests. The large initial run took 2.2 % longer
with 1,869 fewer requests. The order allowed ±2 s; I accepted it against
the ~5 % noise step 06 measured on the large dataset, which is a deviation
from the order's own rule, recorded here. The required
≤ 600 requests on the large converged run is met with 135; the remaining
requests are chunked listings (19 for addresses, 8 per component kind) and
per-site listings.
