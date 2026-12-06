# CI/CD Pipeline

Two pipelines, with different jobs:

- **GitLab (`.gitlab-ci.yml`)** — the pipeline of record. Tests, builds,
  plans and applies against NetBox. Only this one holds credentials, so only
  this one writes anything.
- **GitHub Actions (`.github/workflows/ci.yml`)** — the review-time checks,
  for pull requests opened on GitHub: formatting, `go vet`, licence headers,
  the unit tests with the same coverage gate, `yamlcheck` (syntax, models and
  the cross-object inventory lint), and a build. It talks to no NetBox and
  needs no secrets.

A change is reviewed wherever the merge or pull request is opened; it reaches
NetBox only through the GitLab `apply` stage.

## Stages & jobs (GitLab)

The `propose` stage holds the manual jobs that write YAML for you and open
it as a merge request (`netbox_export`, `psu_defaults`, `rack_defaults`,
`tidy_imports`, `idrac_scan`, `collect_proxmox`, `netbox_drift`). Nothing they write
reaches NetBox before the merge request is merged and applied; `idrac_scan`
is the one that also writes to NetBox directly, as every scan does.

| Stage | Job | When | Auto/Manual | Purpose |
|-------|-----|------|-------------|---------|
| test | `go_test` | branches + MRs, when code changed | auto | `go test ./pkg/... -race` with a coverage gate (`COVERAGE_THRESHOLD`, default 65%); uploads `coverage.out`. |
| test | `go_lint` | branches + MRs, when code changed | auto | `make lint` — `gofmt -l` (a check, not a rewrite), `go vet`, and the SPDX header check. Blocking. |
| test | `ingest_check` | branches + MRs, when code changed | auto | `tests/e2e/ingest.sh` — the `collect` path (Proxmox, dns) against the sample data. Needs no NetBox and no credentials, which is the claim it makes. |
| test | `yaml_check` | branches + MRs | auto | `go run ./cmd/yamlcheck` (YAML syntax, typed model validation, and the cross-object lint checks: duplicate names and IPs, rack collisions, cables, references). |
| test | `e2e` | branches + MRs, only when `RUN_E2E="true"` | auto | `tests/e2e/{run,rename,repo-data}.sh` against a throwaway NetBox started as a CI service. Never talks to the project's NetBox: it exports its own target in the job shell. |
| build | `go_build` | branches + MRs | auto | Provides the `netbox-gitops` binary (artifact, 1 week): compiles it, or with `REUSE_BUILD="true"` downloads the one an earlier pipeline built from the same source. |
| validate | `debug_environment` | — | manual | Dumps repo/Go/env info for debugging, with `go_build`'s binary. |
| validate | `go_validate` | non-default branches + MRs, unless `RUN_VALIDATE="false"` | auto | `./netbox-gitops validate`: choice values and references against the live instance. The plan is `go_plan`'s. |
| plan | `go_plan` | MRs only, unless `RUN_PLAN="false"` | auto | `--dry-run --prune`, change-based → `plan-output.txt`: what this merge request changes, every picked object with the reason, and what is no longer declared. Does not show drift. |
| plan | `go_plan_full` | MRs + default branch: **manual**; scheduled pipeline: auto | — | `--dry-run --full --prune --detailed-exitcode` → `plan-full-output.txt`: every difference between the YAML and NetBox, hand edits and pending deletions included. Exit 2 (differences found) fails the scheduled job unless `NETBOX_SCHEDULED_APPLY="true"`. |
| apply | `go_apply` | default branch, not in scheduled pipelines | **manual** | `./netbox-gitops --prune`, change-based: applies what changed since the last sync and records the commit in NetBox. Deletes nothing. |
| apply | `go_apply_full` | default branch: **manual**; scheduled pipeline: auto when `NETBOX_SCHEDULED_APPLY="true"` | — | `./netbox-gitops --full --prune`: reconciles everything, reverts hand edits, deletes gitops-tagged objects removed from the YAML. |
| propose | `netbox_export` | default branch | manual | `./netbox-gitops export`: writes what NetBox holds and the YAML does not declare yet, pushes `chore/netbox-export` and opens a merge request. Reads NetBox only. See [Adopting existing objects](#adopting-existing-objects). |

| propose | `psu_defaults` | default branch | manual | `./netbox-gitops psu --write` against a fresh clone of the community device type library: adds the PSU bays, PSU modules and module types the YAML lacks, pushes `chore/psu-defaults-<pipeline>` and opens a merge request. Reads the YAML only. See [Declaring PSUs](#declaring-psus). |
| propose | `idrac_scan` | default branch | manual | `./netbox-gitops scan --write-power` on the runner `SCAN_RUNNER_TAG`: scans the BMCs, writes the `hw_` fields and the power port draw to NetBox, adds the measured draw to the inventory entries that declare none, pushes `chore/scan-power-<job>-<pipeline>` and opens a merge request. See [Measuring the power draw](#measuring-the-power-draw). |
| propose | `collect_proxmox` | default branch | manual | `./netbox-gitops collect`: reads the collect sources in `collectors.yaml` (Proxmox, then dns), writes what the YAML lacks, pushes `chore/collect-<pipeline>` and opens a merge request. Writes no NetBox. See [docs/INGEST.md](docs/INGEST.md). |
| propose | `rack_defaults` | default branch | manual | `./netbox-gitops psu --write`, then `./netbox-gitops rackpower --watts $RACK_FEED_WATTS --draw-percent $RACK_DRAW_PERCENT --write`, both against a fresh clone of the community library: the PSUs the devices lack, a `power:` block on the racks without one, `power.feeds` on the devices with PSUs, and a draw on every device on a feed that no scan source reaches. Pushes `chore/rack-power-<pipeline>` and opens one merge request. Reads the YAML and the library only. See [Declaring rack power](#declaring-rack-power). |
| propose | `tidy_imports` | default branch | manual | `./netbox-gitops tidy`: sorts the `imported*.yaml` files and `imported/` folders of an earlier export into the repository's layout, pushes `chore/tidy-imports-<pipeline>` and opens a merge request. Reads the YAML only; fails, and pushes nothing, unless the same objects are declared afterwards. See [ADOPTING.md](docs/ADOPTING.md). |
| propose | `netbox_drift` | default branch: **manual**; scheduled pipeline: auto, before the full plan and apply | — | `./netbox-gitops drift --write`: finds what people changed in NetBox by hand (from NetBox's change log, so a YAML change that is not applied yet is never taken for it), writes it into the YAML and keeps **one** branch and merge request, `chore/netbox-drift`: rebuilt on every run, deleted (and the merge request closed) when nothing is left. Reads NetBox only. With `NETBOX_SCHEDULED_APPLY="true"` it fails on drift and so stops the automatic `go_apply_full`, which would revert the edits. See [DRIFT.md](docs/DRIFT.md). |

## Variables

Everything the pipeline reads, and what setting it does. Set them in
**GitLab → Settings → CI/CD → Variables** (project-wide) or under
**CI/CD → Run Pipeline** (one run).

| Variable | Default | Effect |
|---|---|---|
| `NETBOX_URL` | — | **Required.** Base URL, no trailing `/api`. Read by `go_validate`, `go_plan`, `go_apply`. |
| `NETBOX_TOKEN` | — | **Required.** v1 (40 hex chars) or v2 (`nbt_<key>.<secret>`). Mark it masked. |
| `RUN_TESTS` | `true` | Exactly `"false"` skips `go_test`; any other value runs it. |
| `RUN_QUALITY_CHECKS` | `true` | Exactly `"false"` skips `go_lint`, `yaml_check` and `ingest_check`. |
| `RUN_VALIDATE` | `true` | Exactly `"false"` skips `go_validate`. |
| `RUN_PLAN` | `true` | Exactly `"false"` skips `go_plan`. A merge request then shows no preview of what `go_apply` will do; `go_plan_full` stays a button. |
| `REUSE_BUILD` | `false` | Exactly `"true"` makes `go_build` store the binary in the project's package registry and reuse it in later pipelines with the same Go source. See [Building once](#building-once). |
| `RUN_E2E` | `false` | Exactly `"true"` enables `e2e`. Needs a Docker-executor runner. |
| `NETBOX_PRUNE` | `true` | Exactly `"false"` drops `--prune` from the sync jobs, so objects removed from the YAML stay in NetBox. Any other value prunes: a `gitops`-tagged object a merged commit removed from the YAML, or `deletions.yaml` lists, is deleted by `go_apply_full` (only a full sync deletes); one never declared is kept and reported, and `netbox_drift` proposes it. Untagged objects are never touched. |
| `NETBOX_SCHEDULED_APPLY` | `false` | Exactly `"true"` lets a **scheduled pipeline** run `go_apply_full` by itself, so hand edits are reverted and removed objects deleted on the schedule. Otherwise the schedule only runs `go_plan_full`, which fails when NetBox differs from the YAML, and applying stays a click. |
| `EXPORT_SITES` | unset | Comma-separated site slugs for a `netbox_export` run: only objects at those sites are exported (shared definitions always). Set it under **Run pipeline** to adopt a site at a time. |
| `EXPORT_REFERENCE` | unset | Set to `true` for a `netbox_export` run to also get `export-reference/` in the job artifacts: everything NetBox holds as YAML, including what the repository already declares (`export --all`). For comparing, not merging; it is never committed. |
| `DEVICETYPE_LIBRARY_REPO` | `https://github.com/netbox-community/devicetype-library.git` | Where `psu_defaults` and `rack_defaults` clone the community device type library from. Point it at a mirror when the runner cannot reach GitHub. |
| `DEVICETYPE_LIBRARY_REF` | `""` | Branch or tag of the library `psu_defaults` and `rack_defaults` clone; empty is its default branch. Pin it to make what they propose repeatable. |
| `RACK_FEED_WATTS` | `15000` | What `rack_defaults` writes for each power feed of a rack that declares no power, in watts. A starting value for the merge request; set it when you start the job. |
| `RACK_FEED_VOLTAGE`, `RACK_FEEDS`, `RACK_POWER_PANEL` | `230`, `A,B`, `""` | The voltage, feed names and power panel `rack_defaults` writes for a rack that declares no power. An empty panel is the rack's site. |
| `RACK_FEED_AMPERAGE` | `""` | The rating of each of those feeds in amperes, instead of `RACK_FEED_WATTS`, for circuits you know. |
| `RACK_FEED_PHASE`, `RACK_FEED_SUPPLY`, `RACK_FEED_MAX_UTILIZATION` | `""` | `single-phase`/`three-phase`, `ac`/`dc`, and the share of a feed that may be drawn (e.g. `80`). Empty writes no field: NetBox's single-phase and AC, and 100 %. |
| `RACK_DRAW_DEFAULTS` | `""` | Draw per power port `rack_defaults` writes for hardware the library has no figure for, storage systems mostly, as `<role or device type>=<watts>`, comma-separated: `storage=550,unity-xt-380=400`. Take it from the data sheet. Used after the library's typical draw and before `RACK_DRAW_PERCENT`; empty writes none, and those devices are named in the report. |
| `RACK_DRAW_PERCENT` | `50` | What `rack_defaults` proposes as the draw of a device on a feed that no scan source reaches and no library entry gives a typical draw for: this share of its PSU rating, per port, under a comment calling it a guess. `0` proposes no guess and only names those devices. |
| `SCAN_RUNNER_TAG` | `$GITLAB_RUNNER_TAG` | Runner tag `idrac_scan` requests: one that reaches the BMCs and NetBox. |
| `SCAN_SOURCES` | `""` | Scan sources `idrac_scan` reads, comma-separated, as named in `collectors.yaml`. Empty: every scan source. The BMC credentials are the CI variables each source's `username_env` and `password_env` name; mask them. |
| `SCAN_DRY_RUN` | `false` | Exactly `"true"` makes `idrac_scan` write nothing to NetBox: the measured draw only goes into the merge request. |
| `COLLECT_SOURCES` | `""` | Collect sources `collect_proxmox` reads, comma-separated, as named in `collectors.yaml`. Empty: every collect source. Each source's token is the CI variable its `token_env` names (e.g. `PROXMOX_TOKEN`: `user@realm!tokenid=secret`, `PVEAuditor` on `/` is enough); mask it. |
| `DNS_REPO_URL`, `DNS_REPO_PATH`, `DNS_REPO_REF`, `DNS_REPO_TOKEN`, `DNS_REPO_USER` | unset, —, `main`, `CI_JOB_TOKEN`, `gitlab-ci-token` | For a dns source whose records live in another repository: `collect_proxmox` clones only `DNS_REPO_PATH` from `DNS_REPO_URL` at `DNS_REPO_REF` and exports its path as `DNS_SOURCE_FILE`; point the source's `path` at `${DNS_SOURCE_FILE}`. `DNS_REPO_TOKEN` needs `read_repository`; mask it. |
| `NETBOX_GITOPS_USER` | unset | NetBox account(s) the sync runs as, comma-separated, for `netbox_drift`. Unset, the job finds it by itself (whoever wrote the tag `gitops-state`). Set it where people also run a sync under their own account. |
| `NETBOX_DRIFT_IGNORE_USERS` | unset | Accounts of other automation whose changes `netbox_drift` does not take for a person's, comma-separated. |
| `NETBOX_DRIFT_SINCE` | unset | How far back `netbox_drift` reads the change log: `30d` or a date. Unset: everything NetBox kept. |
| `GITOPS_PUSH_TOKEN` | — | Required by `netbox_export`, `psu_defaults`, `rack_defaults`, `tidy_imports`, `idrac_scan`, `collect_proxmox` and `netbox_drift`: a project access token with `write_repository` and `api` scope, so they can push a branch and open a merge request. Mask it. |
| `GITOPS_PUSH_USER` | `gitlab-ci-token` | The user name the propose jobs push with, alongside `GITOPS_PUSH_TOKEN`. Any non-empty name works for a project access token. |
| `GITOPS_BOT_NAME`, `GITOPS_BOT_EMAIL` | `NetBox GitOps`, `gitops-bot@example.com` | Author of the propose jobs' commits. Set an address of your domain, e.g. the token's bot user's, so the commits are attributed. |
| `GITOPS_MR_TARGET` | the default branch | The branch the propose jobs' merge requests go into. |
| `EXPORT_BRANCH`, `PSU_BRANCH`, `RACK_BRANCH`, `SCAN_BRANCH`, `COLLECT_BRANCH`, `TIDY_BRANCH` | `chore/<job>-<pipeline>` | The branch each propose job pushes. Job variables, so a project variable of the same name replaces them; keep `${CI_PIPELINE_ID}` in it, or a second run reuses the branch of an unmerged first one. |
| `COVERAGE_THRESHOLD` | `65` | Minimum total statement coverage (%) for `go_test` over `./pkg/...`. Coverage there is ~79% (August 2026). A non-numeric or empty value fails the job rather than disabling the gate. |
| `GITLAB_RUNNER_TAG` | `docker` | Runner tag every job requests. |
| `GOLANG_IMAGE` | `golang:1.24` | Toolchain image for the `go_*` jobs. |
| `NETBOX_IMAGE` | `netboxcommunity/netbox:v4.6-3.3.0` | The `e2e` job's throwaway NetBox service. |
| `POSTGRES_IMAGE` | `postgres:16-alpine` | Its database service. |
| `REDIS_IMAGE` | `valkey/valkey:8-alpine` | Its cache service. |

The `RUN_*` comparisons are literal string matches: `"False"` does not skip
anything and `"True"` does not enable anything. The opt-outs (`RUN_TESTS`,
`RUN_QUALITY_CHECKS`, `RUN_VALIDATE`, `RUN_PLAN`) need exactly `"false"` to skip; the opt-in (`RUN_E2E`)
needs exactly `"true"` to run.

> **Precedence.** A variable set in the UI — project, group or instance level —
> outranks anything written in `.gitlab-ci.yml`, including a job's own
> `variables:` block. The `e2e` job
> therefore sets its NetBox target with a shell `export` instead: it wipes
> every `gitops`-tagged object between seeds, and a project `NETBOX_URL` would
> otherwise aim that at the real instance.

Build config, already set in `.gitlab-ci.yml` and not worth overriding:
`CGO_ENABLED=1` (required by the `-race` detector), `GOPATH`/`GOCACHE` under
`$CI_PROJECT_DIR`, and the module and build caches in the `cache:` block.

The end-to-end scripts additionally read `E2E_SEEDS`, `E2E_KEEP` and
`E2E_WORK` — see [`tests/e2e/README.md`](tests/e2e/README.md).

## Typical flow

1. Push a feature branch → tests, lint, build and `--dry-run` validate run.
2. Open an MR → `go_plan` produces a `plan-output.txt` artifact; review it:
   the objects it picked and why, the planned changes, and the "No longer
   declared" list for anything the MR removes from the YAML.
3. Merge to the default branch → trigger `go_apply` manually to deploy what
   changed.
4. To delete what was removed, or to bring back what somebody edited in
   NetBox, trigger `go_apply_full` — or let the schedule below do it.

### Change-based and full jobs

`go_plan` and `go_apply` look only at what changed in the YAML since the
commit NetBox was last synced to (see
[What a sync looks at](docs/USAGE.md#what-a-sync-looks-at)). That keeps them
short, and it is also what they leave out: they do not notice an edit made in
NetBox by hand, and they delete nothing. `go_plan_full` and `go_apply_full`
compare everything.

Five of the jobs set `GIT_DEPTH: "0"`: the comparison needs the commit NetBox
was last synced to, which a shallow clone may not contain. Without it the run
is a full one and says so. The two full jobs need the commit of the last
pruning run: without it `--prune` deletes nothing undeclared and says so.

The first `go_apply` after this pipeline is installed is a full sync (NetBox
has no record yet) and writes the record; so is the first one after a failed
apply, and after every change to the controller's own Go code.

### Building once

Most commits in a data repository only edit YAML. Two things keep such a
commit from paying for the controller's code:

- **`go_test`, `go_lint` and `ingest_check` run only when code changed**: a
  `.go` file, `go.mod`, `go.sum`, the `Makefile`, `.gitlab-ci.yml`, or
  anything under `tests/`, `example/` or `schema/`. `yaml_check` always runs;
  it is the check of the data. Scheduled and manually started pipelines, and
  the first push of a branch, run everything.
- **`REUSE_BUILD="true"` compiles once per code version.** `go_build`
  computes a key from every tracked Go file, the module files and the
  compiler. If the project's package registry (Deploy → Package registry)
  holds a binary under that key, the job downloads it; otherwise it compiles
  and stores the result. The later jobs see the same artifact either way.

  Because the key is made from the source, a stored binary is never older
  than the code: any change to a `.go` file is a new key. A reused binary
  keeps the `--version` stamp of the commit that built it, which is the
  commit in which the code last changed.

  If the registry cannot be reached or is disabled, the job says so and
  compiles; nothing fails.

  **Why it is off by default.** Every job in a project can upload a package,
  including a job on an unprotected branch. Protected and unprotected refs use
  separate package names, so nothing is shared by accident, but a person who
  can run pipelines could deliberately upload a binary under the protected
  name, and `go_apply` on main would then run it with the NetBox token.
  Enable `REUSE_BUILD` when everyone who can run a pipeline in the project is
  also trusted with what `go_apply` does, which is the usual case for a small
  infrastructure team.

  Stored binaries are about 12 MB each, one per code version. Old ones can be
  deleted under Deploy → Package registry at any time; the next pipeline
  builds again.

### The scheduled full sync

Create a pipeline schedule on the default branch (**Build → Pipeline
schedules**, e.g. nightly). It runs `go_plan_full`:

- With `NETBOX_SCHEDULED_APPLY` unset, the job **fails when NetBox differs
  from the YAML**, which notifies the schedule's owner. Read
  `plan-full-output.txt`, then click `go_apply_full` in that pipeline.
- With `NETBOX_SCHEDULED_APPLY="true"` (set it on the schedule or the
  project), `go_apply_full` runs by itself: hand edits are reverted and
  removed objects deleted every night, and the plan job only warns.

Without a schedule nothing is lost, but nothing is deleted and no drift is
corrected until somebody clicks `go_apply_full`.

### Validating branches that add new objects

`go_plan` runs `--dry-run` against live NetBox, so references are
resolved against what NetBox already contains. Objects a branch *declares* but
has not applied yet (the site/role/device-type for a brand-new device, etc.)
do not exist in NetBox during validation. The controller resolves such
references against the objects reconciled earlier in the *same* run, so a
branch that adds a new site **and** a device in it validates as a plan rather
than failing with `site ... not found`. A reference that is neither in NetBox
nor declared anywhere in the YAML is still reported as an error, so genuine
typos are caught before merge.

## Declaring PSUs

For an inventory that does not say which power supplies its machines have:

1. On the default branch, run the manual **`psu_defaults`** job. It runs
   `netbox-gitops psu --write` and opens a merge request from
   `chore/psu-defaults-<pipeline>` with the PSU bays on the device types, the
   PSU modules on the devices and the module types those install. It talks to
   neither NetBox nor a BMC, and passive hardware is left out.
2. Read the report in the job log (also `psu-report.txt` in the artifacts).
   Whatever was not known is a guess, and says so there and in a comment
   above the lines in the merge request: correct those you know better.
3. The merge request runs the usual checks; `go_plan` lists the module bays,
   modules and power ports the apply will create.
4. Merge, then run `go_apply`.

Run it again after adding servers: it adds only what is still missing, and a
run with nothing to add opens no merge request. Without `GITOPS_PUSH_TOKEN`
the change is kept as `psu-defaults.patch` in the job artifacts instead. See
[Adding PSUs step by step](docs/WRITING_YAML.md#adding-psus-step-by-step)
for what is written and how the guesses are made.

## Declaring rack power

NetBox shows a rack's power utilisation as the `allocated_draw` of the power
ports cabled to its feeds over what the feeds deliver. Two jobs fill in all
of it:

1. On the default branch, run the manual **`rack_defaults`** job. Set
   `RACK_FEED_WATTS` when you start it if your racks are not supplied with
   15000 W per feed. In one merge request from `chore/rack-power-<pipeline>`
   it writes:
   - the PSUs the devices lack (`psu --write`, as `psu_defaults` does);
   - a `power:` block (power panel, feeds A and B, 230 V, the watts) in
     every rack file without one, and where each device's power ports go:
     in a rack with PDUs, the PDUs on the feeds in turn and every other
     device behind them (`power.pdus`); in a rack without, every device
     with PSUs on the feeds (`power.feeds`);
   - a draw on every device on a feed that declares none and that no scan
     source in `collectors.yaml` reaches: the typical draw its type has in
     the library, else `RACK_DRAW_DEFAULTS` for its type or role, else
     `RACK_DRAW_PERCENT` of its PSU rating, marked as a guess. Devices a
     scan source reaches are left to step 3.

   Storage systems are included. A chassis gets the library's PSU bays and
   the PSU `definitions/power_defaults.yaml` names for it; the shipped file
   has one for the PowerScale / Isilon A300, carrying Dell's figures for the
   chassis. Storage with no entry there gets a power port per bay; add an
   entry, or set `RACK_DRAW_DEFAULTS` (e.g. `storage=550`) from its data
   sheet. See [Power defaults](docs/WRITING_YAML.md#power-defaults).
2. Correct the racks you know to differ in the merge request. The values are
   a starting point, written under a comment that says so. `go_plan` lists
   the power panels, power feeds and cables the apply will create. Merge,
   then run `go_apply`.
3. Run **`idrac_scan`** (next section) for the servers a scan source
   reaches. Until it has run, those servers count as 0 W and their racks
   show too little.

Run `rack_defaults` again after adding racks or servers: it adds only what is
still missing. Without `GITOPS_PUSH_TOKEN` the change is kept as
`rack-power.patch` in the job artifacts. See
[Rack power](docs/WRITING_YAML.md#rack-power).

## Measuring the power draw

1. Name the scan sources in `collectors.yaml` (see
   [docs/INGEST.md](docs/INGEST.md)) and set the CI variables their
   `username_env` and `password_env` name, masked.
2. On the default branch, run the manual **`idrac_scan`** job. Set
   `SCAN_RUNNER_TAG` to a runner that reaches the BMCs and NetBox, and
   `SCAN_SOURCES` to scan only some sources. Sources only another runner
   reaches get a job of their own that extends `idrac_scan` (an example is
   in the job's comment in `.gitlab-ci.yml`). It runs
   `netbox-gitops scan --write-power`: the `hw_` fields and the draw go to
   NetBox right away (not with `SCAN_DRY_RUN="true"`), and a merge request
   from `chore/scan-power-<job>-<pipeline>` adds
   `power: { maximum_draw, allocated_draw }` to every scanned device that
   declares no draw.
3. Merge it: from then on the YAML owns the draw of those devices and the
   sync sets it. A later run proposes nothing for them and only lists where
   the measurement differs from what the YAML declares.

Without `GITOPS_PUSH_TOKEN` the change is kept as `scan-power.patch` in the
job artifacts. See
[Proposing the draw for the YAML](docs/INGEST.md#proposing-the-draw-for-the-yaml).

## Adopting existing objects

For a NetBox that was filled in by hand before this repository existed:

1. On the default branch, run the manual **`netbox_export`** job (optionally
   with `EXPORT_SITES`). It opens a merge request from `chore/netbox-export`.
   Its log and artifacts hold the export report: what NetBox holds that the
   YAML cannot carry. Read it.
2. The merge request runs the usual checks. In `go_plan`'s `plan-output.txt`
   the adopted objects show up as **updates that add the `gitops` tag**, and
   nothing else should change. A create or a delete there is worth stopping
   for.
3. Merge, then run `go_apply`. From now on those objects are managed: removing
   one from the YAML deletes it at the next `go_apply_full` (pruning is on; a
   change-based `go_apply` deletes nothing).
4. Run `netbox_export` again for the next site; it skips what is declared, and
   says "Nothing to export" once everything is.

Between exporting and applying, a change someone makes to an exported object
in the NetBox UI is overwritten by the apply with the exported value. Re-run
`netbox_export` (each run opens a branch and merge request of its own; close
the stale one) if the merge request sits for a while, and after adoption make changes through the
YAML: the next apply reverts UI edits of any field the YAML declares.

Why the job uses `git add -f`: `.gitignore` lists `/definitions/` and
`/inventory/*`. Files already tracked stay tracked — an export that adds to one shows up
as a change — but the new files it writes are skipped by a plain `git add`. If you
export locally instead (`./netbox-gitops export`), add them with
`git add -f definitions/ inventory/`.

## GitHub Actions jobs

| Job | Runs |
|-----|------|
| `lint` | `make lint` — `gofmt -l`, `go vet ./...`, and the SPDX header check |
| `test` | `go test ./... -race` with the `COVERAGE_THRESHOLD` gate (65%), uploads `coverage.out` |
| `data` | `go run ./cmd/yamlcheck` — YAML syntax, typed models, cross-object lint |
| `ingest` | `tests/e2e/ingest.sh` — the fact-ingestion path end to end; needs no NetBox |
| `build` | `make build`, then `--version` to show the stamped metadata |

The end-to-end suite is deliberately absent: it needs a NetBox to talk to. Run
it with `make e2e` against a disposable instance, or enable the GitLab `e2e`
job with `RUN_E2E=true`.

## Local equivalents

```bash
go test ./pkg/... -race        # tests
go vet ./... && go fmt ./...   # lint
go run ./cmd/yamlcheck         # YAML syntax + models + cross-object lint
go run ./cmd/yamlcheck --strict  # ... failing on warnings too
go build -o netbox-gitops ./cmd/netbox-gitops/
./netbox-gitops --dry-run      # validate / plan

# What collect_proxmox does, without opening a merge request
./netbox-gitops collect --dry-run
```
