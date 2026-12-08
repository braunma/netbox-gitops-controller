// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"strings"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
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
	// secondary is the kind's second unique key (D12, G-GK), asked only
	// when lookup and rename_from found nothing; nil for a kind without one.
	secondary *secondaryKey
	// narrow, when set, picks among several objects the lookup found the
	// ones it means (a prefix without a VRF: the one in the global table).
	narrow func(found []client.Object) []client.Object
}

// secondaryKey is a second key NetBox keeps unique next to the one an object
// is looked up by: the name of a slug-keyed kind, the manufacturer and model
// of a device type. When the slug changed (in the YAML without rename_from,
// or in the GUI) the slug lookup misses while the object is still there under
// its name, and creating it again would collide with that name. Found by the
// secondary key, it is updated back to the YAML instead (D12).
type secondaryKey struct {
	// lookup is the filter of the second key, e.g. {"name": "Core"}.
	lookup map[string]interface{}
	// what names the key in the log and in errors, e.g. `name "Core"`.
	what string
	// claimedBy returns the other declaration of this run whose key the
	// candidate holds, "" for none. Such a candidate is not taken: it
	// belongs to that declaration, and taking it would swap two objects.
	claimedBy func(obj client.Object) string
	// inScope, when set, narrows both lookups to the declared scope (VLAN
	// groups: their slug and name are unique within a scope, not
	// globally). What the primary lookup finds outside the scope is still
	// taken when nothing is found inside it and no other declaration holds
	// it: the scope was changed, which an update moves as it always did.
	inScope func(obj client.Object) bool
}

// fallback turns a secondary key into the client's fallback for Apply.
func (k *secondaryKey) fallback(c *client.NetBoxClient, app, endpoint string, spec ensureSpec) client.Fallback {
	if k == nil {
		return client.Fallback{}
	}
	fb := client.Fallback{
		Miss: func([]client.Object) (client.Object, error) {
			return k.miss(c, app, endpoint, spec)
		},
	}
	if k.inScope != nil {
		fb.Select = func(found []client.Object) []client.Object {
			if in := filterObjects(found, k.inScope); len(in) > 0 {
				return in
			}
			// Outside the declared scope: the scope changed, unless the
			// object is another declaration's.
			return filterObjects(found, func(obj client.Object) bool { return k.claimedBy(obj) == "" })
		}
	}
	return fb
}

// miss runs the secondary lookup for an object the primary lookup did not
// find. It returns the one object to update, nil to create, or an error
// before anything is written for the object.
func (k *secondaryKey) miss(c *client.NetBoxClient, app, endpoint string, spec ensureSpec) (client.Object, error) {
	candidates, err := k.find(c, app, endpoint)
	if err != nil {
		return nil, fmt.Errorf("failed to look up %s %s by %s: %w", spec.kind, spec.name, k.what, err)
	}
	switch len(candidates) {
	case 0:
		return nil, nil
	case 1:
	default:
		return nil, fmt.Errorf("%s %s: no object has its slug %v, and %d objects have its %s, so it is unclear which one is meant;"+
			" nothing was changed for it. Correct the YAML or remove the duplicates in NetBox",
			spec.kind, spec.name, spec.lookup["slug"], len(candidates), k.what)
	}
	obj := candidates[0]
	slug := objectSlug(obj)
	if other := k.claimedBy(obj); other != "" {
		return nil, fmt.Errorf("%s %s: no object has its slug %v, and the one with its %s has the slug %q, which %s %s"+
			" declares; not taking it, nothing was changed for it. Correct the YAML, or use rename_from",
			spec.kind, spec.name, spec.lookup["slug"], k.what, slug, spec.kind, other)
	}
	if !constants.UntaggableEndpoints[endpoint] && !c.HasManagedTag(obj) {
		return nil, fmt.Errorf("%s %s: no object has its slug %v, and the one with its %s (slug %q) is not managed by this"+
			" tool (no %q tag); not taking it, nothing was changed for it. Declare it under its slug %q to adopt it,"+
			" or rename it in NetBox", spec.kind, spec.name, spec.lookup["slug"], k.what, slug, constants.ManagedTagSlug, slug)
	}
	c.Logger().Info("  ⟳ %s %s found by its %s (slug %q in NetBox); setting it back to the YAML", spec.kind, spec.name, k.what, slug)
	return obj, nil
}

// find runs the secondary lookup, narrowed to the declared scope.
func (k *secondaryKey) find(c *client.NetBoxClient, app, endpoint string) ([]client.Object, error) {
	if lookupUnresolved(k.lookup) {
		// Scoped by an object only planned in this run: nothing under it.
		return nil, nil
	}
	objs, err := c.Filter(app, endpoint, k.lookup)
	if err != nil {
		return nil, err
	}
	if k.inScope != nil {
		objs = filterObjects(objs, k.inScope)
	}
	return objs, nil
}

// lookupsSame compares two lookups by value.
func lookupsSame(a, b map[string]interface{}) bool {
	if len(a) != len(b) {
		return false
	}
	for key, av := range a {
		bv, ok := b[key]
		if !ok || fmt.Sprintf("%v", av) != fmt.Sprintf("%v", bv) {
			return false
		}
	}
	return true
}

// filterObjects returns the objects keep holds for.
func filterObjects(objs []client.Object, keep func(client.Object) bool) []client.Object {
	var out []client.Object
	for _, obj := range objs {
		if keep(obj) {
			out = append(out, obj)
		}
	}
	return out
}

// lookupUnresolved reports whether a lookup is scoped by a reference ID of 0,
// an object only planned in this --dry-run.
func lookupUnresolved(lookup map[string]interface{}) bool {
	for key, value := range lookup {
		if strings.HasSuffix(key, "_id") && fmt.Sprintf("%v", value) == "0" {
			return true
		}
	}
	return false
}

