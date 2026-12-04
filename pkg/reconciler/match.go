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
	// key is the key of a declared object, objectKey that of a NetBox one.
	key       func(T) string
	objectKey func(client.Object) string
	// previous is the key a declared object had before (rename_from); ""
	// for none. It is used only when nothing managed has the current key.
	previous func(T) string
	// fallback looks a declared object up when nothing managed matches it,
	// and returns its ID, or 0 for none. fallbackUnclaimed is fallback that
	// is also given the managed objects no current or previous key claimed,
	// the same list for every call; a managed object it returns counts as
	// matched. fallbackAt, set by decide, is fallbackUnclaimed with the
	// declaration's index. The first set of the three is used.
	fallback          func(T) (int, error)
	fallbackUnclaimed func(T, []client.Object) (int, error)
	fallbackAt        func(int, T, []client.Object) (int, error)
	// record is the client whose run record (D9) the match writes: the
	// managed objects it was given and the matched ID of every declaration,
	// under kind's app and endpoint. Every match in the reconcilers sets it
	// (TestEveryMatchWritesTheRecord); only tests of the match alone leave
	// it nil. decide also reads NetBox through it.
	record *client.NetBoxClient
	kind   matchKind

	// The rest is read by decide only.
	// list: decide lists managed, the objects of the kind tagged gitops
	// (none in a NetBox without the tag yet).
	list bool
	// name names a declaration in messages; renameFrom is its rename_from.
	name, renameFrom func(T) string
	// skipped marks a declaration skipped for an unresolved reference. It
	// is matched by key and previous key only, so its object is neither
	// reported nor pruned, and no other declaration takes an unclaimed
	// object one of its identities finds: it may be its own.
	skipped func(T) bool
	// identities are tried in order once key and previous key missed, on
	// the managed objects no key claimed: a key edited in the NetBox GUI or
	// in the YAML without rename_from (D12 rule 2), or an object moved. Each
	// returns what it is ("serial S-1") and the test of an object, nil for
	// a declaration without it. The first that finds objects decides: one
	// is taken; several, or one an earlier declaration took, are an error.
	identities []identity[T]
	// adopt returns the lookups of an untagged object, tried in order until
	// one finds objects that no other declaration has under its key: one is
	// adopted, several are an error.
	adopt func(T) []adoptLookup
	// previousLookup is the filter that finds a declaration under its
	// previous key: rename_from naming an object without the managed tag
	// stops the run. Nil, or a nil filter, for no check.
	previousLookup func(T) map[string]interface{}
	// placed is where a declaration goes ("cluster prod"): a matched object
	// whose kind.placement differs is logged as moved. "" for no log.
	placed func(T) string
	// moved renders an object an identity found as a move ("rack R01 (ID:
	// 4) from ... to ..."). Nil: an identity finds a key edited elsewhere,
	// and was says how NetBox has the object (nil: "is called <name> in
	// NetBox").
	moved func(T, client.Object, int) string
	was   func(T, client.Object) string
	// report logs the managed objects of the kind no declaration has.
	report bool
}

// identity is a secondary identity of a declaration (see matchInput).
type identity[T any] func(T) (string, objectTest)

type objectTest func(client.Object) (bool, error)

// adoptLookup is one lookup of an untagged object: filter is asked of
// NetBox, or, when it is nil, objs are the objects already read.
type adoptLookup struct {
	filter map[string]interface{}
	objs   []client.Object
	where  string
}

// seq returns 0..n-1: a kind whose declarations need more than themselves
// (a resolved placement) matches their indexes.
func seq(n int) []int {
	s := make([]int, n)
	for i := range s {
		s[i] = i
	}
	return s
}

// matchDuplicate is a key that more than one managed object has.
type matchDuplicate struct {
	key     string
	objects []client.Object
}

// matchResult is what matchObjects decided.
type matchResult struct {
	// ids holds, for each declared object in order, the ID of the NetBox
	// object it is, or 0 for one that is new.
	ids []int
	// renamed marks the declared objects found under their previous key,
	// adopted those found by the fallback.
	renamed []bool
	adopted []bool
	// duplicates are the keys the match needed that more than one managed
	// object has. The match cannot tell which is meant; with any of them the
	// result must not be applied.
	duplicates []matchDuplicate
	// undeclared are the managed objects no declared object matched in this
	// match. The undeclared report does not read it: it reads the run record
	// (matchKind.reportUndeclared), which also holds what other matches and
	// writes of the kind declared.
	undeclared []client.Object
	// read holds the managed objects and the untagged ones decide adopted,
	// which answer the apply by ID.
	read []client.Object
}

