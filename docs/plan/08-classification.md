# 08 — Every kind, every change: classification and gaps

Decisions: D6, D8, D9, D12 in [`../ARCHITECTURE.md`](../ARCHITECTURE.md).
Source: the inventory of step 07 (70 write paths, `pkg/reconciler`, `pkg/client`,
`pkg/facts`), checked by the architect where a finding was severe.

Every kind is checked on two axes:

- **YAML**: someone edits the declaration (rename, move, attribute change,
  removal).
- **GUI**: someone edits the managed object in NetBox by hand (the reason the
  drift detector exists). Rule D12: the YAML wins; a full sync reverts the
  edit, and `drift` reports it first so it can be taken into the YAML.

Status: ✓ handled · ✗ gap (gets a work order) · ~ acceptable, documented.

## Top-level kinds

| Kind | Class | Key | YAML: key edit | YAML: placement / attribute | GUI: key edit | GUI: attribute / delete / untag | Status |
|---|---|---|---|---|---|---|---|
| devices | Movable | name | `rename_from` ✓ | site, rack, role, tenant… ✓ (01) | renamed in GUI → name misses → **created again** | reverted ✓ · recreated ✓ · adopted ✓ | ✗ **G-GUI-1** |
| VMs | Movable | name | `rename_from` ✓ | cluster, site ✓ (02) | renamed in GUI → **created again** | ✓ | ✗ **G-GUI-1** |
| VLANs | Movable | group/site + VID | `rename_from` (VID) ✓ | group gained ✓ (03), name/role/tenant ✓ | VID changed in GUI → **created again** | ✓ | ✗ **G-GUI-1** |
| IP ranges | Movable | VRF + addresses | overlap fallback ✓ (04) | role, status ✓ | addresses changed → overlap fallback ✓ | ✓ | ✓ |
| IP addresses (3 call sites) | Movable | **today** address incl. mask (+VRF) | mask change → **created again**; VRF change → **created again** | assignment ✓; primary moved → **NetBox refuses** | mask/VRF edited → **created again** | ✓ | ✗ **G-IP** |
| prefixes | Special | VRF + prefix | `rename_from` ✓ | site scope, VLAN, role ✓ | prefix edited → created again (a different network) | ✓ | ✗ **G-PFX**: an unresolved VRF is dropped silently and the lookup goes unscoped; "no VRF" searches every VRF (owner decision) |
| sites, tags, roles, platforms, tenants, tenant groups, cluster types, cluster groups, RIRs | Global key | slug | slug changed **without** `rename_from` → create fails mid-run (NetBox also keeps the name unique) | name, description, region, group… ✓ | slug or name edited → create fails mid-run | ✓ | ✗ **G-GK**: second unique key as fallback |
| device types | Global key | slug (NetBox: manufacturer + model) | slug changed → create fails on model uniqueness | ✓ | same | ✓ | ✗ **G-GK** |
| module types | Global key | manufacturer + model | `rename_from` ✓ | ✓ | model edited → created again | ✓ | ~ (rare; covered by G-GK pattern if cheap) |
| VLAN groups | Global key | **today** slug only; NetBox: scope + slug | same slug at two sites → ambiguity error (G1) | scope change → placement | ✓ | ✓ | ✗ **G-GK** (key = scope + slug) |
| VRFs, route targets, clusters, custom fields | Global key | name | `rename_from` (VRF, cluster, CF) ✓; RT none | ✓ | name edited → created again | ✓ | ~ (name is the only unique field; drift reports it) |
| aggregates, ASNs | Global key | prefix / ASN | none | RIR, sites ✓ | edited → created again | ✓ | ~ (the value is the object) |
| manufacturers | Global key | slug | – | – | – | never tagged, never pruned | ~ |
| racks | Special | **today** site + name | `rename_from` keeps the site | **site change → created again** | renamed → created again | ✓ | ✗ **G-RACK** |
| power panels | Special | site + name (NetBox) | – | follows its rack's site → **new panel, old one left** | renamed → created again | ✓ | ✗ **G-RACK** |
| power feeds | Special | panel + name, **name derived from the rack name** | rack `rename_from` → **new feed** | ✓ | renamed → created again | ✓ | ✗ **G-RACK** |

