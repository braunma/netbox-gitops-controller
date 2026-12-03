// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// rackPlacement is a declared rack with its site resolved. ok is false for a
// rack whose site does not resolve; it is skipped and has no key. siteID is
// 0 for a site only planned in this --dry-run.
type rackPlacement struct {
	siteID int
	ok     bool
}

// rackKey is the key of a rack: its name within its site. NetBox repeats rack
// names across sites, so the name alone is not a key.
func rackKey(siteID int, name string) string {
	return fmt.Sprintf("site:%d/%s", siteID, name)
}

func rackObjectKey(obj client.Object) string {
	return rackKey(utils.GetIDFromObject(obj["site"]), objectName(obj))
}

// rackKind names racks in what the match tells the operator.
var rackKind = matchKind{
	label: "rack", app: "dcim", endpoint: "racks",
	placement: func(obj client.Object) string {
		if site := nestedRef(obj, "site", "slug"); site != "" {
			return "site " + site
		}
		return "no site"
	},
	keyText: func(obj client.Object) string {
		return fmt.Sprintf("%s at site %s", objectName(obj), nestedRef(obj, "site", "slug"))
	},
}

// feedKind names power feeds in what the match tells the operator.
var feedKind = matchKind{
	label: "power feed", app: "dcim", endpoint: "power-feeds",
	placement: func(obj client.Object) string {
		var parts []string
		if rack := nestedRef(obj, "rack", "name"); rack != "" {
			parts = append(parts, "rack "+rack)
		}
		if panel := nestedRef(obj, "power_panel", "name"); panel != "" {
			parts = append(parts, "panel "+panel)
		}
		return strings.Join(parts, ", ")
	},
	keyText: func(obj client.Object) string {
		return fmt.Sprintf("%s in rack %s", objectName(obj), nestedRef(obj, "rack", "name"))
	},
}

// resolveRackPlacements resolves the site of every declared rack. A rack
// whose site does not resolve is warned about and marks the racks
// incomplete (resolveRef).
func (fr *FoundationReconciler) resolveRackPlacements(racks []*models.Rack) []rackPlacement {
	placements := make([]rackPlacement, len(racks))
	for i, rack := range racks {
		siteID, ok := resolveRef(fr.client, reference{
			app: "dcim", endpoint: "sites", cacheKind: "sites",
			value: rack.SiteSlug,
			kind:  "Site", forKind: "rack", forName: rack.Name,
			consumerApp: "dcim", consumerEndpoint: "racks",
		})
		placements[i] = rackPlacement{siteID: siteID, ok: ok}
	}
	return placements
}

