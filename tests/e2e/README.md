# End-to-end tests

These drive the built binary against a **real NetBox** and assert the
properties that unit tests with an in-memory fake cannot see.

That distinction is not theoretical. Every defect these tests were written for
was invisible to the unit suite, because a fake echoes back whatever you send
it and therefore always agrees with you. A real NetBox does not: it drops
fields it does not recognise, rejects blank values the schema calls optional,
renames fields between releases while still accepting the old ones, and
returns objects in shapes the payload never used.

## What is asserted

For each generated dataset:

1. **Model validation** — `yamlcheck` accepts the data.
2. **Dry-run plans without writing** — `--dry-run` against an empty NetBox
   succeeds and creates no objects.
3. **Apply succeeds.**
4. **A second apply has nothing to do** — `0 created, 0 updated, 0 deleted`.
   This is the invariant that matters most and the one that kept breaking.
5. **Drift detection agrees** — `--dry-run --detailed-exitcode` exits `0` on a
   converged instance.
6. **Pruning a converged instance deletes nothing.**

Then, once: an object the controller does not manage (no `gitops` tag)
**survives** a prune that removes everything else.

## The one that needs no NetBox

`ingest.sh` is the odd one out and deliberately so. It walks the `collect`
path — an unknown guest becoming generated YAML, adopting it, DNS names on
what Proxmox found, a re-run changing nothing — against a fake Proxmox it
starts itself and a dns file.

It needs **no NetBox, no credentials and no network**, because that is exactly
the claim it exists to make: nothing on the ingestion path can reach NetBox.
So it runs in the ordinary quality-check jobs on every branch, not behind
`RUN_E2E`.

```bash
make e2e-ingest
```

## Which NetBox they run against

Every script that writes to NetBox sources `tests/e2e/guard.sh` first. They
create and prune every `gitops`-tagged object, so they refuse to run (exit 2,
before any request) unless the host of `NETBOX_URL` is `127.0.0.1`,
`localhost` or `::1`. For a disposable NetBox elsewhere, such as the GitLab
e2e job's service container, set `E2E_ALLOW_REMOTE_NETBOX=yes` explicitly:

```bash
E2E_ALLOW_REMOTE_NETBOX=yes NETBOX_URL=http://netbox:8080 tests/e2e/run.sh
```

## The three scripts

| Script | Data | What it proves |
|---|---|---|
| `run.sh` | randomly generated (`gen.py`) | the controller handles inventories it has never seen |
| `rename.sh` | purpose-built fixtures | correcting an identity edits the object instead of duplicating it |
| `changed.sh` | the example data in a git repository of its own | a change-based sync picks what changed and its dependents, leaves drift and deletions to `--full`, and falls back to a full sync whenever the recorded commit cannot be trusted |
| `ipam.sh` | purpose-built fixtures and a few hand-made objects | every IPAM kind through its lifecycle: created with its references in one run, converged, renamed in place, edited by a change-based sync, drift left by one and reverted by `--full`, removals only listed by a change-based `--prune`, kept by `--only devices`, deleted by `--full --prune`, hand-made objects surviving every prune and adopted by `export` with nothing but the tag |
| `tags.sh` | purpose-built fixtures: a server with a PSU module, a PDU, a chassis | every object of a managed device carries the `gitops` tag, including the components NetBox creates untagged from templates (power ports and outlets, console ports, module and device bays, template interfaces); a component that lost the tag gets it back and keeps hand-made tags; no prune takes a template component; a removed module is pruned and its bay stays |
| `power.sh` | purpose-built fixtures | rack power: one panel and the feeds sized to the declared watts, one cable per feed ending on every power port it supplies, a device's own draw keeping the feeds of `defaults`, converged, ports moved when a device's feeds change, a port cabled to a PDU outlet by hand left alone and surviving a prune, and feeds, panel and cables deleted by `--full --prune` once the YAML no longer declares them |
| `pdu.sh` | purpose-built fixtures with no power declared | the chain the `rack_defaults` job proposes: `rackpower --write` writes the rack's feeds, the PDUs on them in turn and the servers behind the PDUs; the sync puts each PDU inlet on its feed and each PSU on a free outlet, clears the inlet's copied rating, converges, moves a server from the feeds behind the PDUs, and prunes it all. With `NETBOX_MANAGE` set to a command running NetBox's `manage.py`, it also asserts the rack utilisation NetBox itself computes |
| `repo-data.sh` | this repository's own `definitions/` + `inventory/` | the sample data converges, and the conventions it is written in hold |
| `scan.sh` | purpose-built fixtures and a fake iDRAC it starts itself | `scan` writes only declared `hw_` fields, each source uses its own credentials, a sync afterwards has nothing to do |
| `drift.sh` | the example data plus a switch file written for it (defaults, a port range, the short forms, German comments), and a second NetBox account | `drift` reports exactly what the second account edited and nothing the controller wrote; tells a hand edit from a YAML change that is not applied yet, and a field both sides changed is a conflict; changed-and-changed-back, unchanged saves, undeclared custom fields and reordered tags are no drift; `--write` puts every change where it belongs (one port out of a range, an override of a default, a moved address, a rename), keeps comments, and leaves a repository that passes `yamlcheck`; after it the full plan undoes nothing and the next run reports nothing; deletions and undeclared objects are reported and never decided; what is at stake comes from the plan of a sync, so a device type set by hand and a declared cable pulled by hand are reported with the file that declares them, and a cable label the YAML has no word on is not at stake; a read that fails reports nothing |
| `export.sh` | a NetBox seeded through the API, no `gitops` tag | `export` + apply adopts everything and changes no field of any object |

