# 14 — One record of what the run declared; prune and the report read it (G-PRUNE)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D8 (G4), D9 · Matrix: [08](08-classification.md)

## Problem
`--prune` decides from three records in `pkg/client`: `seen` (written by
`Apply` and ~20 `MarkSeen` calls), `referenced` (`markReferenced`, from apply
payloads, mapped by field name: an IPAM `role` ID is read as a device role;
`type`, `group`, `power_panel`, `module_bay`, `parent` are not mapped) and
`incomplete` (~22 `MarkReconcileIncomplete` calls). Each new kind must
remember up to three calls; a missed one deletes a declared object or keeps
an orphan. The undeclared report exists only for some Movable kinds.

## Target
- **One record** in `pkg/client`: per `app/endpoint`, the set of declared IDs
  and a "not complete" flag. Written in exactly three places:
  1. every write path (`Apply`, `ApplyByID`, `CreateNew`, `ApplyWith`, and
     the raw create/update paths the reconciler uses for owned objects) marks
     the object it wrote or found unchanged;
  2. `matchObjects` marks the matched ID of every declaration, also of one
     skipped later (unresolved reference), so it is never taken for an orphan;
  3. a declaration skipped **before** it could be matched marks its endpoint
     not complete (today's `MarkReconcileIncomplete`, kept as the one call for
     that case).
- **References become explicit**: one table `(consumer endpoint, field) →
  target app/endpoint` replaces the field-name guess. A unit test walks every
  payload the reconciler tests send and fails on an ID-valued field missing
  from the table. A referenced ID is kept (as today), now for the right kind.
- `MarkSeen` calls that only repeat what (1) or (2) now record are removed;
  the ones left are justified in the Report, one line each.
- `Prune` and the undeclared report read only this record; the report covers
  every Movable kind (devices, VMs, VLANs, IP ranges, IP addresses, racks)
  in a full, unrestricted run. The `Also` sweep (unterminated cables) stays.

## Rules — deletion is irreversible
- **No existing prune, seen, referenced or incomplete test may change.** They
  are the contract; all must pass unchanged.
- New tests must show, per class (Movable, Global key, Component, Special):
  declared → kept; matched but skipped → kept; referenced through each table
  entry → kept; endpoint not complete → nothing deleted there; undeclared
  managed → deleted; untagged → never deleted. Plus: dry-run plans exactly
  the deletes the real run makes.
- Converged-run requests unchanged (the record is in memory).
- Do not edit `CHANGELOG.md`. No real NetBox.

## Done when
- [x] Merge gate: `make check`, `make coverage`, `make build`
- [x] Tests above; reference-table completeness test
- [x] Report: removed/kept `MarkSeen` calls, the table, deviations

## Open questions

Nothing below was decided silently; where the code had to pick, it picked
the side that keeps objects, and says so here.

1. **IP address report covers only the hosts the YAML declares.** The
   address matches read addresses per declared host (or from a preloaded
   routing table, filtered by host), never all managed addresses. The
   report names the managed addresses those matches were given and no phase
   declared (e.g. an old copy of a declared host in another VRF). A managed
   address whose host nothing declares is not named; `--prune` still lists
   and deletes it. Full coverage costs one listing of the managed addresses
   per run, which a run that changes nothing must not add (README rule).
   Decide: accept, or list them only when `--prune` is off? (Prune lists
   them anyway.)
2. **Raw `Update` does not write the record.** The order lists "the raw
   create/update paths the reconciler uses for owned objects". `Create`
   now records what it created. `Update` does not: it is also used on
   objects that are not declared (releasing a primary IP on the device or VM
   it moves away from, `ip_match.go`; the ASNs left on a site,
   `network.go`), and recording those would keep an orphan device from
   `--prune`, a capability `main` has. Every owned object `Update` writes
   was already recorded by its `Apply`/`claim`. Confirm.
