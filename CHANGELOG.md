# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project aims to adhere to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Because this controller can **delete objects from a live NetBox** when run with
`--prune`, treat this file as an upgrade safety document rather than
bookkeeping: read the entries between the version you last ran and the one you
are about to run before applying a sync with pruning enabled.

## [Unreleased]

### Added

- **Devices take a `platform` and a `cluster`.** The platform (an operating
  system or firmware, by slug) and the cluster the device is a host of (by
  name) are written to the device, exported from NetBox, compared by the
  drift detector and checked by `yamlcheck`: `unknown-platform` and
  `unknown-cluster` as for VMs, plus `platform-manufacturer` and
  `cluster-site` for the two conditions NetBox puts on them. A device that
  names neither leaves the values NetBox has alone. A cluster new in the
  same run, or one the same run moves to the device's site, is assigned in
  the virtualization phase, once it is there.
- **`netbox-gitops drift` finds what was changed in NetBox by hand and
  writes it into the YAML.** It reads NetBox's change log for the entries
  that are not the controller's and reports the fields a person wrote last,
  that still differ from where they started, and that the YAML does not
  hold. A YAML change that is merged and not applied is therefore never
  taken for drift, and a field both sides changed is a conflict that is
  reported and not written. `--write` edits the files in place (a value on
  its line, one port taken out of a range, an override of a file's default
  on that object only), keeps comments, and loads every edited file back to
  check it. Deleted objects, objects nobody declares and a removed `gitops`
  tag are reported for a decision. The command only reads NetBox. The new
  pipeline job `netbox_drift` keeps one merge request with the result and
  runs before the scheduled full sync, which would otherwise revert the
  edits. What is at stake is not estimated: the detector plans a full sync
  and reads from its plan which declaration an object belongs to and what a
  sync would undo, so every kind of object the sync manages is covered, and
  after `--write` it plans again and puts the files back unless the plan
  only got smaller. See [docs/DRIFT.md](docs/DRIFT.md).

- **`defaults.interfaces` accepts a range of ports as a key.**
  `"ethernet1/1/{1-52}": { mtu: 9216 }` gives every listed port of that range
  the default, so a switch file no longer repeats the same value on each
  port. A key naming a single port is merged over the range it falls into,
  and a device's own value still wins over both. Two ranges covering the
  same port are an error; a range none of whose ports is listed is reported
  like a name that matches nothing.

### Fixed

- **Second review of the delete-on-review work.** A prefix declared without
  a VRF that NetBox also holds in a VRF is the one in the global table; the
  sync no longer stops on it as ambiguous. `drift --write` proposes none of
  what a prune would keep while the prune base is not known (uncommitted
  changes, a commit missing from the clone): those may be objects a commit
  removed. With findings written, the kept objects are planned and exported
  against the YAML as it is after that write. A port its device type gave a
  device that a commit removed goes with the device and is no longer reported
  as kept. `deletions.yaml` rejects one kind and ID listed twice. A failed
  `git status` is reported as such, not as uncommitted changes. Ignored
  files that do not load together are told apart by halving, not by one
  full load per file. A new tenant whose name a tenant of another group
  has is created: a tenant's name is its second key only within its group,
  as NetBox keeps it unique (a tenant group's name stays unique across every
  parent).
- **Scenario test of the delete-on-review work** (200 devices, five NetBoxes
  incl. 4.2.6). A removal a change-based sync announced is deleted by the
  next pruning run: every commit since the last pruning run's commit counts,
  not only that commit. A power cable with an end on a device a commit
  removed goes with the device instead of staying with one end, kept for
  ever; a cable the power cabling took off in the same run is no longer
  also reported as kept (or, in a dry run, planned twice); and
  `deletions.yaml` deletes an object whose key cannot be read (a cable with
  one end) by its ID. The parts of an object deleted through
  `deletions.yaml` (its interfaces, MAC and IP addresses, services) go with
  it, not reported as kept; an entry whose ID is wrong deletes nothing and
  hides none of them. A commit since the last pruning run whose YAML does
  not load no longer holds the prune base: what only it declared is kept and
  reported. An ignored file that
  does not load holds an address it names by host and a cable it names by
  one end, and such a key is reported as held for that reason. `drift
  --write` proposes a kept device: the gitops tag the sync then adds to
  what NetBox made for it no longer rolls the proposal back, and the report
  shows the proposed objects as written. A prefix
  declared without a VRF no longer takes over the same CIDR the YAML
  declares in a VRF; it is created in the global table. Two declarations of
  a slug-keyed kind (site, role, platform, tenant group, tenant, tag, RIR,
  cluster type, cluster group, device type) under one slug, or a
  `rename_from` naming another declaration's slug, stop that kind before
  any of it is written, as for devices, VLANs and VMs.
- **Older bugs the scenario test found.** An unquoted colour of digits
  (`color: 009688`) keeps its digits instead of going out blank and failing
  the apply, and a colour that is not one is an error of `yamlcheck` and
  `validate`. The ports an installed module brings get the `gitops` tag like
  the device type's, are never pruned on their own, and can be listed in the
  commit that installs the module: modules are installed before the ports
  are looked at, adopt a port of their name that exists already, and need no
  `type` on it in `yamlcheck`. A module whose `module_type` changes is
  installed again, so the device gets the new type's ports. `yamlcheck`
  takes an interface renamed with `rename_from` from a template interface as
  typed. `--only devices` loads the device types and racks devices need,
  so cable paths through panels resolve and racks are found.
  `tagged_vlans: []` removes the last tagged VLAN, and `mode: none` takes a
  port out of 802.1Q. A link on a panel's rear port is no longer laid on the
  front port of the same name. A dry run finds a tenant within a group whose
  slug it plans back. A prune deletes a subinterface before its interface,
  and keeps a removed tenant or VLAN that objects in NetBox still carry
  (reported with them, removal held open) instead of failing with a 409
  after deleting everything else. A device that moves site with its cluster
  moves in one sync. On NetBox 4.2 before 4.2.9 a VLAN at a site in a group
  not scoped to that site is reported before anything is written, by the
  sync and by `validate`. `drift` reports a MAC address changed by hand on a
  declared VM interface as a change of its `mac_address`, and names the file,
  line and device of power ports, feeds and power cables.
- **A run limited in scope no longer takes another declared device's or VM's
  object.** With `--device`, `--vm`, `--site` or a change-based sync, a
  device or VM in scope could find, by serial, asset tag, slot or vmid, the
  managed object of one the run left out and rename it into itself. The
  objects under the name or `rename_from` of a declaration out of scope, and
  those its own identities find, now stay its own.
- **One untagged object is adopted by one declaration only.** Two
  declarations whose adopt lookups found the same object (a VLAN by its
  group and another by its site) both took it and overwrote each other on
  every sync; the run now stops and names both. A managed object a
  `rename_from` claimed is not adopted by another declaration either.
- **`--prune` keeps the base while a removal is not done.** When an object a
  commit removed was kept (another managed object has its key, it is still
  referenced, its kind was not pruned in this run), the prune base no longer
  moves past the removing commit, so the object still counts as removed next
  run instead of being lost to `deletions.yaml`.
- **An ignored file that does not load no longer stops commit-based
  deletion.** Each ignored file is loaded on its own when they do not load
  together; one that fails is reported, keeps only the removed objects it
  names, and holds the base until it loads.
- **`--detailed-exitcode` documents that kept objects exit 2.** An undeclared
  managed object `--prune` keeps is a difference between the YAML and NetBox;
  the flag help, CONFIGURATION.md and USAGE.md now say so.

- **A pruning run that cannot tell what was removed no longer moves the base.**
  When the ignored files did not load, or the YAML at the last pruning run's
  commit did not load with this controller, `--full --prune` still recorded
  `pruned=` at HEAD, and what the commits in between removed was never
  deleted. The base now stays; for a base that does not load, the warning says
  how to give it up (reset `pruned=` and `commit=` on the state tag, and list
  what was removed since in `deletions.yaml`).
- **The base survives an interrupted sync after the upgrade.** A state from
  before `pruned=` existed holds the base only as `commit=`; the in-progress
  note left it out, so a sync that failed made the next prune start over and
  drop the pending removals. The note now carries it.
- **An interface address without a VRF, removed by a commit, is pruned in
  whatever VRF it was matched.** The IP match pairs it with the one managed
  address with its host in any VRF, but the prune compared the VRF-less key
  with the object's `VRF/address` and kept it for ever. It now counts as
  removed when no other managed address has that address.
- **`deletions.yaml` entries need an `id`.** An entry without one loaded, never
  matched, and was reported as "already gone". The log now also says why an
  entry was not reached: declared again, its kind not pruned this run, kept
  by the prune before asking, or no managed object with that ID.
- **`drift --write` puts every file back when a write fails part way**, as it
  already did when the written proposal did not prove out.
- **An IP range whose start or end address changed is moved, not created a
  second time.** NetBox refuses a range that overlaps another one in the same
  VRF (`Defined addresses overlap with range …`), and the old range was only
  pruned at the end, so the run stopped at the new one. A managed range that
  overlaps the declared one and no other declaration keeps is now updated to
  the new addresses in place, keeping its ID; the change-based plan no longer
  lists it as no longer declared.

- **A cluster that moves to its devices' site and the devices that join it
  sync in one run.** Devices are reconciled before clusters, so the device
  update named a cluster NetBox still held at its old site, NetBox refused it
  (`The assigned cluster belongs to a different site`) and the whole run
  stopped; the assignment had to wait for a second sync. A device whose
  cluster the YAML declares at the device's site, while NetBox still holds it
  elsewhere, now gets it after the clusters, like a cluster new in the run,
  and a dry run plans it the same way. That later assignment also kept only
  the `gitops` tag on the device and dropped the tags the YAML gives it, for
  clusters new in the run too; it now sends them along. A device that changes
  site together with a cluster it already belongs to leaves the cluster in
  the same write that moves it, since NetBox moves neither while the other
  is at the old site, and gets it back once the cluster has moved: one
  commit and one sync.

- **An ASN's sites are stored on NetBox 4.2.** That release keeps the
  assignment on the site (`asns`) and drops a `sites` sent to the ASN
  without a word, so the sites were never assigned and every plan showed
  the same update again. The sync asks the endpoint which fields it takes
  and, where `sites` is not among them, sets the assignment from the site's
  side.

- **A dry run now counts data cables.** A cable a sync would create, change
  or delete was only logged in `--dry-run` and missing from the plan: not in
  the summary, not in `--output json`, and a run with nothing but cable
  changes exited 0 under `--detailed-exitcode`. They are in the plan now.
  A cable's declared `type`, `color` and `length` are sent only when they
  differ from what NetBox has, so a cable that already is as declared is no
  longer patched on every sync.

- **A template interface missing on a device is created with the template's
  type.** NetBox adds a device type's interfaces only when it creates the
  device, so after a device's type changed the new template's interfaces are
  missing. Declared without a type, as a template interface usually is, the
  create failed with "type: This field is required". The type now comes from
  the device type when the device lacks the interface; an existing interface
  keeps its own type.

- **A managed device the YAML moved to another site is moved, not created
  twice.** A device is looked up by name within its declared site, so after
  its site changed the lookup missed it: the create failed with "device with
  this asset tag already exists", or, without an asset tag, left a second
  device for prune to delete the original with its interfaces, addresses and
  cables. When the declared site has no device of that name, the one device
  of that name carrying the `gitops` tag is now updated and moved instead.
  An unmanaged device of the same name is not taken over.

- **A managed VM the YAML moved to another cluster is moved, not created
  twice.** A clustered VM is looked up by name within its declared cluster,
  so after its cluster changed the lookup missed it: a second VM was
  created, moving the primary address over failed with "Cannot reassign IP
  address while it is designated as the primary IP for the parent object",
  and prune would have deleted the original with its interfaces, MAC
  addresses and services. When the declared cluster has no VM of that name,
  the one VM of that name carrying the `gitops` tag is now updated and moved
  instead. An unmanaged VM of the same name is not taken over. A
  change-based plan no longer lists a moved device or VM as no longer
  declared, since neither is left behind any more.

- **An object with a half assignment can be adopted.** NetBox can hold an IP
  address with an `assigned_object_type` but no `assigned_object_id`, for
  example when its interface is gone. NetBox rejects every change to such an
  object with "assigned_object_id: This field cannot be null.", so the first
  sync stopped at the tag write. An update now clears the dangling type
  along with its own changes and logs a warning; the reference points at
  nothing, so no information is lost.

- **An interface whose VLANs do not fit its mode can be adopted.** NetBox
  can hold an interface with tagged VLANs but no 802.1Q mode (or `access`
  or `tagged-all`), or with an untagged VLAN but no mode, and rejects every
  change to it with "Interface mode does not support tagged vlans". When the
  YAML declares no mode, an update now sets the mode to `tagged` (or
  `access` for an untagged VLAN alone), so the VLANs stay, and logs a
  warning. A declared mode is left as declared.

- **A VLAN already in its declared group is found even when its site
  differs.** The sync looked a VLAN up by site and VID only, so after a site
  was merged into another, every VLAN still at the old site was missed and
  its create failed with "VLAN with this Group and VLAN ID already exists".
  A VLAN declared with a group is now looked up by group and VID first, and
  the existing VLAN is moved to the declared site. A VLAN not yet in the
  group is still found by its site.

- **A VM interface's MAC address no longer fails with "Select a valid
  choice".** The sync looked up an existing MAC address by
  `assigned_object_type=virtualization.vminterface`, which some NetBox
  releases only accept as a content type ID, so every VM with a
  `mac_address` stopped the run with a 400. The lookup now uses
  `vminterface_id`, with `assigned_object_id` kept as a guard.
- **`interface-not-in-template` no longer reports breakout ports.** A switch
  names the sub-ports of a port in breakout mode after the port, with a colon
  and a lane number (`ethernet1/1/25:1`). Which ports are broken out differs
  from switch to switch, so they cannot be in the device type; an interface
  named like that is now accepted when the port before the colon is a
  template port.
- **`ip-vrf-mismatch` accepts a network declared in several VRFs.** NetBox
  allows the same prefix in more than one VRF. The check kept one VRF per
  prefix, so every address in the other VRF was reported as an error. An
  address now fits when its VRF is any of those the prefix is declared in,
  and the message names all of them. No VRF is derived for an address
  without one from such a prefix, since the prefix does not say which; the
  address has to name its VRF.
