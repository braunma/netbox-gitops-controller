// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// FoundationReconciler handles foundation resources (sites, racks, roles, tags)
type FoundationReconciler struct {
	client *client.NetBoxClient
	logger *utils.Logger
	// reportUndeclared says whether the run covers every declared rack, so
	// a managed rack none of them matches may be named as undeclared.
	reportUndeclared bool
	// groupIDs holds the tenant groups this run reconciled, by declared
	// slug. In a dry run a group whose slug was changed by hand is found by
	// its name and only planned back to its slug, so a live lookup by slug
	// does not find it for its children.
	groupIDs map[string]int
}

// ReportUndeclared turns on the line that lists the managed racks the YAML
// does not declare. Only a run that reconciles every declared rack can say
// that, so it is off unless the caller knows the run is full and
// unrestricted.
func (fr *FoundationReconciler) ReportUndeclared(on bool) {
	fr.reportUndeclared = on
}

// NewFoundationReconciler creates a new foundation reconciler
func NewFoundationReconciler(c *client.NetBoxClient) *FoundationReconciler {
	return &FoundationReconciler{
		client: c,
		logger: c.Logger(),
	}
}

// ReconcileSites reconciles site definitions
func (fr *FoundationReconciler) ReconcileSites(sites []*models.Site) error {
	fr.logger.Info("Reconciling %d sites...", len(sites))

	if err := declaredOnce(fr.client, "site", len(sites), func(i int) string { return sites[i].Slug },
		func(i int) string { return renamedSlug(sites[i].RenameFrom) }, func(i int) any { return sites[i] }); err != nil {
		return err
	}
	declared := declaredKeys{}
	for _, site := range sites {
		declared.add(site.Name, site.Slug, renamedSlug(site.RenameFrom))
	}
	for _, site := range sites {
		payload := map[string]interface{}{
			"name":   site.Name,
			"slug":   site.Slug,
			"status": defaultStatus(site.Status),
		}

		if site.Region != "" {
			payload["region"] = site.Region
		}
		if site.TimeZone != "" {
			payload["time_zone"] = site.TimeZone
		}
		if site.Description != "" {
			payload["description"] = site.Description
		}
		if site.Comments != "" {
			payload["comments"] = site.Comments
		}
		setTenant(fr.client, payload, site.Tenant, "site", site.Name)

		if _, err := ensure(fr.client, "dcim", "sites", ensureSpec{
			subject:     site,
			kind:        "site",
			name:        site.Name,
			lookup:      map[string]interface{}{"slug": site.Slug},
			renameField: "slug",
			renameFrom:  client.SlugifiedRename(site.RenameFrom),
			secondary:   byName(site.Name, site.Slug, declared),
			payload:     payload,
			tags:        site.Tags,
			// Register so later phases (racks, VLANs, devices) can resolve a
			// site created in this same run, including in --dry-run where it
			// is not written to NetBox.
			register: func(id int) {
				fr.client.Cache().Register("sites", id, site.Slug, site.Name)
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// ReconcileRacks reconciles rack definitions. Every declared rack, and every
// feed its power block declares, is paired with the NetBox object it is
// before the first rack is written (matchRacks, matchFeeds), so a rack moved
// to another site or renamed is updated in place with its feeds, and one
// that cannot be told apart stops the run while nothing has changed yet.
func (fr *FoundationReconciler) ReconcileRacks(racks []*models.Rack) error {
	fr.logger.Info("Reconciling %d racks...", len(racks))

	placements := fr.resolveRackPlacements(racks)
	matched, kept, err := fr.matchRacks(racks, placements)
	if err != nil {
		return err
	}
	feeds, err := fr.matchFeeds(racks, placements, matched)
	if err != nil {
		return err
	}

	panels := map[string]int{} // power panels applied in this run
	for i, rack := range racks {
		p := placements[i]
		if !p.ok {
			continue
		}
		siteID := p.siteID

		payload := map[string]interface{}{
			"name":   rack.Name,
			"site":   siteID,
			"status": defaultStatus(rack.Status),
		}

		if rack.Width > 0 {
			payload["width"] = rack.Width
		}
		if rack.UHeight > 0 {
			payload["u_height"] = rack.UHeight
		}
		if rack.Description != "" {
			payload["description"] = rack.Description
		}
		setTenant(fr.client, payload, rack.Tenant, "rack", rack.Name)
		if old := objectByID(kept, matched[i]); old != nil && utils.GetIDFromObject(old["site"]) != siteID {
			// The YAML declares no location and the tool does not manage it,
			// but NetBox refuses a rack at a site with a location of another
			// one: a location set by hand is cleared when the rack moves, and
			// only then.
			payload["location"] = client.Clear
		}

		// A rack matchRacks paired with one in NetBox is that one, at
		// whatever site and under whatever name; any other is created
		// without a second lookup, named in the plan by the lookup it always
		// had. The match has settled rename_from.
		rackID, err := ensure(fr.client, "dcim", "racks", ensureSpec{
			subject: rack,
			kind:    "rack",
			name:    rack.Name,
			lookup: map[string]interface{}{
				"site_id": siteID,
				"name":    rack.Name,
			},
			matched: true,
			id:      matched[i],
			payload: payload,
			tags:    rack.Tags,
			// NetBox racks have no slug of their own — they are identified by
			// name within a site — so the YAML slug exists only here. Register
			// it (and the name) site-scoped, or a device's `rack` resolves
			// nothing and the device is silently created with no rack,
			// position or face.
			register: func(id int) {
				fr.client.Cache().RegisterSite("racks", siteID, id, rack.Slug, rack.Name)
			},
		})
		if err != nil {
			return err
		}
		if err := fr.reconcileRackPower(rack, siteID, rackID, feeds[i], panels); err != nil {
			return err
		}
	}

	return nil
}

// ReconcileRoles reconciles role definitions
func (fr *FoundationReconciler) ReconcileRoles(roles []*models.Role) error {
	fr.logger.Info("Reconciling %d roles...", len(roles))

	if err := declaredOnce(fr.client, "role", len(roles), func(i int) string { return roles[i].Slug },
		func(i int) string { return renamedSlug(roles[i].RenameFrom) }, func(i int) any { return roles[i] }); err != nil {
		return err
	}
	declared := declaredKeys{}
	for _, role := range roles {
		declared.add(role.Name, role.Slug, renamedSlug(role.RenameFrom))
	}
	for _, role := range roles {
		payload := map[string]interface{}{
			"name":        role.Name,
			"slug":        role.Slug,
			"color":       utils.NormalizeColor(role.Color),
			"vm_role":     role.VMRole,
			"description": role.Description,
		}

		if _, err := ensure(fr.client, "dcim", "device-roles", ensureSpec{
			subject:     role,
			kind:        "role",
			name:        role.Name,
			lookup:      map[string]interface{}{"slug": role.Slug},
			renameField: "slug",
			renameFrom:  client.SlugifiedRename(role.RenameFrom),
			secondary:   byName(role.Name, role.Slug, declared),
			payload:     payload,
			// Register so the device phase can resolve a role created this run
			// (the cache otherwise reflects only roles that already existed).
			register: func(id int) {
				fr.client.Cache().Register("roles", id, role.Slug, role.Name)
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// ReconcilePlatforms reconciles platform definitions. The optional
// manufacturer is resolved from the global cache and auto-created on a miss,
// mirroring the device/module type reconcilers.
func (fr *FoundationReconciler) ReconcilePlatforms(platforms []*models.Platform) error {
	fr.logger.Info("Reconciling %d platforms...", len(platforms))

	if err := declaredOnce(fr.client, "platform", len(platforms), func(i int) string { return platforms[i].Slug },
		func(i int) string { return renamedSlug(platforms[i].RenameFrom) }, func(i int) any { return platforms[i] }); err != nil {
		return err
	}
	declared := declaredKeys{}
	for _, platform := range platforms {
		declared.add(platform.Name, platform.Slug, renamedSlug(platform.RenameFrom))
	}
	for _, platform := range platforms {
		payload := map[string]interface{}{
			"name": platform.Name,
			"slug": platform.Slug,
		}
		if platform.Description != "" {
			payload["description"] = platform.Description
		}

		if platform.Manufacturer != "" {
			mfgID, err := ensureManufacturer(fr.client, platform.Manufacturer)
			if err != nil {
				return err
			}
			payload["manufacturer"] = mfgID
		}

		if _, err := ensure(fr.client, "dcim", "platforms", ensureSpec{
			subject:     platform,
			kind:        "platform",
			name:        platform.Name,
			lookup:      map[string]interface{}{"slug": platform.Slug},
			renameField: "slug",
			renameFrom:  client.SlugifiedRename(platform.RenameFrom),
			secondary:   byName(platform.Name, platform.Slug, declared),
			payload:     payload,
			tags:        platform.Tags,
			// Register so a device or VM can resolve a platform created in
			// this same run.
			register: func(id int) {
				fr.client.Cache().Register("platforms", id, platform.Slug, platform.Name)
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// ReconcileTenantGroups reconciles tenant group definitions. A parent group
// may have been created earlier in this same run, so it is resolved with a
// live lookup rather than the cache.
func (fr *FoundationReconciler) ReconcileTenantGroups(groups []*models.TenantGroup) error {
	fr.logger.Info("Reconciling %d tenant groups...", len(groups))

	if err := declaredOnce(fr.client, "tenant group", len(groups), func(i int) string { return groups[i].Slug },
		func(i int) string { return renamedSlug(groups[i].RenameFrom) }, func(i int) any { return groups[i] }); err != nil {
		return err
	}
	declared := declaredKeys{}
	for _, group := range groups {
		declared.add(group.Name, group.Slug, renamedSlug(group.RenameFrom))
	}
	for _, group := range groups {
		payload := map[string]interface{}{
			"name": group.Name,
			"slug": group.Slug,
		}
		if group.Description != "" {
			payload["description"] = group.Description
		}

		// NetBox keeps a tenant group's name unique across every parent.
		secondary := byName(group.Name, group.Slug, declared)
		if group.ParentSlug != "" {
			if parentID, ok := fr.lookupTenantGroupID(group.ParentSlug); ok {
				payload["parent"] = parentID
			} else {
				fr.logger.Warning("Parent tenant group %s not found for %s, leaving unset", group.ParentSlug, group.Name)
			}
		}

		id, err := ensure(fr.client, "tenancy", "tenant-groups", ensureSpec{
			subject:     group,
			kind:        "tenant group",
			name:        group.Name,
			lookup:      map[string]interface{}{"slug": group.Slug},
			renameField: "slug",
			renameFrom:  client.SlugifiedRename(group.RenameFrom),
			secondary:   secondary,
			payload:     payload,
			tags:        group.Tags,
		})
		if err != nil {
			return err
		}
		if id > 0 {
			if fr.groupIDs == nil {
				fr.groupIDs = map[string]int{}
			}
			fr.groupIDs[group.Slug] = id
		}
	}

	return nil
}

// ReconcileTenants reconciles tenant definitions. The optional group is
// resolved with a live lookup, since it may have been created in this run by
// ReconcileTenantGroups (which must run first).
func (fr *FoundationReconciler) ReconcileTenants(tenants []*models.Tenant) error {
	fr.logger.Info("Reconciling %d tenants...", len(tenants))

	if err := declaredOnce(fr.client, "tenant", len(tenants), func(i int) string { return tenants[i].Slug },
		func(i int) string { return renamedSlug(tenants[i].RenameFrom) }, func(i int) any { return tenants[i] }); err != nil {
		return err
	}
	declared := declaredKeys{}
	for _, tenant := range tenants {
		declared.add(tenant.Name, tenant.Slug, renamedSlug(tenant.RenameFrom))
	}
	for _, tenant := range tenants {
		payload := map[string]interface{}{
			"name": tenant.Name,
			"slug": tenant.Slug,
		}
		if tenant.Description != "" {
			payload["description"] = tenant.Description
		}

		// NetBox keeps a tenant's name unique within its group, not globally.
		secondary := byNameIn(tenant.Name, tenant.Slug, declared, "group", 0)
		if tenant.GroupSlug != "" {
			if groupID, ok := fr.lookupTenantGroupID(tenant.GroupSlug); ok {
				payload["group"] = groupID
				secondary = byNameIn(tenant.Name, tenant.Slug, declared, "group", groupID)
			} else {
				secondary = byName(tenant.Name, tenant.Slug, declared)
				fr.logger.Warning("Tenant group %s not found for tenant %s, leaving unset", tenant.GroupSlug, tenant.Name)
			}
		}

		if _, err := ensure(fr.client, "tenancy", "tenants", ensureSpec{
			subject:     tenant,
			kind:        "tenant",
			name:        tenant.Name,
			lookup:      map[string]interface{}{"slug": tenant.Slug},
			renameField: "slug",
			renameFrom:  client.SlugifiedRename(tenant.RenameFrom),
			secondary:   secondary,
			payload:     payload,
			tags:        tenant.Tags,
			// Register so the sites, racks, VRFs, VLANs, prefixes, devices,
			// clusters and VMs reconciled later can resolve a tenant created
			// in this same run, including in --dry-run where it is not
			// written to NetBox.
			register: func(id int) {
				fr.client.Cache().Register("tenants", id, tenant.Slug, tenant.Name)
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// lookupTenantGroupID resolves a tenant group slug to its ID with a live API
// lookup, so groups created earlier in the same run are found.
func (fr *FoundationReconciler) lookupTenantGroupID(slug string) (int, bool) {
	if id, ok := fr.groupIDs[slug]; ok {
		return id, true
	}
	return lookupRef(fr.client, "", "tenancy", "tenant-groups", slug, "slug")
}

// ReconcileCustomFields reconciles custom field definitions. Custom fields are
// not taggable, so Apply skips managed-tag injection for this endpoint (see
// constants.UntaggableEndpoints); they are consequently not pruned either.
// The field is looked up by its unique name.
func (fr *FoundationReconciler) ReconcileCustomFields(fields []*models.CustomField) error {
	fr.logger.Info("Reconciling %d custom fields...", len(fields))

	for _, cf := range fields {
		payload := map[string]interface{}{
			"name":         cf.Name,
			"type":         cf.Type,
			"object_types": cf.ObjectTypes,
			"required":     cf.Required,
		}
		if cf.Label != "" {
			payload["label"] = cf.Label
		}
		if cf.Description != "" {
			payload["description"] = cf.Description
		}

		if _, err := ensure(fr.client, "extras", "custom-fields", ensureSpec{
			subject:     cf,
			kind:        "custom field",
			name:        cf.Name,
			lookup:      map[string]interface{}{"name": cf.Name},
			renameField: "name",
			renameFrom:  nonEmpty(cf.RenameFrom),
			payload:     payload,
		}); err != nil {
			return err
		}
	}

	return nil
}

// ReconcileTags reconciles tag definitions
func (fr *FoundationReconciler) ReconcileTags(tags []*models.Tag) error {
	fr.logger.Info("Reconciling %d tags...", len(tags))

	if err := declaredOnce(fr.client, "tag", len(tags), func(i int) string { return tags[i].Slug },
		func(i int) string { return renamedSlug(tags[i].RenameFrom) }, func(i int) any { return tags[i] }); err != nil {
		return err
	}
	declared := declaredKeys{}
	for _, tag := range tags {
		declared.add(tag.Name, tag.Slug, renamedSlug(tag.RenameFrom))
	}
	for _, tag := range tags {
		if tag.Slug == constants.StateTagSlug {
			// The controller keeps its sync state in this tag's description;
			// applying a declared one would erase it on every run.
			fr.logger.Warning("Tag %s is the controller's own sync state tag and is not managed from YAML; remove it from definitions/extras", tag.Slug)
			continue
		}
		payload := map[string]interface{}{
			"name":        tag.Name,
			"slug":        tag.Slug,
			"color":       utils.NormalizeColor(tag.Color),
			"description": tag.Description,
		}

		if _, err := ensure(fr.client, "extras", "tags", ensureSpec{
			subject:     tag,
			kind:        "tag",
			name:        tag.Name,
			lookup:      map[string]interface{}{"slug": tag.Slug},
			renameField: "slug",
			renameFrom:  client.SlugifiedRename(tag.RenameFrom),
			secondary:   byName(tag.Name, tag.Slug, declared),
			payload:     payload,
			// Register so objects reconciled later in this run can carry a
			// tag defined in this same run.
			register: func(id int) {
				fr.client.Cache().Register("tags", id, tag.Slug, tag.Name)
			},
		}); err != nil {
			return err
		}
	}

	return nil
}

// defaultStatus returns NetBox's default status when a declaration leaves it
// unset. NetBox rejects an empty status with "This field may not be blank"
// rather than applying its own default, so an object whose YAML simply omits
// the field would fail the whole run.
func defaultStatus(status string) string {
	if status == "" {
		return "active"
	}
	return status
}
