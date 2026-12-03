# 12 — Racks, power panels and feeds follow a rack's move and rename (G-RACK)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D6, D8, D9, D12 · Matrix: [08](08-classification.md)

## Problem
- Racks (`foundation.go`) are applied with `lookup = site_id + name`.
  `rename_from` is looked up at the declared site only. A rack whose site
  changes in the YAML is **created again** at the new site, the old rack keeps
  its devices; rename + site change together also creates.
- Power panels (`rackpower.go`) are site + name. Moving a rack's site needs a
  panel at the new site (correct, a panel is physical), but the feeds stay on
  the old panel.
- Power feeds are `power_panel_id + name`, with the name derived from the
  rack name (`models.FeedName`). A rack rename or move creates **new feeds**;
  the old ones (and their feed cables) are left to prune.

## Target
- **Racks are Movable.** Key = site + name (names repeat across sites, so
  name alone is not a key). Matched with `matchObjects` before the first rack
  write, from one bulk listing of managed racks. Fallback: exactly one
  *unclaimed* managed rack with the same name — or the `rename_from` name — at
  another site is the predecessor and is updated (site, name); more than one
  → error before any write; then today's live lookup (adoption).
  Devices in a moved rack keep their rack; the device step already writes
  site and rack (check the order: rack first, then devices; a device whose
  rack moved must not fail NetBox's site/rack consistency check).
- **Feeds keyed by rack + declared feed label**, the panel is an attribute.
  Read the managed feeds of the run's racks in bulk (by `rack_id`, batched
  like `powerLists`), match each declared feed by its current name, else by
  `FeedName(rename_from, feed)` on the same rack (the rack ID survives the
  rename/move); update name and `power_panel` in place, so feed cables stay.
- **Panels** stay site + name; a panel no rack declares any more is left to
  `--prune` as today (it is already a prune target).
- An unresolved site skips the rack and marks racks incomplete.

## Rules
- Everything `main` can do stays (README rule). No extra request in a
  converged run compared with today (count it).
- Do not edit `CHANGELOG.md`. Existing tests unchanged. No real NetBox.

## Done when
- [ ] Merge gate: `make check`, `make coverage`, `make build`
- [ ] Tests: rack site changed → one update, devices keep it, feeds move to
      the new site's panel by update; rack renamed with `rename_from` →
      feeds renamed, not created; rename + site change together → update;
      two unclaimed predecessors → error, no write; same rack name at two
      sites declared → two racks; untagged rack adopted; converged run →
      request count not higher than before; second run → 0 changes
- [ ] Report filled in

## Open questions
## Report
## Review
