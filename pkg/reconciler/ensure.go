// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// ensureSpec describes one object for ensure: the tail every simple reconcile
// loop shares once its payload is built. Payload building stays per-kind and
// explicit — only what happens after the payload exists is shared.
type ensureSpec struct {
	// kind is the human label for error wrapping, e.g. "site".
	kind string
	// name is the object's own identity, used in errors and rename logs.
	name string
	// lookup is the identity filter the object is found under.
	lookup map[string]interface{}
	// renameField is the identity field a declared rename_from refers to;
	// renameFrom is its previous value, nil when no rename is declared.
	renameField string
	renameFrom  interface{}
	payload     map[string]interface{}
	// subject is the declared object (the model the loader read) this is
	// done for; the plan records it, so that a reader of the plan can find
	// the declaration again.
	subject interface{}
	// tags are the object's declared tag slugs. ensure resolves them into the
	// payload; the managed tag is added by the client either way.
	tags []string
	// register, when set, is called with the applied object's ID (0 for an
	// object only planned in --dry-run) so the caller can seed the reference
	// cache for later phases. Registration differs per kind — global,
	// site-scoped, conditional — so a closure keeps ensure free of flags.
	register func(id int)
	// matched says matchObjects has decided which NetBox object this is: id
	// is its ID, or 0 for an object that is new. A new one is created
	// without a lookup (lookup then only names it in the plan): the match
	// has run the type's fallback already, and a second lookup could land
	// on an object another declaration owns. label names an object applied
	// by its ID in the log and the plan; "" names it by the payload's name.
	matched bool
	id      int
	label   string
}

// ensure is the shared tail of the simple reconcilers: rename-aware lookup,
// apply (or, for a matched type, apply by ID or create), cache registration, error wrapping with the object's name. It
// returns the applied object's ID, which is 0 for an object only planned in
// --dry-run.
func ensure(c *client.NetBoxClient, app, endpoint string, spec ensureSpec) (int, error) {
	if spec.subject != nil {
		previous := c.Recorder().SetSubject(spec.subject)
		defer c.Recorder().SetSubject(previous)
	}
	setTags(c, spec.payload, spec.tags, spec.kind, spec.name)
	var obj client.Object
	var err error
	switch {
	case spec.matched && spec.id > 0:
		obj, err = c.ApplyByID(app, endpoint, spec.id, spec.label, spec.payload)
	case spec.matched:
		obj, err = c.CreateNew(app, endpoint, spec.lookup, spec.payload)
	default:
		var lookup map[string]interface{}
		lookup, err = c.RenamedLookup(app, endpoint, spec.name, spec.lookup, spec.renameField, spec.renameFrom)
		if err != nil {
			return 0, err
		}
		obj, err = c.Apply(app, endpoint, lookup, spec.payload)
	}
	if err != nil {
		return 0, fmt.Errorf("failed to reconcile %s %s: %w", spec.kind, spec.name, err)
	}
	id := utils.GetIDFromObject(obj)
	if spec.register != nil {
		spec.register(id)
	}
	return id, nil
}

// reference names a required reference from one declared object to another,
// for resolveRef.
type reference struct {
	// app/endpoint is where the referenced object lives, e.g. dcim/sites;
	// cacheKind is its kind in the reference cache, e.g. "sites".
	app, endpoint string
	cacheKind     string
	// value is the declared reference: a slug, with a name accepted as
	// fallback.
	value string
	// kind labels the referenced object in the warning, e.g. "Site";
	// forKind/forName identify the referencing object, e.g. rack "R01".
	kind    string
	forKind string
	forName string
	// consumerApp/consumerEndpoint is the endpoint whose reconcile is marked
	// incomplete on a miss, which keeps pruning safe.
	consumerApp, consumerEndpoint string
}