// matchRacks pairs every declared rack with the NetBox rack it is, before any
// rack is written (see matchObjects), and returns, per rack in order, its ID
// or 0 for one that is created, and the NetBox racks it read, which answer
// the apply by ID.
//
// The key is the name within the site. rename_from is the previous name at
// the declared site. A rack no managed one matches that way was moved: among
// the managed racks that no declaration has under its key, exactly one with
// the declared name or the rename_from name (at another site) is the rack,
// and it is updated to its new site and name. Several such racks, or two
// declared racks after one, stop the run. A rack found neither way is looked
// up as it always was, by name at its site: an untagged one there is adopted.
//
// A managed rack whose name a rack skipped for its site holds is not taken:
// it may be that rack's own.
func (fr *FoundationReconciler) matchRacks(racks []*models.Rack, placements []rackPlacement) ([]int, []client.Object, error) {
	managed, err := fr.managedRacks()
	if err != nil {
		return nil, nil, err
	}
	index := make(map[*models.Rack]int, len(racks))
	skipped := map[string]bool{}
	for i, r := range racks {
		index[r] = i
		if !placements[i].ok {
			skipped[r.Name] = true
			if r.RenameFrom != "" {
				skipped[r.RenameFrom] = true
			}
		}
	}
	key := func(r *models.Rack) string {
		p := placements[index[r]]
		if !p.ok {
			return ""
		}
		return rackKey(p.siteID, r.Name)
	}
	previous := func(r *models.Rack) string {
		p := placements[index[r]]
		if !p.ok || r.RenameFrom == "" {
			return ""
		}
		return rackKey(p.siteID, r.RenameFrom)
	}

	// takenBy is the first declared rack that named an unclaimed managed
	// rack, by that rack's ID; moved the managed rack a declared rack takes;
	// found the untagged rack the live lookup adopts.
	takenBy := make(map[int]*models.Rack)
	moved := make(map[int]client.Object)
	found := make(map[int]client.Object)
	fallback := func(r *models.Rack, unclaimed []client.Object) (int, error) {
		p := placements[index[r]]
		if !p.ok {
			return 0, nil
		}
		var hits []client.Object
		for _, obj := range unclaimed {
			name := objectName(obj)
			if name != r.Name && (r.RenameFrom == "" || name != r.RenameFrom) {
				continue
			}
			if skipped[name] {
				fr.logger.Warning("  ⚠ rack %s: the rack %s tagged %s may be the one of a rack skipped for its site;"+
					" not moving it", r.Name, rackKind.describe([]client.Object{obj}), constants.ManagedTagSlug)
				continue
			}
			id := utils.GetIDFromObject(obj)
			if other, ok := takenBy[id]; ok {
				return 0, fmt.Errorf("racks %s (site %s) and %s (site %s) both name the rack %s tagged %s, which no"+
					" declaration has under its site and name, so it is not clear which of them it is; nothing was"+
					" changed in the rack phase. Declare one of them at the rack's current site and name first, or"+
					" delete the rack or remove its %s tag in NetBox",
					other.Name, other.SiteSlug, r.Name, r.SiteSlug, rackKind.describe([]client.Object{obj}),
					constants.ManagedTagSlug, constants.ManagedTagSlug)
			}
			takenBy[id] = r
			hits = append(hits, obj)
		}
		switch {
		case len(hits) == 1:
			id := utils.GetIDFromObject(hits[0])
			moved[id] = hits[0]
			return id, nil
		case len(hits) > 1:
			return 0, fmt.Errorf("rack %s (site %s): %d racks tagged %s that no declaration has under their site and"+
				" name could be it (%s), so it is not clear which one moved; nothing was changed in the rack phase."+
				" Delete the racks that are not meant or remove their %s tag in NetBox",
				r.Name, r.SiteSlug, len(hits), constants.ManagedTagSlug, rackKind.describe(hits), constants.ManagedTagSlug)
		}
		if p.siteID == 0 {
			// A site only planned in this --dry-run holds no rack.
			return 0, nil
		}
		objs, err := fr.client.Filter("dcim", "racks", map[string]interface{}{"site_id": p.siteID, "name": r.Name})
		if err != nil {
			return 0, fmt.Errorf("failed to look up rack %s at site %s: %w", r.Name, r.SiteSlug, err)
		}
		id, err := rackKind.fallbackID(r.Name, "at site "+r.SiteSlug, objs)
		if id != 0 {
			found[id] = objectByID(objs, id)
		}
		return id, err
	}
	res, err := matchObjects(matchInput[*models.Rack]{
		declared:          racks,
		managed:           managed,
		key:               key,
		objectKey:         rackObjectKey,
		previous:          previous,
		fallbackUnclaimed: fallback,
	})
	if err != nil {
		return nil, nil, err
	}
	if len(res.duplicates) > 0 {
		return nil, nil, rackKind.duplicatesError(res.duplicates)
	}
	// rename_from naming an untagged rack at the declared site stays an
	// error, as RenameLookup made it.
	name := func(r *models.Rack) string { return r.Name }
	previousLookup := func(r *models.Rack) map[string]interface{} {
		p := placements[index[r]]
		if !p.ok || p.siteID == 0 || r.RenameFrom == "" || r.RenameFrom == r.Name {
			return nil
		}
		return map[string]interface{}{"site_id": p.siteID, "name": r.RenameFrom}
	}
	if err := checkUnmanagedPrevious(fr.client, rackKind, racks, res, name,
		func(r *models.Rack) string { return r.RenameFrom }, previousLookup); err != nil {
		return nil, nil, err
	}

	byKey := make(map[string]bool, len(managed))
	for _, obj := range managed {
		byKey[rackObjectKey(obj)] = true
	}
	for i, r := range racks {
		id := res.ids[i]
		if id <= 0 {
			continue
		}
		switch {
		case res.renamed[i]:
			fr.logger.Info("  ⟳ Renaming rack %s → %s at site %s (ID: %d)", r.RenameFrom, r.Name, r.SiteSlug, id)
		case res.adopted[i] && moved[id] != nil:
			old := moved[id]
			fr.logger.Info("  ⟳ Moving rack %s (ID: %d) from %s to %s at site %s",
				objectName(old), id, rackKind.placement(old), r.Name, r.SiteSlug)
		case res.adopted[i]:
			fr.logger.Debug("  rack %s (ID: %d) is not tagged %s yet; it is adopted", r.Name, id, constants.ManagedTagSlug)
		case previous(r) != "" && previous(r) != key(r) && byKey[previous(r)]:
			fr.logger.Warning("  ⚠ rack %s declares rename_from %s, but managed racks exist under both names at site %s;"+
				" renaming nothing. Delete the stale one in NetBox, then drop rename_from", r.Name, r.RenameFrom, r.SiteSlug)
		}
	}

	kept := append([]client.Object(nil), managed...)
	for _, obj := range found {
		if obj != nil {
			kept = append(kept, obj)
		}
	}
	return res.ids, kept, nil
}

