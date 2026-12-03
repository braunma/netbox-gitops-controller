# 06 — Benchmark: what a full sync costs

Branch: `claude/gallant-sagan-363p8o` · Decision: D11 in [`../ARCHITECTURE.md`](../ARCHITECTURE.md)

## Goal

A repeatable measurement that every later step (8–13) is held against, and the
evidence for D3 (removing the change-based sync). It measures, for the same
dataset against the same real NetBox:

- the number of HTTP requests (`NetBoxClient.RequestCount`, split into list
  GETs, single GETs and writes if that is cheap to get),
- wall time,

for these runs:

1. **initial**: full sync into an empty NetBox (creates everything),
2. **converged full**: `--full` on a NetBox that already matches (changes nothing),
3. **converged dry-run**: `--dry-run --full` on the same,
4. **one change, change-based**: one device's description changed in a git
   commit, default (change-based) run,
5. **one change, full**: the same change with `--full`.

Each run for two binaries: `origin/main` and the branch head.

## Setup

- A real NetBox is running locally: `NETBOX_URL=http://127.0.0.1:8000`,
  `NETBOX_TOKEN=0123456789abcdef0123456789abcdef01234567` (provisioned with
  `tests/e2e/provision-local.sh`). It holds data from the e2e suites; the
  benchmark must use its own site/tenant names or clean up after itself, and
  must not break later e2e runs. Look at how `tests/e2e/run.sh` isolates and
  cleans its data and follow the same approach.
- Dataset: generated with `tests/e2e/gen.py`, at two sizes: the size `run.sh`
  uses, and a large one (aim for ≥ 300 devices with their interfaces, cables
  and IPs, plus VMs). If `gen.py` cannot be scaled by an argument, add one
  (keep its default output unchanged so the e2e suites are unaffected).
- Build each binary in its own git worktree under the scratchpad directory;
  do not change the main working tree's checkout.

## Deliverables

1. `tests/e2e/bench.sh`: runs the measurement for one binary and one dataset
   and prints one table (run, requests, seconds). Usable by later steps with
   `BIN=… DATASET=… tests/e2e/bench.sh`. SPDX header. Not added to `make e2e`;
   add a `make bench` target with a help comment.
2. If request counts by category are not observable from outside, add the
   smallest debug output that prints them at the end of a run (behind an
   existing debug/verbose flag or an env var); no behaviour change.
3. The results table for both binaries and both sizes in the Report section
   below, with the exact commands, plus the NetBox version and machine notes.

## Rules

- Merge gate (`make check`, `make coverage`, `make build`) still applies to
  anything committed.
- Do not change reconciler behaviour. This step only measures.
- Leave the NetBox in a state where `make e2e` still passes (run `run.sh`
  once at the end to confirm).

## Done when

- [ ] `tests/e2e/bench.sh` and `make bench` committed
- [ ] Results for main and branch, both sizes, all five runs, in the Report
- [ ] `run.sh` still passes afterwards
- [ ] Merge gate passes

## Open questions

## Report

## Review
