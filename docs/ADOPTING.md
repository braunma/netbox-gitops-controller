# Adopting what NetBox already holds

A NetBox that was filled in by hand before this repository existed does not
have to be retyped. `export` reads it and writes every object the repository
does not declare yet as YAML:

```bash
./netbox-gitops export --dry-run          # list the files it would write
./netbox-gitops export                    # write them into definitions/ and inventory/
./netbox-gitops export --site berlin-dc   # one site at a time (shared definitions always)
./netbox-gitops export --out /tmp/review  # somewhere else, to look at first
./netbox-gitops export --all --out /tmp/reference  # everything, declared or not, to compare against
```

`--all` is for a repository that already adopted its objects: it writes them
again, with every field the YAML can carry today, so you can copy over what an
earlier export did not have yet (a `tenant:`, say). It is a reference, not
something to merge. In GitLab, run `netbox_export` with `EXPORT_REFERENCE=true`
and take `export-reference/` from the job artifacts.

**With the GitLab pipeline**, run the manual `netbox_export` job on the
default branch instead: it exports, pushes `chore/netbox-export` and opens the
merge request, so the token never leaves CI. See
[`CI_CD.md`](../CI_CD.md#adopting-existing-objects). Exporting locally, mind that
`.gitignore` lists `/definitions/` and `/inventory/*`: add the new files with
`git add -f definitions/ inventory/`, or most of them are left out of the
commit without a word.

Each object is written under the name or slug it already has, so the next sync
**adopts** it rather than creating a second one: it finds the object, adds the
`gitops` tag, and manages it from then on. Every field the sync would send
carries the value NetBox already holds, so for an object exported unchanged
the first sync changes nothing but the tag list. That includes the object's
existing tags: a sync sets an object's tags to exactly what the YAML declares,
so they are exported, and every tag is exported as a definition.

Then:

1. Read the end of the export's output. It lists everything NetBox holds that
   the YAML cannot carry, and what was therefore left out (see below).
2. `make check` and `./netbox-gitops --dry-run`. The plan should be tag
   additions; anything else is worth a look before merging.
3. Open the merge request. After it is applied the objects are managed like
   any other, **including deletion by `--prune`** once removed from the YAML.

**Where the files go.** The export follows the layout of a hand-written
repository, so it adds to yours instead of standing next to it:

| What | File |
|---|---|
| Tags, roles, tenants, VRFs and the other shared definitions | The file that already holds that kind, when one file holds all of it; else `definitions/<folder>/<folder>.yaml` (`extras/tags.yaml` for tags). |
| Racks, VLANs, VLAN groups, prefixes | One file per site: the one that holds that site's objects already, else `definitions/racks/<site>.yaml` and so on. |
| Device types | One file each, `<slug>.yaml`, in the folder that holds the types of your other devices with the same role (`device_types/servers/`), else in `definitions/device_types/`. |
| Module types | The file that holds your module types, when it is one; else one file each. |
| Devices | `inventory/hardware/active/<site>-<device-type>.yaml` (`passive/` for patch panels): one file per site and model. |
| Virtual machines | `inventory/virtual/<cluster>.yaml`. |

A new file with several objects states what they share once, in `defaults`
(a site's racks their `site` and `u_height`; the servers of one model their
`site`, `device_type`, `role` and, when it is the same, `rack`).

A file that exists is only ever added to: the objects go at the end of its
list, under a comment that says where they come from, and nothing that is
there is rewritten. Under a file's `defaults` an object leaves out what it has
with the same value and keeps what it has differently. Where adding is not
safe — the list is in flow style (`[a, b]`), the file is a single object, or
its `defaults` set something the object does not have (a `tenant`, shared
`tags`, an `interfaces` block), which a sync would then write to NetBox — the
objects are written next to the file (`<name>-2.yaml`) and the report says
why. So a file name that is taken is never a reason for an export to fail or
to replace anything.

**Files of an earlier export.** Before this layout an export wrote files of
its own: `imported.yaml` in every definitions folder, `imported-<site>.yaml`
for the inventory, an `imported/` folder for device and module types.
`netbox-gitops tidy` sorts those into the layout above, when you want it to:

```bash
./netbox-gitops tidy --dry-run   # what would move; touches nothing
./netbox-gitops tidy             # move it, then review `git diff` and open a merge request
```

With the GitLab pipeline, run the manual **`tidy_imports`** job on the default
branch instead: it runs `tidy`, pushes `chore/tidy-imports-<pipeline>` and
opens the merge request, like `psu_defaults` and `rack_defaults` do.

Objects are moved as they are written, so a comment, a field corrected by
hand and the lines `psu --write` or `rackpower --write` added all stay. A
device type goes into the folder (`servers/`, `switches/`) that holds the
types of the other devices with the same role, when that is one folder. It
reads and writes YAML only. Before it writes, it does the move on a copy,
loads the copy before and after and compares every object field by field; it
writes nothing unless they are the same. So the merge request's plan is
empty: no object changes, only the file it is in. A file it cannot move
whole (one rearranged by hand into `defaults:`) is left and named. So is a
file that is only named `imported*.yaml` and does not carry the export's
header, and one an ignore pattern parks: the sync does not apply it, and
sorting it would. Nothing is ever sorted into a parked file.

Running `export` again only writes what is still undeclared. `--force`
overwrites and is only accepted with `--out` pointing outside the data
directory, because replacing a file there would undeclare its objects. With
`--out` elsewhere, a file the repository already has is written there whole,
with the exported objects added, so it can be copied over the repository's
file or compared with it. Objects that share the identity a sync matches on (two devices of
one name at a site, a VID twice at a site, a VRF name twice) are reported and
left out. Nothing is written to NetBox.

**What is not exported, or exported with a caveat.** Each case is reported,
except the first row:

| NetBox holds | What happens |
|---|---|
| A site's region; a VLAN's or prefix's role | Not exported, and not reported. The exported YAML does not set them, so they stay as they are. |
| A device's platform, description, comments, location, OOB IP | Not in the YAML. A sync does not send them, so they stay as they are. |
| Several IP addresses on one interface | The primary one (else the first) is declared; the others stay in NetBox, unmanaged. |
| An address in the global table inside a prefix of a VRF | Not declared: the controller would derive the prefix's VRF, miss the address, and create a copy. |
| A VLAN in no group at a site with exactly one VLAN group | Exported; the first sync moves it into that group (the controller derives it). |
| A prefix with no site whose VLAN is at exactly one site | Exported; the first sync scopes it to that site (derived the same way). |
| VLANs without a site, devices without a name, VM names used twice | Not exported: the repository identifies them by site, name, and name. |
| Cables to circuits, power or console ports; cables the controller would look for differently (e.g. patch panel front to front) | Not exported. |
| Tags on a device role | Cannot be declared; the first sync replaces them with `gitops`. |
| Interfaces, front and rear ports a device type's template already provides | Listed only when they carry something of their own (an IP, VLANs, a cable, a description, tags, ...). |

The plan of that merge request lists one update per adopted object, adding the
`gitops` tag; a cable's adoption is listed too. An interface that is a LAG
member can appear twice, once for itself and once for the LAG binding.
