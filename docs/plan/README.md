# Work orders

Each file here is one step of the plan in [`../ARCHITECTURE.md`](../ARCHITECTURE.md).

## How a step runs

1. The architect writes the work order (`NN-name.md`) and commits it.
2. An implementer works only from the work order and the code. Anything the
   order does not settle is written into the order's **Open questions** section
   and not decided silently.
3. The implementer finishes with every item under **Done when** checked, and
   fills in the **Report** section: what changed, which files, test output,
   deviations from the order and why.
4. The architect reviews against the order and `ARCHITECTURE.md`, reruns the
   merge gate and runs `make e2e` and `tests/e2e/drift.sh` against a throwaway NetBox
   (`tests/e2e/provision-local.sh`) before approving. Findings go
   into the **Review** section; the implementer fixes them. The step is done
   when the review says so.

## The failure question

Every order and every review answers: **what happens when this code takes
the wrong object, or finds none?** If the answer is "data is lost" (deleted,
overwritten, recreated with its links dropped), "rare" is not enough: the
case must stop with an error or become a proposal a person reviews (D13).

## The size question

Every order states a line budget for production code, and every report gives
the lines added and removed (`git diff --stat`, non-test). Code that a new
mechanism replaces is deleted in the same step, not left for later.

## Rules for implementers

- Stay inside the order's scope. "Not in this step" is binding.
- **Merge gate**: `make check`, `make coverage` and `make build` must pass
  before the report. Together they are what CI runs: gofmt, vet, SPDX headers,
  tests with `-race`, the coverage gate (`make check` alone does not enforce
  it), the ingest path and yamlcheck. New Go files need the
  `// SPDX-License-Identifier: Apache-2.0` header.
- The branch must not fall behind `main`. The architect merges `main` into it
  before each step; if `main` moved during a step, report it instead of
  merging yourself.
- Do not change existing tests to make them pass, unless the order says so;
  report it instead.
- **Nothing the tool could do before may be lost, and nothing may get
  slower.** Every behaviour of `main` stays (commands, flags, adoption of
  hand-made objects, dry-run, drift, prune) unless the order removes it
  explicitly. A run that changes nothing must not make more requests than
  before; a new fallback may only cost requests when the primary lookup
  misses. The architect checks this with `make bench` against step 06.
- Commit on the branch the order names. Do not push, do not open a PR.
