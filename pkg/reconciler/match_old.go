// SPDX-License-Identifier: Apache-2.0

package reconciler

// The helpers of the matches not yet on decide; removed with the last port.

import (
	"fmt"
	"strings"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

func checkUnmanagedRenames[T any](c *client.NetBoxClient, k matchKind, declared []T, res matchResult,
	name, previous func(T) string) error {
	return checkUnmanagedPrevious(c, k, declared, res, name, previous, func(d T) map[string]interface{} {
		if prev := previous(d); prev != "" && prev != name(d) {
			return map[string]interface{}{"name": prev}
		}
		return nil
	})
}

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

type secondaryMatch struct {
	kind        matchKind
	takenBy, by map[int]string
	taken       map[int]client.Object
}

func newSecondaryMatch(k matchKind) *secondaryMatch {
	return &secondaryMatch{kind: k, takenBy: map[int]string{}, by: map[int]string{}, taken: map[int]client.Object{}}
}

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

func (s *secondaryMatch) was(id int) (client.Object, string) { return s.taken[id], s.by[id] }

func objectNamed(objs []client.Object, name string) client.Object {
	for _, obj := range objs {
		if objectName(obj) == name {
			return obj
		}
	}
	return nil
}
