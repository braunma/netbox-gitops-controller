# Drift: what was changed in NetBox by hand

The YAML is the source of truth, and people still edit NetBox in the UI: a
status set to active when the server arrives, a description, a VLAN on a
port. A full sync would silently set those values back. `netbox-gitops drift`
finds them first and writes them into the YAML, so that the change is
reviewed as a merge request like any other.

```bash
netbox-gitops drift                 # report
netbox-gitops drift --write         # write the changes into the files
netbox-gitops drift --output json --detailed-exitcode   # for a pipeline: exit 2 = a sync would undo something
```

With `--detailed-exitcode` the exit code is 2 when a full sync would undo
something a person did: a changed field, a conflict, a deleted object it
would create again, a changed cable. An object nobody declares and a removed
`gitops` tag are listed as well, but a sync destroys nothing there, so they
do not change the exit code (`"at_stake"` in the JSON output).

It only reads NetBox. Nothing it does is ever written there.

## How it decides who changed what

Comparing the YAML with NetBox shows that they differ, not which side moved.
A field somebody edited in the UI looks exactly like a field whose YAML
change is merged and not applied yet, and "recording" the second kind would
revert a colleague's merged work.

So the direction comes from NetBox's own change log, which keeps who wrote
every value. The detector reads the entries that were **not** written by the
controller's account and asks, for every field they touched:

1. **Did a person write it last?** If the controller wrote the field
   afterwards, the YAML has spoken since. Not drift.
2. **Is it still different from where the person started?** Changed and
   changed back is no change. Neither is saving a form without changing
   anything.
3. **Does the YAML already hold NetBox's value?** Then it was recorded.
4. **Did the YAML change the same field since the last sync?** Then both
   sides moved: a *conflict*, reported and not written.

What is left is drift.

| Situation | Result |
|---|---|
| A YAML change is merged, not applied yet | not drift (nobody but the controller wrote the field) |
| A person edits field A while the YAML has a pending change to field B of the same object | only A is reported; B stays as the YAML has it |
| A person and the YAML both changed the same field | conflict: reported, never written |
| A person edits during a sync | drift if their write came last, nothing if the sync's did |
| A sync has reverted the edit since | not drift; counted as "a sync has written since" |
| The controller's own writes | never drift |

**The controller's account** is found without configuration: at the end of
every sync the controller writes the tag `gitops-state`, and nothing else
does, so whoever wrote that tag is the controller. Before the first sync
there is no such entry and the detector refuses to run rather than guess.
Name the account with `--controller-user` / `NETBOX_GITOPS_USER` where that
is not enough — in particular where people run a sync under their own
account, because their edits in the UI would then count as the controller's.
Give the pipeline its own NetBox account. Other automation that writes to
NetBox (a scanner) is named with `--ignore-user` /
`NETBOX_DRIFT_IGNORE_USERS`.

The change log is kept for 90 days unless NetBox's `CHANGELOG_RETENTION`
says otherwise. A difference older than that has no author on record and is
not reported here; `--dry-run --full` still shows it.

## What a difference is

Both sides are compared in the YAML's own terms. The detector reads NetBox
the way `export --all` does, which turns IDs into the names and slugs the
files use, and loads the YAML the way a sync does, with defaults, ranges and
derived values resolved. On top of that:

- an omitted key, an empty string and an empty list are the same;
- a list of names (tags, tagged VLANs) is a set;
- surrounding whitespace does not count;
- an omitted `status` is `active`, an omitted `enabled` is `true`;
- only the fields a person changed are looked at, so a value a template or a
  default supplies never shows up because of how it is spelled;
- a custom field counts only if the YAML declares it **on that object**. One
  it does not declare belongs to whoever set it, and a sync leaves it alone;
