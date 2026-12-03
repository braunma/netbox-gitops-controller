// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// NetworkReconciler handles network resources (VLANs, VRFs, Prefixes)
type NetworkReconciler struct {
	client *client.NetBoxClient
	logger *utils.Logger
	// reportUndeclared says whether the run covers every declared VLAN, so
	// that a managed VLAN none of them matched is truly undeclared.
	reportUndeclared bool
}

// ReportUndeclared turns on the line that lists the managed VLANs the YAML
// does not declare. Only a sync that reconciles every declared VLAN may turn
// it on: a change-based sync, or one limited with --site or --only, leaves
// declared VLANs out and would list them.
func (nr *NetworkReconciler) ReportUndeclared(on bool) {
	nr.reportUndeclared = on
}

// NewNetworkReconciler creates a new network reconciler
func NewNetworkReconciler(c *client.NetBoxClient) *NetworkReconciler {
	return &NetworkReconciler{
		client: c,
		logger: c.Logger(),
	}
}

// ReconcileVRFs reconciles VRF definitions
func (nr *NetworkReconciler) ReconcileVRFs(vrfs []*models.VRF) error {
	nr.logger.Info("Reconciling %d VRFs...", len(vrfs))

	for _, vrf := range vrfs {
		payload := map[string]interface{}{
			"name":           vrf.Name,
			"enforce_unique": vrf.EnforceUnique,
		}

		if vrf.RD != "" {
			payload["rd"] = vrf.RD
		}
		if vrf.Description != "" {
			payload["description"] = vrf.Description
		}
		setTenant(nr.client, payload, vrf.Tenant, "VRF", vrf.Name)
		for field, names := range map[string][]string{"import_targets": vrf.ImportTargets, "export_targets": vrf.ExportTargets} {
			// A list the YAML does not write is left as NetBox has it, like
			// every key the YAML says nothing about. An explicit empty list
			// (`import_targets: []`) is a statement, and removes them.
			if names == nil {
				continue
			}
			if ids, ok := nr.routeTargetIDs(vrf.Name, names); ok {
				payload[field] = ids
			}
		}

		if _, err := ensure(nr.client, "ipam", "vrfs", ensureSpec{
			subject:     vrf,
			kind:        "VRF",
			name:        vrf.Name,
			lookup:      map[string]interface{}{"name": vrf.Name},
			renameField: "name",
			renameFrom:  nonEmpty(vrf.RenameFrom),
			payload:     payload,
			tags:        vrf.Tags,
			// Register so a VRF created in this same run resolves for the
			// prefixes and interfaces that reference it later. Without this,
			// the global cache — loaded once, before any phase — still has no
			// entry, so on a fresh NetBox a VRF-scoped prefix was created in
			// the global table and the next run created a second, correctly
			// scoped copy beside it.
			register: func(id int) {
				nr.client.Cache().Register("vrfs", id, vrf.Name)
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// ReconcileVLANGroups reconciles VLAN group definitions
func (nr *NetworkReconciler) ReconcileVLANGroups(groups []*models.VLANGroup) error {
	nr.logger.Info("Reconciling %d VLAN groups...", len(groups))

	declared := declaredKeys{}
	for _, group := range groups {
		if scope, ok := nr.declaredVLANGroupScope(group); ok {
			declared.add(group.Name, scope+"/"+group.Slug)
			if previous := renamedSlug(group.RenameFrom); previous != "" {
				declared.add(group.Name, scope+"/"+previous)
			}
		}
	}
	for _, group := range groups {
		payload := map[string]interface{}{
			"name": group.Name,
			"slug": group.Slug,
		}

		if group.SiteSlug != "" {
			siteID, ok := nr.client.Cache().GetGlobalID("sites", group.SiteSlug)
			if ok {
				setSiteScope(payload, siteID)
			}
		}

		if group.Description != "" {
			payload["description"] = group.Description
		}
		// NetBox 4.2 replaced the scalar min_vid/max_vid fields with vid_ranges,
		// a list of [min, max] pairs. Sending the old fields is silently dropped
		// and re-PATCHed every run; emit a single range covering the configured
		// bounds instead.
		if group.MinVID > 0 && group.MaxVID > 0 {
			payload["vid_ranges"] = []interface{}{
				[]interface{}{group.MinVID, group.MaxVID},
			}
		}

		if _, err := ensure(nr.client, "ipam", "vlan-groups", ensureSpec{
			subject:     group,
			kind:        "VLAN group",
			name:        group.Name,
			lookup:      map[string]interface{}{"slug": group.Slug},
			renameField: "slug",
			renameFrom:  client.SlugifiedRename(group.RenameFrom),
			secondary:   nr.vlanGroupSecondary(group, declared),
			payload:     payload,
			tags:        group.Tags,
			// Seed the cache so VLANs reconciled later in this phase can
			// resolve their group. Site caches (which hold vlan_groups) are
			// not loaded until the device phase, so without this the group
			// lookup in ReconcileVLANs misses and the association is silently
			// dropped. Mirror loadResource's key scheme: site-scoped groups go
			// under the composite site key, global groups under the plain key.
			// Skip dry-run creates (id 0).
			register: func(id int) {
				if id <= 0 {
					return
				}
				if siteID, ok := nr.client.Cache().GetGlobalID("sites", group.SiteSlug); group.SiteSlug != "" && ok {
					nr.client.Cache().RegisterSite("vlan_groups", siteID, id, group.Slug, group.Name)
				} else {
					nr.client.Cache().Register("vlan_groups", id, group.Slug, group.Name)
				}
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// declaredVLANGroupScope is the scope a VLAN group is declared in, as
// vlanGroupScope names it: its site, or "global" without one. ok is false for
// a site that does not resolve; that group is sent without a scope and looked
// up by its slug alone, as before.
func (nr *NetworkReconciler) declaredVLANGroupScope(group *models.VLANGroup) (string, bool) {
	if group.SiteSlug == "" {
		return "global", true
	}
	siteID, ok := nr.client.Cache().GetGlobalID("sites", group.SiteSlug)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("site:%d", siteID), true
}

// vlanGroupScope names the scope NetBox holds a VLAN group in: "site:<id>",
// "<scope type>:<id>" for another kind of scope, or "global".
func vlanGroupScope(obj client.Object) string {
	if site := siteIDFromScope(obj); site != 0 {
		return fmt.Sprintf("site:%d", site)
	}
	if scopeType, _ := obj["scope_type"].(string); scopeType != "" {
		return fmt.Sprintf("%s:%d", scopeType, utils.GetIDFromObject(obj["scope_id"]))
	}
	return "global"
}

// vlanGroupSecondary is a VLAN group's key beyond its slug. NetBox keeps a
// group's slug and its name unique within its scope, not globally, so the
// slug lookup is narrowed to the declared scope (two groups with one slug at
// two sites are two groups), and the name within the scope is the second key.
// A group whose site does not resolve keeps today's lookup by slug alone.
func (nr *NetworkReconciler) vlanGroupSecondary(group *models.VLANGroup, declared declaredKeys) *secondaryKey {
	scope, ok := nr.declaredVLANGroupScope(group)
	if !ok {
		return nil
	}
	return &secondaryKey{
		lookup: map[string]interface{}{"name": group.Name},
		what:   fmt.Sprintf("name %q in its scope", group.Name),
		claimedBy: declared.claimedByOther(scope+"/"+group.Slug, func(obj client.Object) string {
			return vlanGroupScope(obj) + "/" + objectSlug(obj)
		}),
		inScope: func(obj client.Object) bool { return vlanGroupScope(obj) == scope },
	}
}

// ReconcileVLANs reconciles VLAN definitions
func (nr *NetworkReconciler) ReconcileVLANs(vlans []*models.VLAN) error {
	nr.logger.Info("Reconciling %d VLANs...", len(vlans))

	// Where each VLAN goes is resolved first: its key is its VID within its
	// group or site.
	placements := make([]vlanPlacement, len(vlans))
	for i, vlan := range vlans {
		placements[i] = nr.resolveVLANPlacement(vlan)
	}
	// Every declared VLAN is paired with the NetBox VLAN it is before the
	// first one is written, so a VLAN that cannot be told apart stops the
	// run while nothing has changed yet.
	matched, err := nr.matchVLANs(vlans, placements)
	if err != nil {
		return err
	}

	for i, vlan := range vlans {
		p := placements[i]
		if !p.hasSite {
			continue
		}
		siteID := p.siteID

		payload := map[string]interface{}{
			"name":   vlan.Name,
			"vid":    vlan.VID,
			"site":   siteID,
			"status": defaultStatus(vlan.Status),
		}
		if p.hasGroup {
			payload["group"] = p.groupID
		}

		if vlan.Role != "" {
			id, ok := nr.ipamRoleID(vlan.Role, "VLAN", vlan.Name, "vlans")
			if !ok {
				continue
			}
			payload["role"] = id
		}
		if vlan.Description != "" {
			payload["description"] = vlan.Description
		}
		setTenant(nr.client, payload, vlan.Tenant, "VLAN", vlan.Name)

		// A VLAN matchVLANs paired with one in NetBox is that one, at
		// whatever site and under whatever VID; any other is created without
		// a second lookup, named in the plan by the lookup it always had. The
		// match has settled rename_from (the previous VID), so ensure gets
		// none.
		if _, err := ensure(nr.client, "ipam", "vlans", ensureSpec{
			subject: vlan,
			kind:    "VLAN",
			name:    vlan.Name,
			lookup:  map[string]interface{}{"site_id": siteID, "vid": vlan.VID},
			matched: true,
			id:      matched[i],
			payload: payload,
			tags:    vlan.Tags,
			// Seed the cache so prefixes reconciled later in this phase can
			// resolve their VLAN. VLANs are site-scoped and not loaded into
			// the cache until the device phase, so without this the site-aware
			// VLAN lookup in ReconcilePrefixes misses and the association is
			// silently dropped. Index by name under the composite site key,
			// matching loadResource. Skip dry-run creates (id 0).
			register: func(id int) {
				if id > 0 {
					nr.client.Cache().RegisterSite("vlans", siteID, id, vlan.Name)
				}
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// vlanPlacement is where a declared VLAN goes: its site and its group, as
// far as they resolve.
type vlanPlacement struct {
	siteID, groupID   int
	hasSite, hasGroup bool
}

// key is a VLAN's key for a VID: the VID within its group, or within its
// site for a VLAN without a group; "" for a VLAN whose site does not
// resolve. vlanObjectKey builds the same for a NetBox VLAN.
func (p vlanPlacement) key(vid string) string {
	switch {
	case p.hasGroup:
		return fmt.Sprintf("group:%d/%s", p.groupID, vid)
	case p.hasSite:
		return fmt.Sprintf("site:%d/%s", p.siteID, vid)
	}
	return ""
}

// lookup is the filter that finds the VLANs of a VID in the VLAN's key
// scope; nil where there is none to ask, as for a site or group only
// planned in this --dry-run.
func (p vlanPlacement) lookup(vid string) map[string]interface{} {
	switch {
	case p.hasGroup && p.groupID != 0:
		return map[string]interface{}{"group_id": p.groupID, "vid": vid}
	case !p.hasGroup && p.hasSite && p.siteID != 0:
		return map[string]interface{}{"site_id": p.siteID, "vid": vid}
	}
	return nil
}

func vlanObjectKey(obj client.Object) string {
	vid := strconv.Itoa(utils.GetIDFromObject(obj["vid"]))
	if group := utils.GetIDFromObject(obj["group"]); group != 0 {
		return fmt.Sprintf("group:%d/%s", group, vid)
	}
	if site := utils.GetIDFromObject(obj["site"]); site != 0 {
		return fmt.Sprintf("site:%d/%s", site, vid)
	}
	return "global/" + vid
}

// vlanVID renders a declared VID the way vlanObjectKey does, so that
// rename_from "0201" is VID 201; a value that is no number stays as it is.
func vlanVID(s string) string {
	s = strings.TrimSpace(s)
	if n, err := strconv.Atoi(s); err == nil {
		return strconv.Itoa(n)
	}
	return s
}

// resolveVLANPlacement resolves a VLAN's site and its group. A VLAN group can
// be site-scoped or global: the site-scoped one is tried first. A group that
// does not resolve is left off the VLAN, as it always was.
func (nr *NetworkReconciler) resolveVLANPlacement(vlan *models.VLAN) vlanPlacement {
	var p vlanPlacement
	siteID, ok := resolveRef(nr.client, reference{
		app: "dcim", endpoint: "sites", cacheKind: "sites",
		value: vlan.SiteSlug,
		kind:  "Site", forKind: "VLAN", forName: vlan.Name,
		consumerApp: "ipam", consumerEndpoint: "vlans",
	})
	if !ok {
		return p
	}
	p.siteID, p.hasSite = siteID, true
	if vlan.GroupSlug != "" {
		groupID, ok := nr.client.Cache().GetSiteID("vlan_groups", siteID, vlan.GroupSlug)
		if !ok {
			groupID, ok = nr.client.Cache().GetGlobalID("vlan_groups", vlan.GroupSlug)
		}
		if ok {
			p.groupID, p.hasGroup = groupID, true
		} else {
			nr.logger.Warning("VLAN group %s not found for VLAN %s", vlan.GroupSlug, vlan.Name)
		}
	}
	return p
}

// vlanKind names VLANs in what the match tells the operator.
var vlanKind = matchKind{
	label: "VLAN", app: "ipam", endpoint: "vlans",
	placement: func(obj client.Object) string {
		var parts []string
		if group := nestedRef(obj, "group", "slug"); group != "" {
			parts = append(parts, "group "+group)
		}
		if site := nestedRef(obj, "site", "slug"); site != "" {
			parts = append(parts, "site "+site)
		}
		if len(parts) == 0 {
			return "no group or site"
		}
		return strings.Join(parts, ", ")
	},
	keyNoun: "VID",
	keyText: func(obj client.Object) string {
		vid := utils.GetIDFromObject(obj["vid"])
		if group := nestedRef(obj, "group", "slug"); group != "" {
			return fmt.Sprintf("VID %d in group %s", vid, group)
		}
		if site := nestedRef(obj, "site", "slug"); site != "" {
			return fmt.Sprintf("VID %d at site %s", vid, site)
		}
		return fmt.Sprintf("VID %d with no group or site", vid)
	},
}

// matchVLANs pairs every declared VLAN of the run with the NetBox VLAN it
// is, before any VLAN is written (see matchObjects), and returns, per VLAN
// in order, its ID or 0 for one that is created.
//
// A VLAN has no name that identifies it: its key is its VID within its group
// (NetBox keeps that unique), or within its site for a VLAN without a group.
// So a VLAN in a group is found at whatever site it is now, and one without a
// group stays bound to its site. rename_from holds the previous VID, in the
// same scope. Two managed VLANs of one key stop the run. A VLAN no managed
// one matches is looked up as it always was: in its group by VID, then at
// its site by VID. One found there is adopted (a VLAN that gains a group is
// found at its site this way), unless it is the managed VLAN another
// declaration's key names.
//
// A VLAN whose site does not resolve is skipped and has no key.
func (nr *NetworkReconciler) matchVLANs(vlans []*models.VLAN, placements []vlanPlacement) ([]int, error) {
	managed, err := nr.managedVLANs()
	if err != nil {
		return nil, err
	}
	index := make(map[*models.VLAN]int, len(vlans))
	keys := make(map[string]bool, len(vlans))
	for i, vlan := range vlans {
		index[vlan] = i
		if k := placements[i].key(strconv.Itoa(vlan.VID)); k != "" {
			keys[k] = true
		}
	}
	key := func(vlan *models.VLAN) string { return placements[index[vlan]].key(strconv.Itoa(vlan.VID)) }
	previous := func(vlan *models.VLAN) string {
		if vlan.RenameFrom == "" {
			return ""
		}
		return placements[index[vlan]].key(vlanVID(vlan.RenameFrom))
	}
	secondary := newSecondaryMatch(vlanKind)
	res, err := matchObjects(matchInput[*models.VLAN]{
		declared:  vlans,
		managed:   managed,
		key:       key,
		objectKey: vlanObjectKey,
		previous:  previous,
		fallbackUnclaimed: func(vlan *models.VLAN, unclaimed []client.Object) (int, error) {
			p := placements[index[vlan]]
			if id, err := renamedVLAN(vlan, p, unclaimed, secondary); id != 0 || err != nil {
				return id, err
			}
			return nr.unmanagedVLAN(vlan, p, keys)
		},
	})
	if err != nil {
		return nil, err
	}
	if len(res.duplicates) > 0 {
		return nil, vlanKind.duplicatesError(res.duplicates)
	}
	name := func(vlan *models.VLAN) string { return vlan.Name }
	previousLookup := func(vlan *models.VLAN) map[string]interface{} {
		prev := vlanVID(vlan.RenameFrom)
		if prev == "" || prev == strconv.Itoa(vlan.VID) {
			return nil
		}
		return placements[index[vlan]].lookup(prev)
	}
	if err := checkUnmanagedPrevious(nr.client, vlanKind, vlans, res, name,
		func(vlan *models.VLAN) string { return vlan.RenameFrom }, previousLookup); err != nil {
		return nil, err
	}

	byKey := make(map[string]bool, len(managed))
	for _, obj := range managed {
		byKey[vlanObjectKey(obj)] = true
	}
	adopted := make(map[int]bool)
	for i, vlan := range vlans {
		id := res.ids[i]
		if id <= 0 {
			continue
		}
		switch {
		case res.renamed[i]:
			nr.logger.Info("  ⟳ Changing the VID of VLAN %s from %s to %d (ID: %d)", vlan.Name, vlan.RenameFrom, vlan.VID, id)
		case res.adopted[i] && secondary.taken[id] != nil:
			old, by := secondary.was(id)
			nr.logger.Info("  ⟳ VLAN %s (ID: %d) has VID %d in NetBox, not %d (found by its %s): renamed in NetBox, reverted",
				vlan.Name, id, utils.GetIDFromObject(old["vid"]), vlan.VID, by)
		case res.adopted[i]:
			adopted[id] = true
			nr.logger.Debug("  VLAN %s (ID: %d) is not tagged %s yet, or not under its key; it is adopted", vlan.Name, id, constants.ManagedTagSlug)
		case previous(vlan) != "" && previous(vlan) != key(vlan) && byKey[previous(vlan)]:
			nr.logger.Warning("  ⚠ VLAN %s declares rename_from %s, but managed VLANs exist under both VIDs;"+
				" renaming nothing. Delete the stale one in NetBox, then drop rename_from", vlan.Name, vlan.RenameFrom)
		}
	}

	if nr.reportUndeclared {
		// A managed VLAN the fallback found (one that gains a group) is
		// declared, under a key it does not have yet.
		var undeclared []client.Object
		for _, obj := range res.undeclared {
			if !adopted[utils.GetIDFromObject(obj)] {
				undeclared = append(undeclared, obj)
			}
		}
		vlanKind.logUndeclared(nr.logger, undeclared)
	}
	return res.ids, nil
}

// managedVLANs lists every VLAN that carries the managed tag. A NetBox that
// does not have the tag yet (a first --dry-run) has none.
func (nr *NetworkReconciler) managedVLANs() ([]client.Object, error) {
	if nr.client.ManagedTagID() == 0 {
		return nil, nil
	}
	managed, err := nr.client.Filter("ipam", "vlans", map[string]interface{}{"tag": constants.ManagedTagSlug})
	if err != nil {
		return nil, fmt.Errorf("failed to list the VLANs tagged %s: %w", constants.ManagedTagSlug, err)
	}
	return managed, nil
}

// renamedVLAN looks, for a VLAN whose VID and rename_from matched no
// managed VLAN, for the managed VLAN no declaration claimed that is it
// under another VID: changed in the NetBox GUI, or in the YAML without
// rename_from (D12 rule 2). A VLAN is identified so by its name within its
// group, or within its site for a VLAN without a group, where NetBox keeps
// it unique. It returns the VLAN's ID, or 0 for none. A site or group only
// planned in this --dry-run holds no VLAN.
func renamedVLAN(vlan *models.VLAN, p vlanPlacement, unclaimed []client.Object, s *secondaryMatch) (int, error) {
	if vlan.Name == "" {
		return 0, nil
	}
	var hits []client.Object
	var where string
	switch {
	case p.hasGroup && p.groupID != 0:
		where = "group " + vlan.GroupSlug
		for _, obj := range unclaimed {
			if objectName(obj) == vlan.Name && utils.GetIDFromObject(obj["group"]) == p.groupID {
				hits = append(hits, obj)
			}
		}
	case !p.hasGroup && p.hasSite && p.siteID != 0:
		where = "site " + vlan.SiteSlug
		for _, obj := range unclaimed {
			if objectName(obj) == vlan.Name && utils.GetIDFromObject(obj["group"]) == 0 &&
				utils.GetIDFromObject(obj["site"]) == p.siteID {
				hits = append(hits, obj)
			}
		}
	default:
		return 0, nil
	}
	return s.pick(vlan.Name, "name "+vlan.Name+" in "+where, hits)
}

// unmanagedVLAN looks a VLAN that no managed one matched up as it always
// was: by VID in its group, then by VID at its site. It returns the ID of
// the one VLAN NetBox holds there, or 0. A managed VLAN whose key another
// declaration has is that declaration's and is not taken. A skipped VLAN is
// not looked up, and a site only planned in this --dry-run holds no VLAN.
func (nr *NetworkReconciler) unmanagedVLAN(vlan *models.VLAN, p vlanPlacement, declared map[string]bool) (int, error) {
	if !p.hasSite || p.siteID == 0 {
		return 0, nil
	}
	type try struct {
		filter map[string]interface{}
		where  string
	}
	var tries []try
	if p.hasGroup && p.groupID != 0 {
		tries = append(tries, try{map[string]interface{}{"group_id": p.groupID, "vid": vlan.VID}, "in group " + vlan.GroupSlug})
	}
	tries = append(tries, try{map[string]interface{}{"site_id": p.siteID, "vid": vlan.VID}, "at site " + vlan.SiteSlug})
	for _, t := range tries {
		found, err := nr.client.Filter("ipam", "vlans", t.filter)
		if err != nil {
			return 0, fmt.Errorf("failed to look up VLAN %s %s: %w", vlan.Name, t.where, err)
		}
		var free []client.Object
		for _, obj := range found {
			if nr.client.HasManagedTag(obj) && declared[vlanObjectKey(obj)] {
				continue
			}
			free = append(free, obj)
		}
		if len(free) > 0 {
			return vlanKind.fallbackID(vlan.Name, t.where, free)
		}
	}
	return 0, nil
}

// ReconcilePrefixes reconciles prefix definitions
func (nr *NetworkReconciler) ReconcilePrefixes(prefixes []*models.Prefix) error {
	nr.logger.Info("Reconciling %d prefixes...", len(prefixes))

	for _, prefix := range prefixes {
		payload := map[string]interface{}{
			"prefix":  prefix.Prefix,
			"status":  defaultStatus(prefix.Status),
			"is_pool": prefix.IsPool,
		}
		lookup := map[string]interface{}{"prefix": prefix.Prefix}
		// A prefix without a VRF is looked up in every VRF, as it always
		// was. One whose VRF does not resolve is skipped rather than looked
		// up in every VRF, where it could find the same prefix in another
		// one. A VRF only planned in this --dry-run (ID 0) holds nothing
		// yet: NetBox rejects 0 as a value, and in the lookup it plans the
		// prefix as new.
		if prefix.VRFName != "" {
			vrfID, ok := nr.client.Cache().GetGlobalID("vrfs", prefix.VRFName)
			if !ok {
				nr.logger.Warning("VRF %s not found for prefix %s, skipping", prefix.VRFName, prefix.Prefix)
				nr.client.MarkReconcileIncomplete("ipam", "prefixes")
				continue
			}
			if vrfID != 0 {
				payload["vrf"] = vrfID
			}
			lookup["vrf_id"] = vrfID
		}

		if prefix.SiteSlug != "" {
			siteID, ok := nr.client.Cache().GetGlobalID("sites", prefix.SiteSlug)
			if ok {
				setSiteScope(payload, siteID)
			}
		}

		if prefix.VLANName != "" {
			// CRITICAL: VLAN lookup must be site-aware to avoid cache collisions
			// If prefix has a site, use site-scoped VLAN lookup
			if prefix.SiteSlug != "" {
				siteID, ok := nr.client.Cache().GetGlobalID("sites", prefix.SiteSlug)
				if ok {
					vlanID, ok := nr.client.Cache().GetSiteID("vlans", siteID, prefix.VLANName)
					if ok {
						payload["vlan"] = vlanID
					} else {
						nr.logger.Warning("VLAN %s not found at site %s for prefix %s", prefix.VLANName, prefix.SiteSlug, prefix.Prefix)
					}
				}
			} else {
				// Fallback: prefix has no site, try legacy lookup (rare case)
				nr.logger.Warning("Prefix %s has VLAN but no site - using legacy lookup", prefix.Prefix)
				vlanID, ok := nr.client.Cache().GetGlobalID("vlans", prefix.VLANName)
				if ok {
					payload["vlan"] = vlanID
				}
			}
		}

		if prefix.Role != "" {
			id, ok := nr.ipamRoleID(prefix.Role, "prefix", prefix.Prefix, "prefixes")
			if !ok {
				continue
			}
			payload["role"] = id
		}
		if prefix.Description != "" {
			payload["description"] = prefix.Description
		}
		setTenant(nr.client, payload, prefix.Tenant, "prefix", prefix.Prefix)

		// A prefix is identified by the prefix itself, so rename_from carries
		// the previous CIDR — the case where the network was typed wrong.
		if _, err := ensure(nr.client, "ipam", "prefixes", ensureSpec{
			subject:     prefix,
			kind:        "prefix",
			name:        prefix.Prefix,
			lookup:      lookup,
			renameField: "prefix",
			renameFrom:  nonEmpty(prefix.RenameFrom),
			payload:     payload,
			tags:        prefix.Tags,
		}); err != nil {
			return err
		}
	}

	return nil
}

// ReconcileIPAddresses reconciles the addresses that sit on no interface
// (definitions/ip_addresses): VIPs, gateways, reservations. An address is
// found by its host address within its VRF, or the global table for one
// without (see matchIPAddresses). Its assignment is never touched, so an
// address NetBox has on an interface keeps it; the lint rejects declaring
// one address both here and on an interface.
//
// Finding each address costs a request of its own, which for a thousand
// addresses is most of a run that changes nothing. So a routing table with
// addressPreloadMinimum or more declared addresses is listed once up front and
// the match reads it from that list (see client.PreloadAddresses).
func (nr *NetworkReconciler) ReconcileIPAddresses(addresses []*models.IPAddress) error {
	nr.logger.Info("Reconciling %d IP addresses...", len(addresses))

	declared := make(map[string]int)
	for _, a := range addresses {
		declared[a.VRF]++
	}
	for _, a := range addresses {
		if declared[a.VRF] < addressPreloadMinimum {
			continue
		}
		declared[a.VRF] = 0
		if a.VRF == "" {
			defer nr.client.PreloadAddresses("null")()
		} else if vrfID, ok := nr.client.Cache().GetGlobalID("vrfs", a.VRF); ok {
			defer nr.client.PreloadAddresses(vrfID)()
		}
	}

	// Every declared address is paired with the NetBox address it is before
	// the first one is written.
	decls := make([]*ipDecl, len(addresses))
	for i, a := range addresses {
		decls[i] = &ipDecl{address: a.Address, vrf: a.VRF, where: "(on no interface)"}
	}
	phase, err := matchIPAddresses(nr.client, decls)
	if err != nil {
		return err
	}
	defer phase.done()

	for i, a := range addresses {
		m := phase.matches[i]
		if m.skip {
			continue
		}
		payload := map[string]interface{}{
			"address": a.Address,
			"status":  defaultStatus(a.Status),
		}
		m.setVRF(payload)
		// A new address is named in the plan by the lookup it always had.
		lookup := map[string]interface{}{"address": a.Address, "vrf_id": "null"}
		if m.hasVRF {
			lookup["vrf_id"] = m.vrfID
		}
		if a.Role != "" {
			payload["role"] = a.Role
		}
		if a.DNSName != "" {
			payload["dns_name"] = a.DNSName
		}
		if a.Description != "" {
			payload["description"] = a.Description
		}
		setTenant(nr.client, payload, a.Tenant, "IP address", a.Address)

		if _, err := phase.apply(m, a.Address, a, lookup, payload, a.Tags, nil); err != nil {
			return err
		}
	}
	return nil
}

// addressPreloadMinimum is how many addresses a routing table must declare
// before its addresses are listed in one go. Listing costs one request per
// page of the whole table, however few of its addresses are declared, so below
// this the single lookups are cheaper — the case of a change-based sync that
// has a handful of addresses in scope.
const addressPreloadMinimum = 10

// scopeToVRF ties a range to the routing table it is declared
// in, in both the payload and the lookup, and reports false when the object
// must be skipped.
//
// NetBox scopes these objects per VRF, and a filter without vrf_id matches
// every table. So an object declared without a VRF is looked up with
// vrf_id=null, the global table: left unscoped, the lookup would find the same
// address in some VRF and update that one instead of creating the global one.
//
// A VRF that is only planned in this --dry-run has ID 0. NetBox rejects 0 as
// a value, so it stays out of the payload; in the lookup it tells Apply that
// nothing can exist there yet, and the object is planned as new. A VRF that
// does not resolve at all skips the object with a warning and keeps its
// endpoint out of pruning, rather than filing it in the global table.
func (nr *NetworkReconciler) scopeToVRF(vrf string, payload, lookup map[string]interface{}, forKind, forName, endpoint string) bool {
	if vrf == "" {
		lookup["vrf_id"] = "null"
		return true
	}
	vrfID, ok := nr.client.Cache().GetGlobalID("vrfs", vrf)
	if !ok {
		nr.logger.Warning("VRF %s not found for %s %s, skipping", vrf, forKind, forName)
		nr.client.MarkReconcileIncomplete("ipam", endpoint)
		return false
	}
	if vrfID != 0 {
		payload["vrf"] = vrfID
	}
	lookup["vrf_id"] = vrfID
	return true
}

// ReconcileRIRs reconciles regional Internet registries. They come first in
// the network phase: aggregates and ASNs are allocated from one.
func (nr *NetworkReconciler) ReconcileRIRs(rirs []*models.RIR) error {
	nr.logger.Info("Reconciling %d RIRs...", len(rirs))
	declared := declaredKeys{}
	for _, rir := range rirs {
		declared.add(rir.Slug, rir.Slug, renamedSlug(rir.RenameFrom))
	}
	for _, rir := range rirs {
		payload := map[string]interface{}{"name": rir.Name, "slug": rir.Slug, "is_private": rir.IsPrivate}
		if rir.Description != "" {
			payload["description"] = rir.Description
		}
		if _, err := ensure(nr.client, "ipam", "rirs", ensureSpec{
			subject: rir,
			kind:    "RIR", name: rir.Slug,
			lookup:      map[string]interface{}{"slug": rir.Slug},
			renameField: "slug", renameFrom: nonEmpty(rir.RenameFrom),
			secondary: byName(rir.Name, rir.Slug, declared),
			payload:   payload, tags: rir.Tags,
			register: func(id int) { nr.client.Cache().Register("rirs", id, rir.Slug, rir.Name) },
		}); err != nil {
			return err
		}
	}
	return nil
}

// ReconcileRouteTargets reconciles route targets, before the VRFs that
// import and export them.
func (nr *NetworkReconciler) ReconcileRouteTargets(targets []*models.RouteTarget) error {
	nr.logger.Info("Reconciling %d route targets...", len(targets))
	for _, rt := range targets {
		payload := map[string]interface{}{"name": rt.Name}
		if rt.Description != "" {
			payload["description"] = rt.Description
		}
		setTenant(nr.client, payload, rt.Tenant, "route target", rt.Name)
		if _, err := ensure(nr.client, "ipam", "route-targets", ensureSpec{
			subject: rt,
			kind:    "route target", name: rt.Name,
			lookup:  map[string]interface{}{"name": rt.Name},
			payload: payload, tags: rt.Tags,
			register: func(id int) { nr.client.Cache().Register("route_targets", id, rt.Name) },
		}); err != nil {
			return err
		}
	}
	return nil
}

// routeTargetIDs resolves a VRF's import or export targets. It returns false
// when one does not resolve, or is only planned in this --dry-run; the field
// is then left out of the payload rather than written short of a target.
func (nr *NetworkReconciler) routeTargetIDs(vrf string, names []string) ([]int, bool) {
	ids := make([]int, 0, len(names))
	for _, name := range names {
		id, ok := resolveRef(nr.client, reference{
			app: "ipam", endpoint: "route-targets", cacheKind: "route_targets", value: name,
			kind: "Route target", forKind: "VRF", forName: vrf,
			consumerApp: "ipam", consumerEndpoint: "vrfs",
		})
		if !ok || id == 0 {
			return nil, false
		}
		ids = append(ids, id)
	}
	return ids, true
}

// ipamRoleID resolves an IPAM role (ipam/roles) by slug, or by name, for a
// VLAN, prefix or IP range. NetBox takes it as an ID; the slug sent as it was
// is a 400 that stopped the whole sync. On a miss the object is skipped with
// a warning and its endpoint kept out of pruning.
//
// The client's reference bookkeeping reads a payload's "role" as a device
// role; at worst that keeps one orphaned device role of the same ID from
// being pruned in this run.
func (nr *NetworkReconciler) ipamRoleID(role, forKind, forName, consumer string) (int, bool) {
	return resolveRef(nr.client, reference{
		app: "ipam", endpoint: "roles", cacheKind: "ipam_roles", value: role,
		kind: "IPAM role", forKind: forKind, forName: forName,
		consumerApp: "ipam", consumerEndpoint: consumer,
	})
}

// rirID resolves the RIR an aggregate or ASN is allocated from.
func (nr *NetworkReconciler) rirID(rir, forKind, forName, consumer string) (int, bool) {
	return resolveRef(nr.client, reference{
		app: "ipam", endpoint: "rirs", cacheKind: "rirs", value: rir,
		kind: "RIR", forKind: forKind, forName: forName,
		consumerApp: "ipam", consumerEndpoint: consumer,
	})
}

// ReconcileAggregates reconciles aggregates, identified by their prefix.
func (nr *NetworkReconciler) ReconcileAggregates(aggregates []*models.Aggregate) error {
	nr.logger.Info("Reconciling %d aggregates...", len(aggregates))
	for _, a := range aggregates {
		rirID, ok := nr.rirID(a.RIR, "aggregate", a.Prefix, "aggregates")
		if !ok {
			continue
		}
		payload := map[string]interface{}{"prefix": a.Prefix}
		if rirID != 0 {
			payload["rir"] = rirID
		}
		if a.DateAdded != "" {
			payload["date_added"] = a.DateAdded
		}
		if a.Description != "" {
			payload["description"] = a.Description
		}
		setTenant(nr.client, payload, a.Tenant, "aggregate", a.Prefix)
		if _, err := ensure(nr.client, "ipam", "aggregates", ensureSpec{
			subject: a,
			kind:    "aggregate", name: a.Prefix,
			lookup:  map[string]interface{}{"prefix": a.Prefix},
			payload: payload, tags: a.Tags,
		}); err != nil {
			return err
		}
	}
	return nil
}

// ReconcileASNs reconciles autonomous system numbers, identified by the
// number.
func (nr *NetworkReconciler) ReconcileASNs(asns []*models.ASN) error {
	nr.logger.Info("Reconciling %d ASNs...", len(asns))
	// Where an ASN's sites are written depends on the NetBox release: newer
	// ones take `sites` on the ASN, older ones (4.2) only `asns` on the
	// site, and drop a `sites` sent to the ASN without a word — the sync
	// then planned the same update for ever. The endpoint says which fields
	// it takes; where it does not list `sites`, they are set from the
	// site's side after the ASN.
	sitesOnASN := true
	if schema, err := nr.client.Schema("ipam", "asns"); err == nil && schema.Lacks("sites") {
		sitesOnASN = false
	}
	for _, a := range asns {
		name := strconv.FormatInt(a.ASN, 10)
		rirID, ok := nr.rirID(a.RIR, "ASN", name, "asns")
		if !ok {
			continue
		}
		payload := map[string]interface{}{"asn": int(a.ASN)}
		if rirID != 0 {
			payload["rir"] = rirID
		}
		if a.Description != "" {
			payload["description"] = a.Description
		}
		setTenant(nr.client, payload, a.Tenant, "ASN", name)
		// As for a VRF's targets: no `sites` key leaves them alone, an
		// explicit `sites: []` removes them.
		var declaredSites []int
		if a.Sites != nil {
			sites := make([]int, 0, len(a.Sites))
			complete := true
			for _, slug := range a.Sites {
				id, ok := nr.client.Cache().GetGlobalID("sites", slug)
				if !ok || id == 0 {
					nr.logger.Warning("Site %s not found for ASN %s; its sites are left as they are", slug, name)
					complete = false
					break
				}
				sites = append(sites, id)
			}
			if complete && sitesOnASN {
				payload["sites"] = sites
			}
			if !complete {
				sites = nil
			}
			declaredSites = sites
		}
		id, err := ensure(nr.client, "ipam", "asns", ensureSpec{
			subject: a,
			kind:    "ASN", name: name,
			lookup:  map[string]interface{}{"asn": int(a.ASN)},
			payload: payload, tags: a.Tags,
		})
		if err != nil {
			return err
		}
		if declaredSites != nil && !sitesOnASN && id != 0 {
			previous := nr.client.Recorder().SetSubject(a)
			err := nr.assignASNSites(id, name, declaredSites)
			nr.client.Recorder().SetSubject(previous)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// assignASNSites makes the sites of an ASN the declared ones, from whichever
// side this NetBox keeps the assignment on.
func (nr *NetworkReconciler) assignASNSites(asnID int, name string, want []int) error {
	asn, err := nr.client.Get("ipam", "asns", asnID)
	if err != nil {
		return fmt.Errorf("failed to read ASN %s: %w", name, err)
	}
	wanted := map[int]bool{}
	for _, id := range want {
		wanted[id] = true
	}
	if list, onASN := asn["sites"]; onASN {
		have := idSet(list)
		if sameIDSet(have, wanted) {
			return nil
		}
		return nr.client.Update("ipam", "asns", asnID, map[string]interface{}{"sites": want})
	}
	// On the site's side: add the ASN to the declared sites that lack it,
	// and take it off the sites that hold it and are not declared.
	holding, err := nr.client.Filter("dcim", "sites", map[string]interface{}{"asn_id": asnID})
	if err != nil {
		return fmt.Errorf("failed to read the sites of ASN %s: %w", name, err)
	}
	held := map[int]bool{}
	for _, site := range holding {
		siteID := utils.GetIDFromObject(site)
		held[siteID] = true
		if wanted[siteID] {
			continue
		}
		rest := idSet(site["asns"])
		delete(rest, asnID)
		if err := nr.client.Update("dcim", "sites", siteID, map[string]interface{}{"asns": sortedIDs(rest)}); err != nil {
			return fmt.Errorf("failed to take ASN %s off a site: %w", name, err)
		}
	}
	for _, siteID := range want {
		if held[siteID] {
			continue
		}
		site, err := nr.client.Get("dcim", "sites", siteID)
		if err != nil {
			return fmt.Errorf("failed to read a site of ASN %s: %w", name, err)
		}
		asns := idSet(site["asns"])
		asns[asnID] = true
		if err := nr.client.Update("dcim", "sites", siteID, map[string]interface{}{"asns": sortedIDs(asns)}); err != nil {
			return fmt.Errorf("failed to assign ASN %s to a site: %w", name, err)
		}
	}
	return nil
}

// idSet reads the IDs out of a list of nested objects or bare IDs.
func idSet(list interface{}) map[int]bool {
	out := map[int]bool{}
	items, _ := list.([]interface{})
	for _, item := range items {
		if id := utils.GetIDFromObject(item); id != 0 {
			out[id] = true
		}
	}
	return out
}

func sameIDSet(a, b map[int]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for id := range a {
		if !b[id] {
			return false
		}
	}
	return true
}

func sortedIDs(set map[int]bool) []int {
	out := make([]int, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Ints(out)
	return out
}

// ReconcileIPRanges reconciles IP ranges, identified by their two ends
// within their VRF.
func (nr *NetworkReconciler) ReconcileIPRanges(ranges []*models.IPRange) error {
	nr.logger.Info("Reconciling %d IP ranges...", len(ranges))

	// The VRF of each range is resolved first: it is part of the range's
	// key, and the fallback of the match looks the range up in it.
	placements := make([]rangePlacement, len(ranges))
	for i, r := range ranges {
		p := rangePlacement{
			payload: map[string]interface{}{
				"start_address": r.StartAddress,
				"end_address":   r.EndAddress,
				"status":        defaultStatus(r.Status),
				"mark_utilized": r.MarkUtilized,
			},
			lookup: map[string]interface{}{"start_address": r.StartAddress, "end_address": r.EndAddress},
		}
		p.ok = nr.scopeToVRF(r.VRF, p.payload, p.lookup, "IP range", rangeName(r), "ip-ranges")
		placements[i] = p
	}
	// Every declared range is paired with the NetBox range it is before the
	// first one is written, so a range that cannot be told apart stops the
	// run while nothing has changed yet.
	matched, err := nr.matchIPRanges(ranges, placements)
	if err != nil {
		return err
	}

	for i, r := range ranges {
		p := placements[i]
		if !p.ok {
			continue
		}
		name := rangeName(r)
		payload := p.payload
		if r.Role != "" {
			id, ok := nr.ipamRoleID(r.Role, "IP range", name, "ip-ranges")
			if !ok {
				continue
			}
			payload["role"] = id
		}
		if r.Description != "" {
			payload["description"] = r.Description
		}
		setTenant(nr.client, payload, r.Tenant, "IP range", name)
		// A range matchIPRanges paired with one in NetBox is that one, at
		// whatever addresses it has now, and is named by its declared
		// addresses; any other is created without a second lookup, named in
		// the plan by the lookup it always had.
		if _, err := ensure(nr.client, "ipam", "ip-ranges", ensureSpec{
			subject: r,
			kind:    "IP range", name: name, lookup: p.lookup, payload: payload, tags: r.Tags,
			matched: true, id: matched[i], label: name,
		}); err != nil {
			return err
		}
	}
	return nil
}

// rangePlacement is a declared range with its VRF resolved: the payload and
// the lookup by addresses, both scoped to the VRF. ok is false for a range
// whose VRF does not resolve; it is skipped and has no key.
type rangePlacement struct {
	ok      bool
	payload map[string]interface{}
	lookup  map[string]interface{}
}

// vrfKey is the VRF part of a range's key: "global" for the global table,
// "vrf:<id>" otherwise. A VRF only planned in this --dry-run is "vrf:0",
// which no NetBox range has.
func (p rangePlacement) vrfKey() string {
	if id, ok := p.lookup["vrf_id"].(int); ok {
		return fmt.Sprintf("vrf:%d", id)
	}
	return "global"
}

// planned reports a range in a VRF only planned in this --dry-run: nothing
// can exist there yet.
func (p rangePlacement) planned() bool {
	id, ok := p.lookup["vrf_id"].(int)
	return ok && id == 0
}

func rangeName(r *models.IPRange) string { return r.StartAddress + "-" + r.EndAddress }

// rangeKey is the key of a range: its VRF and its two addresses. The mask
// is not part of it, and an address is written the way netip writes it, so
// "2001:DB8::1/64" and "2001:db8::1/64" are one address; a value that does
// not parse is taken as it is.
func rangeKey(vrf, start, end string) string {
	return vrf + "/" + rangeAddr(start) + "-" + rangeAddr(end)
}

func rangeAddr(s string) string {
	s = strings.TrimSpace(s)
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Addr().String()
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return a.String()
	}
	return s
}

func rangeObjectVRF(obj client.Object) string {
	if id := utils.GetIDFromObject(obj["vrf"]); id != 0 {
		return fmt.Sprintf("vrf:%d", id)
	}
	return "global"
}

func rangeObjectKey(obj client.Object) string {
	s, _ := obj["start_address"].(string)
	e, _ := obj["end_address"].(string)
	return rangeKey(rangeObjectVRF(obj), s, e)
}

func rangeObjectName(obj client.Object) string {
	return fmt.Sprintf("%v-%v", obj["start_address"], obj["end_address"])
}

// rangesOverlap reports whether a declared range and a NetBox one share an
// address; false when either does not parse.
func rangesOverlap(r *models.IPRange, obj client.Object) bool {
	start, end, ok := r.Bounds()
	if !ok {
		return false
	}
	s, _ := obj["start_address"].(string)
	e, _ := obj["end_address"].(string)
	objStart, err1 := netip.ParsePrefix(s)
	objEnd, err2 := netip.ParsePrefix(e)
	if err1 != nil || err2 != nil {
		return false
	}
	return objStart.Addr().Compare(end.Addr()) <= 0 && start.Addr().Compare(objEnd.Addr()) <= 0
}

// rangeKind names IP ranges in what the match tells the operator.
var rangeKind = matchKind{
	label: "IP range", app: "ipam", endpoint: "ip-ranges",
	placement: func(obj client.Object) string {
		if vrf := nestedRef(obj, "vrf", "name"); vrf != "" {
			return "VRF " + vrf
		}
		return "global table"
	},
	keyNoun: "address pair",
	keyText: func(obj client.Object) string {
		where := "in the global table"
		if vrf := nestedRef(obj, "vrf", "name"); vrf != "" {
			where = "in VRF " + vrf
		}
		return rangeObjectName(obj) + " " + where
	},
	name: rangeObjectName,
}

// matchIPRanges pairs every declared range of the run with the NetBox range
// it is, before any range is written (see matchObjects), and returns, per
// range in order, its ID or 0 for one that is created.
//
// A range has no name: its key is its VRF and its two addresses. When the
// addresses change, the key changes, and the range it was is found by the
// fallback: among the managed ranges of the same VRF that no declaration has
// under its key, the one that overlaps the declared range. NetBox refuses
// two overlapping ranges in one VRF, so that range can only be the declared
// one at its old addresses, and it is moved in place. Two declared ranges
// overlapping one such range, or one declared range overlapping several,
// stop the run. A range for which no managed one
// is found this way is looked up as it always was, by its addresses in its
// VRF: an untagged one there is adopted.
func (nr *NetworkReconciler) matchIPRanges(ranges []*models.IPRange, placements []rangePlacement) ([]int, error) {
	managed, err := nr.managedIPRanges()
	if err != nil {
		return nil, err
	}
	index := make(map[*models.IPRange]int, len(ranges))
	for i, r := range ranges {
		index[r] = i
	}
	key := func(r *models.IPRange) string {
		p := placements[index[r]]
		if !p.ok {
			return ""
		}
		return rangeKey(p.vrfKey(), r.StartAddress, r.EndAddress)
	}
	// overlappedBy is the first declared range found to overlap an
	// unclaimed managed range, by that range's ID; moved the managed range
	// a declared range takes, by its ID.
	overlappedBy := make(map[int]*models.IPRange)
	moved := make(map[int]client.Object)
	fallback := func(r *models.IPRange, unclaimed []client.Object) (int, error) {
		p := placements[index[r]]
		if !p.ok || p.planned() {
			return 0, nil
		}
		var hits []client.Object
		for _, obj := range unclaimed {
			if rangeObjectVRF(obj) != p.vrfKey() || !rangesOverlap(r, obj) {
				continue
			}
			id := utils.GetIDFromObject(obj)
			if other, ok := overlappedBy[id]; ok {
				return 0, fmt.Errorf("IP ranges %s and %s both overlap the IP range %s tagged %s, which no declaration"+
					" has under its addresses, so it is not clear which of them it is; nothing was changed in the IP range"+
					" phase. Declare one of them with the range's current addresses first, or delete the range or remove"+
					" its %s tag in NetBox",
					rangeName(other), rangeName(r), rangeKind.describe([]client.Object{obj}), constants.ManagedTagSlug, constants.ManagedTagSlug)
			}
			overlappedBy[id] = r
			hits = append(hits, obj)
		}
		switch {
		case len(hits) == 1:
			id := utils.GetIDFromObject(hits[0])
			moved[id] = hits[0]
			return id, nil
		case len(hits) > 1:
			return 0, fmt.Errorf("IP range %s overlaps %d IP ranges tagged %s that no declaration has under their"+
				" addresses (%s), so it is not clear which of them it is, and NetBox refuses it next to the others;"+
				" nothing was changed in the IP range phase. Delete or shrink in NetBox the ranges that are not meant",
				rangeName(r), len(hits), constants.ManagedTagSlug, rangeKind.describe(hits))
		}
		// None: the range is looked up by its addresses, as it always was.
		found, err := nr.client.Filter("ipam", "ip-ranges", p.lookup)
		if err != nil {
			return 0, fmt.Errorf("failed to look up IP range %s: %w", rangeName(r), err)
		}
		return rangeKind.fallbackID(rangeName(r), "in its VRF", found)
	}
	res, err := matchObjects(matchInput[*models.IPRange]{
		declared:          ranges,
		managed:           managed,
		key:               key,
		objectKey:         rangeObjectKey,
		fallbackUnclaimed: fallback,
	})
	if err != nil {
		return nil, err
	}
	if len(res.duplicates) > 0 {
		return nil, rangeKind.duplicatesError(res.duplicates)
	}

	for i, r := range ranges {
		id := res.ids[i]
		if id <= 0 || !res.adopted[i] {
			continue
		}
		if old, ok := moved[id]; ok {
			nr.logger.Info("  ⟳ Moving IP range %s to %s (ID: %d)", rangeObjectName(old), rangeName(r), id)
		} else {
			nr.logger.Debug("  IP range %s (ID: %d) is not tagged %s yet; it is adopted", rangeName(r), id, constants.ManagedTagSlug)
		}
	}
	if nr.reportUndeclared {
		rangeKind.logUndeclared(nr.logger, res.undeclared)
	}
	return res.ids, nil
}

// managedIPRanges lists every IP range that carries the managed tag, once
// per run. A NetBox that does not have the tag yet (a first --dry-run) has
// none.
func (nr *NetworkReconciler) managedIPRanges() ([]client.Object, error) {
	if nr.client.ManagedTagID() == 0 {
		return nil, nil
	}
	managed, err := nr.client.Filter("ipam", "ip-ranges", map[string]interface{}{"tag": constants.ManagedTagSlug})
	if err != nil {
		return nil, fmt.Errorf("failed to list the IP ranges tagged %s: %w", constants.ManagedTagSlug, err)
	}
	return managed, nil
}
