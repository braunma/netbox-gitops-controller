# Fact ingestion

The rest of this project runs one way: YAML is the desired state, a merge
request changes it, a reconciler applies it to NetBox. This document is about
the other direction — how facts discovered *about* running infrastructure get
into that YAML in the first place.

The short version: they get in by being written into the repository and
reviewed like anything else.

```
  Proxmox API  ─┐
                ├─→  collect  →  match  →  YAML changes  →  MR  →  merge  →  sync  →  NetBox
  DNS records  ─┘

  iDRAC (Redfish)  →  scan  →  NetBox      (scan --write-power: the measured draw also into the YAML)
```

## The one rule

**`collect` never writes to NetBox.** Not the collectors, not the YAML writer.
`pkg/ingest` holds no NetBox client and has no way to acquire one; its entire
effect on the world is a set of changed files in this repository.

That is not caution for its own sake. A fact that reaches NetBox without
passing a merge request has not been reviewed by anybody, and the whole value
of documenting infrastructure in git is that somebody looked at the change.

The corollaries hold everywhere:

- `collect` **never deletes** an object from the YAML — a guest that is gone
  from Proxmox is a fact for a human to interpret, not a deletion. The single
  exception loses nothing: a block in a *generated* file is removed once you
  declare that object in a file of your own (see
  [Adopting a discovered object](#adopting-a-discovered-object));
- `collect` **never removes a key it did not write**.

### The one exception: `scan`

Hardware facts read from a BMC are written **straight to NetBox**, with
`netbox-gitops scan`. That is a second route on purpose, not a loophole in the
first: a CPU count is not a decision anybody reviews, the BMC is its source,
and one scan refills it if NetBox were ever lost. Putting it through a merge
request adds a diff on every scan and protects nothing. `collect` does not read
BMCs at all; hardware facts reach NetBox only this way.

The route is narrow enough that it cannot collide with the reconciler; see
[Hardware facts straight to NetBox](#hardware-facts-straight-to-netbox-scan).
One part of it writes YAML: `scan --write-power` also writes the measured power
draw into the inventory entry of each device that declares none, for review in
a merge request (see [Proposing the draw for the YAML](#proposing-the-draw-for-the-yaml)).
Everything else in this document — Proxmox guests and DNS names — reaches
NetBox only through the YAML.

## Several sources, one model

| Source | Command | How it gets its facts |
|---|---|---|
| Proxmox VE | `netbox-gitops collect` | A compiled-in collector reads `/api2/json` with GETs only. |
| DNS zone data | `netbox-gitops collect` | A `dns` source reads a file of records, e.g. from an Ansible repository that feeds BIND. See [DNS names](#dns-names). |

Both produce a `discovery.Snapshot` (`pkg/discovery`), and everything after
that point is source-agnostic. Adding another source means writing one adapter,
not touching the pipeline — see [Adding a source](#adding-a-source).

Sources of type `idrac` in the same `collectors.yaml` are read by `scan`, not
by `collect`; see [Hardware facts straight to NetBox](#hardware-facts-straight-to-netbox-scan).

Within one `collect` run the sources are planned and applied in configuration
order, and that order is the precedence: when two sources write different
values to the same key of the same declared object, the later one wins and the
run warns about the conflict instead of letting the override pass silently.
Across runs the most recent run wins, and the merge request diff is the
record of what it overrode.

## Adding a source

Two very different cases hide behind that sentence, with very different costs.

### A new source of an existing fact kind

OpenStack reporting its guests with the same whitelisted keys as Proxmox:
write **one adapter producing a `discovery.Snapshot`, and nothing else
changes** — matching, the whitelist, the writers and the review gate are
already there. The adapter is a compiled-in collector that fetches the
snapshot itself: it lives in `pkg/collectors`, registers its `type:` in that
package's registry, and is configured as a source in `collectors.yaml`.

Hardware read from a BMC is not a `collect` source; it belongs to `scan`.

### A new fact kind

Facts about a kind of object the pipeline does not write yet — interface-level
facts such as observed MACs, or IP-level facts such as a DNS name — are more
than an adapter. The per-kind shape of the pipeline is deliberate (matching,
whitelist and editing are written out per kind rather than genericized), so a
new kind is added by extending each touch point additively:

- a new slice on `discovery.Snapshot`, or new fields on a kind it already has;
- a matching rule in `pkg/ingest/match.go` that resolves the discovered object
  against the declared inventory — never a guess, same bargain as the rest;
- a whitelist entry in `pkg/ingest/whitelist.go` naming the keys the fact may
  write;
- rendering in the generated writer, where the kind can appear in a file
  `collect` creates;
- custom-field definitions in `definitions/custom_fields/` if the fact is
  stored in one;
- a row in the key table under
  [What a collector may write](#what-a-collector-may-write);
- an assertion in `tests/e2e/ingest.sh` proving the fact lands.

The first use of this recipe is `dns_name` on an IP address, fed by a DNS
source — see [DNS names](#dns-names): `Snapshot.DNSRecords`, address matching
in `pkg/ingest/dns.go`, and the nested `ip:` edit in `pkg/ingest/edit.go`.
NIC data is collected into `discovery.NIC` today (the Proxmox collector fills
each VM's `interfaces`, and generated files render what was seen) but is
**not yet written to declared objects**; interface MACs are the next
extension.

## What a collector may write

**The whitelist is the heart of this design.** It lives in one place in code
(`pkg/ingest/whitelist.go`) and is the complete list of what a source may say
about what it observed:

| Object | Keys |
|---|---|
| Virtual machine | `vcpus`, `memory`, `disk`, `status`, `vmid` |
| IP address on a declared interface (device or VM), or in `definitions/ip_addresses` | `dns_name`, written by a `dns` source only |

A device's hardware facts are not written to the YAML; `scan` writes them to
NetBox (see [The `hw_` fields](#the-hw_-fields)).

**Everything else is human-owned and never written by a machine:** names,
sites, racks, positions, faces, roles, device types, cabling, links, tags,
tenants, platforms, descriptions. The line is what a system can *observe*. The
vCPUs a guest runs with are what the hypervisor reports. Where a machine stands
and what it is for are decisions people make, and no scan is entitled to an
opinion about them.

## Facts are written into the file you wrote

For an object this repository already declares, the facts are written **into
the existing hand-written file, at that object's block**. Not into a shadow
file, not into a sidecar.

```diff
   tenant: "platform-engineering"
   status: "active"
-  vcpus: 4
+  vcpus: 8
   memory: 8192                     # MB
   disk: 100                        # GB
```

That diff is the review gate. A fact that contradicts a declared value shows up
as a change to that line, and **merging it is what makes the fact the truth**.
If the reported value is wrong, you reject the merge request and go fix the
system — you do not argue with the file.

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

A VM a source reports that matches nothing in the repository is written as
new YAML under `inventory/discovered/`, which mirrors the hand-written split so
the reconciler picks it up with no special case:

```text
inventory/
├── hardware/{active,passive}/     # yours
├── virtual/                       # yours
└── discovered/
    └── virtual/<source>/
        ├── <cluster>.yaml         # complete, appliable
        └── _unclustered.yaml      # parked: guests without a cluster
```

**Unknown VMs** become complete, appliable YAML — one file per cluster, sorted,
with a fixed key order, and no timestamp anywhere in the header so the file is
byte-identical on unchanged input. Each VM carries its cluster, node, platform,
status, vcpus, memory, disk and vmid as far as the source reported them, and
its NICs with their MAC addresses. A NIC with one address is written with
`ip:`, one with several (a dual-stack container) with `ips:`, in the order the
source reported them.

Only the source knows the cluster, from the `cluster:` it declares in
`collectors.yaml`. Guests of a source that declares none are written to
`_unclustered.yaml` instead. The filename starts with an underscore, which is
this repository's parking convention, so the loader skips the file and says it
did: a VM with neither a cluster nor a site is not one NetBox accepts, and only
a human can say where it belongs. Each VM in it gets `site: "TODO"`.

### Finishing an unclustered file

Either give the source a `cluster:` in `collectors.yaml`, delete
`_unclustered.yaml` and run `collect` again, so the guests land in
`<cluster>.yaml`; or finish the file by hand:

1. Fill in the `site` of each VM.
2. Drop the leading underscore.
3. `go run ./cmd/yamlcheck definitions inventory` — a `site: "TODO"` left
   behind fails it loudly.
4. Open the merge request. The next sync creates the VMs in NetBox.

The guests in the file count as declared even while it is parked, so later
runs **match them and refresh their facts in place** rather than writing a
second copy. That is also why the file has to go before a run with a cluster
can write them anew.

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
removed.** A guest missing from a run may have been deleted, or its host may
be down; which of those it is, is a fact for a person to interpret, not a
deletion to apply.

One combination is refused rather than half-applied: a single file that has
both new facts to write and an adopted object to remove in the same run. Both
rewrites are computed from the same original line numbers, so applying them
together would corrupt the file. The run says so and writes neither; merge what
it did write and run it again.

## How a discovered object is matched

VMs: name **and** cluster; then name alone if it is unique. (Addresses named by
a `dns` source are matched by address; see [DNS names](#dns-names).)

**Any rule that matches more than one declaration is an error listing the
candidates and their `file:line`** — never a guess. This is the same bargain
`rename_from` strikes elsewhere in this project. Writing observed facts into
the wrong VM's block would be a quiet, plausible corruption of the inventory,
and no heuristic is worth that. Two discovered VMs resolving to one
declaration is the same error seen from the other side.

Every object the repository declares **anywhere** is matched — including in
parked files, and including in files a previous run generated. That is what
keeps one guest from being declared twice.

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
| Written | The draw of the device's power ports (`maximum_draw`, `allocated_draw`), unless the device's `power:` block declares a draw; see [Power draw on the power ports](#power-draw-on-the-power-ports). `--power-draw=false` turns it off. |
| Written | Custom fields with the `hw_` prefix (`--custom-field-prefix`), **and only the ones `definitions/custom_fields/` declares for `dcim.device`**. Declaring a field is what switches it on; a fact with no declared field is left out and named in the summary. Do not want the power draw in NetBox? Do not declare `hw_power_consumed_watts`. |
| Never written | `serial`, `asset_tag`, the name, and every custom field outside the prefix. |
| Never created | Devices. A device NetBox does not hold yet is reported (`not in NetBox yet; run the sync first`) and skipped. Power ports neither: the sync creates them from the device type. |
| Left to the YAML | A `hw_` field a device sets under `custom_fields:` in the YAML. The YAML owns it, the scan says so and does not write it — the next sync would write the YAML value back anyway. |

The sync, for its part, only enforces the custom fields the YAML sets and
leaves every other custom field on a device alone. So **keep `hw_` values out
of the YAML** and the two never touch the same field: a sync after a scan has
nothing to do.

### The `hw_` fields

In the order they are written:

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
| `hw_gpu_count` | Integer | Installed GPUs and accelerators; `0` when there are none |
| `hw_gpu_model` | Text | GPUs grouped by model, e.g. `3× Tesla T4` |
| `hw_gpu_memory_gb` | Integer | Memory of all GPUs together, where the controller reports it |
| `hw_bios_version` | Text | System firmware version |
| `hw_power_state` | Text | `On` / `Off` at the last scan |
| `hw_power_consumed_watts` | Integer | Power draw at the last scan |
| `hw_power_peak_watts` | Integer | Highest draw the controller has recorded |
| `hw_psu_count` | Integer | Installed power supplies |
| `hw_psu_capacity_watts` | Integer | Rating of one installed power supply |
| `hw_last_inventory` | Text | RFC 3339 timestamp of the last successful scan |

The prefix is configurable with `--custom-field-prefix`; nothing outside it is
ever written, so a custom field another team maintains on the same device is
untouched.

The definitions a fresh NetBox needs for these fields ship in
`example/definitions/custom_fields/custom_fields.yaml`. Copy the ones you want
into your private `definitions/custom_fields/` — the reconciler creates them in
the foundation phase, and a scan writes only the fields declared there.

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

**The YAML wins.** A device whose `power:` block declares `maximum_draw` or
`allocated_draw` owns both fields, and the scan does not write them — the next sync would write the YAML values back
anyway. Without that block the sync never touches a draw NetBox already
holds, so the scanned values survive every sync, the same bargain the `hw_`
fields strike. The peak is the iDRAC's own record since its counter was last
reset, so it changes rarely and the ports do not churn from scan to scan.
A `power:` block with only `feeds` declares no draw: the scan writes it.

### Proposing the draw for the YAML

`scan --write-power` also writes the derived draw into the inventory, so the
YAML declares it and the sync sets it from then on:

```bash
./netbox-gitops scan --write-power            # NetBox and the YAML
./netbox-gitops scan --write-power --dry-run  # the YAML only
```

Each scanned device that declares no draw gets it in its own entry, never in
the file's `defaults:`, because no two servers draw the same:

```yaml
  - name: srv-01
    # Power draw measured by `scan --write-power` on 2026-11-29: PSU capacity and the peak the BMC recorded.
    power: { maximum_draw: 1400, allocated_draw: 660 }
```

An entry with a `power:` block (`feeds`, for one) gets the two fields added to
it, in its style. A device that declares a draw is not changed, and where the
measurement differs the run says so, so a reviewer can decide. An entry
written as part of a name range cannot be edited; it is named, with the line
to add by hand. The manual `idrac_scan` CI job runs this and opens a merge
request with what was written (see [CI_CD.md](../CI_CD.md#measuring-the-power-draw)).

Once the values are in the YAML they are fixed: a later scan no longer
writes the draw of that device. Leave `--write-power` off, and the YAML
without a draw, to have every scan keep NetBox current instead.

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
and does not stop the others; the run still exits `0`, because one BMC being
down should not turn a pipeline red. `--strict` makes it exit `1` instead,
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

# See the diffs, write nothing (also: make ingest-preview)
netbox-gitops collect --dry-run

# Exit 2 when the repository would change
netbox-gitops collect --detailed-exitcode
```

Every flag is in [`CONFIGURATION.md`](CONFIGURATION.md).

Each `collect` run ends with a summary in the sync's own shape, and
`--detailed-exitcode` exits `2` when the repository would change, for a script
that has to decide whether there is anything to review:

```text
Facts: 12 updated, 3 new VMs, 41 unchanged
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

Two jobs of the `propose` stage in [`.gitlab-ci.yml`](../.gitlab-ci.yml) run
these commands. Like every job of that stage they run only on the default
branch and only when started by hand; nothing runs them on a schedule.

**`collect_proxmox`** runs `netbox-gitops collect`, with
`--source $COLLECT_SOURCES` when that variable is set (empty: every collect
source, Proxmox then dns, in configuration order). Then:

1. it stages `definitions/` and `inventory/` with `git add -f` (both are in
   `.gitignore`; a dns source can write into `definitions/ip_addresses`);
2. nothing changed → the job ends and opens nothing;
3. otherwise it commits to the branch `chore/collect-<pipeline id>`, pushes it
   and opens a merge request into the default branch;
4. a human reviews the diff and merges;
5. the normal apply pipeline syncs it to NetBox.

Pushing needs `GITOPS_PUSH_TOKEN` (a project access token with
`write_repository` and `api` scope). Without it the change is kept as
`collect.patch` in the job artifacts, next to the report
`collect-report.txt`; apply it with `git apply`. Each source's token is the CI
variable its `token_env` names (e.g. `PROXMOX_TOKEN`); mask it. The job reads
those systems only and does not use `NETBOX_TOKEN`: `collect` never talks to
NetBox.

**`idrac_scan`** runs `netbox-gitops scan --write-power` on the runner
`SCAN_RUNNER_TAG`, which must reach the BMCs and NetBox. Unlike
`collect_proxmox` it uses `NETBOX_TOKEN`: the `hw_` fields and the power port
draw go to NetBox right away (not with `SCAN_DRY_RUN="true"`). The draw it
writes into the YAML goes to a merge request from
`chore/scan-power-<job>-<pipeline id>`, under the same `GITOPS_PUSH_TOKEN`
rule (artifacts: `scan-power.patch`, `scan-report.txt`). `SCAN_SOURCES` limits
it to some sources; a source only another runner reaches gets a job of its own
that extends `idrac_scan`. See
[Measuring the power draw](../CI_CD.md#measuring-the-power-draw).

**DNS records from another repository.** When the zone data lives in a
different GitLab project (the Ansible repository that feeds BIND),
`collect_proxmox` fetches it itself: set `DNS_REPO_URL`, `DNS_REPO_PATH` and a
read token (`DNS_REPO_TOKEN` with `read_repository`, or the job's own
`CI_JOB_TOKEN` if that project allows this one). `DNS_REPO_REF` (default
`main`) picks the branch, `DNS_REPO_USER` (default `gitlab-ci-token`) the user
name. `.fetch_dns_source` makes a shallow, sparse clone of that one file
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

## Seeing it work

`tests/e2e/ingest.sh` walks the `collect` path against the committed sample
data, and needs no NetBox, no credentials and no network — which is the claim
it exists to make:

```bash
make e2e-ingest
```

It covers the two collect sources, Proxmox through a fake Proxmox server and
a `dns` source, and asserts the properties above: a declared guest's facts land
inside its hand-written file; an unknown guest becomes generated YAML that
`yamlcheck` accepts as it stands; declaring it yourself takes it back out of
the generated file; a re-run on unchanged input is byte-identical; and a dns
source run after Proxmox names the addresses Proxmox reported, and only those
the repository declares. It runs in both pipelines (`ingest_check` in GitLab).
`scan` has its own test, `tests/e2e/scan.sh`.

The one step it cannot take is the last one, because that one needs a NetBox:
merge the branch and run a normal sync, and the new facts, the new VMs and
their DNS names are all there.
