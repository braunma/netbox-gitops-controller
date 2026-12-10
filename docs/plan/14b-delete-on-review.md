# 14b — Delete only what a reviewed commit removed; propose the rest (D13)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D6, D9, D13 · Builds on: 14 (run record)

## Problem
`--prune` deletes every `gitops`-tagged object the run did not declare
(`UndeclaredManaged`, `pkg/client/prune.go`). An object can be undeclared for
two reasons:
- a merge request removed it, so a person saw the delete;
- it was never declared or is no longer found. Examples are an object made
  in the GUI, an object renamed where step 13 has no secondary identity, or a
  matching bug.

In the second case the deletion is a guess, and it takes the object's
interfaces, addresses and cables with it. Deletion cannot be undone.

## Target

### Part 1: Two groups, decided by git
- **The base is the last pruning run's commit.** The sync state (the state
  tag, `pkg/client/state.go`) gets a field `pruned=<commit>`. A real (not
  dry-run) run with `--prune` that finished its prune writes it.
  - Do not use `commit=` as the base. A change-based run advances that field
    without pruning, so the removals it passed over would be lost.
  - With no `pruned=` field (the first run after the upgrade), fall back to
    `commit=`.
  - Keep the description within NetBox's 200 characters; shorten the fixed
    text if needed and say so in the Report.
- **Group 1, removed by a commit.** `pkg/changeset.Compare(base, head)`
  already lists what the base declared and the head no longer does, by key
  (`Removed`). Do not write a second YAML-side key.
  - Make `Removed` structured: kind and key, not only display text.
  - A removed device or VM contributes all its parts as well (interfaces,
    ports, modules, addresses, MAC addresses, services, cables), because
    NetBox does not cascade every one of them. An address, for example, only
    loses its assignment.
- **NetBox side.** Each prune target kind gets one function from a NetBox
  object to the same key, kept next to the kind in `changeset`, as one
  table.
  - A prune candidate is deleted when its key is in the base's removed set.
  - A kind without such a function never has group 1 objects. It is
    reported, never deleted.
- **Group 2 is everything else.** The prune never deletes it. It is reported
  (the undeclared report from step 14 extended to every prune target), and
  the plan says so: `not deleted: <kind> <key> (not removed by a commit;
  see drift)`.
- **No base.** No git checkout, the base missing from the clone (shallow), or
  YAML that does not load at the base: nothing falls into group 1. Write one
  warning that names the reason and the way out (`GIT_DEPTH: 0`).
- **Unchanged.** The `Also` sweep (cables with no terminations), `KeepSlugs`,
  the order of targets, the reference check (a referenced object is kept),
  and incomplete endpoints (nothing deleted there).
- **`--dry-run --prune` plans exactly the deletes and the "not deleted"
  lines** that the real run makes.

### Part 2: The proposal and the deletion list
- **`drift --write`** adds group-2 objects to the YAML, rendered the way
  `export` renders them (reuse its code; no second renderer).
  - Each written entry gets a comment: `# undeclared in NetBox; keep it, or
    move it to deletions.yaml to delete it`.
  - If exactly one declaration of the same kind in the same scope is new
    since the base, add: `# possibly the same as <name>; if so, delete this
    entry and add rename_from to that one`.
  - A kind `export` cannot render is reported only, as today.
- **`deletions.yaml`** goes in the data directory's root and is a list of
  `{kind, key, id}`.
  - The next `--prune` deletes an entry only when the object with that ID is
    still managed, still undeclared, and has that key. Otherwise it writes an
    info line ("already gone", "declared again", "key differs") and deletes
    nothing.
  - The loader and `yamlcheck` accept the file. `yamlcheck` warns about an
    entry whose key the YAML declares. A JSON schema goes in `schema/`, like
    the other files.
- **CHANGELOG** is written by the architect. Document the new behaviour for
  users in `docs/` (where `--prune` and `drift` are described), including
  that `--prune` without git history deletes nothing.

