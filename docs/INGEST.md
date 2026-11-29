# Fact ingestion

The rest of this project runs one way: YAML is the desired state, a merge
request changes it, a reconciler applies it to NetBox. This document is about
the other direction — how facts discovered *about* running infrastructure get
into that YAML in the first place.

The short version: they get in by being written into the repository and
reviewed like anything else.

```
  Proxmox API  ─┐
                ├─→  discovery.Snapshot  →  match  →  YAML changes  →  MR  →  merge  →  sync  →  NetBox
  iDRAC scan   ─┘
```

## The one rule

**Nothing on the discovery side writes to NetBox.** Not the collectors, not the
ingest adapters, not the YAML writer. `pkg/ingest` holds no NetBox client and
has no way to acquire one; its entire effect on the world is a set of changed
files in this repository.

That is not caution for its own sake. A fact that reaches NetBox without
passing a merge request has not been reviewed by anybody, and the whole value
of documenting infrastructure in git is that somebody looked at the change. The
sibling `idrac-netbox-importer` has a direct-to-NetBox mode; this project
deliberately does not use it, and consumes its JSON instead.

The corollaries hold everywhere:

- ingest **never deletes** an object from the YAML — a machine that stopped
  answering is a fact for a human to interpret, not a deletion. The single
  exception loses nothing: a block in a *generated* file is removed once you
  declare that object in a file of your own (see
  [Adopting a discovered object](#adopting-a-discovered-object));
- ingest **never removes a key it did not write**.

### The one exception: `scan`

Hardware facts read from a BMC can also be written **straight to NetBox**, with
`netbox-gitops scan`. That is a second route on purpose, not a loophole in the
first: a CPU count is not a decision anybody reviews, the BMC is its source,
and one scan refills it if NetBox were ever lost. Putting it through a merge
request adds a diff every night and protects nothing.

The route is narrow enough that it cannot collide with the reconciler; see
[Hardware facts straight to NetBox](#hardware-facts-straight-to-netbox-scan).
Everything else in this document — Proxmox guests, the idrac-json document,
unknown machines — still reaches NetBox only through the YAML.

## Several sources, one model

| Source | Command | How it gets its facts |
|---|---|---|
| Proxmox VE | `netbox-gitops collect` | A compiled-in collector reads `/api2/json` with GETs only. |
| DNS zone data | `netbox-gitops collect` | A `dns` source reads a file of records, e.g. from an Ansible repository that feeds BIND. See [DNS names](#dns-names). |
| Dell iDRAC | `netbox-gitops ingest --format idrac-json` | Reads the JSON document written by `idrac-inventory -output json`. |

All of them produce a `discovery.Snapshot` (`pkg/discovery`), and everything after
that point is source-agnostic. Adding a third source means writing one adapter,
not touching the pipeline — see [Adding a source](#adding-a-source).

Within one `collect` run the sources are planned and applied in configuration
order, and that order is the precedence: when two sources write different
values to the same key of the same declared object, the later one wins and the
run warns about the conflict instead of letting the override pass silently.
Across runs the most recent scan wins, and the merge request diff is the
record of what it overrode.

### The idrac-json contract

The document is the sibling project's `-output json`: a `servers` array and a
`stats` block. The parser (`pkg/ingestfmt/idracjson`) reproduces the same
derivations the importer makes for its own NetBox custom fields — core count
from the first socket, memory type and speed from the first *populated* DIMM,
the storage summary grouped by capacity — so a device documented through either
path reads identically.

It is deliberately forgiving of that contract:

- a server entry carrying an `error` is skipped and reported by name; a BMC
  that was down during a scan must not stop the other fifty being documented;
- an unknown `schema_version` warns rather than failing, so an importer upgrade
  cannot break every ingest pipeline at once;
- a `stats` block that disagrees with the entries is reported, because that is
  what a truncated artifact looks like.

## Adding a source

Two very different cases hide behind that sentence, with very different costs.

### A new source of an existing fact kind

OpenStack reporting its guests with the same whitelisted keys as Proxmox,
another BMC vendor reporting device hardware: write **one adapter producing a
`discovery.Snapshot`, and nothing else changes** — matching, the whitelist,
the writers and the review gate are already there. Where the adapter lives
depends on how the facts arrive:

- a **compiled-in collector** that fetches the snapshot itself lives in
  `pkg/collectors`, registers its `type:` in that package's registry, and is
  configured as a source in `collectors.yaml`;
- an **external document format** handed to `ingest` lives in
  `pkg/ingestfmt/<name>` and becomes a new `--format` value.

### A new fact kind

Facts about a kind of object the pipeline does not write yet — interface-level
facts such as observed MACs, or IP-level facts such as a DNS name — are more
than an adapter. The per-kind shape of the pipeline is deliberate (matching,
whitelist and editing are written out for devices and for VMs rather than
genericized), so a new kind is added by extending each touch point additively:

- a new slice on `discovery.Snapshot`, or new fields on a kind it already has;
- a matching rule in `pkg/ingest/match.go` that resolves the discovered object
  against the declared inventory — never a guess, same bargain as the rest;
- a whitelist entry in `pkg/ingest/whitelist.go` naming the keys the fact may
  write;
- rendering in the generated and parked writers, where the kind can appear in
  a file ingest creates;
- custom-field definitions in `definitions/custom_fields/` if the fact is
  stored in one;
- a row in the key table under
  [What a collector may write](#what-a-collector-may-write);
- an assertion in `tests/e2e/ingest.sh` proving the fact lands.

The first use of this recipe is `dns_name` on an IP address, fed by a DNS
source — see [DNS names](#dns-names): `Snapshot.DNSRecords`, address matching
in `pkg/ingest/dns.go`, and the nested `ip:` edit in `pkg/ingest/edit.go`.
NIC data is collected into `discovery.NIC` today (the Proxmox collector fills
each VM's `interfaces`, and generated and parked files render what was seen)
but is **not yet written to declared objects**; interface MACs are the next
extension.

## What a collector may write

**The whitelist is the heart of this design.** It lives in one place in code
(`pkg/ingest/whitelist.go`) and is the complete list of what a machine may say
about itself:

| Object | Keys |
|---|---|
| Device | `serial`, `asset_tag`, and `custom_fields:` entries with the `hw_` prefix |
| Virtual machine | `vcpus`, `memory`, `disk`, `status`, `vmid` |
| IP address on a declared interface (device or VM), or in `definitions/ip_addresses` | `dns_name`, written by a `dns` source only |

The `hw_` custom fields, in the order they are written:

| Field | Type | Fact |
|---|---|---|
| `hw_cpu_count` | Integer | Installed processors |
| `hw_cpu_model` | Text | Processor model name |
| `hw_cpu_cores` | Integer | Physical cores per socket |
| `hw_ram_total_gb` | Integer | Installed memory, GB |
| `hw_ram_slots_total` | Integer | Memory slots the machine has |
| `hw_ram_slots_used` | Integer | Memory slots populated |
| `hw_ram_slots_available` | Integer | Memory slots still free |
| `hw_memory_type` | Text | DDR4, DDR5, … |
| `hw_memory_speed_mhz` | Integer | Operating memory speed |
| `hw_disk_count` | Integer | Installed drives |
| `hw_storage_summary` | Text | Drives grouped by capacity, e.g. `2x894GB, 16x14901GB` |
| `hw_storage_total_tb` | Text | Total raw storage, two decimals |
| `hw_gpu_count` | Integer | Installed GPUs and accelerators; `0` when there are none. Written by `scan` only |
| `hw_gpu_model` | Text | GPUs grouped by model, e.g. `3× Tesla T4`. Written by `scan` only |
| `hw_gpu_memory_gb` | Integer | Memory of all GPUs together, where the controller reports it. Written by `scan` only |
| `hw_bios_version` | Text | System firmware version |
| `hw_power_state` | Text | `On` / `Off` at the last scan |
| `hw_power_consumed_watts` | Integer | Power draw at the last scan |
| `hw_power_peak_watts` | Integer | Highest draw the controller has recorded |
| `hw_psu_count` | Integer | Installed power supplies |
| `hw_psu_capacity_watts` | Integer | Rating of one installed power supply |
| `hw_last_inventory` | Text | RFC 3339 timestamp of the last successful scan |

The prefix is configurable with `--custom-field-prefix`; nothing outside it is
ever created, updated or reordered, so a custom field another team maintains on
the same device is untouched.

**Everything else is human-owned and never written by a machine:** names,
sites, racks, positions, faces, roles, device types, cabling, links, tags,
tenants, platforms, descriptions. The line is what a machine can *observe about
itself*. A serial is burned into the hardware. Where the machine stands and
what it is for are decisions people make, and no scan is entitled to an opinion
about them.

The definitions a fresh NetBox needs for these fields ship in
`example/definitions/custom_fields/custom_fields.yaml`. Copy them into your
private `definitions/custom_fields/` — the reconciler creates them in the
foundation phase, before anything sets a value into one.

If you forget, `yamlcheck` says so before anything is applied:

```
✗ device srv-01: custom field "hw_cpu_count" is not declared in this
  repository (unknown-custom-field)
```

which is a better place to find out than a `400` partway through an apply.

## Facts are written into the file you wrote

For an object this repository already declares, the facts are written **into
the existing hand-written file, at that object's block**. Not into a shadow
file, not into a sidecar.

```diff
   - name: "srv-01"
     position: 10 # lowest rack unit
-    serial: "OLD-SERIAL"
+    serial: "CN7792048K0042"
+    asset_tag: "7XKQ2M3"
+    custom_fields:
+      hw_cpu_count: 1
+      hw_cpu_model: "AMD EPYC 9354P 32-Core Processor"
```

That diff is the review gate. A fact that contradicts a declared value shows up
as a change to that line, and **merging it is what makes the fact the truth**.
If the scanned serial is wrong, you reject the merge request and go fix the
machine — you do not argue with the file.

Mechanically, the editing is text surgery guided by the parsed YAML nodes,
never a re-encode of the document: re-encoding loses blank lines and re-flows
anything spaced by hand, which would turn a one-line fact update into a
whole-file diff and destroy the review gate entirely. Comments, key order,
quoting style and every untouched byte survive. Afterwards the rewritten file
is re-parsed and checked against what was intended; if it does not match, the
file is **not written** and the run reports why.

Two properties follow, and both are covered by golden-file tests:

- a fact equal to what the YAML already says writes nothing, so **re-running on
  unchanged input produces a zero diff**;
- a file whose values cannot be located and replaced safely is abandoned whole,
  with an error naming the object and the key. A partially rewritten inventory
  file is far worse than an unwritten one.

## Objects the repository has never heard of

Discovered objects that match nothing in the repository are written as new
files under `inventory/discovered/`, which mirrors the hand-written split so
the reconciler picks them up with no special case:

```text
inventory/
├── hardware/{active,passive}/     # yours
├── virtual/                       # yours
└── discovered/
    ├── virtual/<source>/<cluster>.yaml    # complete, appliable
    └── hardware/<source>/_<serial>.yaml   # parked skeletons
```

**Unknown VMs** become complete, appliable YAML — one file per cluster, sorted,
with a fixed key order, and no timestamp anywhere in the header so the file is
byte-identical on unchanged input. A NIC with one address is written with
`ip:`, one with several (a dual-stack container) with `ips:`, in the order the
source reported them.

**Unknown physical machines** become *parked* skeletons: the filename starts
with an underscore, which is this repository's existing parking convention, so
the loader skips them and says it did. They are parked because a scan reaches a
BMC over the network and **cannot know** which site the machine stands in,
which rack, which unit, which way it faces, what role it plays or which device
type it is. Guessing any of those would put a plausible fiction into NetBox.

The skeleton carries everything the scan does know — the name guess, serial,
asset tag, `hw_*` fields, and the NICs it saw as comments — and explicit `TODO`
markers for everything it does not:

```yaml
- name: "mystery-box" # TODO: the name this device should carry in NetBox
  site: "TODO" # TODO
  role: "TODO" # TODO
  device_type: "TODO" # TODO — the scan reports the model as PowerEdge R7615
  rack: "TODO" # TODO
  position: 0 # TODO: lowest rack unit the chassis occupies
  face: "front" # TODO: front or rear
  serial: "UNKNOWN-42"
```

Every run names the parked files in its summary, because a file nobody notices
is a file nobody finishes.

### Finishing a skeleton

1. Fill in the `TODO` fields.
2. Drop the leading underscore, or move the block into the file for its rack.
3. `go run ./cmd/yamlcheck definitions inventory` — an unfinished skeleton
   fails it loudly (`site "TODO" is not declared in this repository`).
4. Open the merge request. The next sync creates the device in NetBox.

From then on the machine is declared, so later scans **match it and refresh its
facts in place** rather than writing a second copy. That holds even while the
file is still parked: a skeleton stays current until somebody finishes it.

## Adopting a discovered object

A generated file is an ordinary inventory file: it is applied to NetBox like
any other, and the facts of the objects in it are refreshed there in place. To
take an object over, **declare it in a file of your own** — you do not have to
edit the generated file at all. The next run sees two declarations of one
object, keeps yours, and removes the block from the generated file. If that
empties the file, the file is deleted.

That is the only circumstance in which anything is ever removed from the YAML,
and it loses nothing: every object it takes out is, by definition, declared
somewhere else. In particular **an object that stops answering is never
removed.** A machine missing from a scan may have been decommissioned, or its
BMC may be unplugged; which of those it is, is a fact for a person to
interpret, not a deletion to apply.

One combination is refused rather than half-applied: a single file that has
both new facts to write and an adopted object to remove in the same run. Both
rewrites are computed from the same original line numbers, so applying them
together would corrupt the file. The run says so and writes neither; merge what
it did write and run it again.

## How a discovered object is matched

Devices, in order — the first rule that finds exactly one candidate wins:

1. **the management address it was scanned on**, against a declared interface
   carrying that address (an interface whose name reads like a management port
   — `idrac`, `ilo`, `ipmi`, `bmc`, `mgmt`, `oob`, `cimc` — breaks a tie);
2. **serial**;
3. **service tag**, against the declared `asset_tag`;
4. **name** (a BMC's fully qualified name also matches the short name in YAML).

The address goes first because it is not a claim the machine makes about
itself: it is how the scan reached *this* machine and not another one.

VMs: name **and** cluster; then name alone if it is unique.

**Any rule that matches more than one declaration is an error listing the
candidates and their `file:line`** — never a guess. This is the same bargain
`rename_from` strikes elsewhere in this project. Writing an observed serial
into the wrong device's block would be a quiet, plausible corruption of the
inventory, and no heuristic is worth that. Two scanned machines resolving to
one declaration is the same error seen from the other side.

Every object the repository declares **anywhere** is matched — including in
parked files, and including in files a previous run generated. That is what
keeps one machine from being declared twice.

## Volatile metrics and churn

`hw_power_consumed_watts`, `hw_power_state` and `hw_last_inventory` change on
essentially every scan. They are written to git like any other fact, and the
consequence is accepted deliberately: **every scheduled scan produces a diff.**

How often that happens is a property of your CI schedule, not of this tool. A
nightly scan gives you one merge request a night with a readable power history
in the file's git log. An hourly one gives you twenty-four, which nobody will
read. Pick the interval you will actually review; if you want the inventory
facts without the churn, the honest options are to scan less often or to stop
declaring the volatile fields in `definitions/custom_fields/`. Or take hardware
facts out of git altogether and let [`scan`](#hardware-facts-straight-to-netbox-scan)
write them to NetBox directly.

## Hardware facts straight to NetBox (`scan`)

```
  inventory YAML ──→ which hosts ──→ iDRAC (Redfish, GET only) ──→ hw_ custom fields in NetBox
```

`scan` reads the sources of type `idrac` in `collectors.yaml`. There is no host
list and no address range: **the hosts a source scans are the addresses the
inventory declares** on the interface the source names.

```yaml
sources:
  - name: idrac-ceph
    type: idrac
    username_env: IDRAC_CEPH_USER # names the variable, never the value
    password_env: IDRAC_CEPH_PASS
    targets: inventory            # the only value: scan what the YAML declares
    interface: idrac              # the address on each device's `idrac` interface
    select: { tags: ["ceph"] }    # only devices carrying this tag

  - name: idrac-playground
    type: idrac
    username_env: IDRAC_PLAY_USER
    password_env: IDRAC_PLAY_PASS
    targets: inventory
    interface: idrac
    select: { site: "playground" }
```

Because the address came from a device's own block, the result belongs to that
device. Nothing is matched by serial or hostname, and a scan cannot write to
the wrong machine.

**One source per group of machines that shares credentials and network reach.**
`select` picks devices by what the YAML already says about them — `site`,
`rack`, `role`, `tags` (all must be carried) and `prefix` (a CIDR the scanned
address falls into). Every key that is set must match.

- A device two sources select is an **error before anything is scanned**: each
  source carries its own credentials, and no machine should be sent the wrong
  password.
- A device that declares an address on a scanned interface and that no source
  selects is listed as a warning. It is a gap, not a failure.
- `--source` runs one source, so each can run on the runner that reaches its
  management network, with only its own credentials in that job.

### What a scan writes, and what it never does

| | |
|---|---|
| Written | The draw of the device's power ports (`maximum_draw`, `allocated_draw`), unless the YAML declares `power:` for the device; see [Power draw on the power ports](#power-draw-on-the-power-ports). `--power-draw=false` turns it off. |
| Written | Custom fields with the `hw_` prefix (`--custom-field-prefix`), **and only the ones `definitions/custom_fields/` declares for `dcim.device`**. Declaring a field is what switches it on; a fact with no declared field is left out and named in the summary. Do not want the power draw in NetBox? Do not declare `hw_power_consumed_watts`. |
| Never written | `serial`, `asset_tag`, the name, and every custom field outside the prefix. |
| Never created | Devices. A device NetBox does not hold yet is reported (`not in NetBox yet; run the sync first`) and skipped. Power ports neither: the sync creates them from the device type. |
| Left to the YAML | A `hw_` field a device sets under `custom_fields:` in the YAML. The YAML owns it, the scan says so and does not write it — the next sync would write the YAML value back anyway. |

The sync, for its part, only enforces the custom fields the YAML sets and
leaves every other custom field on a device alone. So **keep `hw_` values out
of the YAML** and the two never touch the same field: a sync after a scan has
nothing to do.

### Power draw on the power ports

Besides the `hw_` fields, a scan sets the draw of each power port of the
device, which is what NetBox adds up per PDU and power feed:

| Port field | Derived from |
|---|---|
| `maximum_draw` | the rating of one installed PSU (`PowerSupplies[].PowerCapacityWatts`) |
| `allocated_draw` | the highest draw the iDRAC recorded (`MaxConsumedWatts`, the current draw when there is none), divided by the PSUs of one feed and rounded up to 10 W, never above `maximum_draw` |

The supplies are taken to be split evenly over two feeds, which is how Dell
servers are cabled for redundancy: with two PSUs each port carries the whole
server, with six (3+3) each carries a third. That is the load one feed has to
take when the other fails. An odd number of supplies above one (2+1) does not
split evenly, so no `allocated_draw` is derived and the scan says so; declare
it in the device's `power:` block. Every power port of the device gets the same
values; a PSU count that differs from the number of ports in NetBox is
reported, because then the device type does not match the machine.

```
✓ srv-01: PSU1 maximum_draw 1100 → 1400; PSU1 allocated_draw (unset) → 660; …
```

The ports have to exist: they come with the PSU modules a server installs, or
from `power_ports` on its device type (see
[Power draw](WRITING_YAML.md#power-draw)). A scanned device without any is
reported and its draw is not written.

**The YAML wins.** A device that declares `power:` owns both fields, and the
scan does not write them — the next sync would write the YAML values back
anyway. Without that block the sync never touches a draw NetBox already
holds, so the scanned values survive every sync, the same bargain the `hw_`
fields strike. The peak is the iDRAC's own record since its counter was last
reset, so it changes rarely and the ports do not churn from scan to scan.

### PSU parts

The iDRAC also reports each PSU's slot, Dell part number, description and
serial. Where the device type has `PSU-<slot>` bays, a scan compares them with
the PSU modules the YAML installs. It writes nothing: which PSU a server holds
is the YAML's to say.

A server that installs no module in a bay with a PSU gets the lines to add,
naming the module type when the repository has one for that part:

```
srv-01: the BMC reports PSUs the YAML does not install. Add to the device's modules:
    - { name: "PSU-1", module_type: "7DWXY", serial: "CN1797283R0ABC" } # 07DWXYA02, PWR SPLY,1400W,RDNT
    - { name: "PSU-2", module_type: "TODO", serial: "CN1797283R0ABD" } # 01CW9GA05, PWR SPLY,1100W — no module type for it in this repository; copy the file for 1CW9G from devicetype-library module-types/Dell/ into definitions/module_type_library/Dell/
```

With `--library <clone of devicetype-library>` a part the repository has no
module type for is looked up there, and the line names the library's module
type; `netbox-gitops psu --library <clone> --write` then copies its file in
(see [Adding PSUs step by step](WRITING_YAML.md#adding-psus-step-by-step)).

A declared module that is a different part, or sits in a bay the iDRAC
reports empty or does not list, is a mismatch, reported the way a serial is:

```
⚠ srv-01: PSU-2 MISMATCH — the YAML installs 0CMPGMA03, the BMC reports part 07DWXYA02 (PWR SPLY,1400W,RDNT). Nothing was changed; correct the YAML or check the machine.
```

Parts are matched on Dell's five-character part number, so the iDRAC's
`07DWXYA02` matches a module type named `7DWXY` as well as one named
`07DWXYA01` (another revision of the same part; an exact match is suggested
first). The leading zero and the revision are each optional. Only module
types of manufacturer Dell (also declared as "Dell EMC" or "Dell Inc.") take
part. A module type whose model and part number are not Dell part numbers is
not compared, and a reported part that is not shaped like one is named
instead of being passed over.

### Serial and service tag are compared, not written

The BMC reports a serial number and a service tag; the YAML declares `serial`
and `asset_tag`. A scan compares them and changes neither:

```
⚠ srv-b: serial MISMATCH — the YAML declares "TYPO-B", the BMC at 192.0.2.12
  reports "SERIAL-B". Nothing was changed; correct the YAML or check the machine.
```

A mismatch is a typo or swapped hardware, and which of the two is for a human
to say. Where the YAML declares none, the reported value is printed so it can
be copied in.

### When a BMC does not answer

A host that cannot be reached, or rejects the credentials, is reported by name
and does not stop the others; the run still exits `0`, because a BMC being down
should not turn a nightly pipeline red. `--strict` makes it exit `1` instead,
for when it should.

A BMC that answers for the system but not for one part (the power readings on
an older firmware, say) is scanned as far as it goes. The facts of the missing
part are not written, so the values NetBox already holds stay in place rather
than being zeroed.

### Running it

```bash
netbox-gitops scan --dry-run            # scan and compare, write nothing
netbox-gitops scan                      # every idrac source
netbox-gitops scan --source idrac-ceph  # one source, e.g. on its own runner
```

`scan` needs `NETBOX_URL` and `NETBOX_TOKEN`, the credential variables the
selected sources name, and network reach to both NetBox and the BMCs. Every
request it sends to a BMC is a GET, so a read-only iDRAC user is enough.

`collect` skips sources of type `idrac`, and `scan` reads nothing else: each
source type belongs to exactly one command, so a `collectors.yaml` holding both
kinds is fine.

## DNS names

A `dns` source reads the names a DNS zone gives to addresses and writes them as
`dns_name` onto the `ip:` of the interfaces this repository declares. It is
meant for a setup where the zones live somewhere else — an Ansible repository
whose group_vars render BIND's zone files, say — and NetBox should show the
same names without anyone typing them twice.

```yaml
# collectors.yaml
sources:
  - name: pve-prod                 # first: VMs, NICs and their addresses
    type: proxmox
    url: https://pve.example.com:8006
    token_env: PROXMOX_TOKEN
    cluster: berlin-prod-cluster
  - name: dns-ansible              # then: the names of those addresses
    type: dns
    path: ../ansible/dns/zones.yml # relative to this file
    format: records                # the default
```

The repository is re-read between sources, so a DNS source listed after
Proxmox names the addresses of guests Proxmox wrote in the same run. Under
`--dry-run` nothing is written, so a guest Proxmox finds for the first time
gets its name on the first real run instead.

A name is written onto a declared address and nowhere else:

- **Matched by address.** `10.0.100.21` in DNS matches an interface declaring
  `10.0.100.21/24` under `ip` or as one of its `ips`, on a device or a VM, in
  a hand-written, generated or parked file, or an address on no interface in
  `definitions/ip_addresses` (a VIP gets its name there). A dual-stack
  interface gets each address its own name, from its A and AAAA records. The
  prefix length and the VRF are not compared; DNS has neither.
- **Undeclared addresses are reported, never created.** A name says nothing
  about which machine holds the address or where it stands. The run lists them
  (all of them with `--output json`).
- **One name per address.** NetBox's `dns_name` holds one. With several names
  for one address, the PTR record decides; with several names and no PTR, or
  with two PTRs, nothing is written and the run says why.
- **An address declared twice is left alone** and reported, because one of the
  two declarations is a mistake.
- **A missing record removes nothing.** An address with no name in DNS keeps
  the `dns_name` it has.
- Only A, AAAA and PTR records are read. CNAME, MX, TXT and the rest have
  nothing in this model to attach to and are counted as ignored.

The short `ip:` form is expanded where a name is added, with the address token
kept exactly as written:

```diff
     - name: "eth0"
-      ip: "10.0.100.21/24" # front end
+      ip: # front end
+        address: "10.0.100.21/24"
+        dns_name: "web-01.example.com"
```

An `ips` entry in the short form becomes a mapping the same way
(`- "10.0.100.21/24"` → `- address: "10.0.100.21/24"` plus `dns_name`). An
interface whose addresses the block does not spell out itself (they come from
the file's defaults or the device type), or an address in flow style
(`ip: { address: ... }`, `ips: [ ... ]`), is skipped with the reason rather
than rewritten.

### The `records` format

The default format: zones,
each with records written the way a zone file writes them. A name ending in a
dot is absolute, `@` is the zone, anything else is relative to the zone. A PTR
record's owner name is decoded into its address (`in-addr.arpa` and
`ip6.arpa`; classless RFC 2317 names are refused), and its target must end in
a dot: a relative one would be relative to the reverse zone, which names no
host.

```yaml
zones:
  - name: example.com
    records:
      - { name: web-01, type: A, value: 10.0.100.21 }
      - { name: www, type: CNAME, value: web-01 }      # ignored
  - name: 100.0.10.in-addr.arpa
    records:
      - { name: "21", type: PTR, value: web-01.example.com. }
```

A record that should name an address and cannot be read — an A record holding
something other than an IPv4 address, a PTR owner that does not spell an
address, a PTR target without its trailing dot — fails the source with the
zone and the record named. Another layout is one parser in
`pkg/collectors/dns.go` and a new `format:` value.

### The `bind_zones` format

An Ansible variables file that feeds a BIND role, read as it is: a
`bind_zones` list, each zone with a `name` and its `hosts`.

```yaml
# collectors.yaml
  - name: dns-ansible
    type: dns
    path: ${DNS_SOURCE_FILE}
    format: bind_zones
```

```yaml
# the group_vars file
bind_zones:
  - name: example.com
    hosts:
      - name: web-01
        ip: 10.0.100.21
      - name: registry
        ip: [10.0.100.30, 10.0.100.31]   # one address or a list
        ipv6: "2001:db8::30"
        aliases: ['*.registry']             # not read
```

- A host's `name` is relative to its zone, dots or not (`web-01` is
  `web-01.example.com`, `mgmt.lab` is `mgmt.lab.example.com`); `@` is the
  zone itself, a name ending in a dot is absolute.
- Every `ip` and `ipv6` of a host gets the host's name. Two hosts with one
  address are two names and no way to choose: nothing is written for that
  address and the run says why.
- A wildcard host (`name: '*.apps'`) is read like any other. A wildcard is
  written as `dns_name` only where it is all DNS says about the address (an
  ingress address); beside a host name on the same address it stands back,
  in either format.
- `aliases` are further names for the host, not the address's name, and are
  not read. Neither is any other key, of the file, a zone or a host: the file
  belongs to another project.
- A file without a `bind_zones` key fails the source, as does an `ip` that is
  not an address (a Jinja expression, for instance), with the zone and the
  host named.


## Commands

```bash
# Read every configured source and write what it reports
netbox-gitops collect

# One source only
netbox-gitops collect --source pve-prod

# Proxmox and the DNS names of what it found, in configuration order
netbox-gitops collect --source pve-prod,dns-ansible

# An importer artifact from a CI job
netbox-gitops ingest --format idrac-json --input scan.json

# See the diffs, write nothing
netbox-gitops ingest --format idrac-json --input scan.json --dry-run

# Exit 2 when the repository would change, so CI can decide to open an MR
netbox-gitops collect --detailed-exitcode
```

Every flag is in [`CONFIGURATION.md`](CONFIGURATION.md).

Each `collect` or `ingest` run ends with a summary in the sync's own shape, and `--detailed-exitcode`
exits `2` when the repository would change — which is how a scheduled CI job
decides whether to open a merge request at all:

```text
Facts: 12 updated, 3 new VMs, 2 parked devices, 41 unchanged
```

### Configuring sources

`collect` reads `collectors.yaml` (see
[`collectors.yaml.example`](../collectors.yaml.example)). The file names the
*environment variable* holding each token, never the token, so it is safe to
commit and the secret stays in the CI variable store with `NETBOX_TOKEN`.

```yaml
sources:
  - name: pve-prod # also the directory generated files land in
    type: proxmox
    url: https://pve.example.com:8006
    token_env: PROXMOX_TOKEN # "user@realm!tokenid=secret"; PVEAuditor on / is enough
    verify_tls: true
    cluster: berlin-prod-cluster # the NetBox cluster these guests belong to
```

`verify_tls: false` is per-source and logs a warning on every run, the same
bargain `IGNORE_SSL_ERRORS` strikes for the NetBox client: one lab instance
behind a self-signed certificate must not quietly disable verification
everywhere else.

A mistyped key is an error naming the key, and a `--source` that matches nothing
is an error listing what is configured — neither turns into a run that quietly
scans nothing.

## In CI

The pipeline shape, for both commands, is the same:

1. a **scheduled** job produces a snapshot (run the importer container, or let
   `collect` fetch it);
2. `netbox-gitops … --detailed-exitcode` writes the YAML;
3. exit `2` means the repository changed → commit to a branch and open a merge
   request; exit `0` means nothing changed → the job ends and opens nothing;
4. a human reviews the diff and merges;
5. the normal apply pipeline syncs it to NetBox.

Commented, runnable examples for both are in
[`.gitlab-ci.ingest.example.yml`](../.gitlab-ci.ingest.example.yml). They are
not enabled by default: a job that opens merge requests on a schedule should be
switched on deliberately.

**DNS records from another repository.** When the zone data lives in a
different GitLab project (the Ansible repository that feeds BIND), the example
jobs fetch it themselves: set `DNS_REPO_URL`, `DNS_REPO_PATH` and a read token
(`DNS_REPO_TOKEN`, or the job's own `CI_JOB_TOKEN` if that project allows this
one), and `.fetch_dns_source` makes a shallow, sparse clone of that one file
before `collect` runs. It exports the file's location as `DNS_SOURCE_FILE`,
which the source names:

```yaml
  - name: dns-ansible
    type: dns
    path: ${DNS_SOURCE_FILE}
```

The commit that opens the merge request records which commit of that
repository the names came from. On your own machine, set `DNS_SOURCE_FILE` to
the file in your checkout.

The credentials involved are read-only ones for the scanned systems. The
ingestion jobs need **no** `NETBOX_TOKEN` — they never talk to NetBox.

`scan` is the exception here as well: its job does hold a `NETBOX_TOKEN`, and
opens no merge request. The example file has one scan job per source at its
end.

## Seeing it work

`tests/e2e/ingest.sh` walks the whole path against the committed sample data,
and needs no NetBox, no credentials and no network — which is the claim it
exists to make:

```bash
make e2e-ingest
```

It starts a fake Proxmox, feeds a recorded importer document through `ingest`,
and asserts each of the properties above: the facts land inside the
hand-written file and disturb nothing else in it; an unknown machine becomes a
parked skeleton that fails `yamlcheck` loudly if unparked unfinished; an
unknown guest becomes generated YAML that `yamlcheck` accepts as it stands; and
a re-run of an unchanged scan is byte-identical. It runs on every branch in
both pipelines.

The one step it cannot take is the last one, because that one needs a NetBox:
merge the branch and run a normal sync, and the serial, the `hw_*` fields, the
new VM and the completed device are all there.