`export.sh` makes the claim of `netbox-gitops export` directly: it fills a
NetBox "by hand" (devices with LAGs, VLANs, IPs and modules, cables, a patch
panel, VMs, clusters, tags on everything), snapshots **every field of every
object**, exports, checks the YAML, plans, applies, snapshots again and
compares. The only differences allowed are the `gitops` tag being added (and
created, on a NetBox the controller never wrote to). It also asserts that the
plan holds nothing but tag updates, that a second dry-run and a second export
have nothing to do, and that what the export reports as left out stays
unmanaged.

It seeds untagged objects and deletes **every** object when it is done, so it
refuses to start unless NetBox is empty — nothing in any endpoint it cleans
up. It is therefore not part of `make e2e`; it runs first in the CI job, and
on its own with `make e2e-export`.

`export-more.sh` asserts the same on more data, and is not part of `make e2e`
because it takes a while (about an hour against a single-threaded
`runserver`):

- **variety** — each seed in `E2E_EXPORT_SEEDS` (default 1–10) is generated by
  `gen.py`, applied by the controller, and then has the `gitops` tag taken off
  every object: a hand-made NetBox in every shape the controller produces
  (chassis with blades, patch panel paths, modules, power ports, both device
  type formats). It checks that nothing is managed before the export.
- **volume** — `E2E_EXPORT_SCALE` servers per site (default 100) at four
  sites, created in bulk through the API: LAGs, VLANs, addresses, GPU modules,
  cables straight to a switch and through two patch panels, a VM per server.
  That is about 7,600 objects.

```bash
make e2e-export-more
E2E_EXPORT_SEEDS="" E2E_EXPORT_SCALE=250 ./tests/e2e/export-more.sh   # volume only
```

`tidy.sh` tests `netbox-gitops tidy` the same way, from the other side: a
build from before the layout change (`E2E_OLD_REV`, or a binary in
`E2E_OLD_BIN`) exports into `imported*.yaml`, the result is adopted and given
rack power lines, then tidied. The sync after that must have nothing to do
and leave every field of every object as it was, an export must find nothing
undeclared, and no `imported` file may be left. Same datasets on a smaller
scale (`E2E_TIDY_SEEDS`, default 1–3; `E2E_TIDY_SCALE`, default 20 servers per
site). It needs an empty NetBox like the other two.

```bash
./tests/e2e/tidy.sh
```

