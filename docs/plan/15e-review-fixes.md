# 15e — Fixes from the full review of 880b246

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D6, D9, D13, failure question · Line budget: ≤ +250

## Problem
Five read-only reviews of 880b246 (store, deletion, matching, parity with
`main`, documentation) found paths where data is lost or a signal `main` gave
is gone. Most are older than the branch (`main` has them too), but the
branch's promise is "everything `main` can do, more reliably": a path that
loses data without an error or a proposal is a defect whoever wrote it.
Findings are numbered as below; each gets its own commit and a test that
fails before the fix.

## Target

### A. Data loss (each: error before any write, or keep and report)

**A1. An address on an interface without a VRF takes another device's
address** (`pkg/reconciler/ip_match.go:219-234`). The key rewrite to "the one
tagged address with its host, in whatever VRF" must apply only when that
address is on the declaration's own parent (`sameParent`) or assigned to
nothing. An address of the host on another parent is not this declaration's:
the declaration keeps its global-table key and is matched (or created) as
such. Scenario to test: sw-01 declares `10.0.0.1/24` in VRF Lab, sw-02
declares `10.0.0.1/24` without VRF, one run → sw-01 keeps its address, sw-02
gets its own; the second run changes nothing.

**A2. Same path, adoption** (`ip_match.go:263`). An untagged address of the
host is adopted for a no-VRF declaration only if it is on the declaration's
own parent or assigned to nothing. An untagged address on another (possibly
unmanaged) device is never taken: no adoption, and the declaration is
created in the global table.

**A3. One key declared twice in a kind** (`pkg/reconciler/match.go:143-155`).
The key pass of `decide` raises an error before any write when two
declarations of one kind have one key, naming both and their files (for every
kind on the driver, not only devices). Fix the stale comment at
`devices.go:571`.

**A4. A swap through `rename_from`.** When a declaration's `rename_from`
names a key that another declaration of the same kind declares, `decide`
stops with an error before any write ("X and Y swap names; rename one of them
in a separate commit"). A key hit whose serial or asset tag differs from the
declaration stays an update (a replaced device keeps its name): not in scope.

**A5. The unterminated-cable sweep deletes half-connected cables**
(`cmd/netbox-gitops/main.go`, `Also: {"unterminated": "true"}`;
`pkg/client/prune.go:136,168`). NetBox's `unterminated` filter returns every
cable missing *either* end (`dcim/filtersets.py` `_unterminated`), and NetBox
keeps a cable with one end when the other end's device or port is deleted.
The sweep may delete only cables with no termination on either side
(`a_terminations` and `b_terminations` both empty, checked on the object, not
trusted from the filter). A cable with one end goes through the gate's
`decide` like any undeclared object (kept unless a commit removed it or
`deletions.yaml` lists it). Fix the fake in `pkg/client/prune_test.go:56-62`
so it models NetBox's filter (one end missing is enough); this is a fake, not
an assertion, and goes in the Report.

**A6. A hand-made feed cable is deleted when another device declares the
feed** (`pkg/reconciler/rackpower.go:133-161, 342-349, 409-414`). A cable on a
feed that does not carry the managed tag is never deleted by this phase, as
the `leftFeeds` path already says. If a declaration needs that feed, the run
stops before any write in the phase with an error naming the feed, the cable
and the device it reaches.

**A7. `Gone` may hold a key head still declares** (`pkg/changeset`,
`removedParts`/`missing`). `NewGate` removes from `Gone` every key in
`Declared(head)`, so a key moved between owners in one commit is never
"removed by a commit".

**A8. A parked file's objects are deleted** (`cmd/netbox-gitops/scope.go:300-329`
`loadBase`, `main.go:322-324`). A file renamed to an ignored name (`_x.yaml`)
since the base is not "removed by a commit". The keys declared in files the
head ignores (load them for the gate only, nothing else) are removed from
`Gone`, and the run warns once, naming the files: their objects are kept and
reported, not deleted. The log at `main.go:323` then tells the truth and
names the files, as CONCEPTS.md says.

**A9. Read store invalidation** (`pkg/client/store.go`).
- A write that changes any field `decide` answers (`site`, `vrf`, `rack`,
  `module`, `device`, `tags`, not only the identity and the scope key)
  marks the object changed, so `fromScope` never answers "none" from its old
  data (`store.go:283-287, 415-432`). Test each of: device site, address VRF,
  interface tag.
