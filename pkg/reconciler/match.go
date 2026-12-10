// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// matchInput is what matchObjects pairs up: the objects the YAML declares
// and the objects this tool manages in NetBox, compared by a key that holds
// no field a declaration may change (no site, cluster or tenant), so an
// object is found wherever it is now. A kind's match fills in only what
// differs between kinds and runs decide, the one driver (D1).
type matchInput[T any] struct {
	declared []T
	managed  []client.Object
	// key is the key of a declared object, objectKey that of a NetBox one;
	// previous is the key a declared object had before (rename_from), ""
	// for none, used only when nothing managed has the current key.
	key, previous func(T) string
	objectKey     func(client.Object) string
	// fallback looks a declared object up when nothing managed matches it
	// and returns its ID, 0 for none. fallbackUnclaimed is fallback that is
	// also given the managed objects no key claimed (a managed object it
	// returns counts as matched); fallbackAt, set by decide, is that with
	// the declaration's index. The first set of the three is used.
	fallback          func(T) (int, error)
	fallbackUnclaimed func(T, []client.Object) (int, error)
	fallbackAt        func(int, T, []client.Object) (int, error)
	// record is the client whose run record (D9) the match writes under
	// kind: the managed objects and the matched ID of every declaration.
	// Every match in the reconcilers sets it (TestEveryMatchWritesTheRecord).
	record *client.NetBoxClient
	kind   matchKind

	// The rest is read by decide only. list: decide lists managed, the
	// objects of the kind tagged gitops. name names a declaration in
	// messages, renameFrom is its rename_from.
	list             bool
	name, renameFrom func(T) string
	// others are the declarations of the kind a run limited in scope leaves
	// out (--device, --vm, --site, a change-based sync). They match nothing
	// and are written nowhere, but no declaration in scope takes an object
	// that is theirs: a managed object under one of their keys or previous
	// keys, or one of their identities finds.
	others []T
	// skipped marks a declaration skipped for an unresolved reference: it
	// is matched by key and previous key only, and no other declaration
	// takes an unclaimed object one of its identities finds.
	skipped func(T) bool
	// identities are tried in order on the unclaimed managed objects once
	// the keys missed: a key edited in the GUI or in the YAML without
	// rename_from (D12), or a move. Each returns what it is ("serial S-1")
	// and the test of an object, nil for a declaration without it.
	identities []identity[T]
	// adopt returns the lookups of an untagged object, tried in order.
	adopt func(T) []adoptLookup
	// previousLookup finds a declaration under its previous key, so that a
	// rename_from naming an untagged object stops the run; nil for none.
	previousLookup func(T) map[string]interface{}
	// placed is where a declaration goes ("cluster prod"); a matched object
	// elsewhere is logged as moved.
	placed func(T) string
	// moved renders an object an identity found as a move. Without it, an
	// identity finds a key edited in NetBox, and was says how NetBox has it
	// (default "is called <name> in NetBox").
	moved func(T, client.Object, int) string
	was   func(T, client.Object) string
	// report logs the managed objects of the kind no declaration has.
	report bool
	// declaredTwice: oneObject makes one key one object (IP addresses);
	// origin is the loaded object naming a declaration's file (nil: itself);
	// planned marks a key holding an ID only planned in this --dry-run.
	oneObject bool
	origin    func(T) any
	planned   func(T) bool
}

// identity is a secondary identity of a declaration (see matchInput).
type identity[T any] func(T) (string, objectTest)

type objectTest func(client.Object) (bool, error)

// adoptLookup is one lookup of an untagged object: filter, else objs read.
type adoptLookup struct {
	filter map[string]interface{}
	objs   []client.Object
	where  string
}

// seq is 0..n-1, for a kind that matches declarations by index.
func seq(n int) []int {
	s := make([]int, n)
	for i := range s {
		s[i] = i
	}
	return s
}

type matchDuplicate struct {
	key     string
	objects []client.Object
}

// matchResult is, per declaration, the ID it is (0 new), renamed (by the
// previous key) or adopted (by the fallback); the keys several managed
// objects have (never applied); the managed objects nothing matched; and
// the managed and adopted objects decide read.
type matchResult struct {
	ids              []int
	renamed, adopted []bool
	duplicates       []matchDuplicate
	undeclared, read []client.Object
}

