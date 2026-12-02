// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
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
	// undeclared are the managed objects no declared object matched.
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
		return res, nil
	}
	for i, d := range in.declared {
		if res.ids[i] != 0 || in.fallback == nil {
			continue
		}
		id, err := in.fallback(d)
		if err != nil {
			return res, err
		}
		if id != 0 {
			res.ids[i] = id
			res.adopted[i] = true
		}
	}

	for _, obj := range in.managed {
		if !claimed[utils.GetIDFromObject(obj)] {
			res.undeclared = append(res.undeclared, obj)
		}
	}
	return res, nil
}