## Line budget
- Production code (as measured in ARCHITECTURE.md) grows by **at most +450
  lines** for both parts together, starting from 44,538. (Raised to +600 in
  the review of Part 1, for the keys of power feeds, panels, module types and
  cables.)
- The YAML-side keys and the export renderer are reused, not copied.
- Give before and after per file in the Report.

## The failure question
This order exists because of it. A wrong answer must fall toward *not
deleting*:
- **Lossy keys.** A NetBox-side key that loses part of the D6 key (VRF,
  site, parent device) could make a different object look "removed". Each
  key function needs a round-trip test, driven by a table so that a new
  prune target kind without an entry fails it:
  - declaration → what the reconciler sends to the fake NetBox → key of the
    stored object, which must equal the changeset key of the declaration;
  - two objects that differ only in that part, which must get different
    keys.
- **Failure to decide.** Any failure while deciding (base unreadable, key
  function error) means not deleted plus a warning, never "delete".
- **Deletion list.** An entry deletes nothing unless ID, key and "managed
  and undeclared" all agree.

## Rules — deletion is irreversible
- **Existing tests.** Prune, seen, referenced and incomplete tests stay as
  they are unless D13 changes their expected result: an undeclared object
  with no removing commit is no longer deleted. List every such test in the
  Report, with the old and new expectation, one line each. No other
  assertion may change.
- **New tests, per class** (Movable, Global key, Component, Special):
  - removed by a commit → deleted;
  - never declared → not deleted, reported;
  - removed device → its addresses, interfaces and cables deleted too;
  - base missing → nothing deleted;
  - deletion list: deleted when it matches, not deleted for each of the
    three mismatches;
  - dry run equals the real run;
  - a change-based run between two pruning runs → the removal is still
    deleted by the next pruning run.
- **Requests.** A converged run makes no more requests: the base is read
  from git, not from NetBox.
- Do not edit `CHANGELOG.md`. Do not use the NetBox at 127.0.0.1:8000; the
  architect runs `make e2e`, `drift.sh` and `make bench`.
- e2e scripts (`tests/e2e/*.sh`) that expect a delete D13 no longer makes
  are updated to the new expectation (remove through a commit, or through
  `deletions.yaml`), and listed in the Report; the architect runs them.
- Commit Part 1 and Part 2 separately.

## Done when
- [x] Merge gate: `make check`, `make coverage`, `make build`
- [x] Line budget met; before/after per file
- [x] Tests above, and the key round-trip table covering every prune target
- [x] Report: table of prune targets (key function yes/no), changed
      expectations of existing tests, state description length

## Open questions
1. **Kinds without a key.** Resolved in the review (A): power feeds, power
   panels, module types and cables have keys now. Power cables (feed or
   outlet to power port) still have none; see the Review.
2. **deletions.yaml needs a base.** An entry counts only when the run has a
   base (git, a commit on record, committed data incl. `deletions.yaml`
   itself, YAML that loads at the base). Without one the file is not read at
   all, so an unreviewed list never deletes. This is stricter than the order
   (which tied the list only to ID, key and managed+undeclared); confirm.
3. **"key differs" is a warning line** (`not deleted: ... deletions.yaml lists
   it as X: key differs`), like every kept object, not an info line.
   "already gone" and "declared again" are info lines after the prune.
   "already gone" also covers an entry whose kind the run did not prune
   (`--only`), one that NetBox has but no longer managed, and one kept by
   the reference check or an incomplete endpoint.
4. **The "possibly the same as" hint was not built** (budget). Each proposed
   entry gets the note as a head comment; renames still need a person.
5. **The note text** in the state tag is dropped when it would exceed 200
   characters (only with SHA-256 commits); the fixed text is unchanged.
6. **e2e wipes go through the API** (`export_fixture.py wipe-managed`):
   `--prune` with an empty data directory can no longer wipe a NetBox.