// resolveRef resolves a required reference with one behavior everywhere: the
// run's reference cache first (it holds both the preloaded objects and
// everything registered earlier in this run, including objects only planned
// in --dry-run), then a live lookup by slug, then by name. On a miss it
// warns, marks the consuming endpoint's reconcile incomplete, and returns
// ok=false so the caller skips the object instead of failing the run.
func resolveRef(c *client.NetBoxClient, ref reference) (int, bool) {
	if id, ok := c.Cache().GetGlobalID(ref.cacheKind, ref.value); ok {
		return id, true
	}
	objs, err := c.Filter(ref.app, ref.endpoint, map[string]interface{}{"slug": ref.value})
	if err != nil || len(objs) == 0 {
		objs, err = c.Filter(ref.app, ref.endpoint, map[string]interface{}{"name": ref.value})
	}
	if err == nil && len(objs) > 0 {
		if id := utils.GetIDFromObject(objs[0]); id != 0 {
			return id, true
		}
	}
	c.Logger().Warning("%s %s not found for %s %s, skipping", ref.kind, ref.value, ref.forKind, ref.forName)
	c.MarkReconcileIncomplete(ref.consumerApp, ref.consumerEndpoint)
	return 0, false
}

// ensureManufacturer resolves a manufacturer by name, creating it on a miss:
// manufacturers are declared implicitly by the device types, module types and
// platforms that name them. A created manufacturer is registered so later
// objects in this same run reuse it instead of re-creating it, including in
// --dry-run.
func ensureManufacturer(c *client.NetBoxClient, name string) (int, error) {
	if id, ok := c.Cache().GetGlobalID("manufacturers", name); ok {
		return id, nil
	}
	slug := utils.Slugify(name)
	obj, err := c.Apply("dcim", "manufacturers",
		map[string]interface{}{"slug": slug},
		map[string]interface{}{"name": name, "slug": slug})
	if err != nil {
		return 0, fmt.Errorf("failed to create manufacturer %s: %w", name, err)
	}
	id := utils.GetIDFromObject(obj)
	c.Cache().Register("manufacturers", id, slug, name)
	return id, nil
}

// setTenant resolves an object's declared tenant into its payload, with one
// behavior for every kind that can belong to a tenant (sites, racks, devices,
// VRFs, VLANs, prefixes, clusters, VMs). A tenant is referenced by slug, with
// its name accepted as fallback, like every other reference.
//
// An object that declares no tenant gets no `tenant` field: the controller
// writes what the YAML declares and says nothing about anything else, so a
// tenant somebody assigned in the NetBox UI survives a sync.
//
// A tenant that cannot be resolved is left off with a warning instead of
// failing the object: define it in definitions/tenants and the next run sets
// it. A tenant only planned in this --dry-run (ID 0) is left off too, since
// there is no ID to send yet; that is logged, so the plan says where it
// differs from the apply.
func setTenant(c *client.NetBoxClient, payload map[string]interface{}, tenant, forKind, forName string) {
	if tenant == "" {
		return
	}
	id, ok := resolveTenant(c, tenant)
	if !ok {
		c.Logger().Warning("Tenant %s not found for %s %s, leaving unset (define it in definitions/tenants)", tenant, forKind, forName)
		return
	}
	if id == 0 {
		c.Logger().Info("Tenant %s for %s %s is only planned in this run; the apply sends it", tenant, forKind, forName)
		return
	}
	payload["tenant"] = id
}

// setPlatform resolves an object's declared platform into its payload. Like
// a tenant it is optional: an object that declares none gets no `platform`
// field, so one set in the NetBox UI survives a sync, and a platform that
// cannot be resolved is left off with a warning instead of failing the
// object.
func setPlatform(c *client.NetBoxClient, payload map[string]interface{}, platform, forKind, forName string) {
	if platform == "" {
		return
	}
	id, ok := c.Cache().GetGlobalID("platforms", platform)
	if !ok {
		for _, field := range []string{"slug", "name"} {
			objs, err := c.Filter("dcim", "platforms", map[string]interface{}{field: platform})
			if err == nil && len(objs) > 0 {
				if id = utils.GetIDFromObject(objs[0]); id != 0 {
					c.Cache().Register("platforms", id, platform)
					ok = true
					break
				}
			}
		}
	}
	if !ok {
		c.Logger().Warning("Platform %s not found for %s %s, leaving unset (define it in definitions/platforms)", platform, forKind, forName)
		return
	}
	if id == 0 {
		c.Logger().Info("Platform %s for %s %s is only planned in this run; the apply sends it", platform, forKind, forName)
		return
	}
	payload["platform"] = id
}

