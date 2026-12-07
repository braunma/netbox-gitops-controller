# Configuration reference

Every setting this project reads, in one place: the credentials, the CLI flags
of every command, the collector source configuration, the GitLab CI/CD
variables, and the knobs the end-to-end suite honours.

Every entry below has been exercised against a real NetBox 4.6.7 — see
[How this was verified](#how-this-was-verified) at the end.

## How a setting is resolved

For the controller's configuration, later beats earlier:

1. a built-in default,
2. the `.env` file (or whatever `--config` names),
3. the process environment,
4. a command-line flag.

The file never overwrites something already exported, so a CI runner's
variables are not shadowed by a `.env` that happens to be checked out. Copy
[`.env.example`](../.env.example) to `.env` to start.

```bash
cp .env.example .env      # then fill in NETBOX_URL and NETBOX_TOKEN
```

## Credentials and connection

| Variable | Required | Default | What it does |
|---|---|---|---|
| `NETBOX_URL` | yes | — | Base URL of the NetBox instance, without a trailing `/api`. Missing it stops the run before any request. |
| `NETBOX_TOKEN` | yes | — | API token. A v1 token (40 hex characters) is sent as `Authorization: Token`, a v2 token (`nbt_<key>.<secret>`, NetBox 4.5+) as `Authorization: Bearer`. The format is detected from the prefix; nothing needs configuring. |
| `IGNORE_SSL_ERRORS` | no | unset (certificates **are** verified) | Skips TLS certificate verification, for a lab NetBox behind a self-signed certificate. Accepts `true`, `1`, `yes`, `on` (case-insensitive). Every run that sets it prints a warning naming the variable. |
| `NETBOX_PAGE_SIZE` | no | `1000` | Objects requested per page of a list. NetBox caps it at its own `MAX_PAGE_SIZE` (1000 by default) and links the next page, so a value above the server's limit costs requests, not results. Lower it only if pages of large lists come close to the 30-second request timeout. Must be a whole number of at least 1; anything else stops the run before any request. |

> Certificate verification is on unless you turn it off. If you reach a NetBox
> whose certificate does not validate, the error says so — do not reach for
> `IGNORE_SSL_ERRORS` on a production instance to make it go away.

`collect` reads none of the three. They never contact NetBox; the
credentials they need are the read-only ones for the systems being scanned, and
those are named in [`collectors.yaml`](#collectorsyaml). `scan` needs both: the
NetBox variables above and the BMC credentials its sources name.

## `netbox-gitops`

### Choosing what runs

| Flag | Default | What it does |
|---|---|---|
| `--dry-run` | off | Plans without writing. Every run ends with `Plan: N to create, N to update, N to delete, N unchanged, N kept`. |
| `--full` | off | Reconciles everything the YAML declares. Without it, a run in a git checkout is change-based: only what changed since the commit NetBox was last synced to (recorded in the tag `gitops-state`) is reconciled. See [What a sync looks at](USAGE.md#what-a-sync-looks-at) for the cases that are full anyway. |
| `--changed-since <commit>` | the recorded commit | Compares against the commit you name instead of the one NetBox has on record. Not combinable with `--full` or the four scope flags below. |
| `--verbose` | off | Prints a line for everything the sync looks at: what is loaded, each derived value and cable path, and every object found unchanged. Without it the output is the scope, the changes, the warnings and the summary. `validate` always prints derived values. |
| `--only <phases>` | all phases | Comma-separated or repeated: `foundation`, `network`, `device-types`, `devices`, `virtualization`. Selected phases always run in dependency order regardless of the order you list them. An unknown phase is rejected by name. |
| `--site <slug>` | — | Restricts the **device and virtualization** phases to one site. Foundation and network objects are still reconciled in full. |
| `--device <name>` | — | Restricts device reconciliation to a single device. |
| `--vm <name>` | — | Restricts VM reconciliation to a single VM. |
| `--prune` | off | Deletes the objects with the `gitops` tag that a merged commit removed from the YAML, or that `deletions.yaml` lists. Any other undeclared one (never declared, or declared only in an ignored file) is kept and reported as `not deleted`, counted as kept in the summary; `drift --write` proposes it for the YAML. Untagged objects are never touched. Refused in combination with `--site`/`--device`/`--vm`, because a filtered run cannot tell an out-of-scope object from an orphan. Only a full sync deletes: a change-based one lists what is no longer declared and leaves it for the next `--full --prune`. |

> Skipped phases are not validated. `--only devices` assumes the sites, roles
> and device types it references already exist in NetBox; it does not create
> them, and fails naming the first thing it could not resolve.

### Choosing what it reads

| Flag | Environment | Default | What it does |
|---|---|---|---|
| `--data-dir <dir>` | — | `.` | Directory holding `definitions/` and `inventory/`. **A directory you name explicitly must contain `definitions/`** — if it does not, the run fails rather than falling back, so a typo cannot apply the example dataset to your NetBox. The fallback to `example/` applies only when the flag is absent. |
| `--config <file>` | — | `.env` | `KEY=value` file read into the environment. `#` comments, blank lines, `export ` prefixes and quoted values are all understood. A missing default `.env` is fine; a missing file you named explicitly is an error. |
| `--devicetype-library <dir>` | `DEVICETYPE_LIBRARY` | `<data-dir>/definitions/device_type_library` | Root of a community-format device type library. The flag beats the environment, which beats the conventional path. A root that does not exist is skipped, not an error. |
| `--moduletype-library <dir>` | `MODULETYPE_LIBRARY` | `<data-dir>/definitions/module_type_library` | Same, for the `module-types/` tree. |
| `--ignore-file <glob>` | `IGNORED_FILES` (comma-separated) | `_*.yaml`, `_*.yml` | Filename globs to park. Matched against the filename only, not the path. Every skipped file is logged. An invalid glob fails at startup. |
| `--include-ignored-files` | — | off | Loads parked files anyway. |

### Reporting

| Flag | Default | What it does |
|---|---|---|
| `--output <format>` | `text` | `text` or `json`. `json` prints the plan to stdout and moves all logging to stderr, so the plan can be piped. Any other value is rejected. |
| `--detailed-exitcode` | off | Exit `0` when already in sync, `2` when changes are pending or were applied, or when `--prune` kept a managed object the YAML no longer declares (a kept object is a difference too: delete it with `deletions.yaml` or declare it again), `1` on error — the `terraform plan` convention, so a scheduled `--dry-run` becomes a drift monitor. |
| `--version` | — | Prints the version, commit and build date stamped at link time. |

### `netbox-gitops validate`

Checks the YAML against the live instance without writing: every value the
repository sets for a NetBox choice field is compared with what that instance
offers in its OPTIONS response, string lengths against the same source, and
references the repository does not declare itself are looked up.

```bash
./netbox-gitops validate                    # against $NETBOX_URL
./netbox-gitops validate --data-dir example
```

| Flag | Default | What it does |
|---|---|---|
| `--skip-references` | off | Checks values only, making no existence queries. For a large instance, or a token that may not read every endpoint. |

It inherits `--config`, `--data-dir`, `--devicetype-library`,
`--moduletype-library`, `--ignore-file` and `--include-ignored-files` from the
root command. Exit `0` when everything is accepted, `1` when it is not.

Where the three checks sit: `yamlcheck` needs no NetBox and answers "is this
repository coherent"; `validate` needs one and answers "will this instance
accept these values"; `--dry-run` needs one and answers "what would change".

### `netbox-gitops export`

Reads the live instance and writes every object the repository does not
declare yet as YAML, so that the next sync adopts it. Only GET requests are
made. See [Adopting what NetBox already holds](ADOPTING.md).

```bash
./netbox-gitops export --dry-run
./netbox-gitops export --site berlin-dc --site hamburg-dc
```

| Flag | Default | What it does |
|---|---|---|
| `--out <dir>` | the data directory | Where the `definitions/` and `inventory/` files are written. |
| `--site <slug>` | every site | Only export objects at these sites (comma-separated or repeated). Tags, roles, types and the other shared definitions are always exported. |
| `--force` | off | Overwrite files that already exist; only accepted with `--out` pointing outside the data directory. Without it, an existing file is added to at the end of its list, or — where that is not safe — kept, with the export written next to it (`<name>-2.yaml`); see [ADOPTING.md](ADOPTING.md). |
| `--dry-run` | off | List the files and the report, and write nothing. |
| `--all` | off | Also write what the repository already declares: a reference export of everything NetBox holds, to compare the YAML against. Needs `--out` outside `definitions/` and `inventory/`. Not for merging. |
| `--detailed-exitcode` | off | Exit `2` when there was something to export, `0` when the repository already declares everything. What the `netbox_export` CI job uses to decide whether to open a merge request. |

It inherits `--config`, `--data-dir`, `--devicetype-library` and
`--moduletype-library` from the root command. Unlike the sync, it does not
fall back to `example/` when the data directory holds no `definitions/`, and
it reads parked (`_*.yaml`) files regardless of `--ignore-file`: an object
declared only in a parked file counts as declared. Exit `0` on success, `1`
when the repository's YAML does not load or NetBox cannot be read.

In GitLab the manual `netbox_export` job runs it and opens the merge request;
`EXPORT_SITES` sets `--site`. See [`CI_CD.md`](../CI_CD.md#adopting-existing-objects).

### `netbox-gitops drift`

Reads NetBox's change log for what people changed by hand and reports every
change the YAML does not hold. Only GET requests are made. See
[Drift](DRIFT.md).

```bash
./netbox-gitops drift
./netbox-gitops drift --write --summary drift-report.md
```

| Flag | Default | What it does |
|---|---|---|
| `--write` | off | Write the changes into the files that declare the objects. Every edited file is loaded back and checked; a change that does not read back is taken out again and reported. |
| `--since <30d\|date>` | `$NETBOX_DRIFT_SINCE`, else everything NetBox kept | How far back the change log is read. |
| `--controller-user <name>` | `$NETBOX_GITOPS_USER`, else whoever wrote the tag `gitops-state` | The NetBox account(s) the sync runs as (comma-separated or repeated). Their changes are never drift. |
| `--ignore-user <name>` | `$NETBOX_DRIFT_IGNORE_USERS` | Accounts of other automation whose changes are not a person's. |
| `--output <text\|json>` | `text` | `json` prints the findings to stdout and moves logs to stderr. |
| `--summary <file>` | — | Also write the report as Markdown: the description of the merge request. |
| `--detailed-exitcode` | off | Exit `2` when there is drift, `0` when there is none. |
| `--verbose` | off | Also print what is being read. |

It inherits `--config`, `--data-dir`, `--ignore-file`, `--devicetype-library`
and `--moduletype-library` from the root command. Exit `1` when the YAML does
not load, the controller's account is not known, or NetBox cannot be read
completely — nothing is reported or written then. `NETBOX_TOKEN` needs read
access only.

In GitLab the `netbox_drift` job runs it and keeps one merge request with
the result. See [`CI_CD.md`](../CI_CD.md).

### `netbox-gitops collect`

Reads the collect sources in `collectors.yaml` (Proxmox, dns), matches what
they report against the declared inventory, writes YAML and prints a summary.

**It does not talk to NetBox.** It needs no `NETBOX_URL` and no `NETBOX_TOKEN`;
its only effect is changed files in this repository. See
[`INGEST.md`](INGEST.md).

```bash
./netbox-gitops collect --dry-run                              # print the diffs, write nothing
./netbox-gitops collect --source pve-prod
```

| Flag | Default | What it does |
|---|---|---|
| `--dry-run` | off | Prints a unified diff of every file that would change and writes nothing — not even the `inventory/discovered/` directory. |
| `--output <format>` | `text` | `text` or `json`. `json` prints the change list (summary, per-file action, the keys written) to stdout and moves all logging to stderr. Any other value is rejected. |
| `--detailed-exitcode` | off | Exit `2` when the repository would change, `0` when it already says what the scan found, `1` on error. This is how a CI job decides whether to open a merge request. It reports the change under `--dry-run` too. |

| Flag | Environment | Default | What it does |
|---|---|---|---|
| `--collectors-config <file>` | `COLLECTORS_CONFIG` | `<data-dir>/collectors.yaml` | The source configuration. The flag beats the environment, which beats the conventional path. A missing file is an error naming the path, not a run that scans nothing. |
| `--source <name>` | — | every configured source | Comma-separated or repeated. A name that matches nothing is an error listing what *is* configured. Each source is planned and applied on its own, so one unreachable source does not discard what the others found — the run still exits non-zero. |

It inherits `--config`, `--data-dir`, `--ignore-file` and
`--include-ignored-files` from the root command. `--ignore-file` affects only
*which files the reconciler would apply*: collect always reads parked files, or
it would generate a second copy of a machine somebody has already started
documenting.

### `netbox-gitops scan`

Scans the BMCs of declared devices and writes their hardware facts to NetBox as
`hw_` custom fields, and the draw of their power ports — the one route that
does not pass through the YAML. The
hosts are the addresses the inventory declares; see
[`INGEST.md`](INGEST.md#hardware-facts-straight-to-netbox-scan) for what it
writes and what it never touches.

```bash
./netbox-gitops scan --dry-run              # scan and compare, write nothing
./netbox-gitops scan                        # every source of type idrac
./netbox-gitops scan --source idrac-ceph    # one source
```

| Flag | Environment | Default | What it does |
|---|---|---|---|
| `--dry-run` | — | off | Scans the BMCs and reads NetBox, prints every field that would change, writes nothing. |
| `--source <name>` | — | every scan source | Comma-separated or repeated. Naming a source `collect` reads is an error. Sources that are not selected still take part in the overlap check. |
| `--collectors-config <file>` | `COLLECTORS_CONFIG` | `<data-dir>/collectors.yaml` | The source configuration, shared with `collect`. |
| `--custom-field-prefix <prefix>` | — | `hw_` | The prefix of the custom fields a scan owns. Nothing outside it is ever written. |
| `--power-draw` | — | on | Sets `maximum_draw` and `allocated_draw` on the power ports of every scanned device whose YAML declares no draw (a `power:` block with only `feeds` declares none), from the PSUs the BMC reports. `--power-draw=false` leaves power ports alone. |
| `--write-power` | — | off | Also writes the derived draw into the inventory YAML: `power: { maximum_draw, allocated_draw }` into the entry of each scanned device that declares no draw, or the two fields into the `power:` block it has, under a comment. A device that declares a draw is not changed; the run says where the measurement differs. Not stopped by `--dry-run`. See [Proposing the draw for the YAML](INGEST.md#proposing-the-draw-for-the-yaml). |
| `--library <dir>` | `LIBRARY_CLONE` | none | A clone of the community device type library, looked up for PSU parts the repository has no module type for, so the suggested `modules:` line names the library's module type instead of `TODO`. Nothing from it is synced. |
| `--strict` | — | off | Exit `1` when a selected host could not be scanned or a selected device is missing in NetBox. Without it those are warnings and the run exits `0`. |

Exit `1` also means: the YAML does not load, two sources select the same
device, a credential variable is unset, no `hw_` custom field is declared for
devices, or NetBox refused a write.

### `netbox-gitops psu`

Says which PSU declarations the YAML lacks and prints the lines to add. It
reads the YAML only: no NetBox, no BMC, no credentials. See
[`WRITING_YAML.md`](WRITING_YAML.md#adding-psus-step-by-step) for the flow it
is part of.

```bash
./netbox-gitops psu                                         # what is missing
./netbox-gitops psu --library ../devicetype-library         # ... with defaults from the library
./netbox-gitops psu --library ../devicetype-library --write # ... and add them to the device type files
```

| Flag | Environment | Default | What it does |
|---|---|---|---|
| `--library <dir>` | `LIBRARY_CLONE` | none | A clone of [devicetype-library](https://github.com/netbox-community/devicetype-library): the directory holding `device-types/` and `module-types/`. Only the manufacturers of the device types in use are read. It is a reference: unlike `--devicetype-library` and `--moduletype-library`, nothing in it becomes part of the dataset or reaches NetBox. |
| `--write` | — | off | Writes what is missing into the YAML, by inserting lines; nothing that is there is rewritten. **Device types:** the PSU bays or power ports the library has, into the type's file under `definitions/device_types/` (two PSU bays as a guess for a model the library has nothing on). **Devices:** the `modules:` lines for empty PSU bays, into the inventory file's `defaults:` when every device of the file lacks the same lines, else into each device; the module type is what the type's other devices install, or a guess. **Module types:** each PSU module type a device installs and the repository does not declare, copied from the library into `definitions/module_type_library/<Manufacturer>/` (or wherever `--moduletype-library` points); a PSU the library lacks but `definitions/power_defaults.yaml` declares is written to `definitions/module_types/psu-guessed.yaml`. Every guess is marked as one in the output and in a comment above the lines. A file whose layout cannot take the lines is named and left alone. Review with `git diff`. |

It exits `0` whatever it finds, and `1` when the YAML does not load or the
library is not a clone.

### `netbox-gitops rackpower`

Names the racks without a `power:` block and the devices with PSUs that do
not say which feeds they are on, and prints the line each lacks. It reads the
YAML only. See [`WRITING_YAML.md`](WRITING_YAML.md#rack-power) for what the
sync makes of the lines.

```bash
./netbox-gitops rackpower                        # what is missing
./netbox-gitops rackpower --watts 15000          # ... with the wattage filled in
./netbox-gitops rackpower --watts 15000 --write  # ... and add the lines to the YAML
```

| Flag | Environment | Default | Description |
|---|---|---|---|
| `--watts` | — | — | What each feed of a rack without a `power:` block delivers. This or `--amperage` is required by `--write` when a rack lacks the block; without either the proposal says `watts: TODO`. |
| `--amperage` | — | — | The rating of each feed of those racks in amperes, instead of `--watts`. |
| `--voltage` | — | `230` | Voltage written for those racks. |
| `--phase` | — | not written | `single-phase` or `three-phase`. Left out, NetBox makes the feed single-phase. |
| `--supply` | — | not written | `ac` or `dc`. Left out, NetBox makes the feed AC. A DC feed is single-phase. |
| `--max-utilization` | — | not written | Share of each feed that may be drawn, in percent: `80` for the usual derating of a breaker. Left out, 100. |
| `--feeds` | — | `A,B` | Feed names written for those racks. |
| `--panel` | — | the rack's site | Power panel name written for those racks. |
| `--library` | `LIBRARY_CLONE` | — | A clone of the community device type library: the typical draw and the PSU ratings of its entries. |
| `--draw-percent` | — | `50` | Share of the PSU rating proposed as the draw of a device on a feed that no scan reaches and nothing else gives a draw; `0` proposes none. |
| `--draw-default` | — | — | `<role or device type>=<watts per port>`, repeatable or comma-separated: the draw of hardware the library gives no figure for, from its data sheet. |
| `--write` | — | off | Inserts the missing `power:` lines: into a file's `defaults:` when every rack (or device) of the file lacks the same line, else into each entry. Nothing that is there is rewritten; an entry that cannot take the line is named. Review with `git diff`. |

### `collectors.yaml`

Read by `collect` and `scan`. Each entry under `sources:` configures one source. No secret
is ever written here — the file names the *environment variable* holding the
token — so it is safe to commit. A key this parser does not recognise is an
error naming the key: a mistyped `verify_tsl: false` that was silently dropped
would leave you believing verification is off when it is on.

```yaml
sources:
  - name: pve-prod
    type: proxmox
    url: https://pve.example.com:8006
    token_env: PROXMOX_TOKEN
    verify_tls: true
    cluster: berlin-prod-cluster
```

| Key | Required | Default | What it does |
|---|---|---|---|
| `name` | yes | — | Identifies the source in logs, in `--source`, in the run summary and in the path of any file generated from it. Must be unique and must not contain a path separator. |
| `type` | yes | — | Selects the collector: `proxmox` or `dns` (read by `collect`; `dns` keys below) or `idrac` (read by `scan`, keys below). An unknown type is an error listing the ones that exist. |
| `url` | yes | — | The source's API base URL, e.g. `https://pve.example.com:8006`. |
| `token_env` | yes | — | The **name** of the environment variable holding the token, never the token. For Proxmox that variable holds `user@realm!tokenid=secret`; `PVEAuditor` on `/` is enough, since every request is a GET. An unset variable is an error naming the variable. |
| `verify_tls` | no | `true` | `false` skips TLS certificate verification for this source only, and logs a warning naming the source on every run — the same bargain `IGNORE_SSL_ERRORS` strikes for the NetBox client. |
| `timeout_seconds` | no | `30` | Bounds a single API request. A whole scan may take longer: one request per guest is made to read its NICs. |
| `cluster` | no | — | The NetBox cluster the source's guests belong to. Proxmox reports no name a NetBox cluster can be matched on, so it is declared rather than guessed. Guests from a source without one are written to a *parked* file, since a VM needs a cluster or a site. |

A source of type `dns` reads a file instead of an API, so it takes `name`,
`type` and these instead of `url`, `token_env`, `cluster`, `verify_tls` and
`timeout_seconds`. What it writes is in
[INGEST.md](INGEST.md#dns-names).

```yaml
sources:
  - name: dns-ansible
    type: dns
    path: ../ansible/dns/zones.yml
```

| Key | Required | Default | What it does |
|---|---|---|---|
| `path` | yes | — | The file to read. A relative path is relative to the directory of `collectors.yaml`, so the file reads the same whichever directory the command runs from. `$VAR` and `${VAR}` are replaced from the environment, so a file in another repository can sit in a different place on a CI runner and on your machine (`path: ${DNS_SOURCE_FILE}`); a variable that is empty or unset is an error naming it, raised when that source is read: `scan` and a `collect --source` of another source do not need it. |
| `format` | no | `records` | The layout of the file. `records`: zones, each with a list of `name`/`type`/`value` records. `bind_zones`: an Ansible variables file with a `bind_zones` list, each zone with its `hosts` (`name`, `ip`, `ipv6`). See [docs/INGEST.md](INGEST.md#dns-names). |

A source of type `idrac` takes `name`, `type`, `verify_tls` and
`timeout_seconds` as above, and these instead of `url`, `token_env` and
`cluster`. A key of the other kind is an error, not ignored.

```yaml
sources:
  - name: idrac-ceph
    type: idrac
    username_env: IDRAC_CEPH_USER
    password_env: IDRAC_CEPH_PASS
    targets: inventory
    interface: idrac
    select: { tags: ["ceph"] }
```

| Key | Required | Default | What it does |
|---|---|---|---|
| `username_env`, `password_env` | yes | — | The **names** of the environment variables holding the BMC credentials. An unset one is an error naming it, before any host is contacted. A read-only iDRAC user is enough. |
| `targets` | yes | — | `inventory`, the only value: the hosts are the addresses the selected devices declare on `interface`. |
| `interface` | yes | — | The device interface whose address is scanned, e.g. `idrac`. Declared rather than assumed, so the file says which port a scan talks to. |
| `select` | no | every device with an address on `interface` | Narrows the source: `site`, `rack`, `role`, `tags` (a list; the device must carry all) and `prefix` (a CIDR the scanned address must fall into). Every key that is set must match. A device selected by two sources is an error. |
| `port` | no | `443` | The HTTPS port of the BMC. |
| `concurrency` | no | `5` | Hosts scanned at once, 1–50. |
| `timeout_seconds` | no | `30` | Bounds a single Redfish request. A host takes one request per processor, DIMM slot and drive. |

## `yamlcheck`

Validates a data directory without contacting NetBox: YAML syntax, then the
typed models, then the cross-object checks in `pkg/lint`.

```bash
go run ./cmd/yamlcheck                  # definitions/, inventory/ and example/
go run ./cmd/yamlcheck path/to/data-dir # a directory holding definitions/ or inventory/
```

| Flag | Default | What it does |
|---|---|---|
| `-strict` | off | Treats warnings as failures. For a repository that declares everything it references. |
| `-allow-undeclared-refs` | off | Reports a reference to an object this repository does not declare as a warning instead of an error. For a partial adoption where some objects are managed elsewhere. |
| `-no-lint` | off | Syntax and model validation only, skipping the cross-object checks. |
| `-warnings` | `true` | `-warnings=false` prints errors only. |

The full list of checks is in
[Checking the YAML](CHECKS.md#checking-the-yaml-before-it-reaches-netbox).

## GitLab CI/CD variables

Set these under **Settings → CI/CD → Variables**, or per run under **Run
pipeline**. Two things are true of all of them:

- **Comparisons are case-sensitive and exact.** `RUN_TESTS="False"` does *not*
  skip tests, and `RUN_E2E="True"` does *not* enable the end-to-end job. Use
  lowercase `true`/`false`.
- **A project variable outranks anything in `.gitlab-ci.yml`**, job-level
  values included. That is why the `e2e` job pins its NetBox target with a
  shell `export` rather than a `variables:` entry: your project's `NETBOX_URL`
  would otherwise redirect a suite that deletes every managed object.

### What the pipeline needs from you

| Variable | Required for | Notes |
|---|---|---|
| `NETBOX_URL` | `go_validate`, `go_plan`, `go_apply` | The instance those jobs plan and apply against. |
| `NETBOX_TOKEN` | the same jobs | Mask it. Protect it if only protected branches should apply. |
| `GITLAB_RUNNER_TAG` | every job | Runner tag, default `docker`. Must be a plain value — a variable reference here cannot be expanded further. |

### Turning jobs on and off

| Variable | Default | Effect |
|---|---|---|
| `RUN_TESTS` | `true` | `false` skips `go_test`. |
| `RUN_QUALITY_CHECKS` | `true` | `false` skips `go_lint`, `yaml_check` and `ingest_check`. |
| `RUN_VALIDATE` | `true` | `false` skips `go_validate`. |
| `RUN_PLAN` | `true` | `false` skips `go_plan`, the merge request's preview of what `go_apply` will do. |
| `RUN_E2E` | `false` | Exactly `true` enables `e2e`. Needs a Docker-executor runner that can pull the three service images. |
| `NETBOX_PRUNE` | `true` | Exactly `false` drops `--prune` from `go_plan`, `go_plan_full`, `go_apply` and `go_apply_full`. Otherwise the plans list, and `go_apply_full` deletes, every `gitops`-tagged object a merged commit removed from the YAML or `deletions.yaml` lists; one never declared is kept and reported. |
| `COVERAGE_THRESHOLD` | `65` (from the Makefile) | Minimum total statement coverage. `go_test` runs `make coverage`, which measures `./...` and enforces the bar; setting this variable overrides the Makefile's default. A non-numeric or empty value fails the job rather than disabling the gate. |

### Collecting facts

`collect_proxmox` runs `netbox-gitops collect` by hand and opens a merge
request; it never runs on a push or a schedule. See
[CI_CD.md](../CI_CD.md#variables) for its variables (`COLLECT_SOURCES`, the
`DNS_REPO_*` fetch) and `GITOPS_PUSH_TOKEN`. It holds no NetBox token.

### Images

| Variable | Default |
|---|---|
| `GOLANG_IMAGE` | `golang:1.24` |
| `NETBOX_IMAGE` | `netboxcommunity/netbox:v4.6-3.3.0` |
| `POSTGRES_IMAGE` | `postgres:16-alpine` |
| `REDIS_IMAGE` | `valkey/valkey:8-alpine` |

Mirror the last three into your own registry when running on-prem; they are
pulled only by the `e2e` job.

## End-to-end suite

Honoured by `tests/e2e/*.sh`, and by `make e2e`:

| Variable | Default | What it does |
|---|---|---|
| `NETBOX_URL`, `NETBOX_TOKEN` | — | Required. **Never point these at production**: the suite deletes every `gitops`-tagged object between seeds. |
| `E2E_SEEDS` | `1 2 3` | Space-separated generator seeds for `run.sh`. A failure reproduces from the same seed. |
| `E2E_KEEP` | `0` | `1` keeps the work directory for inspection. A failing run keeps it regardless and prints the path. |
| `E2E_WORK` | a temp dir | Where the binary, datasets and logs are written. |

`tests/e2e/provision-local.sh` builds a throwaway NetBox from source and takes
`NETBOX_VERSION` (default `v4.6.7`), `NETBOX_ROOT` (`/opt/netbox`),
`NETBOX_PORT` (`8000`) and `NETBOX_E2E_TOKEN`.

## GitHub Actions

`.gitlab-ci.yml` is the pipeline of record: it is the only one that plans and
applies against a real NetBox, and the only one that runs the end-to-end suite.

`.github/workflows/ci.yml` is the gate for wherever the code is reviewed. It
runs on every push and pull request and needs no configuration:
format/vet/licence headers, `make coverage` (the same target GitLab calls, so
the two cannot measure different things), `yamlcheck`, and a build. It never
touches a NetBox, so no credentials are involved.

## How this was verified

The tables above are not a description of intent. Each entry was exercised
against NetBox 4.6.7 built from source:

- **Credentials, `.env`, TLS, libraries, ignore patterns, filters, output,
  exit codes, prune** — driven through the built binary and checked against
  what NetBox actually held afterwards.
- **`yamlcheck` flags** — driven against fixture data directories, asserting
  exit codes and output.
- **`collect` flags and `collectors.yaml`** — driven against fixture
  data directories and a recorded Proxmox API, asserting the files written, the
  exit codes and that `--dry-run` writes nothing.
- **GitLab rules** — read against GitLab's documented variable precedence, with
  the shell logic (the coverage gate) executed directly.
- **The properties the sample data relies on** — asserted by
  `tests/e2e/repo-data.sh` on every e2e run.
- **The whole ingestion path** — asserted by `tests/e2e/ingest.sh` on every
  branch, against a fake Proxmox and a dns file.

Unit tests cover the parsing and resolution rules that have edge cases:
`internal/dotenv` (quoting, comments, precedence), `resolveDataDir` (the
explicit-directory rule), and `pkg/lint`.