// matchObjects pairs each declared object with a managed one by key, then by
// its previous key, then through the fallback, each object at most once; a
// previous key never takes an object another declaration's key claims.
func matchObjects[T any](in matchInput[T]) (matchResult, error) {
	byKey := make(map[string][]client.Object)
	for _, obj := range in.managed {
		k := in.objectKey(obj)
		byKey[k] = append(byKey[k], obj)
	}

	res := matchResult{
		ids:     make([]int, len(in.declared)),
		renamed: make([]bool, len(in.declared)),
		adopted: make([]bool, len(in.declared)),
	}
	claimed := make(map[int]bool)
	reported := make(map[string]bool)
	// reserved are the keys and previous keys of the declarations out of
	// the run's scope.
	reserved := make(map[string]bool, len(in.others))
	for _, d := range in.others {
		reserved[in.key(d)] = true
		if in.previous != nil {
			reserved[in.previous(d)] = true
		}
	}
	delete(reserved, "")
	// unique returns the one managed object of a key; a key with several is
	// noted as a duplicate (once) and matches nothing.
	unique := func(key string) (client.Object, bool) {
		objs := byKey[key]
		if len(objs) > 1 && !reported[key] {
			reported[key] = true
			res.duplicates = append(res.duplicates, matchDuplicate{key: key, objects: objs})
		}
		if len(objs) != 1 {
			return nil, false
		}
		return objs[0], true
	}

	// The current keys first, so a rename never takes an object that is
	// declared under its own name.
	for i, d := range in.declared {
		k := in.key(d)
		if len(byKey[k]) == 0 {
			continue
		}
		if obj, ok := unique(k); ok {
			id := utils.GetIDFromObject(obj)
			res.ids[i] = id
			claimed[id] = true
		} else {
			// Not new either: one of the duplicates is it.
			res.ids[i] = -1
		}
	}
	for i, d := range in.declared {
		if res.ids[i] != 0 || in.previous == nil {
			continue
		}
		prev := in.previous(d)
		if prev == "" || prev == in.key(d) || reserved[prev] {
			continue
		}
		if obj, ok := unique(prev); ok {
			if id := utils.GetIDFromObject(obj); !claimed[id] {
				res.ids[i] = id
				res.renamed[i] = true
				claimed[id] = true
			}
		} else if len(byKey[prev]) > 1 {
			res.ids[i] = -1
		}
	}
	if len(res.duplicates) > 0 {
		in.write(res)
		return res, nil
	}
	// What is under a key or previous key of a declaration out of scope is
	// that one's: no declaration in scope finds it by identity or adopts it,
	// and it is not undeclared.
	for k := range reserved {
		for _, obj := range byKey[k] {
			claimed[utils.GetIDFromObject(obj)] = true
		}
	}
	at, unclaimedToo := in.fallbackAt, in.fallbackAt != nil || in.fallbackUnclaimed != nil
	if at == nil && in.fallbackUnclaimed != nil {
		at = func(_ int, d T, u []client.Object) (int, error) { return in.fallbackUnclaimed(d, u) }
	} else if at == nil && in.fallback != nil {
		at = func(_ int, d T, _ []client.Object) (int, error) { return in.fallback(d) }
	}
	var unclaimed []client.Object
	for _, obj := range in.managed {
		if !claimed[utils.GetIDFromObject(obj)] {
			unclaimed = append(unclaimed, obj)
		}
	}
	for i, d := range in.declared {
		if res.ids[i] != 0 || at == nil {
			continue
		}
		id, err := at(i, d, unclaimed)
		if err != nil {
			return res, err
		}
		if id != 0 {
			res.ids[i], res.adopted[i] = id, true
			if unclaimedToo {
				claimed[id] = true
			}
		}
	}

	for _, obj := range in.managed {
		if !claimed[utils.GetIDFromObject(obj)] {
			res.undeclared = append(res.undeclared, obj)
		}
	}
	in.write(res)
	return res, nil
}

// write records every paired declaration as declared (D9), written or
// not, so a skipped one is never taken for an orphan.
func (in matchInput[T]) write(res matchResult) {
	if in.record == nil {
		return
	}
	in.record.RecordMatch(in.kind.app, in.kind.endpoint, in.managed, res.ids)
}