`repo-data.sh` is a different claim from the other two. The sample inventory
leans on conventions whose failure mode is silent: a cable declared on one end
only either wires both ends or quietly wires none; an interface listed without
a `type` either matches a template port or creates a second, typeless one
beside it; a device type slug that matches no definition skips the device with
a warning and exits 0. So beyond the six properties above it asserts the
objects NetBox actually ends up holding — the cable's far end, the child device
in its bay, the interface count against the device type's templates, the
switch port's VLAN, the primary IP.

## The data

`gen.py` generates random but valid Dell inventories from a seed — PowerEdge
R640/R650/R660/R740/R750/R7615/XE9680, PowerSwitch S4148F/S5248F/S5232F/
N3248TE, an MX7000 chassis with MX750c sleds, and a patch panel with cabling.
It varies counts, names, rack placement, declaration order and which optional
fields are present.

Device types are split at random between the two supported formats — the
native list form under `definitions/device_types/`, and the community device
type library layout under `definitions/device_type_library/Dell/` — so both
loader paths and their merge run on every seed.

Seeds are deterministic: a failure reproduces with the same `E2E_SEEDS`.
An optional third argument scales the racks, devices, patch panel ports and
VMs (`gen.py DIR 1 30` is about 400 devices); without it the output is
unchanged.

## The benchmark

`bench.sh` is not part of `make e2e`: it asserts nothing about behaviour, it
measures what a sync costs (decision D11 in `docs/ARCHITECTURE.md`). For one
binary and one generated dataset it runs an initial sync, a converged `--full`,
a converged `--dry-run --full`, one device edited in a git commit with a
change-based run and the same with `--full`, and prints the requests (split
into list GETs, single GETs and writes when NetBox's request log is readable)
and wall seconds of each:

```bash
BIN=./netbox-gitops DATASET=1:30 make bench
```

It cleans up as `run.sh` does: every `gitops`-tagged object is pruned before and
after.

## Running them

### In CI (GitLab)

The `e2e` job runs NetBox, PostgreSQL and Redis as CI services. It is opt-in:

```
RUN_E2E=true
```

Set it per-pipeline or as a project variable. The job needs a **Docker
executor** and the three images in `NETBOX_IMAGE`, `POSTGRES_IMAGE` and
`REDIS_IMAGE` — override those to point at your own registry mirror when
running on-prem.

`FF_NETWORK_PER_BUILD: "true"` is set on the job and is required: without it
the service containers share no network and NetBox cannot reach its database.

### Against any disposable NetBox

The harness only needs a URL and a token, so it also runs against a staging
instance:

```bash
export NETBOX_URL=https://netbox-staging.internal
export NETBOX_TOKEN=...            # v1 or v2 (nbt_<key>.<secret>)
make e2e                           # all three scripts
make e2e-repo                      # this repository's own data only
```

**Never point this at production.** It creates objects and prunes everything
carrying the `gitops` tag between seeds.

### On a machine with no container runtime

`provision-local.sh` installs PostgreSQL, Redis and NetBox from source, then
prints the URL and token to export. Useful on a workstation or a
shell-executor runner:

```bash
make e2e-local
```

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `NETBOX_URL` | — | Base URL of the target NetBox (required) |
| `NETBOX_TOKEN` | — | API token, v1 or v2 (required) |
| `E2E_SEEDS` | `1 2 3` | Space-separated generator seeds |
| `E2E_KEEP` | `0` | Set to `1` to keep the generated data and logs |
| `E2E_WORK` | temp dir | Where datasets, logs and the binary are written |

## API tokens

NetBox 4.5 introduced "v2" tokens, sent as `Authorization: Bearer
nbt_<key>.<secret>`; older "v1" tokens are sent as `Authorization: Token
<key>`. The controller picks the header from the token's own prefix, so either
works with no extra configuration.

This matters for the CI job: the official NetBox container's bootstrap only
ever creates a v2 token, and only when `API_TOKEN_PEPPER_1`,
`SUPERUSER_API_KEY` and `SUPERUSER_API_TOKEN` are all set — which is why the
job sets all three and assembles `NETBOX_TOKEN` from the key and secret.
NetBox 4.7 removes v1 tokens entirely.