- `Listed` returns `ok=false` unless the part is `covered`
  (`store.go:556-565`), so a failed re-listing after a write never serves the
  pre-write snapshot.
- A module PATCH that changes `device` drops the component scopes of the old
  and the new device (`store.go:441-449`).

### B. Signals `main` gave

**B1. Kept objects are missing from the plan and the exit code**
(`pkg/client/prune.go:165-176`, `pkg/client/recorder.go:50-60, 116`). A kept
undeclared managed object appears in `--output json` (action `keep`, with key,
ID and reason), is counted in the summary ("N kept"), and makes
`HasChanges()` true, so `--detailed-exitcode` returns 2 as on `main` and as
`docs/CI_CD.md:36` promises.

**B2. `drift --write` proposes kept objects only when a person edited
something** (`cmd/netbox-gitops/drift.go` `proposeKept`;
`pkg/drift/drift.go:307-311`). The proposal of kept objects is made whenever
the run finds undeclared managed objects, independent of the change-log
window; the window still decides only the GUI-edit findings.

**B3. Plan labels** (`pkg/client/client.go:847` `recordLabel`). No code
change; the architect notes it in the CHANGELOG.

**B4. A prune base lost to rewritten history** (`cmd/netbox-gitops/prune.go:40-50`).
The warning says how to recover (which state field to reset, or run
`--full --prune` once on a commit that descends from…); no behaviour change.

### C. Texts that still describe the pre-D13 prune
Make these true (code strings and user docs; not `CHANGELOG.md`,
`docs/ARCHITECTURE.md`, `docs/plan/`):
- `--prune` help (`cmd/netbox-gitops/main.go:86`).
- Undeclared report (`pkg/reconciler/match.go:547-548`: "--prune deletes them").
- `docs/USAGE.md:108` and the log format at `:256` (ID inside the parentheses).
- `docs/CI_CD.md:64` and `:307`.
- `docs/CONCEPTS.md:7-11` (identity: what errors and what is found now),
  `:86-89` (parked files, after A8).
- `docs/DRIFT.md:142` (who writes undeclared objects now).

## Not in this step
- Virtual chassis peers in chunked interface listings, and page-boundary
  ties in interface ordering (store review 4, 6): no duplicate is possible
  (NetBox's unique name per device fails the create); noted, not fixed.
- A dry run on a side branch that plans deletes from the merge base (prune
  review 5): plan only, nothing deleted.
- Serial or asset tag that differs on a key hit (A4 note).

## Line budget
Production code ≤ **45,121** lines (44,871 + 250). Give before/after per file.

## The failure question
This order *is* the failure question, applied to what the reviews found. For
each finding the Report states: before (what was lost), after (error, or kept
and reported), and the test that proves it.

## Rules
- Existing tests unchanged, assertions and messages included. Exceptions,
  each listed in the Report: the `prune_test.go` fake (A5); a test whose
  expected outcome is exactly the data loss this order removes (say which
  finding).
- No request may be added to a converged run; the bench rows of 15c stay at
  or below 81 / 79 / 33 / 82 (small).
- Do not edit `CHANGELOG.md`, `docs/ARCHITECTURE.md` or `docs/plan/` other than
  this order's Report and Open questions. Do not use the NetBox at
  127.0.0.1:8000; the architect runs `make e2e`, `drift.sh` and `make bench`.
- One commit per finding (A1…A9, B1, B2, B4, C), each green on its own.

## Done when
- [x] Merge gate: `make check`, `make coverage`, `make build`
- [x] Every A and B finding has a test that fails on 880b246 and passes after
- [x] Line budget met; before/after per file
- [x] Report: per finding before/after/test; fake and test changes listed

## Open questions
1. **IP addresses are exempt from A3.** `TestReconcileIPAddressesListsEachTableOnce`
   expects one address declared twice (on two interfaces) to be one address,
   so the IP match sets `oneObject` and is not checked for a key declared twice.
   Should a second declaration of one address be an error too?
2. **A1 still errors when two or more tagged candidates exist elsewhere.** An
   address without a VRF with no own or free candidate and several tagged ones
   keeps the existing error (`TestIPAddressWithoutVRFHeldInTwoVRFsIsAnError`).
   With exactly one tagged candidate on another parent the key becomes
   `global/<host>`, so a new address is created and the other one is left alone.
   *Resolved by review (A1 follow-up, `d175032`):* candidates on other parents
   are never the declaration's, however many there are. They are all ignored
   and the key stays `global/<host>`. Only two or more on the declaration's own
   parent, or unassigned, are an error.
3. **A6 errors only when the hand-made cable would change.** A hand-made feed
   cable that already connects exactly the declared ports is left alone and
   does not stop the phase. The order does not say whether that case is also
   an error.
4. **A5: untagged cables with one end are never touched.** The sweep skips
   them, and they are not prune targets because they are untagged. A managed
   one goes through the D13 decision.
5. **A8 adds a local YAML load.** A `--prune` run with ignored files present
   loads the data directory a second time, without ignore patterns, for the
   gate only. It costs no NetBox requests. If that load fails, nothing counts
   as removed by a commit in that run (deletions.yaml still applies), and a
   warning names the error. Should a broken parked file block removal like this?
6. **B1: `id` is now in the JSON of every record.** It was `json:"-"`. Kept
   records need it, and `omitempty` drops it for creates. Every
   `--output json` record now carries the NetBox ID. Is that acceptable for
   consumers of the plan JSON?
7. **B2 adds a full plan to `drift --write` with no edits in the window.**
   Before, the detector did not plan at all then. The extra plan only reads
   NetBox, and a run without `--write` is unchanged.
8. **Docs outside the order's list.** `docs/CONFIGURATION.md` (around lines 59
   and 399) and the doc comment of `loader.IgnoredFiles` still describe the
   pre-D13 prune (undeclared managed objects deleted). C did not touch them
   because the order does not list them. *Resolved by review (C follow-up,
   `7f307a1`):* `--prune`, `NETBOX_PRUNE` (now naming all four jobs it
   controls), the summary line (`N kept`) and the `IgnoredFiles` comment
   describe D13.