// decide is the match of every kind before its phase writes (D1): by key
// and previous key (matchObjects), then, unless skipped, by identity among
// the unclaimed managed objects, then by adopting an untagged object. Every
// ambiguity is an error before any write: duplicate keys, an identity that
// finds several objects or one another declaration took, several untagged
// objects, a rename_from naming an untagged object.
func (in matchInput[T]) decide() (matchResult, error) {
	c, k := in.record, in.kind
	if in.list && c.ManagedTagID() != 0 {
		managed, err := c.Filter(k.app, k.endpoint, map[string]interface{}{"tag": constants.ManagedTagSlug})
		if err != nil {
			return matchResult{}, fmt.Errorf("failed to list the %ss tagged %s: %w", k.label, constants.ManagedTagSlug, err)
		}
		in.managed = managed
	}
	if err := in.declaredTwice(); err != nil {
		return matchResult{}, err
	}
	skipped := func(d T) bool { return in.skipped != nil && in.skipped(d) }
	keys := map[string]bool{}
	var skippedTests []objectTest
	for _, d := range in.declared {
		keys[in.key(d)] = true
		for _, ident := range in.identities {
			if _, test := ident(d); skipped(d) && test != nil {
				skippedTests = append(skippedTests, test)
			}
		}
	}
	// A declaration out of the run's scope holds what it would find, as a
	// skipped one does.
	for _, d := range in.others {
		keys[in.key(d)] = true
		for _, ident := range in.identities {
			if _, test := ident(d); test != nil {
				skippedTests = append(skippedTests, test)
			}
		}
	}
	takenBy := map[int]int{}
	by := make([]string, len(in.declared))
	was := make([]client.Object, len(in.declared))
	var adopted []client.Object

	// identify finds a declaration among the unclaimed managed objects.
	identify := func(i int, d T, unclaimed []client.Object) (int, error) {
		for _, ident := range in.identities {
			what, test := ident(d)
			if test == nil {
				continue
			}
			var hits []client.Object
			for _, obj := range unclaimed {
				ok, err := test(obj)
				if err != nil {
					return 0, err
				}
				held, err := anyTest(skippedTests, obj)
				if err != nil {
					return 0, err
				}
				if ok && held {
					c.Logger().Warning("  ⚠ %s %s: the %s %s tagged %s may be the one of a %s skipped for an unresolved"+
						" reference or not in this run's scope; not taking it", k.label, in.name(d), k.label, k.describe([]client.Object{obj}),
						constants.ManagedTagSlug, k.label)
				}
				if ok && !held {
					hits = append(hits, obj)
				}
			}
			switch {
			case len(hits) == 0:
				continue
			case len(hits) > 1:
				return 0, fmt.Errorf("%s %s: %d %ss tagged %s that no declaration has under their %s have its %s (%s),"+
					" so it is not clear which of them it is; nothing was changed in the %s phase. %s",
					k.label, in.name(d), len(hits), k.label, constants.ManagedTagSlug, k.noun(), what, k.describe(hits),
					k.label, k.notMeantText())
			}
			id := utils.GetIDFromObject(hits[0])
			if j, ok := takenBy[id]; ok {
				return 0, fmt.Errorf("%ss %s (by %s) and %s (by %s) both identify the %s %s tagged %s, which no declaration"+
					" has under its %s, so it is not clear which of them it is; nothing was changed in the %s phase."+
					" Declare one of them under the %s's current %s first, or delete the %s or remove its %s tag in NetBox",
					k.label, in.name(in.declared[j]), by[j], in.name(d), what, k.label, k.describe(hits), constants.ManagedTagSlug,
					k.noun(), k.label, k.label, k.noun(), k.label, constants.ManagedTagSlug)
			}
			takenBy[id], by[i], was[i] = i, what, hits[0]
			return id, nil
		}
		return 0, nil
	}
	// adopt finds a declaration as an object NetBox holds without the tag,
	// or a managed one no key claimed. An object is adopted once: a second
	// declaration that finds it is an error, as for an identity.
	adopt := func(i int, d T, unclaimed []client.Object) (int, error) {
		if in.adopt == nil {
			return 0, nil
		}
		for _, l := range in.adopt(d) {
			objs := l.objs
			if l.filter != nil {
				var err error
				if objs, err = c.Filter(k.app, k.endpoint, l.filter); err != nil {
					return 0, fmt.Errorf("failed to look up %s %s %s: %w", k.label, in.name(d), l.where, err)
				}
			}
			var free []client.Object
			for _, obj := range objs {
				key := in.objectKey(obj)
				// A managed object is free only while no key claimed it
				// (a rename_from, a declaration out of scope).
				managedFree := !keys[key] && objectByID(unclaimed, utils.GetIDFromObject(obj)) != nil
				if !c.HasManagedTag(obj) || managedFree || key == in.key(d) {
					free = append(free, obj)
				}
			}
			if len(free) > 0 {
				id, err := k.fallbackID(in.name(d), l.where, free)
				if err != nil || id == 0 {
					return id, err
				}
				if j, ok := takenBy[id]; ok && j != i && !(in.oneObject && in.key(in.declared[j]) == in.key(d)) {
					return 0, fmt.Errorf("%ss %s (by %s) and %s (by adoption %s) both find the %s %s, so it is not clear which"+
						" of them it is; nothing was changed in the %s phase. Declare them so that only one of them finds it,"+
						" or create the other in NetBox first",
						k.label, in.name(in.declared[j]), by[j], in.name(d), l.where, k.label, k.describe(objectsByID(free, id)), k.label)
				}
				takenBy[id], by[i] = i, "adoption "+l.where
				if obj := objectByID(free, id); obj != nil {
					adopted = append(adopted, obj)
				}
				return id, nil
			}
		}
		return 0, nil
	}
	in.fallbackAt = func(i int, d T, unclaimed []client.Object) (int, error) {
		if skipped(d) {
			return 0, nil
		}
		if id, err := identify(i, d, unclaimed); id != 0 || err != nil {
			return id, err
		}
		return adopt(i, d, unclaimed)
	}
	res, err := matchObjects(in)
	if err != nil {
		return res, err
	}
	if len(res.duplicates) > 0 {
		return res, k.duplicatesError(res.duplicates)
	}
	if err := in.checkPrevious(res, skipped); err != nil {
		return res, err
	}
	in.log(res, skipped, by, was)
	if in.report {
		k.reportUndeclared(c)
	}
	res.read = append(append([]client.Object(nil), in.managed...), adopted...)
	return res, nil
}

