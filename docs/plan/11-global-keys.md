# 11 — Slug-keyed kinds: slug and name as each other's fallback (G-GK)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D6, D8, D12 · Matrix: [08](08-classification.md)

## Problem
Sites, tags, device/IPAM roles, platforms, tenants, tenant groups, cluster
types, cluster groups, RIRs, VLAN groups and device types are applied through
`ensure()` with `lookup = {"slug": …}` (`foundation.go`, `network.go`,
`virtualization.go`, `device_types.go`). NetBox keeps the **name** unique as
well (device types: manufacturer + model). When the slug changes without
`rename_from` — in the YAML or in the GUI — the slug lookup misses, the create
collides with the unique name and the run stops mid-way. VLAN groups are
looked up by slug only, although NetBox scopes them (scope + slug).

## Target
- One mechanism in `ensure()`: an optional **secondary lookup** in
  `ensureSpec`, tried only after the primary lookup and `rename_from` missed.
  Exactly one hit → update that object by ID (its slug is set back to the
  YAML, D12 "YAML wins"); more than one → error before any write (G1); none
  → create as today. Each kind only declares its secondary lookup:
  name for the slug kinds; manufacturer + model for device types; for VLAN
  groups the primary key becomes scope + slug and the secondary scope + name.
- A candidate found by the secondary lookup whose slug is declared by another
  entry of the same kind in this run is **not** taken (no swapping); error.
- The reverse case (name edited, slug unchanged) already updates; add a test.
- No extra request in a run where every primary lookup hits.

## Rules
- Do not edit `CHANGELOG.md`. Existing tests unchanged. Merge gate applies.
- Do not use the NetBox at 127.0.0.1:8000; unit tests only.

## Done when
- [x] Merge gate: `make check`, `make coverage`, `make build`
- [x] Tests per mechanism, plus one per kind that it is wired: slug changed in
      YAML → updated, not created; slug edited in GUI → reverted; name edited
      → reverted; two name hits → error, no write; candidate whose slug is
      declared elsewhere → error; VLAN group with the same slug in two scopes
      → two groups, no ambiguity; converged run → no additional request
      (count); second run → 0 changes
- [x] Report filled in

## Open questions

_(implementer)_