9. **Declarations with planned IDs.** In a dry run, a key that holds an ID only
   planned in that run is not compared by A3/A4, so two such declarations meet
   only at apply. Real runs compare them.
10. **An extra commit for the line budget.** The fifteen commits A1…C put
    production code at 45,159 lines, 38 over. A sixteenth commit, `6aaad58`,
    compacts code and comments added by this order, with no behaviour change.
    The one visible difference is that the A6 error lists devices as `[a, b]`.
    The rule is one commit per finding, so should this have been folded into
    the findings instead?
11. **Bench not run.** The 15c bench rows (81 / 79 / 33 / 82) need the NetBox
    at 127.0.0.1:8000, which this order forbids. The fixes add no request to a
    converged run on paths the tests exercise:
    - A6's device lookup runs only when the run is about to error.
    - A8's load is local.
    - A9 makes `Listed` answer "not stored" only for a part a write touched,
      and a converged run makes no write.

    `make bench` remains the architect's to confirm.

## Report
Worktree branch `worktree-agent-a0927d9537eaccb69`, based on `2048875`. The
`pkg`/`cmd` code is identical to `880b246`, so each new test fails there, by
assertion or because the API it calls does not exist yet. Each test passes
from its own commit on, and every commit is green on `go test ./...`.

| Finding | Commit | Before (what was lost) | After | Test |
|---|---|---|---|---|
| A1 | `89c9c4a` | An interface address without a VRF took the key of a tagged address on another device, which was rewritten onto this interface. | The key is rewritten only to an address assigned to nothing or to the same parent. One tagged address elsewhere: the key becomes `global/<host>` and the other address stays. Several: the existing error. | `TestIPAddressWithoutVRFDoesNotTakeAnotherDevicesAddress` (pkg/reconciler/ip_match_test.go) |
| A2 | `f52ca76` | Adoption took an untagged address of another device by host. | Adoption considers only untagged addresses that are free or on the same parent. | `TestIPAddressWithoutVRFDoesNotAdoptAnotherDevicesAddress` |
| A3 | `db73fbe` | Two declarations with one key: the second overwrote the first, which was lost. | The phase errors before any write and names both declarations with `file:line` (`SetOrigin`). VMs, VLANs, IP ranges, racks, power feeds and the other matched kinds are covered; IP addresses are exempt (Open question 1). | `TestOneKeyDeclaredTwiceStopsTheRun` (pkg/reconciler/declared_twice_test.go) |
| A4 | `ef5b92b` | A `rename_from` naming another declaration's key swapped the two objects' attributes. | The phase errors before any write: "… swap names; rename one of them in a separate commit". | `TestSwapThroughRenameFromStopsTheRun` |
| A5 | `4b2011f` | The `unterminated` sweep deleted cables with one end left, including untagged ones. | The sweep deletes only cables with no end. A managed cable with one end goes through the D13 decision (kept and reported); an untagged one is left alone. | `TestPruneSweepKeepsCablesWithOneEnd` (pkg/client/prune_test.go) |
| A6 | `940188d` | A hand-made (untagged) power feed cable was rewritten or deleted, and PDU outlet cables were deleted before that was known. | Before any write, a hand-made feed cable that would change stops the phase. The error names the feed, the cable ID and the devices it reaches. Outlet cable deletions wait for that check. | `TestFeedCablesStopAtAHandMadeCable` (pkg/reconciler/rackpower_test.go) |
| A7 | `face940` | A key that head still declares (moved between files or owners in one commit) counted as removed by that commit and was deleted. | `NewGate` drops from `gone` every key that head declares. | `TestGateKeepsAKeyHeadStillDeclares` (pkg/changeset/prune_test.go) |
| A8 | `420ea84` | A file renamed to an ignored name made its objects "removed by a commit", so they were deleted. | The gate also loads the ignored files and treats what they declare as not removed. The run warns and names the files. If the files do not load, nothing counts as removed. | `TestPruneKeepsParkedObjects` (cmd/netbox-gitops/prune_test.go) |
| A9 | `a22cd2b` | The read store answered lookups by tags, parent or site from data a write had changed, and `Listed` answered from such data. A module move refreshed only one device. | A write of any field `decide` reads marks the part as changed. `Listed` answers only for covered parts. A module move drops both devices' components. | `TestStoreWriteOfAFilteredFieldIsLive`, `TestStoreListedIsOnlyWhatIsCovered`, `TestStoreModuleMoveDropsBothDevices` (pkg/client/store_test.go) |
| B1 | `ac0fd0b` | Kept objects were missing from `--output json`, the summary and `--detailed-exitcode` (exit 0 with objects kept). | Kept records carry `key`, `reason` and `id` in the plan JSON. The summary shows "N kept" and `keep`, and `HasChanges` counts them. | `TestKeptObjectsArePlanned` (pkg/client/d13_test.go) |
| B2 | `ac05471` | `drift --write` proposed no kept object when nobody had edited anything in the change-log window, because no plan was made. | With `--write`, a plan is made for the kept objects when the detector did not plan. | `TestProposeKeptWithoutEdits` (cmd/netbox-gitops/propose_test.go) |
| B4 | `b5da603` | A base lost to a side branch or rewritten history said only that the base stays, with no way out. | The message says how to recover: run once from a descendant on a side branch; after rewritten history, delete `pruned=`/`commit=` from the `gitops-state` tag. | `TestPruneBaseLostSaysHowToRecover` (cmd/netbox-gitops/prune_test.go) |
| C | `acc1cd0` | `--prune` help, the undeclared report, USAGE, CI_CD, CONCEPTS and DRIFT described the pre-D13 prune. | They describe D13, parked files after A8, the identity errors of A3/A4, and the log format `not deleted: <endpoint> <key> (<reason>; ID <id>)`. | No test asserts on these texts |
| — | `6aaad58` | — | Line budget compaction, no behaviour change (Open question 10). | Suite unchanged |
| A1 follow-up | `d175032` | Two or more tagged addresses of the host on other parents stopped the run with an error, although none is the declaration's. | They are all ignored and the key stays `global/<host>`: a new address is created in the global table and theirs stay untouched. The error is only for two or more on the declaration's own parent or unassigned. | `TestIPAddressWithoutVRFIgnoresTwoOnAnotherDevice` (fails before `d175032`) |
| C follow-up | `7f307a1` | `docs/CONFIGURATION.md` (`--prune`, `NETBOX_PRUNE`, summary line) and the `loader.IgnoredFiles` comment described the pre-D13 prune. | They describe D13. | No test asserts on these texts |