// declaredTwice stops the run when two declarations of the kind have one
// key (the second would overwrite the first), or when a rename_from names
// the key another declaration has (the two would swap their attributes).
func (in matchInput[T]) declaredTwice() error {
	if in.oneObject {
		return nil
	}
	where := func(d T) string {
		var obj any = d
		if in.origin != nil {
			obj = in.origin(d)
		}
		return in.name(d) + strings.TrimSuffix(" ("+in.record.Origin(obj)+")", " ()")
	}
	skip := func(d T) bool { return in.key(d) == "" || in.planned != nil && in.planned(d) }
	first := map[string]T{}
	var twice []string
	for _, d := range in.declared {
		if prev, ok := first[in.key(d)]; ok && !skip(d) {
			twice = append(twice, where(prev)+" and "+where(d))
		} else if !skip(d) {
			first[in.key(d)] = d
		}
	}
	if len(twice) > 0 {
		return fmt.Errorf("%ss declared twice under one %s: %s; nothing was changed in the %s phase. Remove or rename one of each pair",
			in.kind.label, in.kind.noun(), strings.Join(twice, "; "), in.kind.label)
	}
	for _, d := range in.declared {
		if in.previous == nil || skip(d) {
			continue
		}
		if prev := in.previous(d); prev != "" && prev != in.key(d) {
			if other, ok := first[prev]; ok {
				return fmt.Errorf("%s %s (rename_from %s) and %s swap names; rename one of them in a separate commit."+
					" Nothing was changed in the %s phase", in.kind.label, where(d), in.renameFrom(d), where(other), in.kind.label)
			}
		}
	}
	return nil
}

func anyTest(tests []objectTest, obj client.Object) (bool, error) {
	for _, test := range tests {
		if ok, err := test(obj); ok || err != nil {
			return ok, err
		}
	}
	return false, nil
}