7. **A dry run on a branch** whose history does not contain `pruned=` uses
   the merge base. A real run in that state deletes nothing undeclared, warns
   and keeps the base (changed in the review, C).
8. **The VLAN key includes its group** (site/group/vid); `Removed` text is
   unchanged, the prune key is a separate field of the change.
9. **`drift --write` decides what to propose from the plan records**
   (`ActionKeep`): `plannedOnly` hides from the export what the plan
   deletes and what is neither planned nor managed (a hand-made tag), so
   only kept objects are added; it runs only when the plan kept something.
   A managed object of a kind no prune touches (a managed tag no longer
   declared) is proposed as well. The write is checked like the findings
   (changed in the review, B).

## Report

### Commits
- Part 1: `47cc23c` (two groups, decided by git).
- Part 2: `613cfb6` (proposal and deletion list).
- Review: the commit after it (A, B, C below).

### Line budget
Measured with the ARCHITECTURE.md command: 44,538 before, 44,907 after
Part 1, 44,987 after Part 2, 45,133 after the review: **+595** (budget +600
after the review).

| file | before | Part 1 | Part 2 | review | change |
|---|---|---|---|---|---|
| `cmd/netbox-gitops/drift.go` | 397 | 414 | 452 | 498 | +101 |
| `cmd/netbox-gitops/main.go` | 983 | 980 | 978 | 978 | -5 |
| `cmd/netbox-gitops/prune.go` | 0 | 57 | 55 | 58 | +58 |
| `cmd/netbox-gitops/scope.go` | 564 | 576 | 572 | 572 | +8 |
| `pkg/changeset/changeset.go` | 842 | 866 | 860 | 867 | +25 |
| `pkg/changeset/prune.go` | 0 | 202 | 230 | 320 | +320 |
| `pkg/client/client.go` | 1348 | 1352 | 1350 | 1350 | +2 |
| `pkg/client/prune.go` | 224 | 257 | 248 | 248 | +24 |
| `pkg/client/recorder.go` | 149 | 152 | 152 | 152 | +3 |
| `pkg/client/state.go` | 146 | 166 | 162 | 162 | +16 |
| `pkg/drift/compare.go` | 643 | 643 | 643 | 643 | +0 |
| `pkg/export/export.go` | 280 | 280 | 282 | 282 | +2 |
| `pkg/export/layout.go` | 612 | 612 | 617 | 617 | +5 |
| `pkg/lint/lint.go` | 1760 | 1760 | 1773 | 1773 | +13 |
| `pkg/loader/dataset.go` | 271 | 271 | 280 | 280 | +9 |
| `pkg/models/foundation.go` | 249 | 249 | 262 | 262 | +13 |
| `pkg/schema/schema.go` | 456 | 456 | 457 | 457 | +1 |
| total of these files | 8924 | 9293 | 9373 | 9519 | +595 |
For the first budget, comments in the touched files were shortened, the
summary warning of kept objects at the end of a prune was dropped (each kept
object has its own line), and the "possibly the same as" hint was left out.
The review's code did not shorten anything else.

### Prune targets
| prune target | key function | key |
|---|---|---|
| dcim/sites, device-roles, platforms, device-types | yes | slug |
| tenancy/tenants, tenant-groups; ipam/rirs | yes | slug |
| virtualization/cluster-types, cluster-groups | yes | slug |
| virtualization/clusters; ipam/vrfs, route-targets | yes | name |
| dcim/devices; virtualization/virtual-machines | yes | name |
| ipam/aggregates | yes | prefix |
| ipam/asns | yes | asn |
| dcim/racks | yes | site/name |
| ipam/prefixes, ip-addresses | yes | vrf/prefix, vrf/address |
| ipam/ip-ranges | yes | vrf/start-end |
| ipam/vlans | yes | site/group/vid |
| ipam/vlan-groups | yes | scope/slug |
| dcim/interfaces, front-ports, rear-ports | yes | device/name |
| dcim/modules | yes | device/bay |
| virtualization/interfaces | yes | vm/name |
| dcim/mac-addresses | yes | vm/interface/mac (other owners: key unreadable, kept) |
| ipam/services | yes | parent type/parent/name |
| dcim/power-panels | yes (review) | site/name |
| dcim/power-feeds | yes (review) | rack/name |
| dcim/module-types | yes (review) | manufacturer slug/model |
| dcim/cables | yes (review) | unordered pair of typed ends `<type> <device>[<port>]`; data ports only, a power cable or one with several ends on a side has none (kept, reported) |