// lookupClusterID resolves a cluster by name: from the run's reference cache
// (which holds the clusters registered earlier in this run, with ID 0 for
// one only planned in --dry-run), else live.
func lookupClusterID(c *client.NetBoxClient, name string) (int, bool) {
	if id, ok := c.Cache().GetGlobalID("clusters", name); ok {
		return id, true
	}
	objs, err := c.Filter("virtualization", "clusters", map[string]interface{}{"name": name})
	if err != nil || len(objs) == 0 {
		return 0, false
	}
	id := utils.GetIDFromObject(objs[0])
	if id != 0 {
		c.Cache().Register("clusters", id, name)
	}
	return id, id != 0
}

// lookupClusterSiteID returns the site NetBox holds a cluster at, or 0 for a
// cluster without a site or one NetBox does not have. The reference cache
// knows a cluster's ID only, so this always asks NetBox.
func lookupClusterSiteID(c *client.NetBoxClient, name string) int {
	objs, err := c.Filter("virtualization", "clusters", map[string]interface{}{"name": name})
	if err != nil || len(objs) == 0 {
		return 0
	}
	return siteIDFromScope(objs[0])
}

// resolveTenant looks a tenant up in the run's reference cache, then live by
// slug and by name. ok is true for a tenant only planned in this --dry-run,
// with ID 0.
func resolveTenant(c *client.NetBoxClient, tenant string) (int, bool) {
	if id, ok := c.Cache().GetGlobalID("tenants", tenant); ok {
		return id, true
	}
	for _, field := range []string{"slug", "name"} {
		objs, err := c.Filter("tenancy", "tenants", map[string]interface{}{field: tenant})
		if err == nil && len(objs) > 0 {
			if id := utils.GetIDFromObject(objs[0]); id != 0 {
				c.Cache().Register("tenants", id, tenant)
				return id, true
			}
		}
	}
	return 0, false
}

// setTags resolves an object's declared tags into its payload as tag IDs. A tag
// is referenced by slug, with its name accepted as fallback, like every other
// reference. The client adds the managed tag on top, so the object ends up
// with exactly the declared tags plus `gitops`, and a tag removed from the
// YAML is removed from NetBox.
//
// An object that declares no tags gets no `tags` field here; the client still
// sends the managed tag alone.
//
// A tag that cannot be resolved is left off with a warning instead of failing
// the object: define it in definitions/extras and the next run adds it. A tag
// only planned in this --dry-run (ID 0) is left off too, since there is no ID
// to send yet; that is logged, so the plan says where it differs from the
// apply.
func setTags(c *client.NetBoxClient, payload map[string]interface{}, slugs []string, forKind, forName string) {
	if len(slugs) == 0 {
		return
	}
	ids := make([]int, 0, len(slugs))
	seen := make(map[int]bool, len(slugs))
	for _, slug := range slugs {
		id, ok := resolveTag(c, slug)
		if !ok {
			c.Logger().Warning("Tag %s not found for %s %s, leaving it off (define it in definitions/extras)", slug, forKind, forName)
			continue
		}
		if id == 0 {
			// Defined in this same --dry-run, so there is no ID to plan
			// with. The apply resolves it; say so, or the plan would
			// silently differ from what is sent.
			c.Logger().Info("Tag %s for %s %s is only planned in this run; the apply sends it", slug, forKind, forName)
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	payload["tags"] = ids
}

// resolveTag looks a tag up in the run's reference cache, then live by slug and
// by name. ok is true for a tag only planned in this --dry-run, with ID 0.
func resolveTag(c *client.NetBoxClient, slug string) (int, bool) {
	if id, ok := c.Cache().GetGlobalID("tags", slug); ok {
		return id, true
	}
	for _, field := range []string{"slug", "name"} {
		objs, err := c.Filter("extras", "tags", map[string]interface{}{field: slug})
		if err == nil && len(objs) > 0 {
			if id := utils.GetIDFromObject(objs[0]); id != 0 {
				c.Cache().Register("tags", id, slug)
				return id, true
			}
		}
	}
	return 0, false
}
