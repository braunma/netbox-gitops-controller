# Writing the YAML

How to describe hardware in this repository: device types, devices, switch ports and cabling, and the conventions that keep the files short. For the checks that catch mistakes, see [Checking the YAML](CHECKS.md).

## Step 1: Define a Device Type (if new)

File: `definitions/device_types/servers.yaml` (every `*.yaml` or `*.yml` under
`definitions/device_types/`, subdirectories included, is loaded, except parked
`_*.yaml` files)

Here we define the "blueprint" including all physical ports. NetBox copies these ports *once* when a device is instantiated.

```yaml
- model: "Dell PowerEdge R640"
  slug: "dell-r640"
  manufacturer: "Dell"
  u_height: 1
  is_full_depth: true
  interfaces:
    - name: "idrac"
      type: "1000base-t"
      mgmt_only: true
    - name: "eth0"
      type: "25gbase-x-sfp28"
  # Optional: console_ports, console_server_ports, power_ports, power_outlets,
  # front_ports/rear_ports for patch panels, module_bays, device_bays
```

Identical ports are written once, as a range. A template name holding
`{a-b}` stands for one template per number, and another ranged field of the
same entry counts along with it, which is how a panel's front ports map onto
its rear ports:

```yaml
  interfaces:
    - { name: "Management 1/1", type: "1000base-t", mgmt_only: true }
    - { name: "Eth1/{1-48}", type: "25gbase-x-sfp28" }
    - { name: "Eth1/{49-54}", type: "100gbase-x-qsfp28" }
  front_ports:
    - { name: "{1-48}", type: "lc", rear_port: "{1-48}" }
  rear_ports:
    - { name: "{1-48}", type: "lc" }
```

Quote a name that starts with the range: unquoted, `{1-48}` is YAML's
flow-mapping syntax. A leading zero sets the width (`{01-12}` gives
`01`…`12`). Two ranges that do not span the same count, a range that runs
backwards, or a range in `rear_port` without one in `name` are errors naming
the entry. The expansion happens when the file is read, so every check and
NetBox see the individual ports. The same works on a device's own
`interfaces`, `modules` and ports.

### Reusing the community device type library

