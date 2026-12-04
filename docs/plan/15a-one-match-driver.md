# 15a — One match driver; per kind only key, lookups and messages (D1, size)

Branch: integrate into `claude/gallant-sagan-363p8o` · Decisions: D1, D6, size budget · Replaces the former 15a and 15b

## Problem
After step 14 the production code (`pkg`, `cmd`, non-test `.go`) is 45,200
lines; `main` has 41,649. The growth is not in the client: its write paths
already share one internal `apply`. It is the per-kind glue around
`matchObjects`, written once per step:

| function | lines |
|---|---:|
| `matchIPAddresses` (`ip_match.go`) | 251 |
| `matchRacks` (`racks.go`) | 157 |
| `matchIPRanges` (`network.go`) | 92 |
| `matchVLANs` + `renamedVLAN` + `unmanagedVLAN` | 145 |
| `matchFeeds` (`racks.go`) | 85 |
| `matchVMs` + `renamedVM` + `unmanagedVM` | 100 |
| `matchDevices` + `renamedDevice` + `unmanagedDeviceAtSite` | 139 |
| `managed*` listings (5×) | 59 |
| `matchAddresses` (devices, virtualization) | 52 |

Each repeats the same steps with its own names: list the tagged objects once;
note declarations skipped for an unresolved parent; find an unclaimed managed
object under the name or `rename_from` elsewhere ("moved"), with the
`takenBy` check that two declarations do not claim one object; the
secondary identities (step 13); the live lookup for an untagged object
(adoption); the check that `rename_from` does not name an untagged object;
the log line per outcome (renamed / moved / adopted / both names exist);
the undeclared report; the list of objects the apply may answer from.

## Target
- **`matchObjects` does all of the above once.** A kind supplies a spec
  with only what differs: the kind (`matchKind`), the listing filter, `key`,
  `objectKey`, `previous`, which names count as "the same object elsewhere"
  (name and `rename_from`, or a predicate), the ordered secondary identities
  (reusing `secondaryMatch`), the adoption lookup (a filter map, or nil),
  the placement text for messages. The result carries ids, renamed / moved /
  adopted per declaration and the objects read, as today.
- Ported onto it: devices, VMs, VLANs, IP ranges, racks, rack feeds, IP
  addresses. A kind that cannot be ported without a special case in the
  driver stays as it is, and the Report says why in one paragraph; a special
  case that only one kind uses is not added to the driver.
- Dead code removed: `matchesEndpoint` and `TestMatchesEndpoint` (decided in
  the review of 09), and every unexported function no production code
  calls (`go run golang.org/x/tools/cmd/deadcode@latest ./...` or
  `staticcheck -checks U1000`; list what was removed).
- The client's `Apply` / `ApplyWith` / `ApplyByID` / `CreateNew` stay unless
  folding them makes the code shorter *and* every call site clearer; this is
  optional and not worth a risk.

## Line budget
- Production code ends at **≤ 44,400 lines** (−800 from 45,200), measured
  as in ARCHITECTURE.md:
  `git ls-tree -r --name-only HEAD pkg cmd | grep '\.go$' | grep -v _test.go | xargs cat | wc -l`.
  Give before and after in the Report, and per file.
- Test code may grow only by tests for the driver itself.

## The failure question
The driver is where a wrong match overwrites one object with another's data,
or makes a create that leaves the real one to be pruned. Therefore:
- Every error a kind raises today (two candidates, `takenBy` conflict,
  duplicate keys, `rename_from` naming an untagged object, ambiguous
  adoption lookup, unresolved parent) must still be raised, before any
  write, by the ported kind. The Report has a table: old error path
  (file:line on fad7159) → where it is raised now.
- A declaration skipped for an unresolved parent still marks its endpoint
  incomplete and never takes an unclaimed object of a skipped name.
- No message the user sees may lose the object's name, placement or the way
  out; wording may be unified across kinds only where a test does not pin it.

## Rules
- **Existing tests unchanged**, assertions and expected messages included.
  They are the contract. If one fails, the port is wrong, not the test.
- No behaviour change and no request change: the request-count tests of
  09–14 must pass unchanged; a converged run makes the same requests.
- Do not edit `CHANGELOG.md`. Do not use the NetBox at 127.0.0.1:8000; the
  architect runs `make e2e`, `drift.sh` and `make bench` on the result.
- Commit per ported kind, so a regression found later points at one kind.

## Done when
- [ ] Merge gate: `make check`, `make coverage`, `make build`
- [ ] Line budget met; before/after per file in the Report
- [ ] Driver tests: each step of the driver once, independent of a kind
      (moved, takenBy conflict, two candidates, secondary, adoption,
      skipped name not taken, undeclared report)
- [ ] Report: error-path table, kinds not ported (with reason), dead code
      removed

## Open questions

## Report

## Review