`TestEveryPruneTargetHasAKeyOrIsListed` fails for a new target without a key
function (the list of unkeyed targets is empty now); `TestPruneKeysRoundTrip` (declaration, reconciler, fake
NetBox, key) and `TestNetBoxKeysTellObjectsApart` (two objects differing in
one part) cover every keyed target.

### Changed expectations of existing tests
Go unit tests: no assertion changed. The prune fixtures
(`newPruneTestServer`, `TestRawCreateAndUpdateKeepWhatTheyReference`,
`newFakeNetBox`, `pruneRun.deletes`) set a decision that counts every
undeclared object as removed by a commit (`removedByCommit`), which is what
they expected before.

e2e (the architect runs them):
- `power.sh` step 5 and `pdu.sh` step 7: back to the expectations before
  14b (feeds, panel and their cables deleted). Both scripts now keep the data
  directory in git and commit before every sync (`commit_data`), so the
  removal is a commit's.
- `tags.sh` step 5: module 0 -> 1 kept (removed outside git), "its power port
  went with it" -> "the run says why" (`not deleted: modules ...`).
- `bench.sh`, `changed.sh`, `ipam.sh`, `pdu.sh`, `power.sh`, `rename.sh`,
  `repo-data.sh`, `run.sh`, `scan.sh`, `tags.sh`, `drift.py`: the wipe goes
  through `export_fixture.py wipe-managed` instead of `--prune` on an empty
  data directory.
- `drift.py`: `drift --write` now also writes kept objects; its scenarios
  have none (everything managed is declared), so no expectation changed.

### State description length
`commit=<sha> settings=<12> pruned=<sha> at=<RFC3339>` plus the note:
181 characters with SHA-1 commits; with SHA-256 189 without the note (the
note is left out where it does not fit 200). `TestSyncStateWithPruneBaseFits`.

### Tests
- Per class (`pkg/reconciler/d13_test.go`): `TestD13Movable` (VMs),
  `TestD13GlobalKey` (VRFs), `TestD13Special` (prefixes),
  `TestD13Component` (interfaces; a removed device takes addresses,
  interfaces, cables). Each runs removed-by-commit, never declared, no base,
  and a change-based run between; every run real and dry, with equal results.
- Deletion list: `TestD13DeletionsYAML` (match deleted, key differs kept;
  with and without base history, real and dry), `TestGateDeletesWhatDeletionsYAMLLists`
  (deleted, key differs, shared key, already gone, declared again),
  `TestPruneBase/deletions.yaml_counts_only_committed`,
  `TestLoadDatasetReadsDeletions`, `TestDeletionDeclared` (lint),
  `TestExportNotesEachEntry`, `TestPlannedOnlyShowsWhatIsKept`.
- Base: `TestPruneBase` (removed since record, change-based run between,
  interrupted run, no record, shallow clone, uncommitted data, YAML that does
  not load, no git, a side branch), `TestRecordWritesThePruneBase`.
- Review: `TestD13Cable`, `TestD13Power` (per class, as above),
  `TestGoneElsewhere`, `TestCableKeyIsUnordered`, the four new kinds in
  `keyPairs` and in `TestPruneKeysRoundTrip`,
  `TestProposeKeptIsCheckedLikeTheFindings`.
- Requests: the base is read from git; a converged run makes no more requests.

