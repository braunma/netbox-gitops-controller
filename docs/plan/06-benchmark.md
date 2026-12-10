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

- [x] `tests/e2e/bench.sh` and `make bench` committed
- [x] Results for main and branch, both sizes, all five runs, in the Report
- [x] `run.sh` still passes afterwards
- [x] Merge gate passes

## Open questions

- **"description" → serial.** A device in the YAML has no `description`
  (`DeviceConfig` has no such field; the loader rejects it), so runs 4 and 5
  change the device's `serial`, the field `changed.sh` edits too. Run 4 sets
  `BENCH-1` in one commit, run 5 sets `BENCH-2` in the next, because after run
  4 the first change is already in NetBox and a `--full` would find nothing.
- **Request split from NetBox's log, not from the controller.** The split is
  observable from outside: NetBox's request log (the runserver log
  `provision-local.sh` writes) has one line per request, so `bench.sh` counts
  it there and works for `main` as well. No Go code changed (deliverable 2 was
  conditional). Against a NetBox whose log the script cannot read, only the
  total (the controller's own `NetBox API requests:` line) is shown. If later
  steps want the split without the log, a debug line in the client is the
  alternative; not done here.
- **Wall time is the dev server's.** NetBox runs under `manage.py runserver`
  (one Python process), which answers a request in about 0.15–0.2 s. Wall
  time is therefore almost exactly proportional to the request count; it is
  not what a gunicorn/uwsgi deployment would show. The request count is the
  number to hold later steps against; seconds compare runs on this machine.
  Single runs, no repetitions: on the small dataset the converged runs vary
  by about ±2 s between identical request counts, and on the large dataset
  the branch's converged runs took 2–4 % longer than main's with 27 fewer
  requests. Differences under ~5 % in seconds are noise here.
- **Large dataset is slow to set up and tear down.** The initial sync takes
  ~52 min, the clean-up prune afterwards ~40 min (one DELETE per object,
  including every interface). The main run's final clean-up was cut off by a
  2 h limit of the harness; its table was rebuilt from the run logs (birth
  and modification time of each run's log for the seconds, the request log
  sliced by those times for the split, which matches the controller's own
  totals exactly). The branch run's own initial clean-up finished the job, as
  its initial run shows the same 2714 creates. `bench.sh` now saves each
  run's request-log slice (`<run>.requests`) and prints each row as it
  finishes, so a cut-off run loses nothing.
- **Isolation is run.sh's.** Like `run.sh`, the benchmark prunes every
  `gitops`-tagged object before and after (and deletes the `gitops-state`
  tag, as `changed.sh` does). It does not keep other suites' managed data;
  `run.sh` and `changed.sh` start by wiping the same way.
- **The branch moved during the step.** The order was written at b1bb8c7;
  "branch" above is 74651e3, whose code is that of work order 05 (89e15e8).
  While the large runs were going, work orders 09–14 landed on the branch
  (head 5bd3916). Only the small dataset was measured for that head (table
  above: a converged full 230 → 206 requests, run 4 38 → 35). Whether the
  baseline for later steps is 74651e3 or 5bd3916, and whether the large
  dataset should be rerun for each of 09–14 (the hold point in
  ARCHITECTURE.md), is the architect's call; each large run takes about 2 h
  here (52 min initial, 3 × 10 min, 40 min clean-up).
- **gen.py scale.** The scale multiplies racks per site, devices per site,
  patch-panel ports and VMs. Interface addresses of a scaled dataset use their
  own numbering (`10.<site>.100+.x`) because the default scheme runs out of
  host numbers past ~58 devices; VM addresses likewise (`10.9.10+.x`). At
  scale 1 the output is byte-identical to before (checked for seeds 1–3).
  Racks grow with the scale too (180 racks for 397 devices), which inflates
  the 180 per-rack lookups below.

## Report

### What changed

- `tests/e2e/bench.sh` (new): one binary, one dataset, five runs, one table.
  `BIN=… DATASET=… tests/e2e/bench.sh`; `DATASET` is `SEED`, `SEED:SCALE` or
  a data directory. Requests are the controller's own total; list GET /
  single GET (path ends in an ID) / writes (POST, PUT, PATCH, DELETE) / other
  are counted from NetBox's request log (`NETBOX_ACCESS_LOG`, default
  `/tmp/netbox-e2e.log`). Every run's log and request-log slice stay in
  `BENCH_WORK`.
