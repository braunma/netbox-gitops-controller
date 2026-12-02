# 05 — `Apply` never guesses: ambiguity is an error, "new" means create

Branch: `claude/gallant-sagan-363p8o` · Decisions: D1, D6 in [`../ARCHITECTURE.md`](../ARCHITECTURE.md)
Builds on: 01–04

## Context

Steps 01–04 put the four types that move (devices, VMs, VLANs, IP ranges) on
`matchObjects`. About 45 other call sites still go through
`client.Apply(lookup, payload)` (`pkg/client/client.go`), directly or through
`ensure` (`pkg/reconciler/ensure.go`): sites, roles, tags, tenants, platforms,
racks, VRFs, RIRs, aggregates, ASNs, route targets, prefixes, IP addresses,
clusters, device and module types, all component templates, interfaces, ports,
modules, MACs, power panels and feeds.

`Apply` has two silent guesses left:

1. **Several objects match the lookup → it takes `existing[0]`.** Which one
   NetBox lists first decides what is updated.
2. **A matched type's "new" object is looked up again.** The match has already
   run the type's fallback; `Apply`'s own lookup can then land on an object
   another declaration owns (step 03, open question 4).

Those other types do not need `matchObjects`: their keys hold no placement
field (D6), so they do not move. They only need the guesses removed.

## Changes

1. **Ambiguity is an error.** When the lookup returns more than one object,
   `Apply` returns an error that names the endpoint, the lookup (with
   `recordLabel`) and every matching ID, and writes nothing for that object.
   This applies to every caller. No caller may rely on `existing[0]`; if one
   does, give it a narrower lookup instead.
2. **"New" means create.** Add a client method that creates without a lookup
   and records exactly like `Apply`'s create branch (log line, recorder
   record, `markSeen`, the component-index bookkeeping, managed tag
   injection). Use it in `reconcileDevice`, `ReconcileVMs`, `ReconcileVLANs`
   and `ReconcileIPRanges` for objects the match classified as new. The
   matched ones keep `Apply` with `{"id": …}`.
   For `--dry-run` the create must plan exactly what `Apply` planned.
3. **Shared create/record path.** `Apply`'s create branch and the new method
   share one internal function; no duplicated recording code.
4. **Plan label for objects without a name.** `recordLabel` falls back to
   `id=<N>` for a lookup by ID when the payload has no `name` (IP ranges,
   step 04 open question 5). Let the caller give the label for a lookup by ID
   (e.g. an optional label argument on the by-ID path) so a matched range
   reads `start_address=<start>` or `<start>-<end>` in the plan, log and
   recorder. Devices, VMs and VLANs keep `name=<name>`.

## Rules

- No new per-type code. If a caller needs a change to satisfy (1), it is a
  narrower lookup at that caller, documented in the report.
- Existing tests that seed two matching objects and expect `existing[0]`
  behaviour: do not edit them; list them in the report. The architect decides.
- The dry-run plan of the example data (`./netbox-gitops --dry-run --data-dir
  example` cannot run here without NetBox; use the recorder tests instead) must
  not change for unambiguous data.

## Not in this step

`matchObjects` for further types, undeclared reports for further types,
`--prune`, the change-based sync, performance work.

## Done when

- [ ] Merge gate: `make check`, `make coverage` and `make build` pass; the branch is not behind `main`
- [ ] All existing tests pass unchanged (or are listed in the report, see Rules)
- [ ] New tests:
  1. `Apply` with two matching objects → error naming both IDs, no write
  2. same through `ensure` for one simple type (e.g. a prefix declared twice in NetBox in one VRF)
  3. a device the match classified as new is created without a lookup request
     (fake counts requests), also in `--dry-run`
  4. the step 03 edge case: an ungrouped VLAN whose VID exists at its site only
     in a group another declaration owns → created, the grouped VLAN untouched
  5. the create path records the same plan entry as before (label, fields)
  6. a matched IP range is labelled by its addresses, not `id=<N>`, in the
     recorder and in the update log line
- [ ] `CHANGELOG.md`: short note (ambiguous lookups now stop the run)
- [ ] Report section filled in

## Open questions

## Report

## Review