- **Power cabling: a change-based sync ends where a full one would.**
  - A declared power cable that could not be made (the PDU has no free
    outlet, the PDU or the rack's feed is not in NetBox, the device has no
    power ports) now leaves the run incomplete, as a network cable whose port
    is missing does: the commit is not recorded as synced, so the next sync
    is a full one and tries again, and that run prunes no cables. Before,
    the commit was recorded and the port stayed uncabled until somebody ran
    `--full`.
  - Outlets added to a PDU's device type reach the PDUs that already exist.
    NetBox copies outlet templates only when it creates a device; the sync
    now creates the missing ones, as it does for power ports.
  - A device that no longer declares `power.pdus` (or `power.feeds`, when no
    other device of the run declares feeds) comes off the outlet or feed
    cable **the sync made** in that same run, so the outlet is free for the
    next device. Before, the cable stayed until a full `--prune`. A cable
    made by hand is left alone.
  - Outlets a run frees count as free in that run: two servers that swap
    PDUs both move, also when every outlet is taken.
  - A rack's `phase` and `supply` are sent when they are left out too
    (single-phase, AC, as documented), so a feed goes back to them once the
    field is removed. Before, a feed made DC stayed DC.
- **Power is read in batches.** The power ports and outlets of the devices
  of a run are listed 50 devices per request and their cables 50 per
  request, instead of two listings per device and a read per cable; the rack
  of a device on feeds is taken from the device the sync just applied.

- **yamlcheck warns about a PDU with too few outlets**
  (`pdu-over-capacity`): `power.pdus` puts more power ports on a PDU than
  its device type has outlets.

- **The propose jobs push to `CI_SERVER_URL`.** They pushed to
  `https://${CI_SERVER_HOST}/…`, which a self-hosted GitLab on another port
  or on plain http does not answer.
- **Nothing in the propose jobs is hardcoded.** The commit and push they
  each repeated is one shell function (`.propose_git`), and what it wrote in
  as literals is now a variable with the old value as default:
  `GITOPS_BOT_NAME`, `GITOPS_BOT_EMAIL`, `GITOPS_PUSH_USER`,
  `GITOPS_MR_TARGET`. `rack_defaults` takes `RACK_FEED_VOLTAGE`,
  `RACK_FEEDS` and `RACK_POWER_PANEL` besides the watts, and both library
  jobs `DEVICETYPE_LIBRARY_REF`.

- **`export` and `tidy` no longer put objects into a parked file.** A file an
  ignore pattern matches (`_*.yaml`, `--ignore-file`, `IGNORED_FILES`) counted
  as the file that "holds a kind", so objects were added or sorted into a file
  the sync does not read; sorted there by `tidy`, a `--prune` sync would have
  deleted them from NetBox. `tidy` also leaves an export file alone that an
  ignore pattern parks, and its check now compares what the sync applies as
  well as what the directory declares.
- **`tidy` only sorts files that carry the export's header.** A hand-written
  file that is merely named `imported*.yaml` is left and named in the report.
- **`export`: a file that steps aside as `<name>-2.yaml` can no longer land on
  another file of the same export** (sites `dc` and `dc-2`) and overwrite it.
- **`export --out <elsewhere>`** writes the whole of a repository file with
  the exported objects added, where it used to write a file of that name with
  the new objects only: copied over the repository's file, that would have
  undeclared everything in it.
- **A load fails while `inventory/discovered/hardware/` still holds a file
  that is not parked**, instead of no longer declaring its devices in silence
  (see "Removed" below). Move the devices into `inventory/hardware/`.
- **`idrac_scan` proposes what a scan measured even when the scan failed for
  some device**, and fails afterwards; before, it stopped without a merge
  request although NetBox and the YAML were written.