## Components and connections

| Kind | Key | YAML | GUI | Status |
|---|---|---|---|---|
| interfaces (device, VM) | parent + name | `rename_from` ✓; type, mode, VLANs ✓ | renamed → created again; template interfaces adopted ✓ | ~ (parent-scoped; drift reports) |
| front/rear ports | device + name | no `rename_from` → rename = new + prune | same | ~ |
| templates (all) | owner + name | untaggable, never pruned; removed template stays | – | ~ documented |
| device bays, module bays | parent + name | from templates | – | ~; dry-run of a missing device bay records nothing ✗ **G-PLAN** |
| modules | device + bay | bay renamed → new module | – | ~ |
| power ports / outlets | device + name | Create/Update raw, not via Apply; tagged in bulk; never pruned | – | ~ |
| MAC addresses (VM) | interface + MAC | MAC changed → new object, old pruned (a new MAC is a different object) | ✓ | ✓ |
| services | parent + name | no `rename_from` → rename = new + prune | – | ~ |
| **data cables** | unordered pair of terminations | ✓ | ✓ | ✗ **G-CABLE**: `cableConnectsTo` compares `object_id` without the object type, so an interface and a front port with the same ID are confused; `findExistingCable` filters on legacy `termination_a/_b` fields that NetBox ≥ 3.3 no longer returns |
| feed cables | feed | ✓ | ✓ | ~ |
| PDU cables | (port, outlet chosen by the run) | ✓ | ✓ | ~ |

## Outside the sync

| Writer | Finding | Status |
|---|---|---|
| `scan` (`pkg/facts`) | looks a device up by name **+ site** | ✗ **G-SCAN**: name only, among managed devices |

## Prune and bookkeeping (D9)

- Three records decide what prune deletes: `seen` (written by `Apply` and ~10
  `MarkSeen` calls), `referenced` (written only by `Apply`'s payloads; IPAM
  `role` IDs are read as device roles; `type`, `group`, `power_panel`,
  `module_bay`, `parent` are not mapped) and `incomplete` (~25 call sites).
  → **G-PRUNE**, D9 order.

## Performance (D11) — to be confirmed by step 06

Per-object reads in a converged run: IPAM roles (never cached, up to 2
lookups per object), cluster site (always live), tenant group (always live),
`setPrimaryIP` (2 GETs per call), services' addresses, cables (per-port GETs),
power feeds by rack. → **G-PERF**, ordered by the benchmark.

## Work orders, in this order

| Order | Gap | Why first |
|---|---|---|
| 09 | **G-CABLE** | wrong-object match on cables; cables are deleted when they block |
| 10 | **G-IP** (+ **G-PFX** unresolved VRF) | duplicates on mask/VRF change; primary move refused by NetBox |
| 11 | **G-GK** | a slug or name edit (YAML or GUI) stops the run mid-way |
| 12 | **G-RACK** | rack site move / rename duplicates racks, panels, feeds |
| 13 | **G-GUI-1** | GUI renames of devices, VMs, VLANs are created again |
| 14 | **G-PRUNE** (D9) | one record instead of three |
| 15 | **G-PERF** + caches (D10) | after the benchmark |
| 16 | change-based sync (D3) | after 15 is measured |
| 17 | **G-SCAN**, **G-PLAN**, peripheral review (D5) | small |

Every order adds the two acceptance tests of D2 for each kind it touches, plus
"edited in the GUI → reverted, not duplicated" (D12), and is checked with
`make e2e` and `tests/e2e/drift.sh` against a real NetBox.