// matchObjects pairs each declared object with a managed one by key, then by
// its previous key, then through the fallback. It makes no change.
//
// A managed object is matched at most once. A previous key whose object the
// current key of another declared object already claims is ignored: that
// object is declared under its own name, so renaming it away would take it
// from its declaration.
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
		if prev == "" || prev == in.key(d) {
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
	unclaimedToo := in.fallbackUnclaimed != nil || in.fallbackAt != nil
	var unclaimed []client.Object
	if unclaimedToo {
		for _, obj := range in.managed {
			if !claimed[utils.GetIDFromObject(obj)] {
				unclaimed = append(unclaimed, obj)
			}
		}
	}
	for i, d := range in.declared {
		if res.ids[i] != 0 || (in.fallback == nil && !unclaimedToo) {
			continue
		}
		var id int
		var err error
		switch {
		case in.fallbackAt != nil:
			id, err = in.fallbackAt(i, d, unclaimed)
		case in.fallbackUnclaimed != nil:
			id, err = in.fallbackUnclaimed(d, unclaimed)
		default:
			id, err = in.fallback(d)
		}
		if err != nil {
			return res, err
		}
		if id != 0 {
			res.ids[i] = id
			res.adopted[i] = true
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

// write puts what the match found into the run record: every declaration it
// paired with an object is declared, whether or not it is written later, so
// one skipped for an unresolved reference is never taken for an orphan.
func (in matchInput[T]) write(res matchResult) {
	if in.record == nil {
		return
	}
	in.record.RecordMatch(in.kind.app, in.kind.endpoint, in.managed, res.ids)
}

// decide is the match every kind runs, before the first write of its phase
// (D1): it lists the managed objects, pairs each declaration by key and
// previous key (matchObjects), then, for one that missed and is not
// skipped, by its identities among the unclaimed managed objects, then by
// adopting an untagged object. Every ambiguity is an error before any
// write: a key that several managed objects have, an identity that finds
// several objects or one another declaration took, several untagged
// objects, a rename_from naming an untagged object. It logs each outcome
// and, with report, the managed objects no declaration has.
func (in matchInput[T]) decide() (matchResult, error) {
	c, k := in.record, in.kind
	if in.list && c.ManagedTagID() != 0 {
		managed, err := c.Filter(k.app, k.endpoint, map[string]interface{}{"tag": constants.ManagedTagSlug})
		if err != nil {
			return matchResult{}, fmt.Errorf("failed to list the %ss tagged %s: %w", k.label, constants.ManagedTagSlug, err)
		}
		in.managed = managed
	}
	skipped := func(d T) bool { return in.skipped != nil && in.skipped(d) }
	keys := map[string]bool{}
	var skippedTests []objectTest
	for _, d := range in.declared {
		keys[in.key(d)] = true
		for _, ident := range in.identities {
			if _, test := ident(d); test != nil && skipped(d) {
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
						" reference; not taking it", k.label, in.name(d), k.label, k.describe([]client.Object{obj}),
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
	// adopt finds a declaration as an object NetBox holds without the tag.
	adopt := func(d T) (int, error) {
		if in.adopt == nil {
			return 0, nil
		}
		for _, l := range in.adopt(d) {
			objs := l.objs
			if l.filter != nil {
				var err error
				if objs, err = c.FindComponent(k.app, k.endpoint, l.filter); err != nil {
					return 0, fmt.Errorf("failed to look up %s %s %s: %w", k.label, in.name(d), l.where, err)
				}
			}
			var free []client.Object
			for _, obj := range objs {
				if key := in.objectKey(obj); !c.HasManagedTag(obj) || !keys[key] || key == in.key(d) {
					free = append(free, obj)
				}
			}
			if len(free) > 0 {
				id, err := k.fallbackID(in.name(d), l.where, free)
				if obj := objectByID(free, id); obj != nil {
					adopted = append(adopted, obj)
				}
				return id, err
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
		return adopt(d)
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

func anyTest(tests []objectTest, obj client.Object) (bool, error) {
	for _, test := range tests {
		if ok, err := test(obj); ok || err != nil {
			return ok, err
		}
	}
	return false, nil
}

// checkPrevious stops the run for a declared object that matched nothing
// while its rename_from names an object NetBox holds without the managed
// tag. Creating it under the new key would leave the old one as a second
// object for the same thing, and renaming it would act on the operator's
// claim about an object this tool does not manage, which a typo could point
// at something unrelated. So it is an error, as RenameLookup made it.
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
		found, err := c.FindComponent(k.app, k.endpoint, filter)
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

// log tells the operator what the match found for each declaration that
// is written: renamed, found by an identity (moved, or edited in NetBox and
// reverted), adopted, held under both its names, moved to another place.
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

// fallbackID returns the ID of the one untagged object a fallback lookup
// found for name at where, 0 for none, and an error for several: the match
// cannot tell which of them is meant.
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

// reportUndeclared lists the managed objects of the kind that the matches
// were given and the run record does not hold as declared. It reads only the
// record, so it costs no request. They are never deleted here; that stays
// with --prune.
func (k matchKind) reportUndeclared(c *client.NetBoxClient) {
	objs := c.UndeclaredManaged(k.app, k.endpoint)
	if len(objs) == 0 {
		return
	}
	c.Logger().Info("%d %s(s) tagged %s in NetBox are not declared in the YAML and are left as they are"+
		" (--prune deletes them): %s", len(objs), k.label, constants.ManagedTagSlug, k.describe(objs))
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