**Fake and test changes**
- `pkg/client/prune_test.go` fake (A5): the fake's `unterminated` filter now
  returns a cable missing *either* end, as NetBox does. Before, it returned
  only a cable missing both ends.
- `pkg/reconciler/d13_test.go` `TestPruneKeysRoundTrip` (A7): the gate is
  built with `NewGate(gone, &loader.Dataset{})` instead of `&ds`. With `&ds`
  as head, the test expected keys that head still declares to be deleted,
  which is exactly the A7 data loss.
- `pkg/reconciler/ip_match_test.go` `TestIPAddressWithoutVRFHeldInTwoVRFsIsAnError`
  (A1 follow-up): the address without a VRF is now declared on sw-01, the
  device that holds both tagged addresses, instead of on sw-02. On sw-02 the
  review's rule makes it no error. The assertions are unchanged: the error
  says "declares no VRF" and there are 0 mutations.
- No other existing test or assertion changed. New tests were added in the
  files named in the table.

**Line budget**: 44,871 before, 45,119 after (limit 45,121), measured with
`git ls-tree -r --name-only HEAD pkg cmd | grep '\.go$' | grep -v _test.go | xargs cat | wc -l`
at `7f307a1`. The follow-ups add no production lines (`ip_match.go` stays
455, `pkg/loader/loader.go` 479 → 479, comment only).