- `Makefile`: `make bench` (not part of `make e2e`).
- `tests/e2e/gen.py`: optional third argument `scale` (default 1, output
  unchanged).
- `tests/e2e/README.md`: the scale argument and the benchmark.
- No Go code changed. Size: production code (`pkg`, `cmd`, non-test `.go`)
  +0/−0; the step adds `tests/e2e/bench.sh` and touches `gen.py`, the
  Makefile and two docs.

### Setup

- NetBox 4.6.7 (`tests/e2e/provision-local.sh`: `manage.py runserver
  --insecure --noreload`, PostgreSQL 16.15, Redis 7.0.15, all on the same
  machine), Django 6.0.7, Python 3.12.3.
- Machine: 4 vCPU Intel Xeon @ 2.10 GHz, 15 GB RAM, Linux 6.18; go1.24.7.
  Nothing else ran during the measurements.
- Binaries, each built in its own worktree under the scratchpad:
  `main` = `origin/main` e8ee235, `branch` = 74651e3 (code as of 89e15e8,
  work order 05).
- Datasets: **small** = `gen.py DIR 1` (the size `run.sh` uses: 3 sites,
  6 racks, 16 devices, 11 modules, 6 VLANs, 6 prefixes, 3 VMs; 207 objects
  reconciled); **large** = `gen.py DIR 1 30` (3 sites, 180 racks, 397
  devices, 436 modules, 1233 declared interface settings, 891 interface IPs,
  150 cables, 8 VLANs, 8 prefixes, 30 VMs; 3948 objects reconciled).

Commands (the large `main` run was started the same way):

```bash
export NETBOX_URL=http://127.0.0.1:8000 NETBOX_TOKEN=0123456789abcdef0123456789abcdef01234567
git worktree add --detach $SCRATCH/wt-main origin/main
git worktree add --detach $SCRATCH/wt-branch HEAD
(cd $SCRATCH/wt-main   && go build -o $SCRATCH/bin-main   ./cmd/netbox-gitops/)
(cd $SCRATCH/wt-branch && go build -o $SCRATCH/bin-branch ./cmd/netbox-gitops/)
BIN=$SCRATCH/bin-main   DATASET=1    tests/e2e/bench.sh
BIN=$SCRATCH/bin-branch DATASET=1    tests/e2e/bench.sh
BIN=$SCRATCH/bin-main   DATASET=1:30 tests/e2e/bench.sh
BIN=$SCRATCH/bin-branch DATASET=1:30 tests/e2e/bench.sh
```

### Results

Small dataset (`DATASET=1`), `main`:

| run | requests | list GET | single GET | writes | other | seconds | result |
|---|---:|---:|---:|---:|---:|---:|---|
| 1 initial | 683 | 365 | 3 | 314 | 1 | 109.2 | 187 created, 126 updated, 0 deleted, 1 unchanged |
| 2 converged full | 230 | 219 | 8 | 2 | 1 | 31.4 | 0 created, 0 updated, 0 deleted, 207 unchanged |
| 3 converged dry-run | 228 | 219 | 8 | 0 | 1 | 31.3 | 0 to create, 0 to update, 0 to delete, 207 unchanged |
| 4 one change, change-based | 38 | 34 | 1 | 3 | 0 | 4.6 | 0 created, 1 updated, 0 deleted, 5 unchanged |
| 5 one change, full | 231 | 219 | 8 | 3 | 1 | 34.2 | 0 created, 1 updated, 0 deleted, 206 unchanged |

Small dataset, `branch`:

| run | requests | list GET | single GET | writes | other | seconds | result |
|---|---:|---:|---:|---:|---:|---:|---|
| 1 initial | 667 | 349 | 3 | 314 | 1 | 103.0 | 187 created, 126 updated, 0 deleted, 1 unchanged |
| 2 converged full | 230 | 219 | 8 | 2 | 1 | 32.1 | 0 created, 0 updated, 0 deleted, 207 unchanged |
| 3 converged dry-run | 228 | 219 | 8 | 0 | 1 | 33.0 | 0 to create, 0 to update, 0 to delete, 207 unchanged |
| 4 one change, change-based | 38 | 34 | 1 | 3 | 0 | 5.7 | 0 created, 1 updated, 0 deleted, 5 unchanged |
| 5 one change, full | 231 | 219 | 8 | 3 | 1 | 33.9 | 0 created, 1 updated, 0 deleted, 206 unchanged |