3. **References are read from the Apply paths only, as before.** Payloads
   of `Create` and `Update` (cables' terminations, a site's ASN list) still
   mark no reference: marking them would keep, e.g., the ASNs left on a
   site that are no longer declared. The table covers those fields anyway
   (the completeness test walks every payload). Should they mark?
4. **No `MarkReconcileIncomplete` call was removed.** Some fire for a
   declaration skipped *after* the match (a device whose role does not
   resolve, a VM whose cluster does not): the match now records the
   object, but its children (interfaces, ports, services) are not covered,
   and removing the call would let prune delete them. All ~22 stay.
5. **Skipped VMs and devices now keep their parts (rule 3 applied).**
   Found while auditing the skip paths: a VM skipped for an unresolved
   cluster/site marked only `virtual-machines` not complete, so `--prune`
   deleted its declared interfaces, MAC addresses and services; a skipped
   device kept its ports, modules and cables but not its services. Now a
   skipped VM marks `virtualization/interfaces`, `dcim/mac-addresses` and
   `ipam/services` not complete (only those it declares), and a skipped
   device keeps its own services by ID (`protectSkippedServices`). The
   latter costs one list request per skipped device that exists and
   declares services, only on that skip path; the zero-request alternative
   (mark `ipam/services` not complete) would make a dry run whose parent
   device is only planned plan fewer service deletes than the real run.
   Confirm both, or name the preferred alternative.
6. **The reference table keeps more than the old field-name map.** Newly
   mapped: `primary_ip4/6`, `oob_ip`, generic `scope_id`,
   `assigned_object_id`, `parent_object_id`, cable terminations, `type`,
   `group`, `parent`, `power_panel`, `module_bay`, `installed_device`,
   `location`, `region`, `asns`, `nat_inside`, `bridge`, `module`, `tags`. An
   object a payload of this run points at through one of them is kept with
   the existing warning, where `main` deleted it (or NetBox refused the
   delete). And it keeps less where the old map was wrong: a prefix's,
   VLAN's or IP range's `role` no longer keeps the device role of that ID.
   Content types not in `contentTypeEndpoints` mark nothing (as before).
7. **"Referenced through each table entry" is tested at the client, not per
   class.** `TestEveryReferenceTableEntryKeepsItsTarget` walks every entry
   (top level, list items, every content type of the generic ones) and
   prunes its target; reconciler-level: VRF kept by a declared prefix (new),
   site kept by a declared VLAN (existing).
8. Racks report from the foundation phase (`FoundationReconciler.ReportUndeclared`,
   wired with `scope.reportsUndeclared()`, off in drift). Power feeds and
   panels have no report; the order names only the Movable kinds.

## Report

Worktree started at e8ee235; reset to `claude/gallant-sagan-363p8o`
(94b6b3d) before any change.

**What changed**

- `pkg/client/record.go` (new): `runRecord`, the one record (D9). Per kind
  (`app/endpoint`): `declared` IDs, `incomplete`, `referenced` IDs and the
  managed objects the matches `listed`. Replaces the three maps `seen`,
  `incomplete`, `referenced` and `seenMu` in `NetBoxClient`. Kept API:
  `MarkSeen`, `IsSeen`, `MarkReconcileIncomplete`, `ReconcileIncomplete`
  (moved from `state.go`), `markSeen`, `seenIDs` (now a copy),
  `reconcileIncomplete`, `isReferenced`. New: `RecordMatch` (what a match
  writes) and `UndeclaredManaged` (what the report reads). All in memory: no
  request.
- `pkg/client/references.go` (new): the reference table `(consumer kind,
  field) → target`, with value fields (VID, MTU, heights, ...), generic
  references resolved through their type field (`scope_type`,
  `assigned_object_type`, `parent_object_type`, a termination's
  `object_type`) and list items (cable terminations, 4.5 `rear_ports`).
  `markReferenced(app, endpoint, payload)` replaces the field-name map;
  `prepare` passes the kind. Exported for tests: `ReferenceField`,
  `ReferenceItemField`, `ReferenceEntries`.
