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
4. The architect reviews against the order and `ARCHITECTURE.md`. Findings go
   into the **Review** section; the implementer fixes them. The step is done
   when the review says so.

## Rules for implementers

- Stay inside the order's scope. "Not in this step" is binding.
- `go build ./...`, `go vet ./...` and `go test ./...` must pass before the report.
- Do not change existing tests to make them pass, unless the order says so;
  report it instead.
- Commit on the branch the order names. Do not push, do not open a PR.