// checkPrevious stops the run for a declaration that matched nothing while
// its rename_from names an untagged object: creating would duplicate it,
// renaming would trust a claim a typo could aim at something unrelated.
func (in matchInput[T]) checkPrevious(res matchResult, skipped func(T) bool) error {
	if in.previousLookup == nil {
		return nil
	}
	c, k := in.record, in.kind
	var problems []string
	for i, d := range in.declared {
		filter := in.previousLookup(d)
		if res.ids[i] != 0 || filter == nil || skipped(d) {
			continue
		}
		prev := in.renameFrom(d)
		found, err := c.Filter(k.app, k.endpoint, filter)
		if err != nil {
			return fmt.Errorf("failed to look up the previous %s %s of %s %s: %w", k.noun(), prev, k.label, in.name(d), err)
		}
		var unmanaged []client.Object
		for _, obj := range found {
			if !c.HasManagedTag(obj) {
				unmanaged = append(unmanaged, obj)
			}
		}
		if len(unmanaged) == 0 {
			continue
		}
		problems = append(problems, fmt.Sprintf("%s %s: rename_from %s matches an object that is not managed by this tool"+
			" (no %q tag: %s), and renaming it could rename something unrelated. Rename it in NetBox by hand, or declare"+
			" it under its current %s first so it is adopted",
			k.endpoint, in.name(d), prev, constants.ManagedTagSlug, k.describe(unmanaged), k.noun()))
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s; nothing was changed in the %s phase", strings.Join(problems, "\n"), k.label)
	}
	return nil
}

// log tells the operator what the match found for each written declaration.
func (in matchInput[T]) log(res matchResult, skipped func(T) bool, by []string, was []client.Object) {
	logger, k := in.record.Logger(), in.kind
	label := strings.ToUpper(k.label[:1]) + k.label[1:]
	managedKeys := make(map[string]bool, len(in.managed))
	for _, obj := range in.managed {
		managedKeys[in.objectKey(obj)] = true
	}
	for i, d := range in.declared {
		id := res.ids[i]
		if id <= 0 || skipped(d) {
			continue
		}
		name := in.name(d)
		switch old := was[i]; {
		case res.renamed[i] && in.was != nil:
			logger.Info("  ⟳ %s %s (ID: %d) %s (rename_from %s): changing it", label, name, id,
				in.was(d, objectByID(in.managed, id)), in.renameFrom(d))
		case res.renamed[i]:
			logger.Info("  ⟳ Renaming %s %s → %s (ID: %d)", k.label, in.renameFrom(d), name, id)
		case old != nil && in.moved != nil:
			logger.Info("  ⟳ Moving %s", in.moved(d, old, id))
		case old != nil:
			how := "is called " + objectName(old) + " in NetBox"
			if in.was != nil {
				how = in.was(d, old)
			}
			logger.Info("  ⟳ %s %s (ID: %d) %s (found by its %s): renamed in NetBox, reverted", label, name, id, how, by[i])
		case res.adopted[i]:
			logger.Debug("  %s %s (ID: %d) is not tagged %s yet; it is adopted", label, name, id, constants.ManagedTagSlug)
		case in.previous != nil && in.previous(d) != "" && in.previous(d) != in.key(d) && managedKeys[in.previous(d)]:
			logger.Warning("  ⚠ %s %s declares rename_from %s, but managed %ss exist under both %ss;"+
				" renaming nothing. Delete the stale one in NetBox, then drop rename_from", label, name, in.renameFrom(d), k.label, k.noun())
		}
		if in.placed == nil {
			continue
		}
		if obj, to := objectByID(in.managed, id), in.placed(d); obj != nil && to != "" && k.placement(obj) != to {
			logger.Info("  ⟳ Moving %s %s (ID: %d) from %s to %s", k.label, name, id, k.placement(obj), to)
		}
	}
}

// matchKind names a matched type in what the match tells the operator.
type matchKind struct {
	// label is the type in a sentence ("device", "VM"); app and endpoint
	// are where NetBox holds it.
	label         string
	app, endpoint string
	// placement says where a NetBox object of the type is, e.g.
	// "site berlin-dc" or "cluster prod".
	placement func(client.Object) string
	// keyNoun is what the key is called in a sentence; "" for "name".
	// keyText renders the key of a NetBox object for the operator, e.g.
	// "VID 100 in group fabric"; nil to show the key as it is.
	keyNoun string
	keyText func(client.Object) string
	// name names a NetBox object of the type for the operator; nil for its
	// name field. A type without a name (an IP range) renders its key.
	name func(client.Object) string
	// notMeant is the way out when an identity finds several objects; ""
	// for deleting them or removing their tag.
	notMeant string
}

// noun is what the key of the type is called in a sentence.
func (k matchKind) noun() string {
	if k.keyNoun == "" {
		return "name"
	}
	return k.keyNoun
}

func (k matchKind) notMeantText() string {
	if k.notMeant != "" {
		return k.notMeant
	}
	return fmt.Sprintf("Delete the %ss that are not meant or remove their %s tag in NetBox", k.label, constants.ManagedTagSlug)
}