Large dataset (`DATASET=1:30`), `main` (rebuilt from the run logs, see Open
questions):

| run | requests | list GET | single GET | writes | other | seconds | result |
|---|---:|---:|---:|---:|---:|---:|---|
| 1 initial | 13690 | 5160 | 4 | 8525 | 1 | 3088.8 | 2714 created, 5810 updated, 0 deleted, 1 unchanged |
| 2 converged full | 3403 | 3246 | 154 | 2 | 1 | 588.4 | 0 created, 0 updated, 0 deleted, 3948 unchanged |
| 3 converged dry-run | 3401 | 3246 | 154 | 0 | 1 | 618.8 | 0 to create, 0 to update, 0 to delete, 3948 unchanged |
| 4 one change, change-based | 33 | 30 | 0 | 3 | 0 | 3.9 | 0 created, 1 updated, 0 deleted, 6 unchanged |
| 5 one change, full | 3404 | 3246 | 154 | 3 | 1 | 634.5 | 0 created, 1 updated, 0 deleted, 3947 unchanged |

Large dataset, `branch`:

| run | requests | list GET | single GET | writes | other | seconds | result |
|---|---:|---:|---:|---:|---:|---:|---|
| 1 initial | 13266 | 4736 | 4 | 8525 | 1 | 3096.6 | 2714 created, 5810 updated, 0 deleted, 1 unchanged |
| 2 converged full | 3376 | 3219 | 154 | 2 | 1 | 602.0 | 0 created, 0 updated, 0 deleted, 3948 unchanged |
| 3 converged dry-run | 3374 | 3219 | 154 | 0 | 1 | 644.8 | 0 to create, 0 to update, 0 to delete, 3948 unchanged |
| 4 one change, change-based | 33 | 30 | 0 | 3 | 0 | 4.6 | 0 created, 1 updated, 0 deleted, 6 unchanged |
| 5 one change, full | 3377 | 3219 | 154 | 3 | 1 | 639.7 | 0 created, 1 updated, 0 deleted, 3947 unchanged |

Small dataset, branch head at the end of this step (5bd3916, work orders
09–14 merged while the benchmark ran; one extra data point, the large
dataset was not repeated for it):

| run | requests | list GET | single GET | writes | other | seconds | result |
|---|---:|---:|---:|---:|---:|---:|---|
| 1 initial | 670 | 352 | 3 | 314 | 1 | 107.4 | 187 created, 126 updated, 0 deleted, 1 unchanged |
| 2 converged full | 206 | 200 | 3 | 2 | 1 | 28.7 | 0 created, 0 updated, 0 deleted, 207 unchanged |
| 3 converged dry-run | 204 | 200 | 3 | 0 | 1 | 28.0 | 0 to create, 0 to update, 0 to delete, 207 unchanged |
| 4 one change, change-based | 35 | 32 | 0 | 3 | 0 | 4.1 | 0 created, 1 updated, 0 deleted, 5 unchanged |
| 5 one change, full | 207 | 200 | 3 | 3 | 1 | 29.5 | 0 created, 1 updated, 0 deleted, 206 unchanged |

Runs 1, 2, 3 and 5 report `Scope: full sync`, run 4 `Scope: changes since
<previous commit>`, for both binaries and both sizes. The two writes of a
converged `--full` are the sync state tag (withdraw, record).

### Verification

- Merge gate on 5bd3916 plus this step's changes: `make check`, `make coverage`
  (total 76.0 %, minimum 65 %) and `make build` pass.
- `tests/e2e/run.sh` (seeds 1 2 3) after all benchmark runs: all checks
  passed.
- `gen.py DIR SEED` and `gen.py DIR SEED 1` produce byte-identical output to
  the previous `gen.py` for seeds 1, 2 and 3; `go run ./cmd/yamlcheck` passes
  on the large dataset (0 errors; warnings are the `ip-outside-prefix` kind
  the small datasets have too).