// managedRacks lists every rack that carries the managed tag, once per run.
// A NetBox that does not have the tag yet (a first --dry-run) has none.
func (fr *FoundationReconciler) managedRacks() ([]client.Object, error) {
	if fr.client.ManagedTagID() == 0 {
		return nil, nil
	}
	managed, err := fr.client.Filter("dcim", "racks", map[string]interface{}{"tag": constants.ManagedTagSlug})
	if err != nil {
		return nil, fmt.Errorf("failed to list the racks tagged %s: %w", constants.ManagedTagSlug, err)
	}
	return managed, nil
}

// matchFeeds pairs the feeds every rack's power block declares with the
// power feeds NetBox holds on that rack, before any rack is written, and
// returns per rack the ID of each declared feed (0 for one the apply looks up
// as it always did, by panel and name), and the feeds it read, which answer
// the apply by ID.
//
// A feed's key is its rack and its name, which is derived from the rack name
// (models.FeedName); the panel is an attribute. The rack's ID survives a
// rename and a move, so a feed is found on it under its name, or under the
// name rename_from gives it; it is then updated in place, with its new name
// and panel, and its cable stays. Only managed feeds are renamed; an untagged
// feed on the rack under its own name is adopted. The feeds of the racks are
// listed in batches by rack, not one by one.
func (fr *FoundationReconciler) matchFeeds(racks []*models.Rack, placements []rackPlacement, rackIDs []int) ([][]int, []client.Object, error) {
	out := make([][]int, len(racks))
	var ids []int
	for i, r := range racks {
		if placements[i].ok && rackIDs[i] > 0 && r.Power != nil && len(r.Power.Feeds) > 0 {
			ids = append(ids, rackIDs[i])
		}
	}
	if len(ids) == 0 {
		return out, nil, nil
	}
	sort.Ints(ids)
	byRack := map[int][]client.Object{}
	var all []client.Object
	for start := 0; start < len(ids); start += powerChunk {
		chunk := ids[start:min(start+powerChunk, len(ids))]
		objs, err := fr.client.Filter("dcim", "power-feeds", map[string]interface{}{"rack_id": chunk})
		if err != nil {
			return nil, nil, fmt.Errorf("failed to list the power feeds of %d racks: %w", len(chunk), err)
		}
		for _, obj := range objs {
			rackID := utils.GetIDFromObject(obj["rack"])
			byRack[rackID] = append(byRack[rackID], obj)
		}
		all = append(all, objs...)
	}

	var dups []matchDuplicate
	for i, r := range racks {
		if !placements[i].ok || rackIDs[i] <= 0 || r.Power == nil || len(r.Power.Feeds) == 0 {
			continue
		}
		var managed, untagged []client.Object
		for _, obj := range byRack[rackIDs[i]] {
			if fr.client.HasManagedTag(obj) {
				managed = append(managed, obj)
			} else {
				untagged = append(untagged, obj)
			}
		}
		rack := r
		in := matchInput[string]{
			declared:  r.Power.Feeds,
			managed:   managed,
			key:       func(feed string) string { return models.FeedName(rack.Name, feed) },
			objectKey: objectName,
			fallback: func(feed string) (int, error) {
				name := models.FeedName(rack.Name, feed)
				var hits []client.Object
				for _, obj := range untagged {
					if objectName(obj) == name {
						hits = append(hits, obj)
					}
				}
				return feedKind.fallbackID(name, "on rack "+rack.Name, hits)
			},
		}
		if r.RenameFrom != "" {
			in.previous = func(feed string) string { return models.FeedName(rack.RenameFrom, feed) }
		}
		res, err := matchObjects(in)
		if err != nil {
			return nil, nil, err
		}
		dups = append(dups, res.duplicates...)
		for j, feed := range r.Power.Feeds {
			if res.renamed[j] {
				fr.logger.Info("  ⟳ Renaming power feed %s → %s (ID: %d)",
					models.FeedName(r.RenameFrom, feed), models.FeedName(r.Name, feed), res.ids[j])
			}
		}
		out[i] = res.ids
	}
	if len(dups) > 0 {
		return nil, nil, feedKind.duplicatesError(dups)
	}
	return out, all, nil
}