// declaredKeys collects, per key, the declaration of this run that holds it:
// its current slug and its rename_from. claimedByOther then tells a
// secondary candidate that belongs to another declaration.
type declaredKeys map[string]string

// add records the keys of one declaration; empty keys are skipped.
func (d declaredKeys) add(name string, keys ...string) {
	for _, key := range keys {
		if key != "" {
			if _, taken := d[key]; !taken {
				d[key] = name
			}
		}
	}
}

// claimedByOther returns the claimedBy of a secondary key whose candidate's
// key is keyOf(obj): the declaration holding that key, unless it is own.
func (d declaredKeys) claimedByOther(own string, keyOf func(client.Object) string) func(client.Object) string {
	return func(obj client.Object) string {
		key := keyOf(obj)
		if key == own {
			return ""
		}
		return d[key]
	}
}

// objectSlug is the slug of a NetBox object.
func objectSlug(obj client.Object) string {
	slug, _ := obj["slug"].(string)
	return slug
}

// byName is the secondary key of a kind whose slug and name NetBox both keep
// unique: the name. declared holds the slugs of this run's declarations of
// the kind; slug is the object's own.
func byName(name, slug string, declared declaredKeys) *secondaryKey {
	return &secondaryKey{
		lookup:    map[string]interface{}{"name": name},
		what:      fmt.Sprintf("name %q", name),
		claimedBy: declared.claimedByOther(slug, objectSlug),
	}
}

// declaredOnce stops a kind's reconcile before its first write when two
// declarations have one key, or a rename_from names the key another
// declaration has: the second would overwrite the first, or the two would
// swap their attributes. key and previous give declaration i's key and
// rename_from key ("" for none); origin the loaded object, for its file.
func declaredOnce(c *client.NetBoxClient, kind string, n int, key, previous func(int) string, origin func(int) any) error {
	where := func(i int) string {
		return key(i) + strings.TrimSuffix(" ("+c.Origin(origin(i))+")", " ()")
	}
	first := map[string]int{}
	var problems []string
	for i := 0; i < n; i++ {
		if j, twice := first[key(i)]; twice && key(i) != "" {
			problems = append(problems, fmt.Sprintf("%s and %s are declared under one key", where(j), where(i)))
		} else if key(i) != "" {
			first[key(i)] = i
		}
	}
	for i := 0; i < n; i++ {
		if prev := previous(i); prev != "" && prev != key(i) {
			if j, ok := first[prev]; ok {
				problems = append(problems, fmt.Sprintf("%s has rename_from %s, which %s declares: the two would swap", where(i), prev, where(j)))
			}
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s: %s; no %s was written. Remove or rename one of each pair, or rename in two commits",
			kind, strings.Join(problems, "; "), kind)
	}
	return nil
}

// byNameIn is byName for a kind whose name NetBox keeps unique only within
// a parent (a tenant within its group, a tenant group within its parent):
// the name is looked for among the objects whose field holds id (0: none).
func byNameIn(name, slug string, declared declaredKeys, field string, id int) *secondaryKey {
	key := byName(name, slug, declared)
	key.what += " in its " + field
	key.inScope = func(obj client.Object) bool { return utils.GetIDFromObject(obj[field]) == id }
	return key
}

// renamedSlug is the slug a declaration's rename_from names, for declaredKeys.
func renamedSlug(renameFrom string) string {
	if previous, ok := client.SlugifiedRename(renameFrom).(string); ok {
		return previous
	}
	return ""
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
		if !lookupsSame(lookup, spec.lookup) {
			// rename_from found the object under its previous key: applied
			// exactly as before, without the secondary key.
			obj, err = c.ApplyWith(app, endpoint, lookup, spec.payload, client.Fallback{Select: spec.narrow})
		} else {
			fb := spec.secondary.fallback(c, app, endpoint, spec)
			if fb.Select == nil {
				fb.Select = spec.narrow
			}
			obj, err = c.ApplyWith(app, endpoint, lookup, spec.payload, fb)
		}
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
	if id, ok := lookupRef(c, ref.cacheKind, ref.app, ref.endpoint, ref.value, "slug", "name"); ok {
		return id, true
	}
	c.Logger().Warning("%s %s not found for %s %s, skipping", ref.kind, ref.value, ref.forKind, ref.forName)
	c.MarkReconcileIncomplete(ref.consumerApp, ref.consumerEndpoint)
	return 0, false
}

// lookupRef resolves value among the objects of app/endpoint: from the run's
// reference names (cacheKind, none for ""), else by each of fields in turn,
// from the read store or NetBox. A hit found by a field is registered under
// value.
func lookupRef(c *client.NetBoxClient, cacheKind, app, endpoint, value string, fields ...string) (int, bool) {
	if id, ok := c.Cache().GetGlobalID(cacheKind, value); ok && cacheKind != "" {
		return id, true
	}
	for _, field := range fields {
		objs, err := c.Filter(app, endpoint, map[string]interface{}{field: value})
		if id := 0; err == nil && len(objs) > 0 {
			if id = utils.GetIDFromObject(objs[0]); id != 0 && cacheKind != "" {
				c.Cache().Register(cacheKind, id, value)
			}
			return id, id != 0
		}
	}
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
	id, ok := lookupRef(c, "platforms", "dcim", "platforms", platform, "slug", "name")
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
	return lookupRef(c, "clusters", "virtualization", "clusters", name, "name")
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
	return lookupRef(c, "tenants", "tenancy", "tenants", tenant, "slug", "name")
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
	return lookupRef(c, "tags", "extras", "tags", slug, "slug", "name")
}