- `pkg/client/client.go`: write path 1 — `Apply`, `ApplyByID`, `ApplyWith`,
  `CreateNew` record as before (through `apply`/`createRecorded`); `Create`
  now records the object it created.
- `pkg/reconciler/match.go`: write path 2 — `matchInput` has `record`
  (the client) and `kind`; `matchObjects` calls `RecordMatch` with the
  managed objects and every matched ID (also on the duplicates return), so
  a declaration skipped after the match is never an orphan.
  `matchKind.reportUndeclared` logs `UndeclaredManaged`. All seven matches
  (devices, VMs, VLANs, IP ranges, IP addresses, racks, power feeds) set
  both fields; `TestEveryMatchWritesTheRecord` parses the package and fails
  on a `matchInput` literal without them.
- Undeclared report reads the record for devices, VMs, VLANs, IP ranges
  (same place, same text as before), and now racks (`matchRacks`, flag on
  `FoundationReconciler`) and IP addresses (`ReportUndeclaredAddresses`,
  called in `main.go` after phase 4 when the run is full, unrestricted and
  ran network, devices and virtualization). See open questions 1 and 8.
- `Prune` is unchanged in logic: it reads `declared`, `incomplete` and
  `referenced` of the one record. The `Also` sweep is unchanged.
- Skip paths (open question 5): `markSkippedVMParts`
  (`virtualization.go`), `protectSkippedServices` (`devices.go`).
- `cmd/netbox-gitops`: `runFoundation` takes the report flag (drift passes
  false); the IP address report call.

**`MarkSeen` calls removed** (they repeated what `Create` now records):
`cables.go` `createCable`, `pducables.go` PDU cable create, `rackpower.go`
feed cable create.

**`MarkSeen` calls kept** (none repeats write path 1 or 2):

| Call | Why it stays |
|---|---|
| `cables.go` `claim` | an existing cable the cable reconciler found by its terminations (its own identity, not `matchObjects`) and kept unchanged; no client write path saw it |
| `devices.go` `protectTemplatePorts` | template ports NetBox created from the device type; never applied unless declared, but owned |
| `devices.go` `protectSkippedDevice` (devices) | finds the skipped device by name *and* `rename_from` at its site, which can be an object the match did not pair (the stale twin); kept as `main` kept it |
| `devices.go` `protectSkippedDevice` (components) | interfaces, ports, modules of a skipped device: never written this run |
| `devices.go` `protectSkippedDevice` (cables) | cables on the skipped device's ports: never claimed this run |
| `devices.go` `protectSkippedServices` (new) | services of a skipped device: never written this run (open question 5) |
| `pducables.go` 198 | an untagged power cable with no far end, left as it is |
| `pducables.go` 219 | a power cable already where the YAML puts it whose read failed, so `claim` cannot run |
| `pducables.go` 229 | a hand-made cable to another PDU's outlet, left as it is |
| `pducables.go` 238 | a cable to something that is no PDU outlet, left as it is |
| `pducables.go` 327 | the cable of a port that stays where it is (PDU has no free outlet) |
| `rackpower.go` 334 | an unmanaged cable on a power feed, left as it is |

**Reference table** (`pkg/client/references.go`; *value* = a number that
is no reference; every kind: `tags` → extras/tags, `custom_fields` value)

