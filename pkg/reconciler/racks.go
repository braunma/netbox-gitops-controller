// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"sort"
	"strings"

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
// rack is written (see decide), and returns, per rack in order, its ID or 0
// for one that is created, and the NetBox racks it read, which answer the
// apply by ID.
//
// The key is the name within the site. rename_from is the previous name at
// the declared site. A rack no managed one matches that way was moved: the
// one managed rack that no declaration has under its key and has the
// declared name or the rename_from name (at another site) is the rack, and
// it is updated to its new site and name. A rack found neither way is
// looked up as it always was, by name at its site, and adopted. A managed
// rack whose name a rack skipped for its site holds is not taken: it may be
// that rack's own.
func (fr *FoundationReconciler) matchRacks(racks []*models.Rack, placements []rackPlacement) ([]int, []client.Object, error) {
	keyOf := func(i int, name string) string {
		if !placements[i].ok || name == "" {
			return ""
		}
		return rackKey(placements[i].siteID, name)
	}
	res, err := matchInput[int]{
		record: fr.client, kind: rackKind, declared: seq(len(racks)), list: true, report: fr.reportUndeclared,
		key:        func(i int) string { return keyOf(i, racks[i].Name) },
		objectKey:  rackObjectKey,
		previous:   func(i int) string { return keyOf(i, racks[i].RenameFrom) },
		name:       func(i int) string { return racks[i].Name + " (site " + racks[i].SiteSlug + ")" },
		renameFrom: func(i int) string { return racks[i].RenameFrom },
		skipped:    func(i int) bool { return !placements[i].ok },
		identities: []identity[int]{func(i int) (string, objectTest) {
			r := racks[i]
			return "name " + r.Name + " or its rename_from", func(obj client.Object) (bool, error) {
				name := objectName(obj)
				return name == r.Name || (r.RenameFrom != "" && name == r.RenameFrom), nil
			}
		}},
		adopt: func(i int) []adoptLookup {
			// A site only planned in this --dry-run holds no rack.
			if placements[i].siteID == 0 {
				return nil
			}
			return []adoptLookup{{filter: map[string]interface{}{"site_id": placements[i].siteID, "name": racks[i].Name},
				where: "at site " + racks[i].SiteSlug}}
		},
		previousLookup: func(i int) map[string]interface{} {
			r := racks[i]
			if placements[i].siteID == 0 || r.RenameFrom == "" || r.RenameFrom == r.Name {
				return nil
			}
			return map[string]interface{}{"site_id": placements[i].siteID, "name": r.RenameFrom}
		},
		moved: func(i int, old client.Object, id int) string {
			return rackKind.movedText(old, id, racks[i].Name+" at site "+racks[i].SiteSlug)
		},
	}.decide()
	return res.ids, res.read, err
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
	powered := func(i int) bool {
		return placements[i].ok && rackIDs[i] > 0 && racks[i].Power != nil && len(racks[i].Power.Feeds) > 0
	}
	var ids []int
	for i := range racks {
		if powered(i) {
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

	// One match over every declared feed, keyed by rack ID and name.
	type feed struct {
		rack int
		name string
	}
	var decls []feed
	var managed []client.Object
	untagged := map[int][]client.Object{}
	panels := map[string]int{} // declared panel by site and name, see feedsOnDeclaredPanel
	for i, r := range racks {
		if !powered(i) {
			continue
		}
		var tagged []client.Object
		for _, obj := range byRack[rackIDs[i]] {
			if fr.client.HasManagedTag(obj) {
				tagged = append(tagged, obj)
			} else {
				untagged[i] = append(untagged[i], obj)
			}
		}
		tagged, err := fr.feedsOnDeclaredPanel(r, placements[i].siteID, tagged, panels)
		if err != nil {
			return nil, nil, err
		}
		managed = append(managed, tagged...)
		for _, f := range r.Power.Feeds {
			decls = append(decls, feed{i, f})
		}
	}
	feedKey := func(rackID int, name string) string { return fmt.Sprintf("%d/%s", rackID, name) }
	name := func(d feed) string { return models.FeedName(racks[d.rack].Name, d.name) }
	renameFrom := func(d feed) string {
		if racks[d.rack].RenameFrom == "" {
			return ""
		}
		return models.FeedName(racks[d.rack].RenameFrom, d.name)
	}
	res, err := matchInput[feed]{
		record: fr.client, kind: feedKind, declared: decls, managed: managed,
		key:       func(d feed) string { return feedKey(rackIDs[d.rack], name(d)) },
		objectKey: func(obj client.Object) string { return feedKey(utils.GetIDFromObject(obj["rack"]), objectName(obj)) },
		previous: func(d feed) string {
			if renameFrom(d) == "" {
				return ""
			}
			return feedKey(rackIDs[d.rack], renameFrom(d))
		},
		name: name, renameFrom: renameFrom,
		adopt: func(d feed) []adoptLookup {
			var hits []client.Object
			for _, obj := range untagged[d.rack] {
				if objectName(obj) == name(d) {
					hits = append(hits, obj)
				}
			}
			return []adoptLookup{{objs: hits, where: "on rack " + racks[d.rack].Name}}
		},
	}.decide()
	if err != nil {
		return nil, nil, err
	}
	for k, d := range decls {
		out[d.rack] = append(out[d.rack], res.ids[k])
	}
	return out, all, nil
}

// feedsOnDeclaredPanel settles the managed feeds of a rack that share a name
// the rack declares (its feed names, or those rename_from gives them). Earlier
// versions created a second feed of the name on the rack whenever the rack's
// panel changed, and looked a feed up by panel and name, so NetBox can hold
// such pairs. As before, the one on the declared panel is the feed: the
// others are left out of the match and stay for --prune. Where none or
// several of them are on the declared panel, all stay, and the match reports
// the name as held by more than one feed. The declared panel is looked up
// only for a rack with such a pair, once per site and panel name (panels).
func (fr *FoundationReconciler) feedsOnDeclaredPanel(r *models.Rack, siteID int, managed []client.Object, panels map[string]int) ([]client.Object, error) {
	declared := map[string]bool{}
	for _, feed := range r.Power.Feeds {
		declared[models.FeedName(r.Name, feed)] = true
		if r.RenameFrom != "" {
			declared[models.FeedName(r.RenameFrom, feed)] = true
		}
	}
	byName := map[string][]client.Object{}
	for _, obj := range managed {
		byName[objectName(obj)] = append(byName[objectName(obj)], obj)
	}
	drop := map[int]bool{}
	for name, objs := range byName {
		if len(objs) < 2 || !declared[name] {
			continue
		}
		panelID, err := fr.declaredPanelID(r, siteID, panels)
		if err != nil {
			return nil, err
		}
		var on []client.Object
		for _, obj := range objs {
			if panelID != 0 && utils.GetIDFromObject(obj["power_panel"]) == panelID {
				on = append(on, obj)
			}
		}
		if len(on) != 1 {
			continue
		}
		keep := utils.GetIDFromObject(on[0])
		for _, obj := range objs {
			if id := utils.GetIDFromObject(obj); id != keep {
				drop[id] = true
			}
		}
		fr.logger.Info("  power feed %s: %d feeds of the name on rack %s; the one on panel %s (ID: %d) is it, the others are left for --prune",
			name, len(objs), r.Name, r.Power.Panel, keep)
	}
	if len(drop) == 0 {
		return managed, nil
	}
	kept := make([]client.Object, 0, len(managed)-len(drop))
	for _, obj := range managed {
		if !drop[utils.GetIDFromObject(obj)] {
			kept = append(kept, obj)
		}
	}
	return kept, nil
}

// declaredPanelID is the ID of the power panel a rack declares, at its site:
// 0 when NetBox holds none or several of that name there, or the site is
// only planned in this --dry-run.
func (fr *FoundationReconciler) declaredPanelID(r *models.Rack, siteID int, panels map[string]int) (int, error) {
	key := fmt.Sprintf("%d\x00%s", siteID, r.Power.Panel)
	if id, ok := panels[key]; ok {
		return id, nil
	}
	id := 0
	if siteID != 0 {
		objs, err := fr.client.Filter("dcim", "power-panels", map[string]interface{}{"site_id": siteID, "name": r.Power.Panel})
		if err != nil {
			return 0, fmt.Errorf("failed to look up power panel %s of rack %s: %w", r.Power.Panel, r.Name, err)
		}
		if len(objs) == 1 {
			id = utils.GetIDFromObject(objs[0])
		}
	}
	panels[key] = id
	return id, nil
}
