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
- [ ] Merge gate: `make check`, `make coverage`, `make build`
- [ ] Every A and B finding has a test that fails on 880b246 and passes after
- [ ] Line budget met; before/after per file
- [ ] Report: per finding before/after/test; fake and test changes listed

## Open questions

## Report

## Review