| Consumer | Field → target |
|---|---|
| dcim/cables | `a_terminations`, `b_terminations`: items `object_id` → by `object_type`; `length` value |
| dcim/*-port/bay templates | `device_type` → dcim/device-types, `module_type` → dcim/module-types; front-port-templates `rear_port`/`rear_ports[].rear_port` → dcim/rear-port-templates; power-outlet-templates `power_port` → dcim/power-port-templates; draws, positions value |
| dcim/console-ports, console-server-ports, power-ports, power-outlets, rear-ports, module-bays | `device` → dcim/devices, `module` → dcim/modules; power-outlets `power_port` → dcim/power-ports; draws, positions value |
| dcim/device-bays | `device`, `installed_device` → dcim/devices |
| dcim/device-types, module-types, platforms | `manufacturer` → dcim/manufacturers; `u_height`, `weight` value |
| dcim/devices | `site`, `rack`, `location`, `role` → dcim/device-roles, `device_type`, `platform`, `tenant`, `cluster` → virtualization/clusters, `primary_ip4/6`, `oob_ip` → ipam/ip-addresses; `position`, `vc_*` value |
| dcim/front-ports | `device`, `module`, `rear_port` and `rear_ports[].rear_port` → dcim/rear-ports; positions value |
| dcim/interfaces | `device`, `module`, `lag`/`parent`/`bridge` → dcim/interfaces, `untagged_vlan`/`tagged_vlans` → ipam/vlans, `vrf`, `primary_mac_address` → dcim/mac-addresses; `mtu`, `speed` value |
| dcim/locations | `site`, `parent` → dcim/locations, `tenant` |
| dcim/mac-addresses | `assigned_object_id` → by `assigned_object_type` |
| dcim/modules | `device`, `module_bay` → dcim/module-bays, `module_type` |
| dcim/power-feeds | `power_panel` → dcim/power-panels, `rack`, `tenant`; electrical values |
| dcim/power-panels | `site`, `location` |
| dcim/racks | `site`, `location`, `role` → dcim/rack-roles, `tenant`; `u_height`, `width`, `starting_unit` value |
| dcim/sites | `tenant`, `region` → dcim/regions, `group` → dcim/site-groups, `asns` → ipam/asns |
| ipam/aggregates | `rir`, `tenant` |
| ipam/asns | `rir`, `sites` → dcim/sites, `tenant`; `asn` value |
| ipam/ip-addresses | `assigned_object_id` → by `assigned_object_type`, `vrf`, `tenant`, `nat_inside` → ipam/ip-addresses |
| ipam/ip-ranges | `role` → **ipam/roles**, `vrf`, `tenant` |
| ipam/prefixes | `role` → **ipam/roles**, `scope_id` → by `scope_type`, `vrf`, `vlan`, `tenant` |
| ipam/roles | `weight` value |
| ipam/route-targets | `tenant` |
| ipam/services | `device`, `virtual_machine`, `parent_object_id` → by `parent_object_type`, `ipaddresses` → ipam/ip-addresses; `ports` value |
| ipam/vlan-groups | `scope_id` → by `scope_type`; `vid_ranges` value |
| ipam/vlans | `group` → **ipam/vlan-groups**, `role` → **ipam/roles**, `site`, `tenant`; `vid` value |
| ipam/vrfs | `import_targets`, `export_targets` → ipam/route-targets, `tenant` |
| tenancy/tenant-groups | `parent` → tenancy/tenant-groups |
| tenancy/tenants | `group` → **tenancy/tenant-groups** |
| virtualization/clusters | `type` → virtualization/cluster-types, `group` → virtualization/cluster-groups, `scope_id` → by `scope_type`, `site`, `tenant` |
| virtualization/interfaces | `virtual_machine`, `parent`/`bridge` → virtualization/interfaces, VLANs, `vrf`, `primary_mac_address`; `mtu` value |
| virtualization/virtual-machines | `cluster`, `site`, `role` → dcim/device-roles, `platform`, `tenant`, `device`, `primary_ip4/6`; `vcpus`, `memory`, `disk` value |
| (no fields) | dcim/device-roles, dcim/manufacturers, ipam/rirs, virtualization/cluster-groups, cluster-types |

Content types of generic references: dcim.{consoleport, consoleserverport,
device, frontport, interface, location, powerfeed, poweroutlet, powerport,
rack, rearport, region, site, sitegroup}, ipam.ipaddress,
virtualization.{cluster, clustergroup, virtualmachine, vminterface}.

**Tests** (no existing prune, seen, referenced or incomplete test changed;
the only edit to an existing test file is one line in `fakenetbox_test.go`
that hands each POST/PATCH body to the completeness check)

- `pkg/client/record_test.go`: every table entry keeps its target and only
  at its endpoint (281 subtests); a prefix role keeps the IPAM role, not
  the device role; Apply/CreateNew mark references per kind; `Create`
  records; `RecordMatch` declares matched IDs (also skipped ones) and
  `UndeclaredManaged` lists the rest in order; dry run plans exactly the
  real deletes (declared, matched-skipped, referenced, incomplete,
  untagged, Also).
- `pkg/reconciler/prune_record_test.go`: `TestMain` walks every payload
  the package's tests sent and fails on a number field missing from the
  table (checked by `TestUnmappedFieldsCatchesAnUnknownNumber`, and by
  hand: removing `vid` fails the package); `TestEveryMatchWritesTheRecord`;
  per class, real run and dry run compared: Movable (VMs; matched but
  skipped VM keeps the VM and its interfaces; record alone keeps a matched
  VM), Global key (VRFs; referenced by a prefix; unresolved route target →
  not complete), Component (device interfaces; missing LAG member → not
  complete), Special (prefixes; unresolved VRF → not complete); undeclared
  managed deleted and untagged kept in each. Reports: racks (only when
  asked), IP addresses (stale copy in another VRF named, declared not).

**Merge gate**: `make check` passed, `make coverage` 76.0% (min 65%),
`make build` passed.

**Requests**: the record is in memory; a converged run sends the same
requests (the existing request-count tests pass unchanged). The only new
request is on a skip path (open question 5).

**Deviations**: open questions 2, 3 (raw `Update` and raw payload
references not recorded) and 5 (skip-path fixes beyond the order's text,
per its rule 3).

**Round 1** (review finding R1, open question 3 decided: mark them)

- `pkg/client/client.go`: raw `Create` and `Update` now mark the references
  their payload carries through the same table (`markReferenced`), before
  the request, so a dry run marks the same. `Update` marks them also when
  the updated object is not declared; it still does not record the updated
  object itself (open question 2 stands, accepted). Cable terminations of a
  raw-created cable, the ASNs a raw update gives a site, etc. are now kept
  from `--prune`.
- `pkg/client/record_test.go`: `TestRawCreateAndUpdateKeepWhatTheyReference`
  — a raw-created cable keeps the interface and power port it terminates
  on, a raw update of an undeclared site keeps the ASN it gives the site
  while the site itself is still deleted, the unreferenced ones are
  deleted; the dry run plans exactly the real deletes.
- Merge gate rerun: `make check` passed, `make coverage` passed,
  `make build` passed.

## Review

Architect:

- Round 0 (188e1a6): target met. One record (`record.go`), an explicit
  reference table (`references.go`) with a completeness test, all seven
  matches write the record (enforced by a test). Two data-loss paths found
  and fixed on the keep side (a skipped VM's interfaces, MACs and services;
  a skipped device's services). Finding R1 (Q3, failure question): raw
  `Create`/`Update` payloads did not mark their references. Q1, Q2, Q4–Q8
  accepted; Q1 and Q8 are completed by step 14b (D13).
- Round 1 (a85bc2e): R1 fixed. Mutation check by the architect: with the two
  `markReferenced` lines removed, `TestRawCreateAndUpdateKeepWhatTheyReference`
  fails with exactly the wrong deletes; with them it passes. Gate rerun on the
  merged branch: `make check` ✓, `make coverage` 76.0 % ✓, `make build` ✓.
- Outstanding before "approved": `make e2e`, `tests/e2e/drift.sh`, `make bench`
  against a real NetBox (hold point).
- Approved after the hold point on fad7159: `make e2e` (run, rename,
  changed, repo-data, ipam, tags, power, pdu), `tests/e2e/drift.sh` and
  `make bench` (small dataset: converged full 206 requests / 27.1 s, `main`
  230 / 31.4 s; change-based 35 / 4.7 s, `main` 38 / 4.6 s) all passed.
