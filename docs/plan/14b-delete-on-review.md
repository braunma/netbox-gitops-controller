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
  lines** for both parts together, starting from 44,538.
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
- [ ] Merge gate: `make check`, `make coverage`, `make build`
- [ ] Line budget met; before/after per file
- [ ] Tests above, and the key round-trip table covering every prune target
- [ ] Report: table of prune targets (key function yes/no), changed
      expectations of existing tests, state description length

## Open questions

## Report

## Review