| File | Before | After | Δ |
|---|---|---|---|
| `cmd/netbox-gitops/drift.go` | 498 | 512 | +14 |
| `cmd/netbox-gitops/main.go` | 978 | 986 | +8 |
| `cmd/netbox-gitops/prune.go` | 58 | 92 | +34 |
| `pkg/changeset/prune.go` | 320 | 329 | +9 |
| `pkg/client/client.go` | 1359 | 1371 | +12 |
| `pkg/client/prune.go` | 248 | 255 | +7 |
| `pkg/client/recorder.go` | 152 | 163 | +11 |
| `pkg/client/store.go` | 770 | 785 | +15 |
| `pkg/reconciler/devices.go` | 2045 | 2045 | 0 |
| `pkg/reconciler/ip_match.go` | 433 | 455 | +22 |
| `pkg/reconciler/match.go` | 597 | 649 | +52 |
| `pkg/reconciler/network.go` | 1137 | 1144 | +7 |
| `pkg/reconciler/rackpower.go` | 551 | 603 | +52 |
| `pkg/reconciler/racks.go` | 315 | 319 | +4 |
| `pkg/reconciler/virtualization.go` | 803 | 804 | +1 |
| **Total** | 44,871 | 45,119 | +248 |

**Merge gate** (at `7f307a1`):
- `make check`: exit 0, ending "✅ Model validation passed!"
- `make coverage`: "Total statement coverage: 76.6% (minimum: 65%)"
- `make build`: exit 0
  (`go build … -o netbox-gitops ./cmd/netbox-gitops/`)

## Review

Sent back on 9bcf8b1 for two points: A1 with two or more candidates on other
parents (ignore them, no error) and `docs/CONFIGURATION.md` (C). Done in
d175032 and 7f307a1. The changed `TestIPAddressWithoutVRFHeldInTwoVRFsIsAnError`
(declared on the holding device instead of another one; assertions
unchanged) follows directly from that decision and is accepted.

**Approved on bd21d92 (merge of c1492f0).** Merge gate green (coverage
76.6 %), 45,119 lines (+248, budget 45,121). Existing tests: 4 lines removed,
all in the three changes listed in the Report. Against a real NetBox: all
eight `make e2e` suites, `tests/e2e/drift.sh` and `make bench` (small).

| run | 880b246 (rechecked today) | 15e |
|---|---:|---:|
| initial | 550 / 76.3 s | 559 / 79.2 s |
| converged full | 81 / 8.3 s | 81 / 7.8 s |
| converged dry run | 79 | 79 |
| change-based | 33 / 3.3 s | 33 / 3.1 s |
| one change, full | 82 | 82 |

The converged rows the order fixed are unchanged. The initial run makes 9
more requests, all `dcim/interfaces?device_id=…` re-listings: A9 now treats a
write to a filter field as a change, so a device's interfaces are read again
after the run wrote to them instead of being answered from data that may be
stale. A run that writes nothing does not pay it. Accepted as the cost of
the fix; recorded as a deviation from "nothing gets slower" for runs that
write.