## Review

Sent back on 613cfb6 (A, B, C); everything else accepted.

**A. Keys for power feeds, power panels, module types and cables.**
- `changeset.NetBoxKeys` has `dcim/power-panels` (site slug/name),
  `dcim/power-feeds` (rack name/feed name), `dcim/module-types`
  (manufacturer slug/model) and `dcim/cables` (`cableKey`).
- YAML side: a module type's prune key is `Slugify(manufacturer)/model`, the
  slug the sync gives the manufacturer. `goneElsewhere` adds what base
  declares and head does not: the panel of a rack's `power:` block (gone once
  no rack at that site names it) and its feeds (`FeedName`), both also in
  `Removed`, and every cable declared with `link:` (from `links()`, after the
  loader expanded `via` paths).
- A cable's end is typed as the sync picks it: the source by the list the
  link is on, the peer by `findPort`'s role rule (rear port between two patch
  panels, front port toward a patch panel, else interface). Where the peer's
  role is not declared, head claims every type, so doubt keeps the cable. Head
  also claims a cable under the names its ends had before a `rename_from`.
- The gate's special rule for cables (decided by a removed port at an end) is
  gone: a removed port or device removes its links, so its cables are in Gone.
- Not keyed: power cables (feed or PDU outlet to power port). A removed feed
  leaves its cable without an end, which the end-of-run sweep deletes; the
  sync takes a device that declares no feeds or PDUs off its outlets itself
  (`planPDUCables`). If `pdu.sh` step 7 still finds outlet cables, it is
  that path, not the prune, which has to take them.
- In `TestPruneKeysRoundTrip` the link to the patch panel is declared on the
  panel's front port: the fake does not nest a device's role, so the sync
  finds a panel's port only from the panel's side. `TestGoneElsewhere`
  covers the role rule for the other directions.
- Tests of this order that changed with it: `TestGateDecides` (a cable is
  decided by its key, a power cable is kept as unreadable),
  `TestGoneListsRemovedKeys` (the removed link's cable is in Gone),
  `TestUnreadableKeysAreErrors` (a power cable instead of a power feed), and
  the `unkeyed` list of `TestEveryPruneTargetHasAKeyOrIsListed` (empty).
  No test from before 14b changed.

**B. `drift --write` checks what it adds.** `proposeKept` notes the files
the export will touch (`planExport`), writes, loads the repository again and
plans a full sync; `drift.Prove` with no findings must report nothing, i.e.
the plan has nothing the first plan did not. Otherwise every touched file is
put back and a file the write created is removed, with a warning naming the
first violation. (A directory the write created stays, empty.)

**C. The base only moves forward.** A real run whose HEAD does not descend
from the stored base gets no base (nothing undeclared deleted, a warning that
names a side branch or rewritten history) and does not advance: `pruned=`
stays. A dry run on such a branch still plans from the merge base.


**Approved on 296e690.** Merge gate green (coverage 76.4 %), 45,133 lines
(+595, within the raised budget of +600); no test from before 14b removed.
Against a real NetBox: all eight `make e2e` suites, `tests/e2e/drift.sh` and
`make bench` passed. `pdu.sh` step 7 finds no outlet cables, so
`planPDUCables` takes them as described above. Bench against c66bb13:
converged full 206 requests / 23.2 s (23.7), dry run 204, change-based
35 / 3.2 s (3.4), one change full 207. The initial run creates one object
more (673 requests instead of 671) because `bench.sh` now cleans up through
the API (`wipe-managed`) instead of `--prune`, which removes one more object
beforehand; the tool's own requests are unchanged.
The decision paths were read for the failure question: no repository, no
stored commit, uncommitted data or `deletions.yaml`, a base that is not in the
clone, a side branch, and a base that does not load each end in "nothing
undeclared deleted, a warning", and the base advances only where that is
harmless.
Left open, not blocking: a directory `drift --write` created stays empty
after a rejected proposal.
