# 09 — Cables keyed by typed terminations (G-CABLE)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D6, D8, D12 · Matrix: [08](08-classification.md)

## Problem
- `cableConnectsTo` (`pkg/reconciler/cables.go`) compares `object_id` without the
  object type: an interface and a front port with the same ID are confused.
- `findExistingCable` filters on legacy `termination_a_type/_id` and reads
  `termination_b_*`; NetBox ≥ 3.3 returns `a_terminations`/`b_terminations`
  (the README requires NetBox 3.6+). Only the unit-test fakes supply the old fields.
- Cables are read port by port (per-port GETs).

## Target
- Key of a cable = the unordered pair of sides, each side a set of
  `(object_type, object_id)`. Every comparison uses the type.
- Existing cables are read in bulk for the devices of the run (cables by
  `device_id`, batched like `powerLists`), not per port.
- A cable that blocks a declared connection is still replaced (documented
  behaviour), but only when it is identified by typed terminations.
- No legacy `termination_a/_b` reads remain.

## Rules
- The test fakes may be updated to return `a_terminations`/`b_terminations`
  as NetBox 3.6+ does, **without changing any assertion**. List each fake you
  change in the Report.
- No changes outside cable code except what the bulk read needs.
- Do not edit `CHANGELOG.md` (the architect writes it). Merge gate applies.

## Done when
- [ ] Merge gate: `make check`, `make coverage`, `make build`
- [ ] New tests: interface and front port with the same ID → no false match;
      cable between two ports already correct → 0 changes on a second run;
      blocking cable replaced only when typed ends match; converged run makes
      no per-port cable GET (count requests)
- [ ] Report filled in

## Open questions
## Report
## Review