// objName names a NetBox object of the type.
func (k matchKind) objName(obj client.Object) string {
	if k.name != nil {
		return k.name(obj)
	}
	return objectName(obj)
}

// describe renders objects as "name (ID 4, site berlin), ...".
func (k matchKind) describe(objs []client.Object) string {
	parts := make([]string, 0, len(objs))
	for _, obj := range objs {
		parts = append(parts, fmt.Sprintf("%s (ID %d, %s)", k.objName(obj), utils.GetIDFromObject(obj), k.placement(obj)))
	}
	return strings.Join(parts, ", ")
}

// movedText renders an object found at another place, for matchInput.moved.
func (k matchKind) movedText(old client.Object, id int, to string) string {
	return fmt.Sprintf("%s %s (ID: %d) from %s to %s", k.label, k.objName(old), id, k.placement(old), to)
}

// duplicatesError names every key that more than one managed object has,
// with the IDs and placements of each.
func (k matchKind) duplicatesError(dups []matchDuplicate) error {
	lines := make([]string, 0, len(dups))
	for _, d := range dups {
		key := d.key
		if k.keyText != nil {
			key = k.keyText(d.objects[0])
		}
		lines = append(lines, fmt.Sprintf("  %s: %s", key, k.describe(d.objects)))
	}
	return fmt.Errorf("%d %s %s(s) are held by more than one %s tagged %s, so it is not clear which one"+
		" the YAML means; nothing was changed in the %s phase. For each, delete the %ss that are not meant"+
		" or remove the %s tag from them:\n%s",
		len(dups), k.label, k.noun(), k.label, constants.ManagedTagSlug, k.label, k.label, constants.ManagedTagSlug, strings.Join(lines, "\n"))
}

// fallbackID is the ID of the one untagged object found, 0 for none; several
// are an error.
func (k matchKind) fallbackID(name, where string, found []client.Object) (int, error) {
	switch len(found) {
	case 0:
		return 0, nil
	case 1:
		return utils.GetIDFromObject(found[0]), nil
	}
	return 0, fmt.Errorf("%s %s: %d %ss of that %s exist %s and none is tagged %s (%s);"+
		" delete or rename all but one in NetBox", k.label, name, len(found), k.label, k.noun(), where, constants.ManagedTagSlug, k.describe(found))
}

// reportUndeclared lists, from the run record (no request), the managed
// objects of the kind no declaration has. --prune decides on them (D13), not
// this.
func (k matchKind) reportUndeclared(c *client.NetBoxClient) {
	objs := c.UndeclaredManaged(k.app, k.endpoint)
	if len(objs) == 0 {
		return
	}
	c.Logger().Info("%d %s(s) tagged %s in NetBox are not declared in the YAML and are left as they are"+
		" (--prune deletes only those a commit removed or deletions.yaml lists): %s", len(objs), k.label, constants.ManagedTagSlug, k.describe(objs))
}

// customFieldInt reads an integer custom field of a NetBox object; 0 when
// it is not set.
func customFieldInt(obj client.Object, field string) int {
	cf, _ := obj["custom_fields"].(map[string]interface{})
	switch v := cf[field].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err == nil {
			return n
		}
	}
	return 0
}

func objectName(obj client.Object) string {
	name, _ := obj["name"].(string)
	return name
}

// objectByID returns the object of objs with that ID, or nil.
func objectByID(objs []client.Object, id int) client.Object {
	for _, obj := range objs {
		if utils.GetIDFromObject(obj) == id {
			return obj
		}
	}
	return nil
}

// objectsByID returns the object of objs with that ID as a list, for describe.
func objectsByID(objs []client.Object, id int) []client.Object {
	if obj := objectByID(objs, id); obj != nil {
		return []client.Object{obj}
	}
	return nil
}

// nestedRef renders a reference NetBox nests in an object (a site, a
// cluster) by the given field of the nested object, or by its ID when the
// response holds only that; "" when there is none.
func nestedRef(obj client.Object, ref, field string) string {
	if nested, ok := obj[ref].(map[string]interface{}); ok {
		if s, _ := nested[field].(string); s != "" {
			return s
		}
	}
	if id := utils.GetIDFromObject(obj[ref]); id != 0 {
		return fmt.Sprintf("%d", id)
	}
	return ""
}
