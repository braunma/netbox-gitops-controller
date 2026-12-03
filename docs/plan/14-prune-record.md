# 14 — One record of what the run declared; prune and the report read it (G-PRUNE)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D8 (G4), D9 · Matrix: [08](08-classification.md)

## Problem
`--prune` decides from three records in `pkg/client`: `seen` (written by
`Apply` and ~20 `MarkSeen` calls), `referenced` (`markReferenced`, from apply
payloads, mapped by field name: an IPAM `role` ID is read as a device role;
`type`, `group`, `power_panel`, `module_bay`, `parent` are not mapped) and
`incomplete` (~22 `MarkReconcileIncomplete` calls). Each new kind must
remember up to three calls; a missed one deletes a declared object or keeps
an orphan. The undeclared report exists only for some Movable kinds.

## Target
- **One record** in `pkg/client`: per `app/endpoint`, the set of declared IDs
  and a "not complete" flag. Written in exactly three places:
  1. every write path (`Apply`, `ApplyByID`, `CreateNew`, `ApplyWith`, and
     the raw create/update paths the reconciler uses for owned objects) marks
     the object it wrote or found unchanged;
  2. `matchObjects` marks the matched ID of every declaration, also of one
     skipped later (unresolved reference), so it is never taken for an orphan;
  3. a declaration skipped **before** it could be matched marks its endpoint
     not complete (today's `MarkReconcileIncomplete`, kept as the one call for
     that case).
- **References become explicit**: one table `(consumer endpoint, field) →
  target app/endpoint` replaces the field-name guess. A unit test walks every
  payload the reconciler tests send and fails on an ID-valued field missing
  from the table. A referenced ID is kept (as today), now for the right kind.
- `MarkSeen` calls that only repeat what (1) or (2) now record are removed;
  the ones left are justified in the Report, one line each.
- `Prune` and the undeclared report read only this record; the report covers
  every Movable kind (devices, VMs, VLANs, IP ranges, IP addresses, racks)
  in a full, unrestricted run. The `Also` sweep (unterminated cables) stays.

## Rules — deletion is irreversible
- **No existing prune, seen, referenced or incomplete test may change.** They
  are the contract; all must pass unchanged.
- New tests must show, per class (Movable, Global key, Component, Special):
  declared → kept; matched but skipped → kept; referenced through each table
  entry → kept; endpoint not complete → nothing deleted there; undeclared
  managed → deleted; untagged → never deleted. Plus: dry-run plans exactly
  the deletes the real run makes.
- Converged-run requests unchanged (the record is in memory).
- Do not edit `CHANGELOG.md`. No real NetBox.

## Done when
- [ ] Merge gate: `make check`, `make coverage`, `make build`
- [ ] Tests above; reference-table completeness test
- [ ] Report: removed/kept `MarkSeen` calls, the table, deviations

## Open questions
## Report
## Review