You do not have to hand-write a device type that already exists. The NetBox
community publishes thousands of them in the
[devicetype-library](https://github.com/netbox-community/devicetype-library),
and that format is consumed **unchanged** — one device type per file, laid out
as `<library>/<Manufacturer>/<model>.yaml`, with hyphenated component keys
(`console-ports`, `power-ports`, …).

Point the controller at a library checkout:

```bash
# Explicit path (a git submodule, a clone, or a directory of vendored files)
./netbox-gitops --devicetype-library ../devicetype-library/device-types

# Or via the environment
export DEVICETYPE_LIBRARY=../devicetype-library/device-types
```

With neither set, `definitions/device_type_library/` inside the data directory
is used if it exists — so vendoring just the models you need is as simple as
copying the files in:

```text
definitions/
├── device_types/              # Native format: a YAML list per file
│   └── servers.yaml
└── device_type_library/       # Community format: one device type per file
    └── Dell/
        └── poweredge-r650.yaml
```

Library entries are merged with your native definitions. If both define the
same slug, **your local definition wins** and the override is logged, so a
vendored library can be customised without editing the checkout. Inventory
items, which this project does not manage, are reported rather than dropped
silently. A few other library-only fields (an interface's `bridge`, the image
and `is_powered` flags, a module type's `profile` and `attribute_data`) are
accepted and ignored.

See `example/definitions/device_type_library/` for a working example.

### Module types from the same library

The library ships a `module-types/` tree alongside `device-types/`, covering
the hardware that goes *into* module bays — line cards, NIC mezzanines,
transceivers, power supplies. It is consumed the same way:

```bash
./netbox-gitops --moduletype-library ../devicetype-library/module-types
export MODULETYPE_LIBRARY=../devicetype-library/module-types
```

With neither set, `definitions/module_type_library/` inside the data directory
is used if it exists. A module type carries the same component templates as a
device type (interfaces, console and power ports, front/rear ports, module
bays — everything except device bays, which NetBox allows only on a device
type).

Component names in this library commonly contain the literal `{module}`
placeholder:

```yaml
interfaces:
  - name: '{module}-1GbE-0'
    label: '1'
    type: 1000base-t
```

NetBox substitutes it with the module bay position when the module is
installed, so the same module type in two bays produces `1-1GbE-0` and
`2-1GbE-0` rather than colliding. The placeholder is passed through verbatim.

> **Note:** NetBox requires a module type's manufacturer and model to be
> unique together, and module types have no slug. Two library files claiming
> the same pair cannot both be applied; the loader reports every such conflict
> at once so you can park the unwanted file with `--ignore-file` (the flag
> replaces the default patterns, so repeat `_*.yaml,_*.yml` alongside it). The published
> library currently contains one (two Panduit part numbers sharing a model
> name).

### Referring to a module type

A device installs a module by naming its bay and the module type:

```yaml
modules:
  - name: OCP-1                       # the module bay on the device
    module_type: dell-ocp-25g
```

(`module_type_slug:` is accepted as well; see [Field names](#field-names).)
The slug is a local reference key, not something NetBox stores:

  * A module type defined **natively** uses the `slug` you gave it. The slug is
    optional; without one, refer to the type by its model name, which is
    accepted as a key too.
  * A module type read from a **library** has no slug in the file, so the key
    is derived from its model — `Dell OCP 25GbE Mezz` becomes
    `dell-ocp-25gbe-mezz`.

Different vendors may legitimately ship the same model name. When that happens
the bare name is ambiguous and is **not** accepted; use the
manufacturer-qualified form, which always works:

```yaml
    module_type: dell/sfp-10g-sr
```

`yamlcheck` rejects the bare name as an unknown module type and lists the keys
that exist. A sync warns `Module type <name> not found, skipping` and leaves
that module out; when both colliding types are reconciled in the same run it
also lists the qualified keys to use.

The ports a module brings are the device's like the ports of its device type.
List one under `interfaces:` by the name NetBox gives it (`{module}` replaced
by the bay's position, `ocp1-p1`) to set its description, addresses or link;
it needs no `type`, in the commit that installs the module as well. The sync
installs the modules before it looks at the ports, and a module it installs
takes over a port of the same name that exists already. Ports of an installed
module carry the `gitops` tag and are never pruned on their own; they go with
their module.

Changing a module's `module_type` installs the module again: NetBox makes a
module's ports only when the module is installed, so the module is removed,
with the ports of the old type, its cables and the addresses on them, and the
new type is installed in the bay. Ports, addresses and links the YAML
declares on it are set up again in the same run.

## Step 2: Create Device Instances (Server/Switch)

File: `inventory/hardware/active/servers.yaml`

Inventory files support a grouped form: fields under `defaults` are merged
into every device in the file (device values win, `tags` are combined). The
same form works for every definition kind too — racks, VLANs, prefixes and so
on — with the list under `items:` instead of `devices:` (either key is
accepted in any file, but not both at once).
Since the ports already come from the device type template, an interface is
only listed here when it carries device-specific data — IPs, VLANs, cabling —
without repeating `type` or `enabled`.

```yaml
defaults:
  site: "berlin"
  role: "server"
  device_type: "dell-r640"
  rack: "rack-a01"
  tags: ["production"]
  interfaces:                    # per interface name, see below
    idrac:
      description: "Dell iDRAC"
      ip: { vrf: "Management" }
    eth0:
      ip: { vrf: "Production" }
      address_role: "primary"    # sets the primary IP on the device

devices:
  - name: "srv-web-01"
    position: 10
    interfaces:
      - name: "idrac"
        ip: "10.0.10.50/24"      # string shorthand for `ip: { address: ... }`
      - name: "eth0"
        ip: "10.0.20.50/24"
        link: { peer_device: "sw-leaf-01", peer_port: "Eth1/1", cable_type: "cat6a" }

  - name: "srv-web-02"
    position: 12
    interfaces:
      - name: "idrac"
        ip: "10.0.10.51/24"
```

The classic form — a plain YAML list of devices — is still fully supported;
`defaults` is just a shortcut, and every field can still be set per device.

### Platform and cluster

A device can name its platform (operating system or firmware) and the cluster
it is a host of, both declared under `definitions/`:

```yaml
defaults:
  site: "berlin"
  role: "storage"
  device_type: "isilon-a300-node"
  platform: "onefs"              # definitions/platforms, by slug
  cluster: "isilon-berlin"       # definitions/virtualization/clusters, by name
```

NetBox puts two conditions on them, and `yamlcheck` reports both before a
sync does: a platform with a `manufacturer` fits only device types of that
manufacturer (`platform-manufacturer`), and a cluster at a site holds only
devices of that site (`cluster-site`). Like `tenant`, a device that names no
platform or cluster leaves the one NetBox has alone.

Clusters are reconciled after the devices. A device that names a cluster new
in the same commit is created first and assigned to it once the cluster
exists, in the same run. The same goes for a cluster the commit moves to the
device's site (its `site` changes to the device's): NetBox refuses a device
whose cluster is at another site, so the device is assigned once the cluster
has moved, in the same run.

Devices that change site together with a cluster they already belong to move
in one commit as well. NetBox moves neither the cluster nor its devices while
the other is still at the old site, so each such device leaves the cluster in
the write that moves it, and gets it back once the cluster has moved, in the
same run. If the run stops in between, the devices are without their cluster
until the next sync.

### Several addresses on one interface

`ip:` holds one address. An interface with more — IPv4 and IPv6, or a
secondary address — lists them under `ips:` instead, each entry in either
spelling `ip:` takes:

```yaml
      - name: "eth0"
        address_role: "primary"       # primary_ip4 AND primary_ip6
        ips:
          - "10.0.20.50/24"
          - address: "2001:db8:20::50/64"
            dns_name: "srv-web-01.example.com"
          - address: "10.0.20.60/24"  # a secondary: not primary,
            description: "service IP" # the first IPv4 above is
```

  * Set `ip` or `ips` on an interface, not both.
  * `address_role: primary` on the interface makes its first address **of each
    family** the primary IP, so a dual-stack interface sets both
    `primary_ip4` and `primary_ip6`. To pick a different one, put
    `address_role: primary` on that address instead; a marked address wins in
    its family. Two IPv4 addresses on a primary interface with neither marked
    is `ambiguous-primary-ip`.
  * An `ip:` default under `defaults.interfaces` (a VRF, a status) applies to
    every `ips` entry, and a VRF is derived per entry from its prefix, just as
    for `ip`.
  * `export` writes an interface with several addresses in NetBox as `ips`,
    each primary one marked on the address.

### IP roles

Every address — `ip`, an `ips` entry, or one on no interface (below) — takes
NetBox's IP `role`: `loopback`, `secondary`, `anycast`, `vip`, `vrrp`, `hsrp`,
`glbp` or `carp`.

```yaml
      - name: "lo0"
        type: "virtual"
        ips:
          - { address: "10.255.0.1/32", role: "loopback" }
          - { address: "10.255.1.1/32", role: "anycast" }
```

`role` is not `address_role`: `address_role: primary` says an address is the
object's primary IP, `role` says what kind of address it is. `status` takes
`active` (the default), `reserved`, `deprecated`, `dhcp` or `slaac`.

### Addresses on no interface

A virtual IP that moves between cluster members, a gateway, an address kept
free for later — an address that belongs to no single interface is declared in
`definitions/ip_addresses/`:

```yaml
# definitions/ip_addresses/ip_addresses.yaml
- address: "10.0.200.10/24"
  role: "vip"
  dns_name: "web.berlin.example.com"
  description: "keepalived VIP in front of the web servers"

- address: "10.0.200.1/24"
  role: "vrrp"
  description: "default gateway of the production network"

- address: "10.0.200.250/24"
  status: "reserved"
```

  * Keys: `address` (required), `vrf`, `status`, `role`, `dns_name`,
    `description`, `tenant`, `tags`. `defaults:` works as in every other file.
  * The VRF is derived from the enclosing prefix when not given, like an
    interface address's.
  * An address is identified by its address within its VRF. Declaring one
    both here and on an interface is `duplicate-ip`; an address that an
    interface uses belongs on that interface.
  * The sync never changes an address's assignment: one NetBox already has on
    an interface stays there.
  * Removing an entry deletes the address on a full sync with `--prune`.
  * `export` writes the addresses NetBox has on no interface here (not in a
    site-filtered export, since an address has no site).
  * A [`dns` source](INGEST.md#dns-names) writes `dns_name` onto these too.

### The rest of IPAM

Each kind has a folder of its own under `definitions/`, takes `defaults:` like
every other file, and is reconciled in the network phase in the order its
references need: RIRs and route targets, then VRFs, VLANs, aggregates,
prefixes, ASNs, IP ranges and addresses.

```yaml
# definitions/rirs/rirs.yaml — what aggregates and ASNs are allocated from
- { name: "RFC 1918", slug: "rfc1918", is_private: true }

# definitions/aggregates/aggregates.yaml — the blocks prefixes are carved from
- { prefix: "10.0.0.0/8", rir: "rfc1918", date_added: "2024-01-15" }

# definitions/asns/asns.yaml
- { asn: 4200000001, rir: "rfc6996", sites: ["berlin-dc"] }

# definitions/route_targets/route_targets.yaml — named by their value
- { name: "65000:100" }

# definitions/vrfs/vrfs.yaml — a VRF lists the targets it uses
- { name: "Production", rd: "65000:100", import_targets: ["65000:100"], export_targets: ["65000:100"] }

# definitions/ip_ranges/ip_ranges.yaml — a DHCP or address pool
- start_address: "10.0.200.100/24"   # `start` and `end` also work
  end_address: "10.0.200.199/24"
  mark_utilized: true
```

  * **RIR**: `name`, `slug`, `is_private`, `description`, `tags`;
    `rename_from` renames by slug.
  * **Aggregate**: identified by `prefix` (a network, no host bits) and needs
    an `rir`. NetBox allows no aggregate inside another (`aggregate-overlap`).
  * **ASN**: identified by `asn` (1 to 4294967294); needs an `rir`; `sites`
    names the sites that use it.
  * **Removing the last entry of a list**: a VRF's `import_targets` and
    `export_targets` and an ASN's `sites` are left as NetBox has them when
    the key is not written, like every key the YAML says nothing about. To
    remove them all, write the empty list: `import_targets: []`.
  * **Route target**: identified by `name` (its value, at most 21
    characters); `tenant`, `description`, `tags`.
  * **IP range**: identified by its two ends within its `vrf`. Both ends need
    the same prefix length and family, start before end. The VRF is derived
    from the prefix the range starts in. `role` names an IPAM role by slug,
    which must already exist in NetBox. Ranges in one VRF must not overlap
    (`ip-range-overlap`).
  * **Without a VRF**, an IP range or an address in `definitions/ip_addresses`
    belongs to the global table and is looked up only there: the same address
    in a VRF is another object and is not touched. A `vrf` that does not
    exist skips the object with a warning.
  * `export` writes all of these, and the VRFs' targets. Aggregates and IP
    ranges have no site, so a site-filtered export leaves them out; an ASN is
    exported there when one of its sites is in the filter.

### Services

A device or VM lists the services it offers:

```yaml
- name: "web-01"
  # ...
  services:
    - { name: "ssh", protocol: "tcp", ports: [22], ip_addresses: ["10.0.100.21/24"] }
    - { name: "https", protocol: "tcp", ports: [443, 8443] }
```

  * `protocol` is `tcp`, `udp` or `sctp`; `ports` are 1 to 65535.
  * A service is identified by its `name` on its device or VM, so a name
    appears once per object.
  * `ip_addresses` narrows the service to some of the object's own addresses,
    which must be declared on its interfaces (`unknown-service-ip`); leave it
    out for all of them.
  * On NetBox 4.3 and later a service is attached through its parent object,
    before that through `device`/`virtual_machine`; the controller writes
    whichever the connected NetBox expects, and `export` reads both.

### Interface defaults

Under `defaults`, `interfaces` is a mapping from an interface **name** to the
fields every interface of that name gets. It works in device and VM files.

  * It applies to interfaces a device **lists**. A device that should get the
    defaults lists the interface, if only by name (`- name: "eth1"`). The one
    exception is explicit: an entry with `always: true` is added to every
    device in the file that does not list it, for a port whose whole
    configuration is shared (a PXE port and its VLAN). Use it only in a file
    whose devices all have that port.
  * The device's own values win. Nested mappings — `ip`, `link` — are merged
    key by key, so a default `ip: { vrf: ... }` combines with the device's
    `ip: "10.0.0.5/24"` shorthand. `tags` are combined.
  * An `ip` default is for the interfaces that have an address and a `link`
    default for those that are cabled: an interface listed by name alone gets
    neither block, only the other fields.
  * A name under `defaults.interfaces` that no device in the file lists is an
    error (it is a typo or a leftover), and so is a field the interface does
    not have.
  * A name may hold a range, as a template name may:
    `"ethernet1/1/{1-52}": { mtu: 9216 }` is the default of all 52 ports, for
    the ones a device lists. A key that names one of those ports is merged
    over the range, so a single port can differ; two ranges may not cover the
    same port. A range is an error only when none of its ports is listed.

### Interfaces as a mapping

`interfaces:` may also be written as a mapping keyed by interface name, the
way `defaults.interfaces` is: an address alone, a mapping of fields, or
nothing to list the interface for its defaults. A server that is its name,
its position and two addresses then fits in three lines:

```yaml
  - name: "srv-web-03"
    position: 14
    interfaces: { idrac: "10.10.10.103/24", eth0: "10.10.20.103/24" }
```

The interfaces are sorted by name, since a YAML mapping keeps no order. The
list form is unchanged; one object uses one or the other.

### Field names

References to other objects use the short name of the object they point at.
The longer spelling the repository used before is still accepted; writing
both forms of one field in the same mapping is an error.

| Object | Short name | Also accepted |
|---|---|---|
| device | `site`, `role`, `device_type`, `rack` | `site_slug`, `role_slug`, `device_type_slug`, `rack_slug` |
| device module | `module_type` | `module_type_slug` |
| rack, VLAN group | `site` | `site_slug` |
| VLAN | `site`, `group` | `site_slug`, `group_slug` |
| prefix | `site`, `vrf`, `vlan` | `site_slug`, `vrf_name`, `vlan_name` |
| tenant | `group` | `group_slug` |
| tenant group | `parent` | `parent_slug` |
| cluster | `site`, `type`, `group` | `site_slug`, `type_slug`, `group_slug` |
| VM | `site`, `role` | `site_slug`, `role_slug` |

Most "is not declared" errors list what is declared — the racks at that
site, the VLANs at that site, the device type's template ports — and a
collision names the way out: `rack-collision` lists the free units of the
rack, `duplicate-ip` the next free address in the prefix.

Every key is checked against the object it belongs to, nested ones (an
interface's `ip`, a module) included. A misspelled field — `vfr:` for `vrf:`,
`rack_name:` for `rack:` — fails the load with the file, the entry and the
path to the key, and a suggestion where one is obvious, instead of being
dropped without a word as it was before. `custom_fields` is free-form and not
checked.

### Power draw

A server's PSUs are modules: the device type has a bay per PSU, and each
server says which PSU sits in it. The module type, usually from the community
library's `module-types/Dell/`, brings the power port with the PSU's real
rating and inlet:

```yaml
# definitions/device_types/servers/poweredge-r7615.yaml
  module_bays:
    - { name: "PSU-1", position: "1" }
    - { name: "PSU-2", position: "2" }

# inventory: in `defaults` when the whole batch has the same PSUs
  modules:
    - { name: "PSU-1", module_type: "7DWXY" }   # Dell 1400 W, C14
    - { name: "PSU-2", module_type: "7DWXY" }
```

Copy the library files for your PSUs into
`definitions/module_type_library/Dell/` (or point `--moduletype-library` at a
clone of the library). Which part each server has, `netbox-gitops scan`
tells you: it prints the `modules:` lines for a server that declares none, and
a mismatch for a declared PSU that is not the one the iDRAC reports. See
[INGEST.md](INGEST.md#psu-parts).

Name the bays `PSU-1`, `PSU-2`, … with the slot number as position: the
library's PSU ports are named `PSU-{module}`, so the ports become `PSU-1`,
`PSU-2`, and the slot number is how the scan matches a bay to the PSU the
iDRAC reports in it. A bay added to a device type later is created on the
devices that already exist when they install a module in it (NetBox itself
adds bays only when it creates a device).

Then `scan` sets the measured draw on each port; see
[INGEST.md](INGEST.md#power-draw-on-the-power-ports).

#### Adding PSUs step by step

`netbox-gitops psu` checks the three declarations above in the order they
build on each other, and hands over the lines for whatever is missing. Give
it a clone of the community library to take the defaults from; the clone is
only read, and nothing in it is synced:

```bash
git clone --depth 1 https://github.com/netbox-community/devicetype-library ../devicetype-library
./netbox-gitops psu --library ../devicetype-library
```

```
1. Device types: a bay per PSU, or fixed power ports
  ✗ poweredge-r7725 (4 devices): no PSU bays and no power ports
    The library's Dell PowerEdge R7725 (device-types/Dell/PowerEdge-R7725.yaml) has 2 PSU bays. Add to the device type:
        module_bays:
          - { name: "PSU-1", position: "1" }
          - { name: "PSU-2", position: "2" }
  ✓ poweredge-r7615 (8 devices): 2 PSU bays

2. PSU modules: which PSU sits in each bay of each device
  ✗ poweredge-r7615: 2 of 8 devices with an empty PSU bay: srv-07, srv-08
    Installed on this type so far: 7DWXY ×12. The same for these, in their modules:
        modules:
          - { name: "PSU-1", module_type: "7DWXY" }
          - { name: "PSU-2", module_type: "7DWXY" }

3. Module types: the PSUs the devices install
  ✗ 7DWXY (installed 12 times): not declared. The library has it as module-types/Dell/7DWXY.yml (1400 W, iec-60320-c14).
    --write copies it to definitions/module_type_library/Dell/7DWXY.yml
```

1. **Device types.** Your device types stay your own; only the PSU bays are
   taken from the library's entry for the same model, renamed to `PSU-<n>`
   with the slot as position whatever the library calls them. A switch with
   fixed supplies gets a `power_ports:` block instead. Paste the block, or
   let `--write` add it to the type's file under `definitions/device_types/`:
   the lines are inserted at the end of the type (or of its `module_bays:`
   list when it has one), with a comment naming the library file, and nothing
   that is there is rewritten. A type the library was matched to on the end
   of the model name only ("S5248F-ON" to "PowerSwitch S5248F-ON") is written
   too and flagged, so check it. A model the library has nothing on gets a
   guess, marked as one in the output and in the comment: two PSU bays, which
   is what nearly every rack server and switch has (six for the PowerEdge
   XE9680). Correct the number in the file if it is wrong. A type whose list
   is written in flow style is left for you.
2. **PSU modules.** Where other devices of the type already install PSUs, the
   same module type is proposed for the ones that do not. Where none does,
   the YAML cannot know the part, so the proposal is a guess: the PSU the
   model is known to ship with (the PowerEdge XE9680's 2800 W supply), else
   a PSU whose description names the model ("S3048-ON 200W AC PSU"), else
   the usual PSU of the server line (for a PowerEdge the 1400 W `7DWXY`),
   when the repository or the library has it. With nothing to go on the line comes
   with `module_type: "TODO"`. `--write` adds the lines to the inventory
   file: into its `defaults:` when every device of the file lacks the same
   lines and none has a `modules:` list of its own, else into each device. A
   device that takes its modules from `defaults` while its neighbours differ
   is named and left to you, because a list of its own would replace the one
   in `defaults`. Every line written this way sits under a comment saying it
   is a guess and what it rests on.
3. **Module types.** Once devices install a PSU module type the repository
   does not declare, `psu --library … --write` copies its file from the
   library. A PSU the library lacks but the [power defaults](#power-defaults)
   declare (the XE9680's 2800 W one in the shipped file) is written to
   `definitions/module_types/psu-guessed.yaml` instead, as a guess to check.

`--write` does all three steps in one run and prints what it added; look at
it with `git diff` before committing. A guessed PSU is a starting point, not
a finding: `netbox-gitops scan` reports a `MISMATCH` for every server whose
iDRAC names another part, prints nothing for the ones that were right, and
sets the rating it reads on the power ports either way.
`netbox-gitops scan --dry-run --library ../devicetype-library` before the
write gives you the real parts instead of the guess.

Passive hardware is left out altogether: a device declared under
`inventory/hardware/passive/` has no PSU, so it is not checked, gets no bays
and no modules, and a device type only passive devices use is not touched.

Run it again after each step; it ends with "Nothing to add" when every
device type in use declares its PSUs and every device installs them. Without
`--library` it names the same gaps without the defaults.

**Without modules.** A device type may instead declare the PSUs as fixed
`power_ports` with a `maximum_draw`; the sync then creates them on devices
that lack them, and fills a draw NetBox holds no value for. Use one or the
other on a type, never both: each server would have its PSU ports twice and
every total would double.

**Setting the draw yourself.** Declare it on the device. It applies to every
power port of the device, and once declared the YAML owns it, so the scan
leaves it alone:

```yaml
  - name: "srv-gpu-01"
    position: 20
    power: { maximum_draw: 2800, allocated_draw: 1200 }   # watts, per PSU
```

Both values are **per port**, as NetBox adds them up. With one PSU on feed A
and one on feed B, each port declares the whole server: when one feed fails,
the other carries all of it, and that is the load each feed has to be planned
for. A field you leave out is not touched; `allocated_draw` may not exceed
`maximum_draw`, and `yamlcheck` says so before NetBox would. A `power:` block
on a device that has neither PSU modules nor a type with `power_ports` is a
`power-without-ports` warning.

### Rack power

A rack says what it is supplied with, and a device which of its rack's feeds
its power ports are on. NetBox then shows each rack's power utilisation: the
allocated draw of the ports on its feeds, over what the feeds deliver.

```yaml
# definitions/racks/berlin-dc.yaml
defaults:
  site: "berlin-dc"
  u_height: 42
  power: { panel: "berlin-dc", feeds: ["A", "B"], voltage: 230, watts: 15000 }

items:
  - { name: "rack-a01", slug: "rack-a01" }
  - { name: "rack-a02", slug: "rack-a02", power: { watts: 22000 } }   # the rack that differs
  - name: "rack-a03"                                                   # a known circuit
    slug: "rack-a03"
    power: { voltage: 400, phase: "three-phase", amperage: 32, max_utilization: 80 }
```

```yaml
# inventory/hardware/active/servers.yaml
defaults:
  power: { feeds: ["A", "B"] }      # PSU-1 to feed A, PSU-2 to B, PSU-3 to A again
```

The sync creates the power panel at the rack's site, one power feed per name
(called `<rack name>-<feed>`, so `rack-a01-A` and `rack-a01-B`), and one cable
per feed that ends on every power port fed from it. No PDU is needed for that;
NetBox lets a feed's cable end on the ports of many devices. Two racks on one
panel whose feeds would get the same name (rack `R01` with feed `A-1` and rack
`R01-A` with feed `1`) are a `power-feed-name-clash` error.

  * **`watts` is per feed.** With an A and a B feed, each is declared with the
    whole rack, because either carries all of it when the other fails. That
    matches how a device's draw is declared (per port, each port the whole
    server), so the utilisation NetBox computes is draw over capacity.
  * **NetBox stores volts and whole amperes.** `watts` is converted with the
    declared `voltage` (and `phase`): 15000 W at 230 V is 65 A, which NetBox
    shows as 14950 W. When you know the circuit, declare `amperage` instead of
    `watts` and the feed is exact.
  * **`max_utilization` is the derating.** The share of the circuit that may
    be drawn, in percent: `{ amperage: 32, max_utilization: 80 }` is a 32 A
    breaker loaded to 80 %, which NetBox shows as 5888 W at 230 V. Left out,
    it is 100, so the feed delivers what you declared (NetBox's own default
    would take 20 % off). With `watts`, the amperage is sized so NetBox still
    shows the watts after the derating.
  * **`supply` is `ac` or `dc`.** Left out, AC. A DC feed is single-phase.
  * **What is required.** `panel`, `feeds`, `voltage` and one of `watts`
    or `amperage`. `phase`, `supply` and `max_utilization` may be left out
    and are then NetBox's single-phase and AC, and 100 %. A rack's own `power:` is merged with
    the one in `defaults` field by field, so it names only what differs;
    `watts` and `amperage` replace each other.
  * **A device names feeds its rack has.** `power.feeds` on a device whose
    rack declares no power, or not that feed, is an `unknown-power-feed`
    error. A device's `power:` is merged with its file's `defaults` in the
    same way, so a server that sets its own draw keeps the feeds.
  * **The YAML decides where a port is.** The sync puts the power ports of a
    device that declares `power.feeds` onto the feeds, and moves them when
    the list changes. A declared device that no longer lists a feed is
    taken off it by the next sync that reconciles the device, even when other
    devices keep the feed's cable in use. A port of a device the YAML does
    not declare stays where it is, and a port somebody cabled to a PDU outlet
    is reported and left alone. The power panels, feeds and cables carry the
    `gitops` tag and are removed by a `--prune` sync once the YAML no longer
    declares them.
  * **Behind PDUs.** A device behind PDUs names them instead of feeds, and
    each PDU names the feeds its inlets are on:

    ```yaml
    # inventory/hardware/passive/pdus.yaml
    devices:
      - { name: "pdu-a01-a", device_type: "apc-ap8941", rack: "rack-a01", power: { feeds: ["A"] } }
      - { name: "pdu-a01-b", device_type: "apc-ap8941", rack: "rack-a01", power: { feeds: ["B"] } }
    # inventory/hardware/active/servers.yaml
    defaults:
      power: { pdus: ["pdu-a01-a", "pdu-a01-b"] }   # PSU-1 to PDU A, PSU-2 to PDU B
    ```

    The sync cables each port to the first free outlet of its PDU, outlets
    in the order of their names, with one cable per port. A port already on
    an outlet of the PDU it is given stays where it is, so the outlets do
    not shift from one sync to the next. A port moves from a feed to a PDU
    when the list changes. A port on another PDU's outlet moves only when the
    sync made that cable; one cabled by hand is reported and left. A PDU is
    any device with power outlets. Its inlet keeps no `maximum_draw` or
    `allocated_draw`, which NetBox would otherwise copy from the device type:
    with neither, NetBox adds up what is plugged into the outlets, and the
    rack counts it. A PDU whose `power:` declares a draw keeps that. `power.pdus`
    naming a device that is not declared (`unknown-pdu`) or has no outlets
    (`pdu-without-outlets`) is an error; a PDU in another rack is a warning,
    and so is one given more ports than its type has outlets
    (`pdu-over-capacity`). A port that finds no outlet is reported and the
    sync is not recorded as complete, so the next one is a full sync that
    tries again. A device whose `power.pdus` is removed comes off the outlet
    cables the sync made, in the next sync that reconciles it.
  * **Utilisation needs an allocated draw.** NetBox adds up `allocated_draw`,
    which `scan` measures or the device's `power:` block declares. Until one
    of them has run, a rack shows its feeds at 0 %. `scan --write-power` (or
    the `idrac_scan` CI job) writes the measured draw into the device's
    `power:` block. For a device no scan reaches, `rackpower --write`
    proposes one (see below).

#### Adding rack power step by step

`netbox-gitops rackpower` names the racks without a `power:` block and the
devices with PSUs that declare neither feeds nor PDUs, with the line each
lacks. In a rack with PDUs it proposes the chain: each PDU on the rack's
feeds in turn (the first PDU's inlet on feed A, the second's on B, by the
order of their names), and every other device with PSUs behind the PDUs. A
rack without PDUs has its devices on the feeds. PDUs are included though
they are often filed as passive hardware:

```bash
./netbox-gitops rackpower --watts 15000
```

```
1. Racks: the feeds of each rack and what they deliver
  ✗ definitions/racks/berlin-dc.yaml: 8 racks with no power block: rack-a01, rack-a02, ...
        power: { panel: "berlin-dc", feeds: ["A", "B"], voltage: 230, watts: 15000 }

2. Devices: which feeds the power ports are cabled to
  … waiting for their rack's power block: 28 devices: srv-01, srv-02, ...
```

`--watts` is what each feed delivers, and the one value the command cannot
know; `--voltage` (230), `--feeds` (A,B) and `--panel` (the rack's site) have
defaults, and all four end up written in the YAML, where you can read and
change them. `--write` inserts the lines under a comment saying where they
come from: into the file's `defaults:` when every rack (or device) of the
file lacks the same line, else into each entry. An entry written on one line
(`- { name: "pdu-a" }`) takes the block inside its braces, the comment on a
line above it; the draw goes in the same way. An entry that has a `power:`
block already is named with the line to add by hand. Devices without PSUs
in the YAML are left out: run [`psu`](#adding-psus-step-by-step) first.
Passive hardware is left out too, except PDUs.

The values are a starting point. When a rack turns out to have other feeds,
change its `power:`; when a server is on other feeds, change its
`power.feeds`; nothing else has to be rewritten.

The third step is the draw. NetBox counts a port on a feed that has no
`allocated_draw` as 0 W, so a rack whose devices declare none shows 0 %
however full it is. For each device on a feed whose YAML declares no
`allocated_draw`, the most exact value there is is taken:

1. **The scan.** A device a scan source in `collectors.yaml` reaches gets
   nothing here: `scan --write-power` (the `idrac_scan` job) proposes what
   its BMC measures. A guess is never written for it, because once in the
   YAML the guess would win over the measurement.
2. **Its type's typical draw.** A device or PSU module type that gives its
   power ports an `allocated_draw` (the library has one for many switches:
   310 W per PSU of an S5248F-ON) needs nothing written; the sync fills it
   into ports that have none.
3. **The library's typical draw.** With `--library`, the same from the
   library's entry for the type when the repository's type lacks it.
4. **A default you give.** `--draw-default storage=550` (repeatable, or
   comma-separated) is the draw per power port of every device of that
   role or device type slug; a device type's wins over a role's. This is
   for hardware the library has no figure for, storage systems mostly:
   take the value from the data sheet.
5. **A share of the PSU rating.** `--draw-percent` (50) of the
   `maximum_draw` of a power port, written under a comment that calls it a
   guess. Server PSUs carry only their rating in the library, so this is
   what most servers no scan reaches get. The share is per port, as the
   scan's value is: 50 % of a 1400 W PSU is 700 W on each port.

PDUs are left out: their load is what is plugged into them. A device with
neither a draw nor a rating is named.

Storage systems come in through `psu`: a parent chassis is looked at though
it has no interfaces of its own. Matched to the library (under its current
name, with the [power defaults](#power-defaults)' `model_aliases`), it gets
the PSU bays the library gives it. The library has no PSU module for
storage, so a chassis gets the PSU the power defaults name for it (the
shipped file has one for the PowerScale / Isilon A300, carrying Dell's
figures for the chassis), else a fixed power port per bay, without a rating,
whose draw is then the `--draw-default` for its role or type. A `collectors.yaml` that cannot be
read leaves the step unchecked rather than guessing.

```
3. Draw: what NetBox adds up for each device on a feed
  ✓ typical draw from their device or module type: 3 devices: leaf-01, leaf-02, leaf-03
  … measured by `scan` (run idrac_scan): 24 devices: srv-01, srv-02, ...
  ✗ no draw, a guess at 50 % of the PSU rating: 1 device
        lab-srv-01: allocated_draw: 700 (PSU 7DWXY)
```

The guess goes into the device's own `power:` block, next to its feeds.
Replace it with a measurement when you have one.

#### Power defaults

What `psu`, `rackpower` and `scan` know about hardware beyond the YAML and
the library is data, in `definitions/power_defaults.yaml`; no model is built
into the tool. Without the file, only the YAML and the library are used.
Copy `example/definitions/power_defaults.yaml` to start from:

```yaml
psus:              # PSUs the library lacks, and the hardware they ship in
  - model: "PowerScale A300 PSU"
    manufacturer: "Dell"
    power_ports:
      - { name: "PSU-{module}", maximum_draw: 1230, allocated_draw: 1070 }
    ships_in: ["PowerScale A300"]       # device type models or slugs
usual_psus:        # the usual PSU of a line, by the start of the model name
  - { model_prefix: "PowerEdge", module_type: "7DWXY" }
psu_counts:        # PSU bays for a model the library lacks, if not two
  "PowerEdge XE9680": 6
model_aliases:     # older names; "" drops a word naming the form
  isilon: "powerscale"
  chassis: ""
```

* **`psus`** are module types, written as in `definitions/module_types/`,
  plus `ships_in`. For a type in `ships_in` that installs no PSU yet,
  `psu --write` proposes this one and declares it in
  `definitions/module_types/psu-guessed.yaml`. An `allocated_draw` on its
  port is the typical draw the sync fills in and `rackpower` counts.
* **`usual_psus`** name a module type in the repository or the library.
* A model in `ships_in` or `psu_counts` matches a device type's model with
  punctuation ignored and under `model_aliases`, or its slug.

To add hardware, add an entry in a merge request: a new storage system with
its PSU and the draw from its data sheet, or a server line's usual PSU.
Unknown keys and impossible values (an `allocated_draw` over the
`maximum_draw`) are errors that name the file.

## Step 3: Configure Switch Ports & VLANs

File: `inventory/hardware/active/switches.yaml`

```yaml
- name: "sw-leaf-01"
  # ... (Header params like site, role...) ...
  interfaces:
    - name: "Eth1/1"
      mode: "access"
      untagged_vlan: "Server-Vlan"
      # OR for Trunks:
      # mode: "tagged"
      # tagged_vlans: ["Vlan10", "Vlan20"]
```

A key the YAML leaves out is left as NetBox has it. To take a port out of its
VLANs, say so: `tagged_vlans: []` removes every tagged VLAN, and `mode: none`
takes the port out of 802.1Q altogether, with its untagged and tagged VLANs.
The same holds for VM interfaces.

The colour of a role or a tag is six hex digits. Quote one
that is all digits (`color: "009688"`); unquoted it still loads as written,
and a value that is not a colour is an error of `yamlcheck` and `validate`.

## Cabling through patch panels

A strand between two racks is three cables and two panel-internal bridges:

![A cable path from a server through two patch panels to a switch: patch cord, backbone, patch cord](img/cable-path.svg)

```text
srv[eth1] -- pp-a01[front 2 > rear 2] ==== pp-b02[rear 2 > front 2] -- leaf-02[Eth1/2]
   patch cord          backbone (rear to rear)           patch cord
```

The bridges are in the panel's device type (front port 2 maps to rear port 2).
The three cables are written once, on the endpoint, as the path they form:

```yaml
- name: "eth1"
  link: { via: ["pp-a01:2", "pp-b02:2"], peer_device: "leaf-02", peer_port: "Eth1/2" }
```

`via` names the panels by the front port the cord lands on, in order from
this port to the peer.

The loader derives the cables from it when the data is read. `yamlcheck`,
`validate` and a sync run with `--verbose` print each path as NetBox will hold
it:

```text
Cable path: srv[eth1] > pp-a01[front 2] > pp-a01[rear 2] > pp-b02[rear 2] > pp-b02[front 2] > leaf-02[Eth1/2]
```

  * **The panel says what its cables are.** `cable_defaults` on a patch panel
    (or in its file's `defaults:`) gives the type and colour of the cords into
    its front ports and the backbones out of its rear ports (on a one-panel
    path the rear cable is a cord and takes `front`), so a path carries only
    where it goes:

    ```yaml
    cable_defaults:
      front: { cable_type: "smf-os2", color: "yellow" }
      rear: { cable_type: "smf-os2", color: "purple" }
    ```

    A path overrides them where it differs. `cable_type`, `color` and
    `length` on the link describe its **patch cords** (both ends); the
    backbone between the panels is the panels' own and keeps their `rear`
    defaults. A hop written as a mapping sets the cable **leaving** that
    panel toward the peer, backbone included:
    `{ device: "pp-a01", port: "3", color: "green" }` makes that backbone
    green. Precedence: hop, then link (cords only), then the panel's
    defaults. They apply only to the cables a path produces; a cable declared
    on its own with a `link:` is exactly what it says, since it may be a
    different cable.
  * A path runs through one panel (cord in on the front, the rear port wired
    on to the peer) or two. A longer run would need a front-to-front cord
    between two panels, which the reconciler wires as a backbone, so it is
    refused; declare such a run as separate cables on the panels' ports.
  * Every panel on the path must be declared here with role `patch-panel`,
    and its device type (or the panel itself) must map the named front port
    to a rear port. Anything else is an error that quotes the path as written.
  * A rear port the panel already declares is reused: with no link it gets the
    backbone, with a link to the same far end and the same cable it is left
    alone (two strands on one trunk), with a link elsewhere or a different
    type, colour or length it is an error quoting both.
  * The explicit form — one `link:` per cable, the backbone on the panel's
    `rear_ports` — keeps working and is what `via` expands to. Mixing both for
    the same strand is allowed only where they agree; a disagreement is an
    error rather than one of them winning quietly.
  * The far end should be declared in this repository. A peer that exists only
    in NetBox is wired by its NetBox role at apply time, which `yamlcheck`
    cannot see (`undeclared-peer-device`).

`tests/e2e/repo-data.sh` asks NetBox to trace both sample strands end to end,
so the shape above is exercised against a real NetBox on every e2e run.

## What the controller fills in

A value the YAML leaves out and another declared object determines is filled
in when the data is loaded, and said out loud, one line per value (`Derived:
device srv-01 interface idrac: vrf "Management" (from prefix
10.0.10.0/24)`).
`validate` and `yamlcheck` print every line; a change-based sync or plan
prints the lines of the objects it picked; a full sync prints them only with
`--verbose`. The last three rows of the table are fixed defaults applied when
the object is written; they print no line. A value written in the YAML is never changed. The rules:

| Left out | Filled from | Rule |
|---|---|---|
| a device's `site` | its `rack`, or its `parent_device` | a rack is at one site; a child sits where its chassis sits |
| a device's `face` | its `position` | a positioned device is front-mounted unless it says `rear` |
| an address's `vrf` | the prefix it falls into | the most specific declared prefix containing the address, when that prefix is in a VRF |
| a prefix's `site` | its `vlan` | when that VLAN is declared at exactly one site |
| a VLAN's `group` | its site | when the site has exactly one VLAN group |
| `status` on sites, racks, VLANs, prefixes, devices, modules | — | `active` |
| the `gitops` tag | — | on every taggable object |

A device with neither `site`, `rack` nor `parent_device` is an error naming
all three. Not derived, on purpose: an interface's VLAN. A port's layer 2
(access, trunk, routed) is not implied by its address, and a wrong guess
there changes what the switch is told. With these rules a server in an existing rack is its name, its
position, its serial and asset tag, and its addresses.

## Conventions that keep the YAML small

  * **Ports live in the device type, not the inventory.** Define every
    physical port once as an interface template (Step 1). In the inventory,
    only list an interface when it needs device-specific settings, and never
    repeat its `type` — `type` on a concrete device is only needed for
    interfaces that do *not* exist in the template (e.g. virtual or LAG
    interfaces).
  * **Interfaces are enabled by default.** `enabled: true` is implied; only
    write `enabled: false` to shut a port.
  * **One interface carries `address_role: primary`.** NetBox stores a single
    `primary_ip4` and a single `primary_ip6` per device, so exactly one
    interface may claim it per address family — usually the in-band management
    NIC, not the BMC/iDRAC (an out-of-band address is documented by leaving the
    role off). The role may sit on the interface or inside its `ip:` mapping;
    both spellings mean the same thing. Two interfaces claiming it is
    `duplicate-primary-ip`, since NetBox would keep whichever one was written
    last. A dual-stack interface claims both families at once; see
    [Several addresses on one interface](#several-addresses-on-one-interface).
  * **Declare each cable on one end only.** Pick a convention (e.g. the
    server/endpoint side owns the `link:`) — the reconciler wires both ends
    from a single declaration. Declaring the same cable from both sides works
    but means every re-patch is a two-file edit.
  * **Write a run through patch panels as one path.** A strand from a server
    through the panel in its rack, the backbone, and the panel in the far rack
    to a switch is three cables; `link.via` declares it once, at the endpoint
    (see [Cabling through patch panels](#cabling-through-patch-panels)).
  * **Group shared fields in `defaults`.** One file per rack, role or
    hardware batch with a `defaults` block keeps each device down to its name,
    position and IPs. Definitions take the same block with an `items:` list,
    e.g. `defaults: { site: "berlin-dc", u_height: 42 }` for a site's
    racks.
  * **Put what every BMC or uplink shares in `defaults.interfaces`.** The
    description, VRF, status and `address_role` of `idrac` or `eth0` are the
    same on every server of a batch; written once under the interface's name,
    each device keeps only its addresses and its cable. See
    [Interface defaults](#interface-defaults).
  * **Use the short field names.** `site`, `role`, `device_type`, `rack` and
    the others in [Field names](#field-names) are what the bundled files use;
    the `*_slug` spellings still load but read worse.
  * **`face` defaults to `front`.** NetBox requires a face with every rack
    position. A device that declares `position` but no `face` is sent as
    front-mounted; write `face: "rear"` for the exceptions. It is one of the
    values the controller fills in (see
    [What the controller fills in](#what-the-controller-fills-in)); the rule is
    in the model (`EffectiveFace`).
  * **Leave out what is already the default.** `tags: ["gitops"]` is never
    needed — the managed tag is stamped on every taggable object automatically — and
    `status: "active"` is what sites, racks, VLANs, prefixes, devices and
    modules get when `status` is omitted. Write `status` only when it is
    something else.
  * **Start from the parked template.** `inventory/hardware/active/_new-server.yaml`
    holds a filled-in skeleton. The leading underscore parks it, so it is never
    applied (see *Parking a File* below) — copy a block out of it rather than
    editing it.

## Adding a server, end to end

With those conventions in place, a new machine in an existing rack is its
identity and its addresses, and nothing else:

```yaml
# inventory/hardware/active/servers.yaml — `defaults` supplies site and role,
# and `defaults.interfaces` the description, VRF and status of idrac and
# eth0 and eth0's primary-IP role
  - name: "berlin-srv-web-03"
    device_type: "poweredge-r740"
    rack: "berlin-rack-a01"
    position: 14
    serial: "WEB03-SN-KLMNO"
    tags: ["production"]

    interfaces:
      - name: "idrac"
        ip: { address: "10.10.10.103/24", dns_name: "berlin-srv-web-03-idrac.example.com" }
      - name: "eth0"
        ip: { address: "10.10.20.103/24", dns_name: "berlin-srv-web-03.example.com" }
        link: { peer_device: "berlin-leaf-01", peer_port: "Eth1/4", cable_type: "dac-active" }
```

Then check it before it reaches NetBox:

```bash
go run ./cmd/yamlcheck definitions inventory
```

Nothing else has to change — the switch side is wired from the server's
`link:`, and the ports come from the device type. The switch is edited only
when the new port needs a VLAN it does not already have.
