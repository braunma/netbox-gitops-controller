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
- [x] Merge gate: `make check`, `make coverage`, `make build`
- [x] Tests: rack site changed → one update, devices keep it, feeds move to
      the new site's panel by update; rack renamed with `rename_from` →
      feeds renamed, not created; rename + site change together → update;
      two unclaimed predecessors → error, no write; same rack name at two
      sites declared → two racks; untagged rack adopted; converged run →
      request count not higher than before; second run → 0 changes
- [x] Report filled in

## Open questions

_(implementer)_

- **Q1 — NetBox's own consistency rules on a site change (not verified
  against a real NetBox; from NetBox's model and signal code as I know it,
  the architect's e2e run should confirm).**
  - *Devices*: NetBox moves the devices of a rack itself. A `post_save`
    signal on `Rack` (`handle_rack_site_change` in `dcim/signals.py`) sets
    `site` and `location` of every device in the rack to the rack's. So
    after the rack PATCH the devices already are at the new site, and the
    device phase (phase 3, always after the foundation phase that writes
    racks, `cmd/netbox-gitops/main.go`) sends the site and the same rack ID
    and finds nothing to change, or writes the site again; NetBox's check
    "rack must belong to the device's site" holds either way. A device whose
    YAML still names the **old** site does not resolve its rack slug there
    any more (the rack is registered under the new site only, and
    `LoadSite(old)` no longer lists it): the device phase warns
    "Rack … not found at site …; the device will have no rack, position or
    face", as it does today for any rack that does not resolve. No lint rule
    checks that a device's rack is declared at the device's site; not added
    (out of scope).
  - *Location*: the YAML has no rack `location`, so the payload sends none.
    `Rack.clean()` refuses a location of another site ("Assigned location
    must belong to parent site"). A rack given a location by hand in the GUI
    therefore cannot be moved by the sync: the PATCH fails with NetBox's
    message and the run stops there (racks before it are written). Options:
    (a) leave it (today's behaviour for that case, loud); (b) send
    `location: null` when the site changes, which drops a GUI edit (D12 says
    the YAML wins, but the YAML says nothing about location). **Not
    decided; implemented (a).**
  - *Feeds*: `PowerFeed.clean()` requires the feed's rack and panel to be at
    one site. The rack PATCH does not re-validate its feeds, so the order is:
    rack PATCH (site), panel at the new site (applied or created), then each
    feed PATCH with the new `power_panel` (and the unchanged `rack`) in one
    request — consistent at every write NetBox validates.
  - *Power panel of the old site*: left in place; no rack declares it any
    more, so `--prune` deletes it as before. A panel with a `location` has
    the same location rule as a rack; the sync never sets one.
- **Q2 — A managed rack whose name a rack skipped for its site holds is not
  moved.** The fallback would otherwise take the managed rack of a
  declaration whose site did not resolve (it is unclaimed because that
  declaration has no key) and move it to another declaration of the same
  name. It is left alone with a warning, and the declared rack is looked up
  at its site as today (and created if missing). The order says only
  "unresolved site skips the rack and marks racks incomplete"; this guard is
  mine. Test: `TestRackMatchDoesNotTakeTheRackOfASkippedDeclaration`.
- **Q3 — Two declared racks naming one unclaimed managed rack** (same name
  or rename_from at two new sites) → error before any write, like the rule
  for IP ranges (step 04). The order names only "more than one candidate".
  Test: `TestRackMatchTwoDeclaredRacksNamingOneStopTheRun`.
- **Q4 — Feeds: what is read.** The feeds of the run's matched racks are
  listed by `rack_id` (chunks of `powerChunk` = 50) **without** a tag
  filter. Managed feeds are matched by key and by rename_from; an untagged
  feed on the rack under its current name is adopted (fallback, no
  request); only managed feeds are renamed. A feed found neither way is
  applied as today by `power_panel_id + name`, so an untagged feed made by
  hand on the panel is still adopted. A listing that fails stops the run
  (as the managed listings of the other matched kinds do) instead of
  falling back silently, since the match decides identity.
- **Q5 — Two managed feeds with one name on one rack** (only possible by
  hand, on two panels) are now an error before any rack write (G1). Before,
  the panel + name lookup took the one on the declared panel.
- **Q6 — Undeclared racks / feeds are not reported.** `FoundationReconciler`
  has no `ReportUndeclared` switch and the order does not ask for one;
  `matchObjects`' undeclared list is not logged.
- **Q7 — Dry-run move to a site only planned (ID 0).** The rack is matched
  across sites by name as in a real run (planned as an update with
  `site: 0`), and its feeds are planned with `power_panel: 0` like every
  other reference to a planned object.
- **Q8 — GUI rename of a rack** (D12): still created again; racks have no
  secondary identity in D12's list and the order does not add one.

## Report

_(implementer)_

Worktree started at `e8ee235` (before `03699fb`); reset to `03699fb`
(`claude/gallant-sagan-363p8o`) before the work, as instructed.

### What changed

- `pkg/reconciler/racks.go` (new): `rackPlacement`, `rackKey` /
  `rackObjectKey` (`site:<id>/<name>`), `rackKind`, `feedKind`,
  `resolveRackPlacements`, `matchRacks`, `managedRacks`, `matchFeeds`.
  - `matchRacks` uses `matchObjects` with `previous` (rename_from at the
    declared site) and `fallbackUnclaimed`: exactly one unclaimed managed
    rack with the declared name or the rename_from name (necessarily at
    another site) is the predecessor and is moved; more than one, or two
    declarations after one, → error before any write; none → the old live
    lookup `site_id + name` (adoption via `fallbackID`). Duplicates of a
    key → `duplicatesError`. rename_from naming an untagged rack at the
    declared site stays an error (`checkUnmanagedPrevious`, as
    `RenameLookup` made it). The "both names exist" warning of
    `RenameLookup` is kept. Log lines: rename, move (old site → new site),
    adoption (debug).
  - `matchFeeds` lists the feeds of the matched racks in batches by
    `rack_id` and runs `matchObjects` per rack (key = `FeedName(rack.Name,
    feed)`, previous = `FeedName(rename_from, feed)`, fallback = untagged
    feed of the rack under the key, no request). Duplicates of all racks
    are collected and are one error before any rack write.
- `pkg/reconciler/foundation.go` `ReconcileRacks`: resolve sites →
  `matchRacks` → `matchFeeds` → apply. Racks go through `ensure` with
  `matched: true` (ApplyByID / CreateNew); the plan label stays
  `name=<rack>` (no `label`, so `recordLabel` reads the payload name, as the
  old `site_id + name` lookup was labelled). Registration in the reference
  cache unchanged (`RegisterSite` under the declared site).
- `pkg/reconciler/rackpower.go` `reconcileRackPower`: new `feedIDs`
  argument; a matched feed is applied by ID (new name and panel in one
  PATCH, cable untouched), any other as before by `power_panel_id + name`.
  Panels unchanged (site + name).
- `pkg/client/components.go`: `KeepObjects(app, endpoint, objs)`, the
  endpoint-generic form of `KeepAddresses` (same snapshot, same rules,
  answers `{"id": N}` only until the run writes the object);
  `KeepAddresses` now calls the shared `keep`. No second mechanism: the
  racks and feeds the match read answer the apply by ID, so a matched rack
  or feed costs no extra GET.
- No change in `cmd/`, `CHANGELOG.md`, existing tests.

### Requests in a converged run (counted)

`TestRackMatchConvergedRunRequests` — 3 racks, 2 feeds each, one panel,
second run: **3 requests** (1 rack listing `tag=gitops`, 1 panel lookup,
1 feed listing `rack_id=…`), 0 reads by ID, 0 mutations. The same test run
on `03699fb` (test file copied into a `git archive` of that commit): **10
requests** (3 rack lookups, 1 panel lookup, 6 feed lookups). In general
before: R + P + F; now: ⌈rack listing pages⌉ + P + ⌈R_powered / 50⌉. The
fallback lookups (`site_id + name` for a rack, `power_panel_id + name` for
a feed, rename_from check) cost requests only for a rack or feed the match
left new. A rack with rename_from no longer costs the two extra
`RenameLookup` requests per run.

### Done when → tests (`pkg/reconciler/rack_match_test.go`)

- rack site changed → one update, devices keep it, feeds to the new site's
  panel by update, second run 0: `TestRackMatchSiteChangeIsOneUpdate`
  (1 rack PATCH, no rack/feed POST, both feed IDs on the new panel; then
  `ReconcileDevices` with the device at the new site in the rack: same
  device, same rack, new site; second rack run 0 mutations)
- rename_from → feeds renamed, not created:
  `TestRackMatchRenameFromRenamesFeeds` (0 POST, R02-A/R02-B on the same
  IDs, second run 0)
- rename + site change → one update: `TestRackMatchRenameAndMoveIsOneUpdate`
  (exactly 1 mutation, the PATCH; second run 0)
- two unclaimed predecessors → error, no write:
  `TestRackMatchTwoUnclaimedPredecessorsStopTheRun` (also
  `TestRackMatchTwoDeclaredRacksNamingOneStopTheRun`,
  `TestRackMatchDuplicatesStopTheRun`)
- same rack name at two sites → two racks: `TestRackMatchSameNameAtTwoSites`
  (second run 0)
- untagged rack adopted: `TestRackMatchAdoptsUntaggedRack` (and an untagged
  rack of the name at another site is left alone, like devices)
- converged run request count: `TestRackMatchConvergedRunRequests` (3 vs 10)
- also: `TestRackMatchRenameFromUntaggedRackStopsTheRun`,
  `TestRackMatchDoesNotTakeTheRackOfASkippedDeclaration`,
  `TestRackMatchMoveIsPlannedInDryRun` (plan: one update `name=R01`, no
  write)

Existing tests unchanged and green, among them `TestRenameRackByName`,
`TestReconcileRacks*`, `TestRackPower*`, `TestFeedCables*` (their racks and
feeds are untagged, so they go through the adoption fallbacks).

### Gate

`make check` exit 0 (gofmt, vet, SPDX, tests with `-race`, ingest path,
yamlcheck "Model validation passed"). `make coverage` exit 0: total 75.8 %
(minimum 65 %). `make build` exit 0. Branch not behind `origin/main`
(0 commits).

### Deviations

- None from the order's scope. Q2, Q3 and Q5 are behaviours the order does
  not name; Q1 (location) is left as NetBox's error, not decided.
  *Q1 and Q5 changed in round 1, see below.*

### Round 1 fixes

- **R1 (Q1, location)** — `pkg/reconciler/foundation.go` `ReconcileRacks`:
  when a matched rack's site in NetBox (from the objects the match read)
  differs from the declared site, the payload gets `location` =
  `client.Clear`, so the move's PATCH carries `location: null`. Only on a
  site change; a rack that stays gets no `location` in its payload.
  `pkg/client/client.go`: new payload value `client.Clear` (marshals as
  null). `calculateDiff` sends it as `null` only where NetBox holds a value,
  and drops it otherwise. A plain `nil` payload value is still never sent:
  the existing test `TestCalculateDiff/nil value ignored` pins that, so a
  separate value was needed instead of changing what `nil` means.
  Test: `TestRackMatchMoveClearsTheLocation`. A moved rack with a location
  gets one PATCH with site hamburg and `location: null`. A staying rack with
  a location and a changed description gets a PATCH without `location`,
  and keeps location 7. The second run makes 0 changes.
- **R2 (Q5, feed pairs)** — `pkg/reconciler/racks.go`: new
  `feedsOnDeclaredPanel` and `declaredPanelID`, called in `matchFeeds`
  before `matchObjects`. A name the rack declares (current or rename_from)
  can be held by several managed feeds on the rack. Then the declared panel
  is looked up (`site_id + name`, once per site and panel, only for such a
  rack). If exactly one of those feeds is on it, the others are left out of
  the match: they are not written, not renamed and stay for `--prune`.
  If none or several are on the declared panel, all stay, and
  `matchObjects` reports the name as a duplicate (error before any write,
  naming every ID). Cost: one panel lookup per rack that holds such a pair
  (the apply looks the panel up again, as before). A converged run without
  pairs is unchanged (`TestRackMatchConvergedRunRequests` still 3).
  Test: `TestRackMatchFeedPairsOnOneRack`. Its subtests:
  - one on the declared panel: 2 feed PATCHes (A, B), the stale feed
    untouched on its panel, 0 POST, second run 0;
  - none on the declared panel: error, 0 mutations;
  - several on the declared panel: error, 0 mutations.
- Gate: `make check` exit 0, `make coverage` exit 0 (total 75.9 %, minimum
  65 %), `make build` exit 0.

## Review

Architect:

- Round 0 (49cae98): target met; findings R1 (a location set by hand blocks
  a site move; racks declare no location) and R2 (several managed feeds with
  one name on one rack became an error: a regression for data the old code
  created on every panel change). Q2–Q4, Q6–Q8 accepted.
- Round 1 (c138491): R1 fixed with `client.Clear`, sent only on a site
  change; R2 fixed, the feed on the declared panel is taken, others left to
  `--prune`, error only when none or several are on it. Gate rerun:
  `make check` ✓, `make coverage` 75.9 % ✓, `make build` ✓.
- Converged-run requests in the unit test: 3 instead of 10.
- Outstanding before "approved": `make e2e`, `tests/e2e/drift.sh`, `make bench`
  against a real NetBox, together with 09–11.
- Approved after the hold point on fad7159: `make e2e` (run, rename,
  changed, repo-data, ipam, tags, power, pdu), `tests/e2e/drift.sh` and
  `make bench` (small dataset: converged full 206 requests / 27.1 s, `main`
  230 / 31.4 s; change-based 35 / 4.7 s, `main` 38 / 4.6 s) all passed.