1. **A secondary candidate without the `gitops` tag is not taken.** D12 says
   "exactly one unclaimed *managed* object"; the order does not say what
   happens to an unmanaged one. Implemented: an error before any write for
   that object ("not managed by this tool … declare it under its slug to
   adopt it"), the same rule `rename_from` applies. Today the create would
   fail on NetBox's unique name anyway, so nothing that worked before is
   lost; the run now stops with a clear message instead of a 400. Tags
   (untaggable endpoint) are exempt, as for `rename_from`. Alternative:
   adopt the hand-made object (and rewrite its slug). Needs the architect's
   decision.
2. **"Declared by another entry" includes `rename_from`.** A candidate whose
   slug is another declaration's current slug *or* its `rename_from` is not
   taken (that object is the other declaration's predecessor). The order
   names only the slug.
3. **The client got a hook (`pkg/client`).** The order puts the mechanism in
   `ensure.go`. Asking the secondary key "only after the primary lookup
   missed" without a second request on a hit needs the result of Apply's own
   lookup, so `client.ApplyWith(…, Fallback{Select, Miss})` was added (Apply
   and ApplyByID are unchanged and call the same code with an empty
   Fallback). The secondary lookup itself, the claim and managed checks and
   the per-kind keys live in `ensure.go` and the kind files.
4. **VLAN groups: scope is applied to the slug lookup's result, not sent to
   NetBox.** The request stays `slug=<slug>` (one request, as before); the
   result is narrowed to the declared scope (site, or global without
   `site_slug`) in the client hook. This avoids relying on NetBox's
   `scope_type`/`scope_id` filters, in particular for "no scope", which the
   unit tests cannot check. Consequences:
   - **Scope change kept (no-regression rule):** when no group with the slug
     is in the declared scope, the one with the slug in another scope that
     no other declaration holds there is updated (moved), as the slug-only
     lookup did before; two such → ambiguity error, as before. Only then is
     the secondary key (name within the scope) asked. The order lists only
     "primary scope + slug, secondary scope + name"; without this step a
     site change in the YAML would create a second group.
   - A group whose `site_slug` does not resolve is sent without a scope (as
     before) and keeps the slug-only lookup without a secondary key.
   - A group declared without a site that someone scoped in the GUI is still
     found (by the step above) and its scope is not cleared: the YAML
     declares none, as before.
   Needs confirmation with `make e2e` against a real NetBox.
5. **Dry-run vs apply.** The claim check reads NetBox as it is when the
   declaration is reached. If an earlier declaration in the same run renames
   the object that holds this declaration's name, the apply no longer finds
   it (and creates), while `--dry-run` (nothing written) can stop with the
   claimed-candidate error. Rare (two declarations exchanging names in one
   edit); not handled.
6. **Not in this step, noted:** device type slugs are unique per manufacturer
   in NetBox ≥ 4.0, but the primary lookup stays the slug alone; module types
   (keyed by manufacturer + model already) are not wired. After a secondary
   hit the preloaded reference cache still maps the old slug to the object
   until the next run, as after a `rename_from`.

## Report

_(implementer)_

Started from cf0e1b4 (the worktree began at e8ee235 and was fast-forwarded to
`claude/gallant-sagan-363p8o`).

### What changed

- **`ensureSpec.secondary`** (`pkg/reconciler/ensure.go`): an optional
  `*secondaryKey` {lookup, label, `claimedBy`, optional `inScope`}. `ensure`
  passes it to the client only when `rename_from` did not pick the previous
  key (a rename is applied exactly as before, with plain `Apply`). When the
  primary lookup finds nothing, `secondaryKey.miss` runs the secondary
  lookup: none → create as today; more than one → error, nothing written;
  one → error if its slug (or `rename_from`) is declared by another entry of
  the kind in this run, error if it is not managed (Open question 1), else it
  is updated by ID with the YAML payload, which sets the slug back (D12).
  Logged as `⟳ <kind> <name> found by its <key> (slug "<x>" in NetBox);
  setting it back to the YAML`. A secondary lookup scoped by a planned
  reference (ID 0, dry-run) finds nothing without a request.
- **`client.ApplyWith` / `client.Fallback`** (`pkg/client/client.go`): Apply
  with `Select` (narrow the lookup's result) and `Miss` (asked only when
  nothing is left; returns the object to update or nil to create; an error
  stops before any write). Not asked for a lookup scoped by a planned
  reference. `Apply` and `ApplyByID` pass an empty Fallback: unchanged.
- **Wiring** (each kind only declares its key; `declaredKeys` collects the
  run's slugs and `rename_from`s per kind before the loop):
  - name: sites, device roles, platforms, tenant groups, tenants, tags
    (`foundation.go`), RIRs (`network.go`), cluster types, cluster groups
    (`virtualization.go`);
  - manufacturer + model: device types (`device_types.go`);
  - VLAN groups (`network.go`): key scope + slug (slug lookup narrowed to the
    declared scope, then the unclaimed group with the slug in another scope —
    Open question 4), secondary scope + name.
- **Requests:** a run in which every primary lookup hits sends exactly what it
  sent before (one slug lookup per object); the secondary lookup costs one
  request only on a miss.

### Files

- `pkg/reconciler/ensure.go`, `pkg/reconciler/foundation.go`,
  `pkg/reconciler/network.go`, `pkg/reconciler/virtualization.go`,
  `pkg/reconciler/device_types.go`, `pkg/client/client.go`.
- Tests (new): `pkg/reconciler/global_key_test.go`,
  `pkg/client/apply_with_test.go`.

### Tests (fake NetBox)

`global_key_test.go`, each for all ten slug kinds (sites, roles, platforms,
tenant groups, tenants, tags, cluster types, cluster groups, RIRs, device
types): slug changed in the YAML → one PATCH `{slug}` of the same object, no
create; slug edited in the GUI → one PATCH back; name (model) edited in the
GUI → one PATCH back; two objects with the name → ambiguity error, 0 writes;
candidate holding another declaration's slug → error, 0 writes; unmanaged
candidate → error, 0 writes (tags: taken); `rename_from` still renames, and
the secondary key is not asked; converged run of three objects → one slug
lookup each, no secondary lookup, request count = 3 (device types: lookups
counted on the endpoint, they also read templates); every scenario ends with
a second run of 0 writes. Also: candidate holding another declaration's
`rename_from` → error; a secondary hit in `--dry-run` is planned as an update
of that object, no write. VLAN groups: same slug at two sites plus global →
three groups, second run 0 writes; slug changed in the YAML (same name at
another site present) → one PATCH; slug / name edited in the GUI → reverted;
site changed in the YAML → the group is moved (one PATCH of `scope_id`); two
name hits in the scope → error, 0 writes; claimed candidate → error; converged
run → one request per group. `apply_with_test.go`: Miss not asked on a hit (1
request); Miss's object updated by ID; Miss error writes and records nothing;
Select narrows and Miss sees the raw result; planned-reference lookup skips
Miss. With the secondary key disabled, 14 of the new tests fail (the others
are guards). All existing tests pass unchanged.

Gate: `make check` ok (gofmt, vet, SPDX, `-race` tests, ingest, yamlcheck),
`make coverage` total 75.7 % (minimum 65 %; reconciler 85.0 %, client
80.9 %), `make build` ok.

### Deviations

- `pkg/client` changed (`ApplyWith`), Open question 3.
- VLAN group scope applied client-side, plus the unclaimed other-scope step
  that keeps a site change working, Open question 4.
- Unmanaged candidate → error, Open question 1; `rename_from` counts as
  declared, Open question 2.
- Not verified against a real NetBox (`make e2e`, `drift.sh`): the order
  excludes the shared instance.

## Review

Architect, after 4b64846:

- Target met: one secondary lookup in `ensure()`, answered from the primary
  lookup's own result (`ApplyWith` + `Fallback`), so a converged run sends no
  extra request. Ten slug kinds wired; VLAN groups by scope + slug. Gate
  rerun: `make check` ✓, `make coverage` 75.7 % ✓, `make build` ✓.
- Open questions:
  1. Untagged name match → error: **accepted**. Today that create fails on
     NetBox's unique name as well, so nothing is lost; the error must name
     the object and suggest `rename_from` (it does).
  2. `rename_from` counts as declared: accepted.
  3. `ApplyWith` in `pkg/client`: accepted. The client now has `Apply`,
     `ApplyByID`, `CreateNew`, `ApplyWith`; step 15 consolidates them into
     one entry point (D10).
  4. Scope filtered in code, other-scope group taken when unclaimed:
     accepted, it keeps a group's site move working. Verified by `make e2e`.
  5. Accepted (rare, dry-run only, stops instead of guessing).
  6. Noted for step 15; module types stay ~ (matrix).
- Outstanding before "approved": `make e2e`, `tests/e2e/drift.sh`, `make bench`
  against a real NetBox, together with 09 and 10.
- Approved after the hold point on fad7159: `make e2e` (run, rename,
  changed, repo-data, ipam, tags, power, pdu), `tests/e2e/drift.sh` and
  `make bench` (small dataset: converged full 206 requests / 27.1 s, `main`
  230 / 31.4 s; change-based 35 / 4.7 s, `main` 38 / 4.6 s) all passed.