- a field the YAML has no key for (a device's `comments`) is listed under
  "no key in the YAML" and is not drift: a sync never touches it.

## What is reported

| Change in NetBox | Result |
|---|---|
| A field of a declared object | written into the file that declares it |
| Tags added or removed | added to / removed from the object's own list; tags from the file's `defaults` are not copied |
| 802.1Q mode or VLANs | mode, untagged and tagged VLANs are written together |
| An address added, changed, removed or moved to another interface | the interface's `ip` / `ips`; a moved address is taken out at the old interface and put in at the new |
| A device renamed | the `name` changes in place — not a delete and a new object |
| A device moved to another site or rack | `site`, `rack`, `position` change in the file it lives in |
| An interface created on a declared device | added to that device |
| A declared object deleted | **needs a decision**: remove it from the YAML to keep it deleted, or let the next full sync create it again |
| The `gitops` tag removed | reported on its own: the object is no longer pruned and `rename_from` no longer finds it until a sync puts the tag back |
| An object nobody declares | listed as not declared; the `netbox_export` job writes it |
| YAML and NetBox both changed a field | conflict: needs a decision |
| A cable, a module, a front or rear port, a device type, a power feed | listed as not handled, for a person to look at |

Every entry by a person ends up in exactly one place of the report — a
finding, or one of the counts under "Nothing to do for" — so the numbers add
up and nothing is dropped silently.

## How it writes

`--write` edits the files as text. A value on its own line is replaced where
it stands, so quoting, spacing and the comment behind it stay; a new key is
one new line. Where the structure changes, only the entry that holds the
change is written again:

```yaml
# before                                   # after: port 3 got a description by hand
- name: "Eth1/{1-8}"   # server ports        - name: "Eth1/{1-2}"
  mode: "access"                               mode: "access"
                                             - name: "Eth1/3"
                                               description: "srv-07"
                                               mode: "access"
                                             - name: "Eth1/{4-8}"
                                               mode: "access"
```

- A value that comes from the file's `defaults` is overridden on that object
  only. The defaults are never rewritten, and no other default is copied
  onto the object.
- A port that exists only through the device type or `defaults.interfaces`
  gets an entry of its own with just the changed field.
- The change lands in the file the object already lives in.

Every edited file is then **loaded back and checked**: the object must now
read what NetBox holds, and nothing else in the repository may have changed.
A change that fails the check is taken out again and listed under "could not
be written", with the reason (for example: a tag that comes from the file's
defaults cannot be removed on one device).

## The pipeline job

`netbox_drift` runs the detector and keeps **one** branch and merge request
(`DRIFT_BRANCH`, default `chore/netbox-drift`):

- It is rebuilt from the default branch on every run, so it never piles up
  and never goes stale. Do not commit to it by hand.
- When nothing is left — the merge request was merged, or the change was
  undone in NetBox — the branch is deleted, which closes the merge request.
- If NetBox cannot be read completely (an API error, a timeout), nothing is
  pushed or deleted. A partial read would show unread objects as changed.

It is a button on the default branch and runs by itself in a scheduled
pipeline, **before** `go_plan_full` and `go_apply_full`. The order matters: a
full sync reverts hand edits, and one that ran first would destroy what the
detector is there to record. With `NETBOX_SCHEDULED_APPLY: "true"` the job
fails when a sync would undo a hand edit (exit code 2, see above), which
stops the pipeline before the automatic apply. Then:

- **merge** the merge request to keep the change, or
- **close** it and press `go_apply_full` to revert the change.

Either way the next run finds nothing.

The job needs `NETBOX_TOKEN` with read access only, and `GITOPS_PUSH_TOKEN`
to push. It pushes to the GitLab project the pipeline runs in and to
nothing else.

## Limits

- Cables, modules, front and rear ports, device types and power are
  reported, not written.
- A renamed device changes its `name`; entries that refer to it
  (`peer_device`, `parent_device`, a VM's `node`) are not rewritten. The
  check after the write catches a reference that no longer resolves.
- An object NetBox holds in a form the YAML cannot carry (see the warnings
  of `export`: a global address inside a VRF's prefix, a VLAN of another
  site on an interface) is reported as not handled.
- Something the detector does not write and a person deleted (a cable) stays
  listed until its change log entry is older than the window; pass `--since`
  to cut it off. It does not change the exit code. Made and removed again by
  hand is not listed at all.
- A change without an author on record — older than the change log, or made
  before the first sync — is not drift here. Use `--dry-run --full`.
