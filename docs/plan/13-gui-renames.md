# 13 — Key edits in the GUI: secondary identities for devices, VMs, VLANs (G-GUI-1)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D8, D12 (rule 2) · Matrix: [08](08-classification.md)

## Problem
A device or VM renamed in the NetBox GUI, or a VLAN whose VID was changed
there, no longer matches its key: the next sync creates it a second time and
the edited object stays (and is pruned with its interfaces, IPs and cables).
The same happens when the YAML renames without `rename_from`.

## Target
Extend the existing `fallbackUnclaimed` hooks of `matchDevices`, `matchVMs`
and `matchVLANs` (no new mechanism). After key and `rename_from` missed, take
exactly one **unclaimed managed** object with the same secondary identity,
tried in this order and only with fields the YAML declares:

- device: `asset_tag`; else `serial`; else site + rack + position + face —
  the position match is refused when the candidate's device type differs
  from the declared one, or when candidate and declaration both carry a
  serial or asset tag and they differ (a swapped device is a new device);
- VM: the `vmid` custom field within its cluster;
- VLAN: name within its group (or site without a group).

One candidate → update it back to the YAML (name/VID included; D12 "YAML
wins"), logged as "renamed in NetBox, reverted". More than one → error
before any write (G1). None → today's path (adoption, then create).
`drift` must report such a pair as a rename of the existing object, not as
create + delete (check `pkg/drift`, `recreated()`; add a test there).

## Rules
- Everything `main` can do stays. A run where every key hits makes no
  additional request (the candidates come from the listing `matchObjects`
  already has).
- Do not edit `CHANGELOG.md`. Existing tests unchanged. No real NetBox.

## Done when
- [ ] Merge gate: `make check`, `make coverage`, `make build`
- [ ] Tests per kind: renamed in GUI → reverted, not created; renamed in
      YAML without `rename_from` → updated; two candidates → error, no write;
      device in the same slot with another device type or serial → created,
      not taken; secondary field not declared → today's behaviour; drift
      reports the rename; converged run → no extra request; second run → 0
      changes
- [ ] Report filled in

## Open questions
## Report
## Review