### Review fix R1

- `tests/e2e/guard.sh` (new, sourced): every e2e script that writes to NetBox
  (bench, changed, drift, export, export-more, ipam, pdu, power, rename,
  repo-data, run, scan, tags, tidy) exits 2 before any request unless the host
  of `NETBOX_URL` is `127.0.0.1`, `localhost` or `::1`, or
  `E2E_ALLOW_REMOTE_NETBOX=yes` is set. The GitLab e2e job exports it next to
  its service URL and keeps its own check of that URL. Documented in
  `tests/e2e/README.md`.
- Verified: `NETBOX_URL=http://netbox.example.com` makes `run.sh`, `bench.sh`
  and `changed.sh` exit 2 at once; host parsing accepts `[::1]:8000`,
  `user:pass@127.0.0.1`, `LOCALHOST` and refuses `netbox:8080`,
  `127.0.0.1.evil.com`, `localhost.example.com`. `run.sh` against the local
  NetBox: all checks passed. Merge gate passes.

### Reading

- **D11 is far from met on both binaries.** A converged full sync of the
  large dataset costs ~3400 requests and ~10 min here, i.e. ~0.85 requests per
  reconciled object; the change-based run costs 33. The branch saves 27 on a
  converged full and 424 on the initial sync. VMs: 60 lookups by name and by
  cluster + name become one tag listing plus 30 `?id=` lookups; VLANs: 8
  lookups by site + VID become one tag listing plus 8 `?id=` lookups; one more
  tag listing for IP ranges. Initial: 154 instead of 551 device lookups by
  name. The `?id=` lookups after a match are per-object requests the store of
  step 8 should remove.
- **Where a converged full sync of the large dataset spends its requests**
  (identical on both binaries unless noted, from `2-converged-full.requests`):

  | requests | request |
  |---:|---|
  | 907 | `ipam/ip-addresses/?address=` (one per interface/VM address) |
  | 436 | `dcim/module-bays/?device_id=&name=` (one per module) |
  | 436 | `dcim/modules/?device_id=&module_bay_id=` (one per module) |
  | 394 | `dcim/interfaces/?device_id=` (one per device) |
  | 300 | `dcim/cables/?termination_a_id=&termination_a_type=` (two per cable) |
  | 180 | `dcim/racks/?name=&site_id=` (one per rack) |
  | 150 + 150 + 150 | `dcim/cables/{id}/`, `dcim/interfaces/?id=`, `dcim/front-ports/?device_id=&name=` (one each per cable) |
  | 34 | `dcim/device-roles/?slug=` |
  | 32 | `virtualization/clusters/?name=` |
  | 30 + 30 (main) / 30 (branch) | VM by name and by cluster+name (main); VM by ID (branch) |

  Per-object lookups of addresses, modules, component lists per device and
  cables make up over 90 % of it; that is what steps 8–12 have to turn into
  per-kind listings.
- **D3 evidence.** Today a one-device change costs 33 requests change-based
  against ~3400 with `--full` (~100×; 4 s against 10 min here). Removing the
  change-based sync is only cheap once the full sync is close to its D11
  budget (a few dozen listings for the large dataset).

## Review

Architect:

- Round 0 (9649d6f): measurement and deliverables accepted. Finding R1
  (failure question): the e2e scripts prune every gitops-tagged object of
  whatever `NETBOX_URL` names, guarded only by a comment.
- Round 1 (9e89652): `tests/e2e/guard.sh`, sourced by all 14 writing
  scripts, refuses a non-local NetBox unless `E2E_ALLOW_REMOTE_NETBOX=yes`;
  the CI e2e job sets it next to its service URL. Checked by the architect:
  `NETBOX_URL=http://netbox.example.com tests/e2e/run.sh` exits 2.
- Decisions: baseline for "not slower" is `main` (e8ee235); the small
  dataset is run per step, the large one at milestones. **Approved.**
- The two writes of a converged full run (also on `main`) are the sync-state
  tag: `PATCH extras/tags/<state>` to "in progress" at the start and to the
  commit at the end. Intended, not a convergence bug.
