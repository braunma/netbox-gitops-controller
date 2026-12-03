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
// object is found wherever it is now.
type matchInput[T any] struct {
	declared []T
	managed  []client.Object
	// key is the key of a declared object, objectKey that of a NetBox one.
	key       func(T) string
	objectKey func(client.Object) string
	// previous is the key a declared object had before (rename_from); ""
	// for none. It is used only when nothing managed has the current key.
	previous func(T) string
	// fallback looks a declared object up live when nothing managed matches
	// it, for an object NetBox holds without the managed tag. It returns the
	// object's ID, or 0 when there is none. Nil for no fallback.
	fallback func(T) (int, error)
	// fallbackUnclaimed is fallback for a type whose previous object is found
	// among the managed ones (an IP range whose addresses changed): it is
	// also given the managed objects that no current or previous key
	// claimed, the same list for every call. A managed object it returns
	// counts as matched. Used instead of fallback when set.
	fallbackUnclaimed func(T, []client.Object) (int, error)
	// record is the client whose run record (D9) the match writes: the
	// managed objects it was given and the matched ID of every declaration,
	// under kind's app and endpoint. Every match in the reconcilers sets it
	// (TestEveryMatchWritesTheRecord); only tests of the match alone leave
	// it nil.
	record *client.NetBoxClient
	kind   matchKind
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
	var unclaimed []client.Object
	if in.fallbackUnclaimed != nil {
		for _, obj := range in.managed {
			if !claimed[utils.GetIDFromObject(obj)] {
				unclaimed = append(unclaimed, obj)
			}
		}
	}
	for i, d := range in.declared {
		if res.ids[i] != 0 || (in.fallback == nil && in.fallbackUnclaimed == nil) {
			continue
		}
		var id int
		var err error
		if in.fallbackUnclaimed != nil {
			id, err = in.fallbackUnclaimed(d, unclaimed)
		} else {
			id, err = in.fallback(d)
		}
		if err != nil {
			return res, err
		}
		if id != 0 {
			res.ids[i] = id
			res.adopted[i] = true
			if in.fallbackUnclaimed != nil {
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
}

// noun is what the key of the type is called in a sentence.
func (k matchKind) noun() string {
	if k.keyNoun == "" {
		return "name"
	}
	return k.keyNoun
}

// describe renders objects as "name (ID 4, site berlin), ...".
func (k matchKind) describe(objs []client.Object) string {
	parts := make([]string, 0, len(objs))
	for _, obj := range objs {
		name := objectName(obj)
		if k.name != nil {
			name = k.name(obj)
		}
		parts = append(parts, fmt.Sprintf("%s (ID %d, %s)", name, utils.GetIDFromObject(obj), k.placement(obj)))
	}
	return strings.Join(parts, ", ")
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
// record, so it costs no request.
func (k matchKind) reportUndeclared(c *client.NetBoxClient) {
	k.logUndeclared(c.Logger(), c.UndeclaredManaged(k.app, k.endpoint))
}

// logUndeclared lists the managed objects no declaration matched. They are
// never deleted here; that stays with --prune.
func (k matchKind) logUndeclared(logger *utils.Logger, objs []client.Object) {
	if len(objs) == 0 {
		return
	}
	logger.Info("%d %s(s) tagged %s in NetBox are not declared in the YAML and are left as they are"+
		" (--prune deletes them): %s", len(objs), k.label, constants.ManagedTagSlug, k.describe(objs))
}

// checkUnmanagedRenames stops the run for a declared object that matched
// nothing while its previous name (rename_from) names an object NetBox holds
// without the managed tag. Creating it under the new name would leave the
// old one as a second object for the same thing, and renaming it would act
// on the operator's claim about an object this tool does not manage, which
// a typo could point at something unrelated. So it is an error, as
// RenameLookup made it. previous returns "" for an object not to check.
func checkUnmanagedRenames[T any](c *client.NetBoxClient, k matchKind, declared []T, res matchResult,
	name, previous func(T) string) error {
	return checkUnmanagedPrevious(c, k, declared, res, name, previous, func(d T) map[string]interface{} {
		if prev := previous(d); prev != "" && prev != name(d) {
			return map[string]interface{}{"name": prev}
		}
		return nil
	})
}

// checkUnmanagedPrevious is checkUnmanagedRenames for a type whose previous
// key is not a name alone: lookup returns the filter that finds an object
// under its previous key, or nil for an object not to check.
func checkUnmanagedPrevious[T any](c *client.NetBoxClient, k matchKind, declared []T, res matchResult,
	name, previous func(T) string, lookup func(T) map[string]interface{}) error {
	var problems []string
	for i, d := range declared {
		filter := lookup(d)
		if res.ids[i] != 0 || filter == nil {
			continue
		}
		prev := previous(d)
		found, err := c.FindComponent(k.app, k.endpoint, filter)
		if err != nil {
			return fmt.Errorf("failed to look up the previous %s %s of %s %s: %w", k.noun(), prev, k.label, name(d), err)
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
			k.endpoint, name(d), prev, constants.ManagedTagSlug, k.describe(unmanaged), k.noun()))
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s; nothing was changed in the %s phase", strings.Join(problems, "\n"), k.label)
	}
	return nil
}

// secondaryMatch finds, for a declared object whose key and rename_from
// missed, the one unclaimed managed object with the same secondary identity
// (D12 rule 2): the object a key edit in the NetBox GUI, or a rename in the
// YAML without rename_from, left under another key. It is the part of a
// fallbackUnclaimed hook the device, VM and VLAN matches share, and it reads
// nothing from NetBox: the candidates are the managed objects the match
// already listed.
type secondaryMatch struct {
	kind matchKind
	// takenBy names the declaration that took an object, by its ID, by the
	// secondary identity it was found by, and taken holds the object as
	// NetBox had it.
	takenBy, by map[int]string
	taken       map[int]client.Object
}

func newSecondaryMatch(k matchKind) *secondaryMatch {
	return &secondaryMatch{kind: k, takenBy: map[int]string{}, by: map[int]string{}, taken: map[int]client.Object{}}
}

// pick returns the ID of the one object of hits, which have the secondary
// identity by (e.g. "serial X") of the declared object name, or 0 for none.
// Several hits, or an object an earlier declaration took, are an error: the
// match cannot tell which is meant, so nothing is written in the phase.
func (s *secondaryMatch) pick(name, by string, hits []client.Object) (int, error) {
	k := s.kind
	switch {
	case len(hits) == 0:
		return 0, nil
	case len(hits) > 1:
		return 0, fmt.Errorf("%s %s: %d %ss tagged %s that no declaration has under their %s have its %s (%s),"+
			" so it is not clear which of them it is; nothing was changed in the %s phase. Delete the %ss that"+
			" are not meant or remove their %s tag in NetBox",
			k.label, name, len(hits), k.label, constants.ManagedTagSlug, k.noun(), by, k.describe(hits),
			k.label, k.label, constants.ManagedTagSlug)
	}
	id := utils.GetIDFromObject(hits[0])
	if other, ok := s.takenBy[id]; ok {
		return 0, fmt.Errorf("%ss %s and %s both identify the %s %s tagged %s, which no declaration has under its %s,"+
			" so it is not clear which of them it is; nothing was changed in the %s phase. Declare one of them"+
			" under the %s's current %s first, or delete the %s or remove its %s tag in NetBox",
			k.label, other+" (by "+s.by[id]+")", name+" (by "+by+")", k.label, k.describe(hits), constants.ManagedTagSlug, k.noun(),
			k.label, k.label, k.noun(), k.label, constants.ManagedTagSlug)
	}
	s.takenBy[id], s.by[id], s.taken[id] = name, by, hits[0]
	return id, nil
}

// was returns the object a declaration took by its secondary identity, as
// NetBox held it before the run, and the identity it was found by; nil for
// an object not taken this way.
func (s *secondaryMatch) was(id int) (client.Object, string) { return s.taken[id], s.by[id] }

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

// objectNamed returns the object of objs with that name, or nil.
func objectNamed(objs []client.Object, name string) client.Object {
	for _, obj := range objs {
		if objectName(obj) == name {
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