- **`.gitlab-ci.yml`: the `e2e` job's script is valid again.** Two `echo`
  lines containing `: ` were read as YAML mappings, so GitLab rejected the
  whole file ("script config should be a string or a nested array of
  strings").
- The blank line `export` and `tidy` put between two objects goes above the
  comment that heads the second one, not between the comment and its object.

### Changed

- **Devices are matched by name before the device phase writes anything.**
  Every device tagged `gitops` is listed once per run, whatever its size, and
  each declared device is paired with the one of its name at any site (or
  with the one under its `rename_from`), then updated by ID. A device moved
  to another site, or renamed and moved in the same run, is updated in one
  write instead of being created a second time; the special lookup across
  sites is gone. `--dry-run` plans with the same match.
  - **Two `gitops`-tagged devices of one name stop the run** before the
    device phase writes. The error names every such name with the IDs and
    sites of its devices; delete the ones not meant, or remove the `gitops`
    tag from them.
  - **An untagged device is still adopted** when it has the declared name at
    the declared site: it gets the `gitops` tag, as before. An untagged
    device of that name at another site is left alone and a new device is
    created. Two untagged devices of the declared name at the declared site
    (possible with different tenants) now stop the run; before, the first
    one NetBox returned was taken. A `rename_from` that names only an
    untagged device still stops the run, now before the device phase writes:
    rename it in NetBox by hand, or declare it under its current name first
    so it is adopted.
  - A full, unrestricted sync lists the `gitops`-tagged devices the YAML no
    longer declares in one info line. It deletes nothing; that is still
    `--prune`'s.
- **VMs are matched the same way, by name before the first VM is written.**
  The `gitops`-tagged VMs are listed once per run and each declared VM is
  paired with the one of its name in any cluster (or under its
  `rename_from`), then updated by ID. A VM moved to another cluster, or
  renamed and moved in the same run, is one update; the special lookup across
  clusters is gone. Two `gitops`-tagged VMs of one name stop the run with
  their IDs and clusters. An untagged VM is adopted when it has the declared
  name in the declared cluster (by name alone for a VM without a cluster);
  one in another cluster is left alone. Two untagged VMs of the declared name
  there now stop the run instead of the first being taken, and a
  `rename_from` that names only an untagged VM stops it before the VM phase
  writes. A full, unrestricted sync lists the undeclared `gitops`-tagged VMs
  in one info line and deletes nothing.
- **VLANs are matched the same way, by VID within their group or site,
  before the first VLAN is written.** A VLAN's key is its group and VID, or
  its site and VID for a VLAN without a group; `rename_from` still holds the
  previous VID. The `gitops`-tagged VLANs are listed once per run and each
  declared VLAN is updated by ID. A VLAN in a group whose site changed is one
  update, without the special lookup in the group; one without a group stays
  bound to its site. Two `gitops`-tagged VLANs with one key stop the run
  with their IDs, groups and sites. A VLAN nothing tagged matches is looked
  up as before, in its group, then at its site by VID: an untagged one is
  adopted, and a VLAN that gains a group is found at its site and given the
  group. A `rename_from` that names only an untagged VLAN stops the run
  before the VLAN phase writes. A full, unrestricted sync lists the
  undeclared `gitops`-tagged VLANs in one info line and deletes nothing.
  The plan names a matched VLAN `name=<vlan name>` instead of
  `site_id=<id>` or `group_id=<id>`.
- **IP ranges are matched the same way, by VRF and addresses, before the
  first range is written.** The `gitops`-tagged ranges are listed once per
  run instead of once per declared range, and each declared range is updated
  by ID. The same addresses in two VRFs are two ranges. A range whose
  addresses changed is still moved in place: among the tagged ranges of its
  VRF that no declaration has under its addresses, the one it overlaps is
  the range it was. Two declared ranges overlapping one such range now stop
  the run before a range is written, as do one declared range overlapping
  several such ranges (delete or shrink the ones not meant; before, the
  range was created and NetBox refused it mid-run) and two tagged ranges
  with the same VRF and addresses. An untagged range with the declared addresses is
  adopted; an untagged range that only overlaps is left alone (the create
  is refused by NetBox, as before). A full, unrestricted sync lists the
  undeclared `gitops`-tagged ranges in one info line and deletes nothing.
  The plan and the log name a matched range by its declared addresses,
  `<start>-<end>`, instead of `id=<id>`.
- **IP addresses are matched by VRF and host, not by host and mask.** A mask
  changed in the YAML, a VRF changed in the YAML or in NetBox, and an address
  moved to another interface of the same device or VM update the existing
  address instead of creating a second one, and so does an address moved to
  another device or VM. A primary address that moves is released on its old
  device or VM first, as NetBox requires. For a VRF change, exactly one
  unclaimed `gitops` address with the same host in another VRF on the same
  device or VM is taken as the one that moved; two such addresses stop the
  run before an address is written. An address or prefix whose `vrf` does not resolve is
  skipped with a warning and its kind is not pruned in that run; before, the
  VRF was dropped and the address looked up without one.
- **Cables are identified by the type and ID of both ends.** An interface and
  a front port with the same ID were taken for each other, so a cable on the
  wrong port could be kept or deleted. The cables of a run's devices are read
  in batches of 50 devices instead of two reads per port. A correct cable is
  now checked like any other object, so a type, colour or length edited in
  NetBox is set back. A cable on a port with more than one termination on a
  side is not the declared cable and is replaced, as other blocking cables
  are. A failed cable read stops that cable instead of counting as "no
  cable".
- **A changed slug updates the object instead of stopping the run.** Sites,
  tags, roles, platforms, tenants, tenant groups, cluster types and groups,
  RIRs, VLAN groups and device types whose slug changed (in the YAML without
  `rename_from`, or in NetBox) are found by their name (a device type by
  manufacturer and model) and updated; the create used to collide with the
  unique name. Two objects with that name, or one whose slug another entry
  declares, stop the run before it is written. VLAN groups are keyed by
  scope and slug, so the same slug in two scopes is two groups.
- **A rack moved to another site is moved, not created again.** The rack
  keeps its devices; `rename_from` and a site change in one commit work
  together. The rack's power feeds are matched on the rack and renamed or
  moved to the new site's panel in place, so their cables stay. Racks are
  read in one listing and feeds in batches, so a converged run asks less.
  Two `gitops` racks with the same name at other sites stop the run before a
  rack is written.
- **A device, VM or VLAN renamed in NetBox is renamed back.** When the name
  (or a VLAN's VID) no longer matches, the sync takes the one unclaimed
  `gitops` object with the same asset tag, then serial, then rack position
  (device; refused when the device type, serial or asset tag differ), the
  same `vmid` in the cluster (VM), or the same name in the group or site
  (VLAN), and sets it back to the YAML. Before, a second object was created
  and the edited one was pruned with its interfaces, addresses and cables.
  Two candidates stop the run. Only fields the YAML declares are used.
- **`--prune` decides from one record.** Every object the sync writes,
  finds unchanged or matches is recorded as declared, and every object a
  declared one points at is kept, by an explicit table of which field refers
  to which kind (an IPAM role was read as a device role; types, groups,
  panels, module bays and parents were not followed). A full, unrestricted
  sync lists the undeclared `gitops` devices, VMs, VLANs, IP ranges, IP
  addresses and racks in one info line each.
- **Half-connected and hand-made cables are no longer deleted.** The
  end-of-run sweep deletes only cables with no end on either side; a cable
  that lost one end (its other device was deleted in NetBox) is kept unless a
  commit removed it or `deletions.yaml` lists it. A feed cable without the
  `gitops` tag is never deleted by rack power: if a declared device needs
  that feed, the run stops and names the cable.
- **An address on an interface without a VRF no longer takes another
  device's address.** It is matched only to an address of its host on the
  same device or VM, or assigned to nothing; otherwise it is the global
  table's own address.
- **BREAKING: one key declared twice, or two declarations swapping names
  through `rename_from`, stop the run** before anything is written. Before,
  the second declaration overwrote the first one's object.
- **Kept objects are in the plan again.** An undeclared managed object that
  `--prune` keeps is listed in `--output json` (action `keep`, with key, ID
  and reason), counted in the summary (`N kept`) and makes
  `--detailed-exitcode` return 2, as a pending delete did before D13. The
  JSON record of every object now carries its `id`, and objects updated by ID
  are labelled by their name (`name=<name>`).
- **`drift --write` proposes kept objects whenever there are any**, not only
  when someone edited NetBox in the change-log window.
- **A file parked by renaming it (`_x.yaml`) keeps its objects.** `--prune`
  no longer counts it as removed by a commit; the run names the files.
- **Lint warns about a `deletions.yaml` entry the YAML still declares**
  (`deletion-declared`); `schema/deletion.json` validates the file in editors.
  The sync state tag `gitops-state` carries a new `pruned=` field.
- **Pipelines:** `go_plan_full` and `go_apply_full` set `GIT_DEPTH: "0"`; a
  copied pipeline needs it for `--prune` to delete anything. `make bench`
  measures requests and time against a NetBox; the e2e scripts refuse a
  remote NetBox unless `E2E_ALLOW_REMOTE_NETBOX` is set.
- **A full sync reads in bulk.** Interfaces, ports, module bays, modules,
  device bays, templates and IP addresses are listed for up to 50 devices,
  types or hosts per request instead of one request per object, and
  roles, types, clusters and other global kinds answer lookups from the one
  listing of them. On a test dataset of 397 devices a converged full run
  makes 135 requests in 34 s instead of 2,601 in 396 s. What a listing did
  not read completely is still looked up in NetBox, so a failed or partial
  listing never makes an existing object look missing.
- **BREAKING: `--prune` deletes only what a commit removed (D13).** An
  undeclared `gitops` object is deleted only when the YAML that declared it
  was removed by a commit since the last pruning run (`pruned=` in the sync
  state, else `commit=`). An object that was never declared, or whose
  declaration cannot be traced in the git history, is kept and reported;
  `drift --write` writes it into the YAML as a proposal for a merge request,
  and only if the repository then plans nothing new. To delete such an object
  on purpose, list it in `deletions.yaml` (`kind`, `key`, `id`) in a reviewed
  merge request; an entry deletes only if ID, key and "managed and
  undeclared" all agree. Without a git repository, with uncommitted data,
  on a side branch or with a base that is not in the clone, nothing
  undeclared is deleted and the run warns. Scripts that used `--prune` on an
  empty data directory to clean NetBox must delete through the API instead.
- **BREAKING: two declarations that could both be one moved address stop the run.**
  When an address leaves its VRF and the same device or VM declares the host
  in two other VRFs in one commit, it is not clear which of them it moved
  to; the run now stops before an address is written and says so. Before,
  the first declaration took the address and the second was created.
  Declare one of them first, then the other in a later commit.
- **BREAKING: ambiguous lookups now stop the run.** When the lookup of a declared
  object (a site, prefix, interface, template or any other type) finds more
  than one object in NetBox, the run stops with an error that names the
  object, the lookup and every matching ID, and nothing is written for it.
  Before, the first object NetBox listed was updated. Delete the objects
  that are not meant. A device, VM, VLAN or IP range the match finds nothing
  for is now created without a second lookup, so it can no longer be
  written over an object another declaration owns: a VLAN without a group
  whose VID a declared, grouped VLAN holds at the same site is created
  instead of taking that VLAN over.
- **A full sync asks NetBox less.** Every device was looked up by name
  several times over (itself, as a parent, as a cable or power peer), one
  request each, and every interface address once. A run over ten or more
  devices now lists the devices once and the declared routing tables once,
  and reads the device bay templates once per device type. On an inventory
  of 223 devices a full `--dry-run` went from 2210 requests to 1280 and from
  3m10s to 1m48s, with the same plan. A name stops being answered from the
  list as soon as the run writes to a device of that name, creates one or
  renames one to it, and a name the list does not hold is asked of NetBox,
  as before. The same now holds for an address in a listed routing table.
- **A merge request's pipeline plans once.** `go_validate` ran the full
  `--dry-run` that `go_plan` runs right after it, so every merge request
  waited for the same plan twice. It now runs `validate` only. Two new
  opt-outs, `RUN_VALIDATE` and `RUN_PLAN` (exactly `"false"`), skip either job.

- **The addresses of `definitions/ip_addresses` are no longer looked up one by
  one.** A routing table (a VRF, or the global table) that declares ten or more
  addresses is listed once and the lookups are answered from that list, for a
  plan as for an apply. 1253 unchanged addresses took 1269 requests and 81 s
  against a local NetBox, and now take 28 requests and under 3 s. An address
  the list cannot answer exactly — a new one, one NetBox holds twice, an IPv6
  address spelled differently from how NetBox stores it — is still looked up
  on its own, so what is planned and written is unchanged.
- **`export` writes into the repository's layout instead of `imported*.yaml`.**
  A shared definition (tag, role, tenant, ...) is added to the file that
  already holds that kind; racks, VLANs, VLAN groups and prefixes go into
  their site's file (`definitions/racks/<site>.yaml`); a device type gets
  `definitions/device_types/<slug>.yaml`; devices are written as one file per
  site and device type (`inventory/hardware/active/<site>-<device-type>.yaml`)
  and VMs as `inventory/virtual/<cluster>.yaml`. A new file states what its
  objects share once, in `defaults`. An existing file is only added to, at
  the end of its list; where that is not safe (a flow-style list, a
  single-object file, `defaults` the exported object does not share) the
  objects are written next to it as `<name>-2.yaml` and the report says why.
  Files an earlier export wrote stay declared as they are; `tidy` (below)
  sorts them into the new layout. A device type goes into the folder that
  holds the types of other devices with the same role (`servers/`), else
  into `definitions/device_types/`. The `netbox_export` job
  keeps `export.patch` as its artifact instead of the `imported*` files.

### Added

- **`rackpower` proposes the draw, so a rack's utilisation is complete.**
  NetBox counts a power port without `allocated_draw` as 0 W, and only
  `scan` gave one, so devices no BMC scan reaches (switches, storage,
  servers outside every scan source) never counted. A third step now gives
  every device on a feed that declares no draw the most exact value there
  is: nothing for a device a scan source reaches (the scan measures it),
  nothing where its type gives a typical draw (the sync fills it), else the
  library's typical draw (`--library`), else `--draw-percent` (default 50)
  of its PSU rating, written under a comment calling it a guess. PDUs are
  left out. `--write` puts the value into the device's own `power:` block.
- **Storage systems count in the rack's power.** `psu` looks at a parent
  chassis though it has no interfaces, matches it to the library under its
  current name (Isilon to PowerScale, "Chassis" dropped) and gives it the
  library's PSU bays and the PSU the power defaults name for it (shipped
  for the PowerScale / Isilon A300, with Dell's figures for the chassis:
  allocated 1070 W, maximum 1230 W), so the sync fills its draw. A chassis
  with no PSU named gets a fixed power port per bay, so it has ports to
  cable. `rackpower
  --draw-default <role or device type>=<watts>` (CI: `RACK_DRAW_DEFAULTS`)
  gives such hardware its draw from the data sheet.
- **Power defaults are data: `definitions/power_defaults.yaml`.** The PSUs
  the library lacks and the hardware they ship in (`psus`), the usual PSU
  of a server line (`usual_psus`), the PSU count of a model the library
  lacks (`psu_counts`) and older product names (`model_aliases`) were
  tables in the code; `psu`, `rackpower` and `scan` now read them from the
  file. Without it, only the YAML and the library are used.
  **Upgrade:** copy `example/definitions/power_defaults.yaml` to
  `definitions/` to keep proposing the XE9680's 2800 W PSU, six bays for
  it, and `7DWXY` for PowerEdge servers.
- **Every power feed field can be declared and proposed.** A rack's
  `power:` takes `max_utilization` (the derating, in percent; default 100
  as before) and `supply` (`ac`/`dc`); a three-phase DC feed is refused, as
  NetBox does. `rackpower` writes all of them: `--amperage` (instead of
  `--watts`), `--phase`, `--supply` and `--max-utilization`, and so does
  `rack_defaults` with `RACK_FEED_AMPERAGE`, `RACK_FEED_PHASE`,
  `RACK_FEED_SUPPLY` and `RACK_FEED_MAX_UTILIZATION`. With `watts` and a
  derating, the feed is sized so NetBox still shows the watts.
- **PDUs in the power chain: `power.pdus`.** A device names the PDUs its
  power ports are cabled to, in turn, as it names feeds; the sync cables
  each port to the first free outlet of its PDU and leaves a port that is
  on the right PDU already where it is. A PDU (any device with power
  outlets) names the feeds of its inlets. `rackpower` proposes the chain
  for a rack with PDUs: the PDUs on the feeds in turn, the second PDU on
  the second feed, and every other device behind the PDUs; PDUs filed as
  passive hardware are included. Lint: `unknown-pdu`, `pdu-without-outlets`
  (errors) and `pdu-in-another-rack` (warning).
- **A PDU's inlet no longer blocks the rack's utilisation.** The sync
  copied the device type's `maximum_draw` onto every power port, a PDU's
  inlet included, and NetBox adds up what is plugged into a PDU only when
  its inlet has no draw. The sync now clears the draw of a port that feeds
  outlets, unless the PDU's YAML declares one.
- **`rackpower --write` and `scan --write-power` write into entries written
  on one line** (`- { name: "pdu-a" }`): the block goes inside the braces,
  its comment on a line above. They named such an entry and wrote nothing.
- **`rackpower` no longer takes the `pdu` role for a PDU**: a PDU is a
  device with power outlets, whatever its role.
- **`rack_defaults` does the whole chain in one merge request.** It clones
  the library, runs `psu --write` and then `rackpower --library
  --draw-percent $RACK_DRAW_PERCENT --write`: PSUs, rack power, feeds and
  draw. New variable `RACK_DRAW_PERCENT` (default `50`; `0` writes no
  guess).
- **`netbox-gitops tidy`** sorts the `imported*.yaml` files and `imported/`
  folders of an earlier export into the layout above, keeping comments and
  hand edits. It checks on a copy that the repository declares the same
  objects, field for field, before it writes. YAML only, no NetBox. Run it
  locally and review the diff, or run the manual `tidy_imports` job, which
  opens a merge request with the result. See `docs/ADOPTING.md`.

### Fixed

- **`psu --write` skipped device types an export had written.** An exported
  device type was a file of one object rather than a list of one, which the
  loader reads but `psu --write` did not find ("no file ... declares slug"),
  so those types got no PSU bays and `rackpower` then left their devices out
  as having no PSUs. Such files are edited now, and an export writes device
  types as a list of one, like the hand-written files.

### Added

- **`scan --write-power` and the `idrac_scan` job.** A scan can write the
  draw it derives (PSU capacity as `maximum_draw`, the recorded peak as
  `allocated_draw`) into the inventory: into the entry of each scanned device
  that declares no draw, as `power: { maximum_draw, allocated_draw }` or as
  two fields added to the `power:` block it has. A device that declares a
  draw is not changed; the run lists where the measurement differs. The
  manual `idrac_scan` CI job runs it on `SCAN_RUNNER_TAG` (optionally for
  `SCAN_SOURCES`, or with `SCAN_DRY_RUN=true` to leave NetBox alone) and
  opens a merge request. Once merged, the YAML owns the draw of those
  devices and a scan no longer writes it.
- **A `propose` stage for the jobs that open merge requests.**
  `netbox_export`, `psu_defaults`, `rack_defaults`, `idrac_scan` and
  `collect_proxmox` are there. All of them run only when started by hand.

- **Rack power: panels, feeds and the cables from the PSUs.** A rack
  declares `power: { panel, feeds, voltage, watts }` (or `amperage` instead
  of `watts`), usually once in its file's `defaults:`. The sync creates the
  power panel at the rack's site and one power feed per name
  (`<rack name>-<feed>`), sized to the declared watts with `max_utilization`
  100. A device declares `power: { feeds: ["A", "B"] }` and the sync cables
  its power ports to those feeds of its rack in turn, one cable per feed
  ending on every port it supplies, so NetBox shows each rack's power
  utilisation without PDUs being modelled. A port cabled to something other
  than a feed is reported and left alone. `yamlcheck` reports a device naming
  a feed its rack does not declare (`unknown-power-feed`). A `power:`
  block is now merged with the one in its file's `defaults:` field by field
  (before, a device's own block replaced it).
  **Prune:** power feeds and power panels carrying the `gitops` tag are new
  prune targets of the foundation phase; nothing the controller did not
  create carries the tag.
- **`rackpower` and the `rack_defaults` job.** `netbox-gitops rackpower`
  names the racks without a `power:` block and the devices with PSUs that
  declare no feeds; `--watts N --write` inserts the lines, into a file's
  `defaults:` where every entry lacks the same line. The manual
  `rack_defaults` CI job runs it with `RACK_FEED_WATTS` (default 15000) and
  opens a merge request.
- **`psu --write` writes the PSU declarations into the YAML.** A device
  type that declares no PSUs gets the `module_bays:` or `power_ports:` block
  of its library entry inserted into its file under
  `definitions/device_types/`. Devices with empty PSU bays get their
  `modules:` lines in the inventory file: in its `defaults:` when every
  device of the file lacks the same lines, else per device. Existing lines,
  comments and layout are untouched; a file that cannot take the lines is
  named and left alone. Where nothing says what to write, it guesses and
  marks the guess in the output and in a comment: two PSU bays for a model
  the library has nothing on (six for the PowerEdge XE9680), and as PSU the
  one the type's other devices install, one whose description names the
  model, or the usual one of the server line (`7DWXY`, 1400 W, for a
  PowerEdge). The PowerEdge XE9680 gets its 2800 W PSU, which the library
  lacks and `--write` declares in `definitions/module_types/psu-guessed.yaml`. `scan` reports a mismatch where the machine holds another
  part. Devices under `inventory/hardware/passive/` are never looked at:
  passive hardware has no PSU.
- **Pipeline job `psu_defaults`** (manual, default branch): runs
  `psu --write` against a fresh clone of the community library and opens a
  merge request with what it added. Without `GITOPS_PUSH_TOKEN` the change
  is kept as a patch in the job artifacts. `DEVICETYPE_LIBRARY_REPO` names a
  mirror of the library.

- **The rest of IPAM.** RIRs (`definitions/rirs`), aggregates
  (`definitions/aggregates`), ASNs (`definitions/asns`), route targets
  (`definitions/route_targets`, with `import_targets`/`export_targets` on
  VRFs) and IP ranges (`definitions/ip_ranges`) are declared, reconciled in
  the network phase in dependency order, pruned, exported, and checked:
  `aggregate-overlap`, `ip-range-overlap`, `ip-range-outside-prefix`,
  `unknown-rir`, `unknown-route-target`, and duplicate RIRs, route targets and
  ASNs. An IP range's VRF is derived from its prefix.
- **Services on devices and VMs** (`services:` with `name`, `protocol`,
  `ports`, `ip_addresses`, `description`, `tags`). They are written with the
  parent fields the connected NetBox expects (`parent_object_*` from 4.3,
  `device`/`virtual_machine` before), exported in both shapes, pruned when the
  devices and virtualization phases both ran, and an address a service names
  must be the object's own (`unknown-service-ip`). See
  docs/WRITING_YAML.md#services.

- **Addresses on no interface: `definitions/ip_addresses/`.** VIPs, gateways
  and reservations are declared with `address`, `vrf`, `status`, `role`,
  `dns_name`, `description`, `tenant` and `tags`, reconciled in the network
  phase, pruned, exported (from the addresses NetBox has unassigned), checked
  by yamlcheck (`duplicate-ip` against interface addresses, VRF, prefix,
  tenant, tags) and validate, and counted in change-based syncs as part of the
  network group. The VRF is derived from the prefix when not given. A `dns`
  source names them too. See docs/WRITING_YAML.md#addresses-on-no-interface.
- **IP `role` on every address** (`loopback`, `secondary`, `anycast`, `vip`,
  `vrrp`, `hsrp`, `glbp`, `carp`), on `ip`, `ips` entries and addresses on no
  interface; synced and exported. An address's `status` and `role` are now
  checked against NetBox's choices before anything is written.

- **An interface can carry several IP addresses.** `ips:` lists them, each
  entry a string or a mapping like `ip:`, on device and VM interfaces alike;
  an interface sets `ip` or `ips`, not both, and `ip:` keeps working
  unchanged. Every address is synced, pruned, exported, validated and linted
  (duplicates, VRFs, prefixes, tags). `address_role: primary` on a dual-stack
  interface sets both `primary_ip4` and `primary_ip6`; `address_role: primary`
  on one address picks it within its family. The new `ambiguous-primary-ip`
  check reports a primary interface with two addresses of one family and
  neither marked, and `duplicate-primary-ip` now also covers VMs.
  `ip:` defaults under `defaults.interfaces` apply to every `ips` entry.
  `export` writes an interface with several addresses in NetBox as `ips`
  instead of declaring the primary one and warning about the rest; generated
  Proxmox VMs list every address of a NIC instead of a comment; and the `dns`
  source names each address of a dual-stack interface. See
  docs/WRITING_YAML.md#several-addresses-on-one-interface.

- **A `dns` source for `collect` writes `dns_name` onto declared IP
  addresses.** It reads a file of zone records (`format: records` for now; a
  parser for Ansible group_vars follows) and matches A, AAAA and PTR records to
  the addresses interfaces declare, on devices and VMs. Listed after a Proxmox
  source, it names the guests Proxmox wrote in the same run. It writes
  `dns_name` and nothing else; undeclared addresses are reported and never
  created, an address with several names and no PTR record is skipped, and a
  missing record removes nothing. The short `ip: "10.0.0.5/24"` form is
  expanded where a name is added. See docs/INGEST.md#dns-names.
- **The example ingest jobs fetch DNS records from another repository.** With
  `DNS_REPO_URL` and `DNS_REPO_PATH` set, `.gitlab-ci.ingest.example.yml`
  sparse-clones that one file (read token in a header, never in the URL) and
  exports `DNS_SOURCE_FILE`; the merge request's commit names the source
  commit. `path:` in `collectors.yaml` now expands `$VAR`/`${VAR}`, and an
  unset variable is an error naming it.
- **Power draw per device.** A device may declare
  `power: { maximum_draw: 1100, allocated_draw: 450 }` (watts, per PSU); the
  sync sets it on every power port of the device. Without the block, the sync
  creates the device type's power ports on devices that lack them (NetBox
  copies templates only at creation) and fills a draw NetBox holds no value
  for from the template. `yamlcheck` refuses an `allocated_draw` above
  `maximum_draw` and warns about `power:` on a type without power ports
  (`power-without-ports`).
- **`scan` sets the draw of the power ports** from the PSUs the iDRAC
  reports: `maximum_draw` is the rating of one supply, `allocated_draw` the
  recorded peak divided over the supplies of one feed. A device whose YAML
  declares `power:` is left alone. `--power-draw=false` turns it off. Two new
  facts, `hw_psu_count` and `hw_psu_capacity_watts`, are written where
  `definitions/custom_fields/` declares them.
- **PSU bays on the bundled Dell device types** (R740, R7615, XE9680:
  `PSU-1`, `PSU-2`, … with the slot as position). Which PSU sits in each is
  declared per server as a module, usually from the community library's
  `module-types/Dell/`, which brings the power port with the PSU's rating and
  inlet.
- **`scan` reports the PSU parts.** For a server that installs no PSU module
  it prints the `modules:` lines to add, naming the module type when the
  repository has one for that Dell part; a declared PSU that is a different
  part, or in a bay the iDRAC reports empty, is a `MISMATCH` warning. Nothing
  is written.
- **The sync creates missing module bays.** A device that installs a module
  in a bay its device type defines but NetBox lacks (a bay added to the type
  after the device was created) gets the bay, untagged, as NetBox would have
  created it.

- **`format: bind_zones` for dns sources.** Reads an Ansible variables file
  with a `bind_zones` list (each zone with `hosts`: `name`, `ip`, `ipv6`) as
  it sits in group_vars, passing over every key it does not need. A host's
  name is written as `dns_name` on each of its addresses; `aliases` are not
  read. See docs/INGEST.md#the-bind_zones-format.
- **A wildcard DNS name stands back for a host name.** An address named by
  `*.apps.example.com` and by `web-01.example.com` gets the host name instead
  of being skipped for having two; a wildcard is written only where it is the
  address's one name.

- **`netbox-gitops psu`: what the YAML lacks about PSUs, with the lines to
  add.** It reads the YAML only and checks, per device type in use, that the
  type has PSU bays or fixed power ports, that every device installs a PSU
  in each bay, and that the installed module types are declared. With
  `--library <clone of devicetype-library>` a type that declares nothing gets
  the block from the library's entry for the same model (bays renamed to
  `PSU-<n>`), devices get the module type their siblings install, and
  `--write` copies the module types devices install from the library into
  `definitions/module_type_library/`. The clone is a reference: nothing in it
  is synced. `scan --library` uses the same clone to name the module type for
  a PSU part the repository lacks. See
  docs/WRITING_YAML.md#adding-psus-step-by-step.

### Fixed

- **Power ports, bays and other template components now carry the `gitops`
  tag.** NetBox creates a device's power ports, power outlets, console
  ports, module bays, device bays and template interfaces itself, untagged,
  and the ones the sync created (a PSU or bay added to a device type later)
  were left untagged on purpose. A managed device therefore showed PSUs and
  bays that looked unmanaged. The sync now tags them and keeps any tag they
  already have. **On upgrade** the first full sync reports one update per
  such component; the next has nothing to do. No prune deletes them because
  of the tag: power ports, outlets, console ports and bays are not pruned,
  and a port of the device type is kept by every prune. One consequence: an
  interface removed from a device type's `interfaces:` is now an orphan on
  the devices that have it, and a full `--prune` deletes it there.

- **Review fixes to rack power and the managed tag on components.**
  `scan` writes the measured draw again on a device whose `power:` block
  only names feeds (the lines `rackpower --write` adds); only a declared
  `maximum_draw` or `allocated_draw` makes the YAML own the draw. A device
  the sync skips (its parent not in NetBox yet in a dry run, or a site, role
  or device type it cannot find) keeps prune off its own interfaces, ports,
  modules and cables only; before, it switched prune off for those of every
  device, so a plan left out deletions the apply then made. A declared
  device that no longer lists a feed is taken off it, even when other
  devices keep the feed's cable; before, its port stayed until the last
  device left the feed. A dry run plans a power panel for each new site, not
  one for all of them. `yamlcheck` reports two racks on one panel whose
  feeds would get the same name (`power-feed-name-clash`). The untagged
  template components are listed for 50 devices per request instead of one
  request per device and kind. A device with only `power.feeds` and no power
  ports is reported once, as having nothing to cable.

- **Review fixes to the power draw and PSU report.** `scan` no longer
  derives an `allocated_draw` for an odd number of PSUs (2+1), where every
  port got the whole load; it says so instead. PSU part numbers without the
  leading zero or with a revision other than `A..` are recognised, a part
  that cannot be read is named, module types declared as "Dell EMC" or
  "Dell Inc." take part, and a declared PSU in a bay the BMC does not list is
  a mismatch. A bay with no state and no data is not counted as a PSU. Power
  port changes written before a failing port are reported. A dry run no
  longer warns about missing power ports on a device whose PSU modules it
  would install, nor logs bays and ports as created. A declared
  `allocated_draw` dropped when a port is created is said. The editor schema
  refuses negative draws.

- **An unset variable in a dns source's `path:` no longer stops other
  commands.** `collectors.yaml` is shared, and the variable was expanded when
  the file was loaded, so `scan` and `collect --source <another>` failed
  wherever `DNS_SOURCE_FILE` was not set. The error is now raised when the dns
  source itself is read.
- **A PTR target without a trailing dot is refused.** It was read relative to
  the reverse zone, as a zone file reads it, so `web01.example.com` became
  `web01.example.com.0.0.10.in-addr.arpa` and, since a PTR decides, was
  written as `dns_name`. The source now fails naming the record and the
  spelling it expects.
- **An address or IP range declared without a VRF is looked up in the global
  table only.** The lookup matched the same address in any VRF and updated
  that object instead of creating the declared one. A `vrf` that does not
  resolve now skips the object with a warning instead of filing it in the
  global table, and a service whose address exists in several VRFs is skipped
  with the reason instead of being bound to the first.
- **`import_targets: []`, `export_targets: []` and `sites: []` remove what
  NetBox has.** Taking the last route target off a VRF, or the last site off
  an ASN, never reached NetBox. A key that is not written is still left alone.
- The editor schemas say "A list of ip-addresses." and "prefixes." instead of
  "ip-addresss." and "prefixs."

- **A `role` on a prefix or a VLAN no longer fails the sync.** It is an IPAM
  role, which NetBox takes by ID; the slug was sent as written and answered
  with a 400 that stopped the run. It is now resolved to the role's ID, an
  unknown role skips that object with a warning, and `export` writes the role
  of prefixes and VLANs instead of leaving it out.

### Changed

- **`collect_proxmox` is a job of `.gitlab-ci.yml`, like the other propose
  jobs.** It runs by hand on the default branch, pushes
  `chore/collect-<pipeline>` and opens a merge request; `COLLECT_SOURCES`
  picks sources, and the `DNS_REPO_*` fetch moved with it.
  `.gitlab-ci.ingest.example.yml` is gone, and with it `INGEST_SCHEDULE`,
  `INGEST_BRANCH` and `ingest_preview` (run `collect --dry-run` instead).
  The per-source `scan_idrac_*` jobs are replaced by `idrac_scan`; a source
  on another runner gets a job that extends it. **On upgrade:** remove the
  `include:` of `.gitlab-ci.ingest.example.yml`; a job that extended
  `.scan_base` or `.ingest_base` extends `idrac_scan` or `collect_proxmox`.

### Removed

- **`netbox-gitops ingest` and the iDRAC importer route.** The command read
  the JSON of the sibling idrac-netbox-importer (`--format idrac-json`) and
  wrote it into the YAML; the `scan_idrac` and `ingest_idrac` CI jobs ran
  it. `scan` replaces it: it reads the iDRACs itself and writes the hardware
  facts to NetBox (and, with `--write-power`, the measured draw into the
  YAML). **On upgrade:** a pipeline or script calling `ingest` fails with
  an unknown command; `hw_` fields an earlier `ingest` wrote into the YAML
  stay there and are owned by the YAML until you remove them, after which
  `scan` maintains them in NetBox. The code behind it went with it: matching
  scanned servers to the YAML, parked server skeletons, writing
  `custom_fields` into the YAML, and `collect --custom-field-prefix`
  (`scan` keeps its own). `inventory/discovered/hardware/` is no longer
  loaded; **on upgrade**, move a finished device from there into
  `inventory/hardware/` first, or a `--prune` sync deletes it.

- **IP addresses are pruned only when the `devices`, `virtualization` and
  `network` phases all ran.** Before, `--only devices --prune` (or `--only
  virtualization --prune`) pruned the ip-addresses endpoint too, and so deleted
  the managed addresses of the phase that did not run: every VM's addresses,
  or every device's. A full sync prunes as before.

- **`export` adds to an earlier export instead of colliding with it.** A file
  that already exists is kept and the new export is written next to it
  (`imported-2.yaml`); before, the run was refused, and `--force` replaced the
  merged file with only the new objects — undeclaring the rest, which a sync
  with `--prune` then deletes. `--force` is now refused unless `--out` points
  outside the data directory. Devices, VLANs and VRFs that share the identity
  a sync matches on, and module types of one manufacturer whose models share
  a slug, are reported and left out instead of being exported twice or over
  each other.
- **The request timeout scales with the page size**: 30 s up to 250 objects
  per page, 120 s at the default of 1000.
- **`netbox_export` pushes a branch of its own per run**
  (`chore/netbox-export-<pipeline id>`, no force-push), so a second run no
  longer replaces an unmerged export, and it no longer fails when the export
  wrote only `definitions/` or only `inventory/`.
- **`make e2e` no longer runs `export.sh`** (use `make e2e-export`; the CI job
  still runs it). The script deletes every object, so it now refuses to start
  unless every endpoint it cleans up is empty, not only sites, devices, VMs
  and prefixes, and it cleans up after a seed that failed part-way.
- **The README is a landing page; the reference moved to `docs/`.** The README
  went from about 1,600 lines to about 230: what the tool does, one example,
  the Quickstart, the features and an index of guides. The sections it used to
  hold are now `docs/WRITING_YAML.md`, `docs/CHECKS.md`, `docs/USAGE.md`,
  `docs/CONCEPTS.md` and `docs/ADOPTING.md`, with three new diagrams. Links to
  README sections from elsewhere point at the new pages. Every statement was
  checked against the code on the way, and the ones that were wrong are
  corrected, among them: the phase order (module types run before device
  types; per device, ports and bays come before modules), the `scope` key of
  the JSON plan, that `--prune` needs `--full` in a git checkout, that a sync
  stops on load errors but not on `yamlcheck`'s cross-object findings, and
  that a cable blocking a declared connection is deleted without `--prune`
  and whether or not it carries the `gitops` tag. No behaviour changed.

- **A commit that only edits YAML no longer pays for the code** (GitLab
  pipeline). `go_test`, `go_lint` and `ingest_check` run only when code
  changed; `yaml_check` always runs. With the new `REUSE_BUILD="true"`,
  `go_build` compiles once per code version and later pipelines download that
  binary from the project's package registry; the key is made from the Go
  source, so a stored binary is never older than the code. It is off by
  default, see "Building once" in `CI_CD.md` for who can write to the
  registry. The jobs no longer run `go mod download` up front: the ones that
  compile fetch what they need, the ones that only run the binary need
  nothing.

- **A sync in a git checkout is change-based by default.** It reconciles only
  the objects whose YAML changed since the commit NetBox was last synced to,
  instead of comparing every declared object with NetBox on every run. Against
  the sample data a converged full sync sends 171 requests, a sync after
  editing one server 32, and a sync with nothing changed 3. The comparison is
  made on the loaded result (defaults, derived values and cable paths
  applied), not on file names, and each run lists what it picked and why.
  **What this changes for you:**
  - **A change-based sync does not see drift and deletes nothing.** An edit
    made in NetBox by hand stays until a full sync, and `--prune` on a
    change-based run only lists what is no longer declared. Run `--full`
    (with `--prune` to delete) for the previous behaviour; schedule it.
  - **The pipeline has four sync jobs.** `go_plan` and `go_apply` are
    change-based. The new `go_plan_full` and `go_apply_full` compare
    everything; they are manual buttons and run in a scheduled pipeline.
    **Deletions now happen in `go_apply_full` only** — create a pipeline
    schedule, or click it, or objects removed from the YAML stay in NetBox.
    `NETBOX_SCHEDULED_APPLY="true"` lets the schedule apply by itself.
    `go_apply` no longer appears in scheduled pipelines, and both apply jobs
    share a `resource_group`.
  - **NetBox gets a tag named `gitops-state`.** Its description holds the
    commit of the last completed sync. It is never attached to anything;
    do not edit, declare or delete it (deleting it only makes the next sync a
    full one).
  - A sync is still full when there is nothing safe to compare against: no
    git repository, no record yet, a failed or hand-scoped previous run, a
    commit missing from a shallow clone, changed controller code, changed
    ignore patterns or library paths. The first line of the run says which.
    Outside a git repository nothing changes at all.
  - **A sync prints what it changes, not everything it looked at.** Lines for
    loaded folders, cache loading, derived values, cable paths and objects
    found unchanged are printed only with the new `--verbose`. A plan for nine
    new servers went from 632 lines to 64. `validate` prints derived values
    and cable paths as before.
  - Scripts that rely on a second run to prove convergence, or on `--prune`
    to delete, must pass `--full` when they run inside a git checkout.

### Added

- **`scan`: hardware facts from iDRACs, written straight to NetBox.** A source
  of type `idrac` in `collectors.yaml` reads the BMCs of the devices the
  inventory declares, over Redfish, and writes CPU, GPU, memory, storage,
  firmware and power facts as `hw_` custom fields on those devices. The hosts are the
  addresses declared on the interface the source names (`interface: idrac`),
  narrowed by `select` (site, rack, role, tags, prefix); there is no host list
  and no range scan. Each source has its own credentials, and a device two
  sources select is an error. This is the one route to NetBox that does not
  pass through the YAML, and it is narrow: only `hw_` fields declared in
  `definitions/custom_fields` for devices are written, `serial` and
  `asset_tag` are compared and reported but never written, no device is
  created, and a `hw_` field set in a device's YAML is left to the YAML. The
  sync does not undo what a scan wrote. `collect` skips these sources.
  The idrac-json `ingest` format is unchanged.
  GPUs are new with this route: `hw_gpu_count` (written as `0` for a machine
  without one, so a removed card does not stay on record), `hw_gpu_model`
  (cards grouped by model, e.g. `3× Tesla T4`) and `hw_gpu_memory_gb`. The
  example definitions declare all three; add them to your own
  `definitions/custom_fields` to have them written.
- **`export --all`** also writes the objects the repository already declares,
  into a separate `--out` directory: a reference of everything NetBox holds.
  Use it to find what an earlier export could not carry yet, such as the
  `tenant:` of objects adopted before the YAML had that field, and copy those
  lines into your files. It is refused inside `definitions/` or `inventory/`,
  because it would declare objects twice. In GitLab, run `netbox_export` with
  `EXPORT_REFERENCE=true` to get it as the `export-reference/` artifact.

- **`--verbose`** restores the line-per-object output of a sync.

- **`--full`** reconciles everything; **`--changed-since <commit>`** compares
  against a commit you name instead of the recorded one. `--output json`
  gains a `scope` object (`mode`, `base`, the picked objects with their
  reasons, and `no_longer_declared`).

- **`tenant:` on sites, racks, devices, VRFs, VLANs and prefixes.** A tenant
  declared in `definitions/tenants` can now be assigned to every kind that has
  a tenant in NetBox, not only to clusters and VMs. It is referenced by slug
  (the name works too) and can be set for a whole file under `defaults:`.
  Leaving `tenant:` out sends nothing, so a tenant assigned in the UI is kept;
  an unknown tenant is reported by `validate` (`unknown-tenant`, now checked
  on every kind including clusters) and left off with a warning by a sync.
  `export` writes the tenant of each of these kinds.
- **`netbox-gitops export`** writes what a NetBox instance already holds as
  this repository's YAML, so objects created by hand can be adopted instead of
  retyped. Only objects the repository does not declare yet are written, under
  the identity they already have and with their existing tags, so the first
  sync after merging adds the `gitops` tag and changes nothing else. What the
  YAML cannot carry is reported, not silently dropped. Adopted objects are
  managed from then on, including by `--prune`. Read-only against NetBox.
- **`netbox_export` GitLab job** (manual, default branch) runs the export and
  opens a merge request from `chore/netbox-export`, so adoption goes through
  the same review and `go_apply` as every other change. `EXPORT_SITES` limits
  it to some sites. It force-adds the files, because `.gitignore` would
  otherwise drop the new ones from the commit.

### Fixed

- **`make schema` regenerates the schemas again.** The target was missing from
  `.PHONY`, and because a directory named `schema/` exists, make reported
  "'schema' is up to date" and ran nothing. `go run ./cmd/schemagen` always
  worked, and `make lint` still caught a stale `schema/`.

- **Front ports are wired on NetBox 4.5.** The `rear_ports` list of port
  mappings came with NetBox 4.5.0, not 4.6 as the controller assumed. Against
  a 4.5 instance it kept sending the removed `rear_port` /
  `rear_port_position` fields, which NetBox accepts and ignores: front ports
  and front port templates stayed unwired to their rear ports, and every run
  planned the same update for each of them. The first sync after this fix
  wires them, once.

- **A rename no longer lists what it keeps as "no longer declared".** A
  change-based plan compared objects by the names at hand, so renaming a
  site, a VRF or a cluster with `rename_from` listed the VLANs, devices,
  prefixes, addresses and VMs in it as pending deletions, and renaming a
  cabled interface or a cable's peer device listed the cable. A renamed rack
  was listed itself. NetBox was always left as declared; only the list was
  wrong. A real move (a device to another site, a VM to another cluster, a
  cable to another port) is still listed.

- **`mac_address` on a VM interface is applied, once.** NetBox 4.2 made a MAC
  address an object of its own and the interface's `mac_address` field
  read-only; the controller still wrote that field, so the MAC never reached
  NetBox and every run planned the same update again. The address is now
  created as a MAC address object assigned to the interface and set as its
  primary. A changed MAC leaves the old object assigned until a sync with
  `--prune` removes it. Requires NetBox 4.2 or later.

- **A blade can move to another bay.** Changing `device_bay` failed with
  NetBox's "device is already installed in ..." because the device was
  installed into the new bay while the old one still held it. The old bay is
  now emptied first. Two blades swapping bays in one commit still need two
  commits.

- **A device's `rack` and a module's `module_type` resolve when the phase that
  defines them does not run.** NetBox has no slug for racks and module types;
  the YAML slug was only known while the foundation and device type phases
  ran in the same process. With `--only devices` a rack move or a module
  change was skipped with a "not found" warning.

- **A dry run plans with the managed tag.** The client resolved the `gitops`
  tag's ID only when writing, so every planned payload lacked it: an object
  with tags of its own was planned as an update on every run (on a converged
  instance too), and an unmanaged object about to be adopted was planned as
  unchanged — the plan said the opposite of what the apply did. A dry run now
  looks the tag up (read-only) before planning. This was the known issue
  "`--dry-run --detailed-exitcode` reports changes on a converged instance"
  (sites, racks, VRFs, VLAN groups, VLANs and prefixes: the objects the sample
  data tags): `tests/e2e/repo-data.sh` fails its drift check before this fix
  and passes after it, against NetBox 4.6.7.
- **`--dry-run --prune` against a NetBox the controller never wrote to** no
  longer fails with `Select a valid choice. gitops is not one of the available
  choices`: with no managed tag in NetBox, nothing can carry it, so nothing is
  planned for deletion.
- **A cable's adoption is counted in the plan**, as it is in the apply.

### Changed

- **`--prune` no longer deletes tags.** A tag removed from
  `definitions/extras` used to be deleted from NetBox, and with it every
  object's use of that tag, including ones attached by hand or by other tools.
  Tags are now out of the prune logic entirely; the controller still creates
  and updates the tags it declares. Delete an unwanted tag in NetBox by hand.

- **The GitLab pipeline now prunes.** `go_apply` runs `./netbox-gitops --prune`
  and `go_plan` runs `--dry-run --prune`, so removing a rack, device or any
  other object from the YAML deletes it from NetBox at the next apply, and the
  merge request's plan lists it as a deletion. Before, the pipeline never
  passed `--prune` and removed objects stayed in NetBox. Only `gitops`-tagged
  objects are deleted. **Before your first apply with this change, read the
  plan:** every managed object removed from the YAML since you started using
  the controller is deleted in one go. Set `NETBOX_PRUNE=false` to keep the old
  create-and-update-only behaviour.

- **Fewer requests per run.** A converged run against the sample data needs
  about a quarter fewer API requests, and roughly a third less time.
  - The interfaces, front ports and rear ports of a device, a VM's interfaces,
    and the component templates of a device or module type are now listed
    once per parent instead of being looked up one request per component.
    The snapshot answers only exact `{parent, name}` lookups. A name it does
    not hold is still looked up live, so it can never cause a duplicate create,
    and an object the run changes is dropped from it, so it is never diffed
    twice against a stale value.
  - Device and VM lists ask NetBox not to render `config_context`, which the
    controller never reads and NetBox computes per object.
  - The startup caches load four lists at a time instead of one after the
    other.
  - Lists are requested 1000 objects per page instead of 250. The new
    `NETBOX_PAGE_SIZE` overrides it.
  - The HTTP client now uses Go's default transport settings (dial, TLS
    handshake and idle timeouts, HTTP/2). It still ignores `HTTP(S)_PROXY`,
    as before.
  - The run summary reports the number of NetBox API requests.

### Fixed

- **Declared `tags:` now reach NetBox.** Every model accepted a `tags:` list,
  but the reconcilers never sent it: each object got the managed `gitops` tag
  and nothing else, so `tags: ["production"]` was silently ignored. Declared
  tags are now resolved by slug (or name) and sent with the managed tag, on
  every kind that has a `tags:` field — including interfaces, IP addresses,
  modules and ports. The YAML is the full set: a tag removed from the YAML is
  removed from NetBox. **Upgrade note:** objects whose YAML already lists tags
  will be updated on the first sync to carry them; read the `--dry-run` plan.
  A tag that is defined nowhere is skipped with a warning.
- Binding an interface into its LAG no longer strips the member's own tags.
- **Ranges under `defaults` expand.** A shared list in a file's `defaults:`
  block — `modules: [{ name: "GPU Slot {1-8}", ... }]` for a batch of GPU
  nodes — gave every device one module literally named `GPU Slot {1-8}`,
  which the linter then rejected as an unknown module bay. The range is now
  expanded in the defaults, the way it is on a single device.

### Added

- **Cables are managed objects.** Every cable the controller creates carries
  the `gitops` tag; a cable it finds already wired as declared is adopted
  (the tag is added) on the next run. `--prune` deletes a managed cable that
  is no longer declared, before the ports it joined, and sweeps cables with
  no terminations left — the shells NetBox keeps when a port or device is
  deleted — at the end of the run, whether or not they carry the tag, since
  nothing can reach them again. A declared cable that could not be wired
  (peer port not found) makes the cable set incomplete, so prune leaves
  cables alone in that run. **Upgrade note:** the first apply after this
  release tags every existing declared cable; the first `--prune` removes
  the accumulated shells. Ports defined by a device type template are never
  pruned (dropping one from the YAML no longer deletes it and its cable), and
  a declared template port without a `type` gets the template's.
- **JSON Schemas for every data file, for the editor.** `schema/*.json`,
  generated from the models (`make schema`, checked by `make lint`), describe
  each kind of file with all its shapes, short names, shorthands and choice
  values. A `# yaml-language-server: $schema=…` header on each data file
  (`go run ./cmd/schemagen --headers <dir>`) gives VS Code and other editors
  completion and validation while typing.
- **Code Quality report from `yamlcheck`.** `--codequality FILE` writes every
  load problem and lint finding in GitLab's format; the `yaml_check` job
  uploads it, so a merge request shows them on the changed lines. Lint
  findings now carry the file and line of the object they are about.
- **The controller fills in what the data already says.** A device's site
  from its rack or parent device, an address's VRF from the prefix it falls
  into, a prefix's site from its VLAN, a VLAN's group from the one group at
  its site. An interface's VLAN is deliberately not derived from its
  address. Every derivation is printed by every run
  (`Derived: …`), a written value is never changed, and the README lists the
  rules. A device's `site` is therefore required only when neither a rack nor
  a parent device can supply it.
- **Errors name the way out.** Every "is not declared" message lists what is
  declared (racks at the site, VLANs at the site, VRFs, device types, the
  template's ports); `rack-collision` lists the free units of the rack;
  `duplicate-ip` names the next free address in the prefix;
  `untyped-interface` and `unknown-peer-port` list the device type's ports.
- **`always: true` on a per-interface default.** Under `defaults.interfaces`,
  an entry so marked is added to every device of the file that does not list
  the interface, so a port whose whole configuration is shared (PXE and its
  VLAN) is no longer repeated by name on each device. Everything else about
  interface defaults is unchanged: without the flag, a default still applies
  only to listed interfaces.
- **`interfaces:` as a mapping keyed by name.** An address alone
  (`idrac: "10.10.10.103/24"`), a mapping of fields, or nothing to list the
  interface for its defaults; the loader turns it into the list the model
  decodes, sorted by name. The list form is unchanged.
- **`ip-vrf-mismatch` lint check.** An address whose VRF differs from that of
  the most specific declared prefix it falls into is an error; an address
  with no VRF inside a prefix that has one is a warning (NetBox would file it
  in the global table, apart from its network).
- **Ranges in template and port names.** `Eth1/{1-48}` in a device type (or
  a device's own interfaces, modules and ports) is one entry per number, and
  a ranged field of the same entry counts along (`rear_port: "{1-48}"`). The
  bundled S5248F-ON goes from 116 lines to 3 interface lines, the 48-port
  panel from 246 to 2. The loader expands the range when the file is read;
  NetBox and every check see the individual ports.
- **Cable paths through patch panels (`link.via`).** A strand from an
  endpoint through the panel in its rack, the backbone, and the panel in the
  far rack to its peer used to be three `link:`s in three files. It is now
  one declaration on the endpoint, `via: ["pp-a01:2", "pp-b02:2"]`, from
  which the loader derives the three cables using the panels' device types
  for the front-to-rear mapping; each run prints every path as NetBox will
  hold it (`Cable path: …`). A panel's `cable_defaults` (front cords, rear
  backbones) give those cables their type and colour, so a path carries only
  where it goes; a cable declared on its own is untouched by them. The
  explicit form keeps working. The sample
  inventory's two strands between rack A01 and A02 are written this way, and
  the e2e test asks NetBox to trace them end to end.
- **`redundant-port` lint warning.** A front or rear port entry that restates
  nothing but its device type template (type, rear port, a position of 1) is
  flagged: the template already creates the port, so the entry can go.
- **Port checks in `yamlcheck`.** Front and rear ports get what interfaces
  already had: `untyped-port` (a port the device type has no template for and
  that declares no `type`, which NetBox rejects mid-sync), `unknown-rear-port`
  (a front port mapped to a rear port that exists nowhere), and the warnings
  `redundant-port-type` and `port-type-override`. The bundled patch panels no
  longer repeat the template's port types.
- **A misnamed list in a grouped file is named as such.** `defaults:` next to
  `device:` used to fail as two unknown fields on a device without a name; it
  now says the grouped form has no `items` list and which key holds the
  objects.
- **Short field names.** References use the name of what they point at:
  `site`, `role`, `device_type`, `rack`, `module_type`, `group`, `parent`,
  `type`, and on prefixes `vrf`/`vlan`. The previous spellings (`site_slug`,
  `vrf_name`, ...) keep working; a mapping that sets both forms of one field
  is rejected. The README lists every one per object type.
- **Per-interface defaults.** `defaults.interfaces` maps an interface name to
  fields every listed interface of that name gets, merged key by key into
  `ip` and `link`. An `ip` default applies only to interfaces that declare an
  address and a `link` default only to those that declare a peer, so listing
  an interface by name alone is always enough to opt in. A default name no
  device in the file lists is an error.

- **`unknown-tag` lint check.** `yamlcheck` reports a `tags:` entry that no
  tag definition declares. It caught two in the bundled examples (`gpu`,
  `lab`), which are now defined.

- **The grouped `defaults:` form works for every kind under `items:`.**
  Racks, VLANs, prefixes and the other definition kinds could already be
  grouped, but only under a key named `devices:`. The list may now be called
  `items:`; `devices:` keeps working, and a file with both is rejected rather
  than loading one list and dropping the other. `definitions/racks/racks.yaml`
  and the example racks show the form.

### Changed

- **`face` defaults to `front` when a device has a rack position.** NetBox
  rejects a position without a face, and nearly every device is
  front-mounted, so the controller now sends `front` when the YAML names a
  position but no face; `face: "rear"` stays explicit. The lint error
  `position-without-face` is gone with the failure it predicted. This is the
  one value the controller fills in that the YAML does not spell out; the
  README states it under "Conventions that keep the YAML small". **Upgrade
  note:** a device that previously had a position but no face was never
  created (NetBox answered 400); on the next apply it is.
- **Load problems carry the entry's line.** `servers.yaml:41: entry 2: device
  "srv-02": …` instead of `servers.yaml: entry 2: …`, so a problem in a long
  file can be jumped to.
- **A sync checks its data before it contacts NetBox.** The phases loaded
  their files one kind at a time, between writes, so a mistake in
  `racks.yaml` used to stop the run only after sites, roles and tags had been
  applied. Every folder the selected phases apply is now loaded and validated
  first, with the same ignore patterns and libraries; any problem stops the
  run with nothing sent, and the phases work from that one load instead of
  reading the files again. A run restricted with `--only` reads only the
  files of its phases, so a half-written inventory file does not stop a
  foundation-only sync. `validate` and `ingest` report load problems the
  same way.
- **Load problems are listed, all of them, one line each.** A load used to
  stop at the first bad file, and within an entry at the first unknown key,
  so fixing a directory took one run per mistake. Now every file, entry and
  key is checked, and each problem is one line naming the file (relative to
  the working directory), the entry and the object:
  `inventory/hardware/active/servers.yaml:58: entry 3: device "srv-03":
  device_type is required`. The file is no longer printed twice, and a
  validation error with several missing fields is several lines, each with
  its context, instead of one line followed by bare continuations. A value
  of the wrong type is reported the same way, per field and by its path
  (`interfaces[1].mtu: cannot unmarshal !!str `big` into int`).
- **A tag defined in the same `--dry-run` is named in the plan.** It has no
  ID yet, so it cannot be planned onto its objects; the run now says so per
  object instead of leaving it out silently. An apply's diff shows a
  changed tag set as the IDs on each side instead of skipping it.
- **Short field names everywhere the tool speaks.** Validation errors name
  the key as it is written now (`site is required`, not `site_slug is
  required`), and the skeletons `ingest`/`collect` generate use `site:`,
  `role:`, `device_type:` and `rack:`. **Upgrade note:** a parked VM file
  that a previous run generated with `site_slug: "TODO"` is rewritten with
  `site: "TODO"` the next time its source is collected — a one-line diff
  per VM, nothing else.
- **An unknown key gets a spelling hint.** `vfr` suggests `vrf`, `rack_name`
  suggests `rack`; no hint is given when two keys are equally close.
- **Unknown YAML keys are now an error.** A key the model does not have used
  to be dropped silently, so a typo (`vfr:`, `site:` before short names
  existed) synced the object without that field. Every key is now checked,
  nested ones included, and the error names the file, the entry and the key
  path. **Upgrade note:** a file that carries a stray or misspelled key stops
  loading until it is fixed — run `yamlcheck` before syncing. The bundled
  example racks carried `desc_units`, which no model field ever read; it has
  been removed.

- **The bundled YAML no longer spells out defaults.** `tags: ["gitops"]` and
  `status: "active"` were removed from the example, definitions and inventory
  files. The managed tag is stamped automatically, and sites, racks, VLANs,
  prefixes, devices and modules already default an omitted status to
  `active`, so nothing synced differs. IP addresses, VMs and clusters keep
  their explicit `status`: their reconcilers send status only when declared.

- **Every YAML kind is decoded through one path.** The loader had two
  decoders for the same file format: a plain one for most kinds and a
  node-based, provenance-recording one for devices and VMs. Everything now
  goes through the provenance-based decoder, so defaults merging, the grouped
  `defaults:` form, per-file error aggregation and ignore/parking behavior
  cannot drift between kinds. Nothing changes in what the files mean; as a
  side benefit every kind now carries file/node provenance, the prerequisite
  for in-place fact editing of further kinds (e.g. DNS names on IP
  addresses).

- **A missing reference now warns and skips the object everywhere, instead of
  sometimes failing the whole run.** The simple reconcilers resolved
  references in accidentally different ways: racks and VLANs skipped an
  object whose site could not be found, while a device referencing an unknown
  site, role or device type aborted the entire sync with an error. Reference
  resolution is now one shared helper with one behavior: resolve by slug,
  fall back to name, and on a miss warn, mark that endpoint's reconcile
  incomplete (which keeps `--prune` safe), and skip the object. The visible
  change: a device with an unresolvable site, role or device type no longer
  stops the run — it is skipped with a warning, and everything else still
  syncs.

### Removed

- **BREAKING: the Proxmox provisioning path is gone.** `cmd/tfgen`, `pkg/tfgen`,
  the `terraform/` module and the `tf_*` CI jobs are removed, and with them the
  `provision:` key on a virtual machine. The controller no longer creates
  anything on a hypervisor; it documents infrastructure in NetBox, and nothing
  else.

  The direction is now reversed. Instead of YAML being rendered outward into
  Terraform variables that build VMs, facts discovered *about* running
  infrastructure are written inward into this repository's YAML, reviewed as a
  merge request, and become NetBox truth through the same reconcile pipeline as
  every hand-written line. See [`docs/INGEST.md`](docs/INGEST.md).

  **What you have to do.** Delete `provision:` from every VM file. A file that
  still carries it fails validation rather than being quietly ignored:

  ```
  ✗ virtual machine web-01: provision: the Proxmox provisioning path
    (cmd/tfgen, terraform/) was removed and this key no longer does anything —
    delete it; see CHANGELOG.md
  ```

  A key that no longer does anything is worse than an error, because the author
  goes on believing something is still being built somewhere.

  `vmid`, `vm_template_id` and `node` are kept and unchanged: they describe
  where a VM lives on its hypervisor, the first two are stored in NetBox as
  custom fields, and `vmid` is one of the keys a collector may now write.
  The per-environment layout under `inventory/virtual/<env>/` is kept as well —
  it is a directory convention, not a Terraform state boundary.

  The CI variables `ENABLE_PROXMOX`, `TF_ALLOW_DESTROY`, `OPENTOFU_IMAGE` and
  every `TF_VAR_*` are no longer read by anything; remove them from your
  project settings.

- A stray `dump.rdb` that had been committed at the repository root. `*.rdb`
  is ignored now, so a local Redis cannot drop its snapshot back into the
  tree.

- Dead code found by a whole-program analysis: the `Manufacturer` model
  (manufacturers are created implicitly through the device types, module
  types and platforms that name them — nothing ever loaded this struct),
  `utils.IsManaged` and `utils.GetCableColor` (duplicates of the
  implementations actually used in `pkg/client` and the cable reconciler),
  and the test-only `idracjson.ParseBytes`. No YAML key and no behavior is
  affected.

### Added

- **`collect`: a cross-source write conflict warns instead of winning
  silently.** Sources are planned and applied in configuration order, so when
  two sources of one run wrote different values to the same key of the same
  declared object, the later one quietly won. It still wins — configuration
  order is the precedence, and identical values from two sources warrant
  nothing — but the run now says so: a warning names the object, the key, both
  sources and both values; the run summary counts the conflicts; and
  `--output json` lists them in the change list. Across runs the most recent
  scan wins as before, and the merge request diff is the record.

- **`netbox-gitops collect` and `netbox-gitops ingest`: document what is
  actually out there.** The tool's one direction was outward — you write YAML,
  a merge request changes it, the reconciler applies it. That works well for
  infrastructure you are adding and badly for the two hundred machines that
  were racked before anybody wrote a line of this, and for the facts nobody
  wants to type: serial numbers, DIMM counts, BIOS versions, power draw.

  ```
    Proxmox API  ─┐
                  ├─→  Snapshot  →  match  →  YAML changes  →  MR  →  merge  →  sync  →  NetBox
    iDRAC scan   ─┘
  ```

  **Nothing on the discovery side writes to NetBox.** The collectors are
  read-only against their sources, and `pkg/ingest` holds no NetBox client and
  has no way to acquire one; its whole effect on the world is changed files in
  this repository. The sibling `idrac-netbox-importer` has a direct-to-NetBox
  mode and this project deliberately does not use it, because a fact that
  reaches NetBox without passing a merge request has not been reviewed by
  anybody — and that review is the entire value of documenting infrastructure
  in git.

  For a machine the repository already declares, the facts are written **into
  your file, at that machine's block**, with comments, key order, quoting and
  every untouched byte preserved:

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

  That diff is the review gate: a fact contradicting a declared value shows up
  as a change to that line, and merging it is what makes the fact the truth. If
  the scanned serial is wrong you reject the merge request and go fix the
  machine.

  A short, closed whitelist governs what a machine may say — `serial`,
  `asset_tag` and the `hw_*` custom fields on a device; `vcpus`, `memory`,
  `disk`, `status` and `vmid` on a VM. Names, sites, racks, positions, faces,
  roles, device types and cabling are never written by a machine. The line is
  what a machine can observe *about itself*: a serial is burned into the
  hardware, while where it stands and what it is for are decisions people make.

  A generated file is an ordinary inventory file, applied like any other. To
  take an object over you declare it in a file of your own; the next run keeps
  yours and removes the block from the generated file, deleting that file if it
  empties. That is the only circumstance in which anything is removed from the
  YAML and it loses nothing, since every object it takes out is declared
  elsewhere by definition. An object that stops answering is never removed —
  whether it was decommissioned or merely unplugged is a fact for a person to
  interpret.

  Objects the repository has never heard of land under
  `inventory/discovered/` — VMs as complete, appliable YAML, physical machines
  as *parked* skeletons using the existing underscore convention. They are
  parked because a scan reaches a BMC over the network and cannot know which
  rack the machine is in; guessing would put a plausible fiction into NetBox,
  so those fields are `TODO`s for somebody who can walk into the room. Every
  run names the parked files rather than counting them.

  `--dry-run` prints unified diffs and writes nothing; `--output json` emits
  the change list; `--detailed-exitcode` exits `2` when the repository would
  change, which is how a scheduled CI job decides whether to open a merge
  request. A re-run on an unchanged scan produces a zero diff and opens
  nothing.

  Matching resolves a scanned machine to a declaration by the management
  address it answered on, then serial, then service tag against `asset_tag`,
  then name. **Any rule matching more than one declaration is an error naming
  the candidates and their `file:line`** — the same bargain `rename_from`
  strikes, because writing an observed serial into the wrong device's block
  would be a quiet, plausible corruption of the inventory.

  New: `pkg/discovery` (the normalized model), `pkg/collectors` (the Proxmox
  collector and `collectors.yaml`), `pkg/ingestfmt/idracjson` (the importer's
  JSON contract), `pkg/ingest` (matching and the YAML writer), seventeen `hw_*`
  custom field definitions, [`docs/INGEST.md`](docs/INGEST.md) and a commented
  [`.gitlab-ci.ingest.example.yml`](.gitlab-ci.ingest.example.yml). Devices
  gained a `custom_fields:` key so the facts reach NetBox on the next sync.

- **`yamlcheck`: a device's custom fields are checked against the definitions.**
  Facts are written into `custom_fields:` by a machine now, which created a new
  way to be wrong: a repository that ingests `hw_*` facts without copying the
  definitions into `definitions/custom_fields/` produced YAML that `yamlcheck`
  passed and the apply failed on — with a `400` partway through, after earlier
  objects were already written.

  `unknown-custom-field` reports a field nothing declares, and
  `custom-field-wrong-type` one declared for another content type (setting
  `vmid` on a device, say). Both follow the conventions of the reference checks
  beside them: silent when the repository declares no custom fields at all,
  since such a repository manages only part of NetBox, and demoted to a warning
  by `--allow-undeclared-refs`. Neither needs a NetBox.

- **`netbox-gitops validate`: check the YAML against the NetBox that will
  receive it, without writing.** The typed models carry a hardcoded copy of
  NetBox's choice sets, which can only ever approximate a particular instance —
  the values it accepts depend on its release and its plugins, and some sets are
  far too large to keep by hand (NetBox 4.6 offers 216 interface types, so
  `type` was not validated at all). A value the models let through became a
  `400` partway through an apply, after earlier objects were already written.

  `validate` reads each endpoint's `OPTIONS` response — the authority on what
  that server accepts — and checks every choice value and string length the
  repository declares against it, naming the near miss where there is one:

  ```
  ✗ device srv-01 interface eth0: type "25gbase-x-sfp29" is not a value this
    NetBox accepts; did you mean "25gbase-x-sfp28"? (invalid-choice)
  ```

  References the repository does not declare itself are looked up in NetBox, so
  a site that exists only on the server is accepted and one that exists nowhere
  is reported. Everything wrong is reported at once rather than stopping at the
  first rejection, one schema is fetched per endpoint rather than per object,
  and identical references are looked up once. `--skip-references` limits it to
  values. Every request it makes is a read, and the client runs in dry-run mode
  throughout, so the path cannot write even if asked to.

  The three checks now answer three different questions: `yamlcheck` (no NetBox
  needed) whether the repository is coherent with itself, `validate` whether
  this instance accepts these values, `--dry-run` what would change.

- **`docs/CONFIGURATION.md`: every setting in one verified reference.** Each
  environment variable, each flag of `netbox-gitops`, `yamlcheck` and `tfgen`,
  each GitLab CI/CD variable and each end-to-end knob, with its default and
  what it actually does — checked against a NetBox 4.6.7 rather than described
  from intent. It also states the two rules that were previously folklore: how
  a setting is resolved (default → `.env` → environment → flag) and that a
  GitLab **project** variable outranks anything `.gitlab-ci.yml` says.

- **The `.env` file the README always documented is now actually read.**
  `--config` existed as a flag, defaulted to `.env`, and appeared in `--help`
  — but nothing in the program ever opened it: credentials came from the
  environment only. Following the README ("Create a `.env` file in the root
  directory") therefore produced `NETBOX_URL and NETBOX_TOKEN environment
  variables must be set`, which is a poor first five minutes for a new
  colleague. The file is now read at startup, before anything looks at the
  environment, so every setting the controller takes from there —
  `NETBOX_URL`, `NETBOX_TOKEN`, `IGNORE_SSL_ERRORS`, `DEVICETYPE_LIBRARY`,
  `MODULETYPE_LIBRARY`, `IGNORED_FILES` — can come from it.

  Values already exported win over the file, so a stale `.env` in a working
  directory cannot shadow a CI variable. A missing `.env` is ignored (CI has no
  file); a `--config` path given explicitly must exist, so a typo fails instead
  of running against the wrong NetBox. `.env.example` is the committed
  template, and the "must be set" error now names the file to copy.
- **`.github/workflows/ci.yml`.** The repository lives on GitHub while its
  pipeline lives in `.gitlab-ci.yml`, so a pull request opened here ran no
  checks at all — including `yamlcheck`, the one that catches a bad inventory
  edit. Formatting, `go vet`, licence headers, the unit tests with the same 65%
  coverage gate, `yamlcheck` and a stamped build now run on every push and pull
  request. The end-to-end suite stays where it can reach a NetBox
  (`make e2e`, or the GitLab `e2e` job). A pull request template asks for the
  dry-run plan, which is the only reviewable form of a data change.

- **Cross-object lint checks in `yamlcheck` (`pkg/lint`).** Model validation
  sees one object at a time, so everything that is only wrong *in relation to
  something else* used to reach the apply: a device type slug that matches no
  definition (the device is skipped with a warning), two devices in one rack
  unit (NetBox rejects the second, after the first has been created), an IP or
  a name used twice (the second write silently overwrites the first), a switch
  port claimed by two cables, an interface the device type does not have.
  `yamlcheck` now reports all of them from the repository alone, before a merge
  request is applied — 37 checks, listed with their severities in the README
  section *Checking the YAML before it reaches NetBox*.

  Findings that are wrong regardless of what NetBox contains are errors and
  fail the run; ones that may be legitimate (a value the device type template
  already supplies, a cable declared from both ends, an address outside every
  declared prefix, a peer device this repository does not manage) are warnings
  and fail only under `--strict`. A kind of object the repository declares none
  of is not checked at all, so managing devices but not sites stays a supported
  partial adoption; `--allow-undeclared-refs` covers the mixed case.

  `yamlcheck` also gained proper argument handling: a directory that holds
  `definitions/` or `inventory/` is now treated as a data directory, so
  `yamlcheck path/to/data-dir` runs model validation and linting on it instead
  of only checking its YAML syntax.
- **An end-to-end test for this repository's own data**
  (`tests/e2e/repo-data.sh`, `make e2e-repo`). The existing e2e run proves the
  controller copes with inventories it has never seen; this proves the
  inventory *in this repository* applies, converges and means what its
  conventions say. Beyond the six properties `run.sh` asserts, it checks the
  objects NetBox ends up holding: that a cable declared on one end only wires
  both, that an interface listed without a `type` matched a template port
  instead of creating a second one beside it, that the storage node is
  installed in its chassis bay, that the switch port kept its access VLAN when
  the `link:` moved to the server side, and that the parked `_new-server.yaml`
  was not applied.

- **`rename_from`: correcting an identifying field now renames the object
  instead of duplicating it.** Every object is matched against NetBox by an
  identifying field — a slug, name, model, prefix or VID — so editing that field
  used to mean the old value stopped matching: the object was created a second
  time and the original left behind, still holding every reference that pointed
  at it, with the run reporting success either way. Declaring the previous value
  finds the object where it actually is and renames it through the ordinary
  diff, so `--dry-run` reports it as the update it is, `--prune` does not reap
  it, and the declaration becomes a no-op once applied and can be removed.

  Supported on all 21 declarable object types: sites, racks, device roles,
  platforms, tenants, tenant groups, tags, custom fields, VRFs, VLAN groups,
  VLANs, prefixes, device types, module types, devices, device interfaces,
  cluster types, cluster groups, clusters, virtual machines and VM interfaces.
  Which field `rename_from` refers to is per object type and documented in the
  README; for slug-identified objects, changing only the display name still
  needs no declaration.

  Renaming is restricted to objects carrying the `gitops` tag, because
  `rename_from` asserts something about an object's past rather than matching
  its current identity, and a typo in it could otherwise seize an unrelated
  object. A declaration that matches several objects fails; one that matches
  objects under both the old and new identity renames nothing and warns.
- **Module types are managed as fully as device types.** `ModuleType` gained
  the component templates NetBox supports on it — interfaces, console and
  console server ports, power ports and outlets, front and rear ports, and
  module bays — plus `part_number`, `airflow`, `comments` and
  `weight`/`weight_unit`. Previously a module type was created as a bare name
  and any hardware it declared was silently dropped.
- **Community module type library import** (`--moduletype-library`,
  `MODULETYPE_LIBRARY`, else `definitions/module_type_library/`), reading the
  `module-types/` tree that ships alongside `device-types/` in the same
  library. Component names containing the `{module}` placeholder are passed
  through verbatim, so NetBox can substitute the bay position at installation
  and the same module type in two bays does not collide. Because NetBox
  requires a module type's manufacturer and model to be unique together and
  module types have no slug, two files claiming the same pair are rejected —
  with every conflict reported at once.
- **Component template fields the published library actually uses**: `label`,
  `description`, `color`, `enabled`, `poe_mode`, `poe_type` and `rf_role`, all
  verified writable against a live NetBox. Library-only metadata (elevation
  image flags, module type profiles, `_is_power_source`) is accepted so a real
  file parses, and not sent.
- **Apache License 2.0.** The full licence text is in `LICENSE`, and every
  source file carries an `SPDX-License-Identifier: Apache-2.0` line so licence
  scanners can identify the project without parsing it. `make lint` fails if a
  Go file is missing the header, and the container image carries the standard
  OCI annotations including `org.opencontainers.image.licenses`.
- **Pre-flight validation of NetBox choices and field lengths.** Statuses,
  `face`, `subdevice_role`, `airflow` and `weight_unit` are checked against the
  choice sets NetBox actually publishes, and names, serials, asset tags and
  part numbers against its length limits. These were previously rejected by
  the API partway through a sync, after earlier objects had already been
  written; they now fail in `yamlcheck` and `--dry-run` before anything is
  touched. Lengths are counted in runes, so a name of non-ASCII characters is
  not rejected early. A release that adds a choice can be accommodated by
  extending the sets in `pkg/models/choices.go`.
- **`--version`**, reporting the version, commit and build date stamped at link
  time. `make build` and the CI build job stamp it; an unstamped binary reports
  `dev` rather than claiming a version it does not have.
- **A `Dockerfile`** building a static binary onto a distroless base, with the
  build and runtime images overridable by `--build-arg` for on-prem registries.
- **NetBox v2 API token support.** NetBox 4.5 introduced peppered "v2" tokens,
  sent as `Authorization: Bearer nbt_<key>.<secret>`; the older v1 token is
  sent as `Authorization: Token <key>`. The controller now picks the header
  from the token's own prefix, so either works with no extra configuration.
  This is required for containerised deployments: the official NetBox image's
  bootstrap only ever creates a v2 token, so the controller could not
  authenticate against a default container install at all. NetBox 4.7 removes
  v1 tokens entirely.
- **End-to-end tests against a real NetBox** (`tests/e2e/`, `make e2e`).
  Randomly generated but valid Dell inventories are driven through the full
  lifecycle: model validation, a dry run that must write nothing, an apply, a
  second apply that must have nothing to do, drift detection, and a prune that
  must delete nothing — plus a check that an object the controller does not
  manage survives a prune. Device types are split at random between the native
  format and the community library layout, so both loader paths run on every
  seed. Runs in GitLab CI as the opt-in `e2e` job (`RUN_E2E=true`) with
  NetBox, PostgreSQL and Redis as CI services; `tests/e2e/provision-local.sh`
  covers machines with no container runtime.
- **A `Makefile`** with `build`, `test`, `lint`, `check`, `e2e` and
  `e2e-local` targets.
- **Community device type library support.** Device types published in the
  community library layout (`<library>/<Manufacturer>/<model>.yaml`, one
  document per file, hyphenated component keys) can now be consumed unchanged.
  Point `--devicetype-library` or `DEVICETYPE_LIBRARY` at a library checkout,
  or drop files into `definitions/device_type_library/`. Library entries are
  merged with natively defined device types; a local definition with the same
  slug wins and the override is logged. Library files go through the same
  model validation as native ones, multi-document files are read in full,
  empty files are skipped, and two library files claiming the same slug are
  rejected rather than resolved by directory walk order.
- **Device type component templates** for console ports, console server ports,
  power ports and power outlets, plus the `part_number`, `airflow`,
  `description`, `comments` and `weight`/`weight_unit` fields. Power ports are
  reconciled before power outlets so an outlet can resolve the port that feeds
  it.
- **Multi-position patch panel ports.** Rear ports accept `positions` and
  front ports accept `rear_port_position`, so a breakout panel is no longer
  flattened to a single position per port. Both default to 1, and both are
  applied correctly on NetBox 4.6+ (see the front port fix below). Verified
  against NetBox 4.6.7.
- **NetBox version check.** The controller queries `/api/status/` on startup,
  logs the detected release, and refuses to run against a NetBox older than
  3.6 — the release that renamed the device `device_role` field to `role`.
  A server whose version cannot be determined is reported as a warning and the
  run continues.
- **Ignored files.** Files matching an ignore pattern are skipped while
  loading, so inventory owned by another system can stay in the repository
  without being applied. Defaults to `_*.yaml` and `_*.yml`; override with
  `--ignore-file` or `IGNORED_FILES` (comma-separated globs matched against
  the filename), and load everything with `--include-ignored-files`. Every
  skipped file is logged, and a run that both skips files and uses `--prune`
  warns with the list before deleting anything.

  > **Upgrade note:** the `_*` default is new. If your repository already
  > contains YAML files whose names start with an underscore, they will no
  > longer be applied. Objects this controller previously created from such a
  > file still carry the managed tag and would be deleted as orphans by
  > `--prune`. Check with `--dry-run --prune` before the first pruning run
  > after upgrading, or set `IGNORED_FILES` to a pattern that does not match
  > them.
- **Shared test fixture factories** for the reconciler suite
  (`pkg/reconciler/fixtures_test.go`), so tests state only the fields they are
  actually about.
- This changelog.

### Fixed

- **A module's serial is no longer cleared on every sync.** Module
  reconciliation sent `serial: ""` whenever the YAML omitted one, which erased
  the serial of every managed module on every run — including one somebody had
  read off the chassis and typed into the NetBox UI. The plan line said
  `1 to update` and nobody was any the wiser. NetBox's module serial is an
  optional blank field, so omitting it on create leaves it empty just the same
  and omitting it on update leaves what is there alone.

  The rule this restores holds everywhere else already and is now locked in by
  a regression test that checks the request bodies, not just the stored
  objects: **the controller writes what the YAML declares and says nothing
  about anything else.** A NetBox object is not owned exclusively by this
  repository, and a field this repository is silent about must survive a sync
  untouched.

- **`cable-conflict` fired on every patch panel.** The check identified a cable
  end by device and port name alone, so a panel's front port "2" and its rear
  port "2" — two separate objects in NetBox, and the whole point of a patch
  panel — looked like one port holding two cables. A correctly modelled fibre
  run (server to front port, rear-to-rear backbone between panels, front port
  to switch on the far side) failed the linter with two errors it could do
  nothing about. A cable end now carries which port collection it belongs to,
  taking the far end from the same role-based rule the reconciler applies:
  patch panel to patch panel is the rear-to-rear backbone, anything else into
  a patch panel lands on its front port. Two cables on one front port are
  still an error, and the message now names the port kind.
- **`address_role: primary` inside an `ip:` mapping never reached NetBox.** The
  role can be written on the interface or beside the address it applies to, and
  the linter has always accepted both — but the sync and the Terraform
  generator only ever read the interface-level spelling. An inventory using the
  nested form passed `yamlcheck` (including its `duplicate-primary-ip` check)
  and then left `primary_ip4`/`primary_ip6` unset on every device and VM, with
  no error to say so. Both spellings now go through one shared helper, so what
  the linter reasons about is what gets applied.
- **A quoted value in `.env` followed by a comment kept its quotes.**
  `NETBOX_TOKEN="nbt_…"   # rotated in May` was parsed as the token *with* the
  double quotes attached, so NetBox answered `403 Invalid token` and the run
  stopped at the first request. The inline comment was being stripped before
  the quotes, leaving nothing to match. Quoted values now end at their closing
  quote and whatever follows is discarded.
- **An explicit `--data-dir` silently fell back to `example/`.** Any directory
  without a `definitions/` subdirectory — a typo, a wrong relative path, a
  clone where the private data had not been checked out — resolved to the
  bundled example dataset with only a warning. The run then applied *the
  example objects* to whatever NetBox the token pointed at, and with `--prune`
  deleted every managed object the example does not declare. A directory named
  explicitly must now contain `definitions/` or the run stops; the fallback
  remains only for the default, where it is the convenience it was meant to be.

- **The end-to-end CI job could have been pointed at the real NetBox and wiped
  it.** GitLab ranks a UI-set CI/CD variable (project, group or instance level) above
  anything in `.gitlab-ci.yml`, job-level `variables:` included — so the
  `NETBOX_URL` and `NETBOX_TOKEN` that `go_apply` needs silently overrode the
  throwaway values the `e2e` job declared for itself. Those scripts run
  `--prune` against an empty data directory between seeds, which deletes every
  `gitops`-tagged object. Enabling `RUN_E2E="true"` on a configured project
  would have aimed that at production. The job now exports its target in the
  job shell, where nothing outranks it, rebuilds the token from the service's
  own bootstrap values, and refuses to run if the URL is not the CI service.
- **`go_lint` could not fail.** Its script ran `go fmt ./...`, which *rewrites*
  the files it visits and exits 0 either way, so unformatted code reported
  success — and `allow_failure: true` meant even `go vet` could not block. It
  runs `make lint` now (`gofmt -l` as a check, `go vet`, SPDX headers) and is
  blocking.
- **An empty `COVERAGE_THRESHOLD` silently disabled the coverage gate.** awk
  compares a non-numeric operand as a string, so `"79.5" < ""` is false and the
  gate passed. The threshold and the measured total are both validated as
  numbers before the comparison, and either one being unreadable fails the job.
- **`debug_environment` declared `dependencies: [go_build]` from the same
  stage**, which GitLab rejects — `dependencies` may only name jobs from an
  earlier stage. It moved to the `validate` stage, where the dependency is
  legal and the binary it prints is actually available.
- **TLS certificate verification was disabled on every connection.**
  `InsecureSkipVerify: true` was hardcoded in the HTTP client, while the README
  offered `IGNORE_SSL_ERRORS` as an opt-in "for dev environments only" that no
  code read. Every run against every instance, production included, accepted
  any certificate presented to it — silently. Certificates are now verified,
  and `IGNORE_SSL_ERRORS` (`true`, `1`, `yes`, `on`) is the real opt-out; a run
  that sets it logs a warning saying so.

  > **Action required** if you sync a NetBox behind a self-signed or internal
  > CA certificate: the run will now fail on the certificate. Either trust the
  > CA on the machine (right) or set `IGNORE_SSL_ERRORS=true` in `.env` (quick).
- **The sample hardware inventory could not be applied to a real NetBox at
  all.** All three leaf switches declared `position: 40` with no `face`, and
  NetBox answers `400 {"face": ["Must specify rack face when defining rack
  position."]}` — so the run stopped at the first switch, and every interface,
  IP and cable behind it was never created. It went unnoticed because the
  end-to-end tests only ever applied *generated* data, which always emits a
  face; `tests/e2e/repo-data.sh` now applies this repository's data too. The
  switches declare `face: "front"`, and `position-without-face` is a lint
  error, so the next occurrence is caught before an apply rather than by it.
- **`tests/e2e/provision-local.sh` printed an API token that did not work.**
  It minted the v1 token by assigning `plaintext=` directly, but
  `Token.save()` treats an instance whose `token` attribute is None as one
  needing a value and generates a random one, whose setter overwrites
  `plaintext`. The instance ended up holding a token nobody knew, and every
  call made with the printed value answered `Invalid v1 token`. The value is
  now passed as `token=` and the script asserts it survived the save.
- **Two device type references in the sample inventory matched no definition,
  and one module type reference in the example data matched none either.** The
  first lint run found them: `berlin-pp-mm-01` asked for `patchpanel-mm-48`
  where the definition's slug is `pp-48-mm-lc`, `berlin-storage-01` asked for
  `isilon-a300` where the definitions declare an `isilon-a300-chassis` and an
  `isilon-a300-node`, and the example GPU server installed `ex-gpu-a100`, a
  part number rather than a slug the module type declared. Each meant the
  object was skipped at apply time with a warning, not an error. The references
  are corrected, the storage system is modelled the way its device types
  describe it (a racked chassis with a node installed into a device bay), and
  the example module types now declare the slugs they are referenced by.
- **A module type reference could silently resolve to the wrong vendor's
  module.** NetBox identifies a module type by manufacturer and model together
  and gives it no slug, so two vendors may ship the same model name — but the
  reference cache is keyed by name alone, and the second one reconciled
  overwrote the first. A device asking for that name got whichever won the
  race. Module types are now also registered under a manufacturer-qualified
  key (`<manufacturer-slug>/<model-slug>`), which `module_type_slug` accepts;
  when a bare name is genuinely ambiguous it is no longer registered at all, so
  the reference reports "not found" instead of installing the wrong hardware,
  and a warning names the qualified keys to use.
- **The device type library import accepted only a fraction of the real
  library.** Strict decoding rejected any file using `label`, `description`,
  `color`, `enabled`, `poe_mode`, `poe_type`, `bridge`, `rf_role`,
  `_is_power_source`, `front_image`, `rear_image` or `is_powered` — which is
  most of them. Verified by parsing the published library: all 5,980 device
  types and 1,949 module types now load. Decoding stays strict, so a
  native-format file dropped into a library root is still caught.
- **Values ending in whitespace no longer produce a phantom update on every
  run.** Django REST Framework strips whitespace from character fields on
  write, so a `comments` value from a YAML block scalar — which ends in a
  newline, as the community library's do — was stored trimmed and never
  matched the payload. String values are now trimmed to match what NetBox
  will store.
- **Pruning no longer deletes an object that is still in use.** An orphan was
  decided purely by "carries the managed tag and was not reconciled this run",
  so removing a site from YAML while a VLAN still declared it made the site
  look orphaned. Deleting it was either refused by NetBox with a 409 — after
  other objects had already been deleted — or, for a nullable foreign key,
  would have silently unlinked the referring object. References made during
  the run are now tracked, and a referenced object is kept with an explanation
  instead of deleted.
- **A failed prune reports what it already deleted.** Pruning stopped at the
  first error, leaving deletions applied and no account of them. It now
  continues past a failure, deletes what it safely can, says plainly when
  NetBox has been left partially pruned, and reports every failure at the end.
- **A runtime failure no longer prints the whole flag list after the error**
  (`SilenceUsage`), which had buried the actual message under 14 lines of
  usage text.
- **An object declaring no `status` no longer fails the run.** NetBox rejects
  an empty status with "This field may not be blank" instead of applying its
  own default, and sites, racks, VLANs and prefixes sent the field
  unconditionally — so omitting `status`, which the schema marks optional,
  aborted the sync. All four now default to `active`, as devices already did.
- **LAG `members` is implemented.** The field existed in the model and the
  README advertised automatic LAG configuration, but no reconciler ever read
  it: a bond was created with no legs and nothing said so. Members are now
  bound to their LAG after all of a device's interfaces exist, so the LAG may
  be declared before or after them, and a member that does not exist is
  reported rather than passed over.
- **Front ports are wired correctly on NetBox 4.6+.** That release replaced a
  front port's singular `rear_port`/`rear_port_position` fields with a
  `rear_ports` list of `{position, rear_port, rear_port_position}` mappings,
  and accepts the old fields silently instead of rejecting them — so front
  ports were created unwired and re-`PATCH`ed on every run. The shape is now
  chosen from the release reported by `/api/status/`, and the mappings are
  compared as an order-insensitive set so they stay idempotent.
- **A device in a bay is no longer given a rack.** NetBox derives a
  bay-mounted device's location from its parent, and installing it into the
  bay clears `rack`/`position`/`face` — so a blade that inherited `rack_slug`
  from its file's `defaults` had the rack set on every run and cleared again
  on every install.
- **`rack_slug` now resolves.** NetBox racks have no slug of their own — they
  are identified by name within a site — so the YAML slug only ever existed
  locally and nothing registered it. Every device was silently created with no
  rack, position or face, on every run. Racks are now registered site-scoped
  under their YAML slug, and a `rack_slug` that still cannot be resolved is
  reported instead of dropped in silence.
- **`--dry-run` works against an empty NetBox.** An object planned but never
  written is registered with id 0, and NetBox rejects `site_id=0` as an
  invalid choice rather than returning no results — so the first dry-run, the
  run the README tells you to start with, aborted. A lookup scoped by a
  reference that does not exist yet cannot match anything, so it is now
  treated as a create instead of being sent to the API.
- **VRF-scoped prefixes are no longer created twice.** The global cache is
  loaded once, before any phase runs, and `ReconcileVRFs` never registered the
  VRFs it created — so on a fresh NetBox every prefix referencing a VRF was
  created in the global table, and the next run created a second, correctly
  scoped copy beside it. The stale copy persisted until a `--prune` run reaped
  it. VRFs are now registered on creation, as sites, roles and device types
  already were. Found running against a live NetBox 4.6.7.
- **Component templates are no longer re-`PATCH`ed on every run.** The four new
  template endpoints (console port, console server port, power port, power
  outlet) were not registered as untaggable, so the managed tag was injected
  into payloads NetBox silently drops. The tag never came back, the field
  always looked changed, and the diff was invisible because `tags` is hidden
  from diff output. Found by running against a real NetBox 4.6.7.
- **A device type declaring `device_bays` without `subdevice_role: parent`** is
  now rejected by model validation. NetBox refuses the bay with a message that
  names the constraint but not the fix, after the device type itself has
  already been written. The bundled example chassis had this defect and could
  never have been applied to a real NetBox.
- **Decimal fields no longer produce a phantom update on every run.** NetBox
  renders decimal fields (`u_height`, `weight`) as JSON strings when its
  serializer coerces decimals, while the payload carries a number, so the two
  never compared equal and every affected device type was re-`PATCH`ed on
  every sync. Values are now compared numerically when one side is a number
  and the other is a string that cleanly parses as one.
- **Parent devices are reconciled before their children.** A device with
  `parent_device` is installed into a bay on that parent, which is resolved
  with a live NetBox lookup. Devices were previously reconciled in the order
  the loader read the files (lexical by filename, then by position within each
  file), so a child that happened to be listed first aborted the run with
  `parent device X not found`. Devices are now topologically sorted, so a
  parent always precedes its children at any nesting depth, and file layout no
  longer matters. A `parent_device` cycle is reported before any change is
  applied.

### Changed

- **One coverage gate, in the Makefile.** `.gitlab-ci.yml` and
  `.github/workflows/ci.yml` each carried their own copy of the shell that
  reads the total and compares it — and they measured different things, GitLab
  over `./pkg/...` and GitHub over `./...`, while sharing one threshold. Both
  now call `make coverage`, so the scope and the bar are defined once; a CI
  variable still overrides the threshold where you want a different one.
- **The Proxmox module's status is stated consistently.** `providers.tf` and
  `versions.tf` said it was "validated against the live cluster" while the
  README said it had never been run against one; the validation they record was
  on the older 0.83.x provider line, and the current `~> 0.109.0` pin has not
  been exercised. `terraform/VALIDATION.md` is the sequence for settling
  that — one throwaway VM through plan, apply, converge and destroy — and names
  the failure modes a first run meets: the NetBox cluster name being passed
  through as a Proxmox pool ID that must already exist and cannot contain
  spaces, unmapped VLAN names, and the guest-agent default that makes an apply
  hang until it times out when the template has no agent.

- **The data directory is loaded in one place.** `yamlcheck` and the controller
  each had their own copy of "load every definitions and inventory folder, merge
  the type libraries"; they are now one `loader.LoadDataset`, so the two cannot
  drift apart on which folders exist or how libraries merge. `lint.Dataset` is
  an alias for `loader.Dataset`, so nothing that used it had to change.

- **The historical planning documents are gone.** `docs/BUGFIX_PLAN.md`,
  `docs/AUDIT_AND_ROADMAP.md`, `docs/PLAN_VIRTUALIZATION.md` and
  `docs/PLAN_YAML_VM_PIPELINE.md` recorded work that is finished, alongside
  status claims that had drifted out of date — a reader looking for how to
  operate the thing found a June 2026 audit and two design records instead.
  What they documented that is still true lives in the README (phase order,
  the object tables) and `terraform/README.md` (the Proxmox pipeline).
  `docs/MISSING_FEATURES.md` is now `docs/ROADMAP.md`, carrying only what is
  actually missing.
- **The README's *Common Errors* section leads with the errors you can still
  hit.** Three of the four are now reported by `yamlcheck` before any request
  is made, and it says so; the rack-face rejection that the end-to-end suite
  found on real hardware data was added.

- **Every CI/CD variable is now documented where it is set.** The header of
  `.gitlab-ci.yml` listed six of them and omitted the two that are actually
  required (`NETBOX_URL`, `NETBOX_TOKEN`), along with `OPENTOFU_IMAGE`,
  `ENABLE_PROXMOX`, `COVERAGE_THRESHOLD` and `TF_ALLOW_DESTROY`. All of them
  are listed there and in `CI_CD.md` with their defaults and exact effect,
  including the two gotchas: the `RUN_*`/`ENABLE_*` comparisons are literal, so
  `"False"` skips nothing and `"True"` enables nothing; and a project-level
  variable outranks anything this file says. The stale "current coverage is
  ~73%" note is now ~79%, measured.
- `tests/e2e/rename.sh` honours `E2E_KEEP`, which `tests/e2e/README.md`
  documents for the suite as a whole and the other two scripts already
  respected.
- **The README opens with a quickstart instead of reference material.** Build,
  configure, dry-run against the example data, edit, check, plan — one screen at
  the top, followed by a table mapping the task you have to the section that
  covers it. Previously the first instruction on how to *run* the thing was at
  line 556, after the device type library semantics, the module type ambiguity
  rules and the rename table.
- **The German comments in `definitions/` are in English**, like the rest of the
  repository, and the `# NEU` markers that had stopped being new are gone.
  The planning documents that still claimed `yamlcheck` skips model validation
  were corrected; they have since been replaced by `docs/CONFIGURATION.md` and
  `docs/ROADMAP.md`.
- **The sample hardware inventory now uses the conventions the README
  documents.** `inventory/hardware/active/` was written in the classic form
  and predated them: it repeated `type` and `enabled: true` on every interface
  (both already supplied by the device type template and the default), repeated
  the site, role, device type and rack on every device, and declared each cable
  from both ends — so adding one server meant editing two files. The files now
  use the grouped `defaults` form, list an interface only for what is specific
  to the device, and declare every cable from the endpoint side only; the
  switches carry the VLANs and management IPs their ports need and no `link:`.
  Nothing about the resulting NetBox state changes. A parked
  `_new-server.yaml` holds a skeleton to copy from, and the Munich lab server
  moved into its own `munich-lab.yaml` to show the one-file-per-site pattern.
- `DeviceType.UHeight` is now a decimal rather than an integer, so half-height
  (0.5U) device types are represented correctly. Existing whole-number
  definitions are unaffected.
- The phase order and the two intra-phase orderings (cables applied in a
  second pass, parents before children) are documented in the README, and the
  forward phase order is now pinned by a test alongside the existing prune
  order test.
