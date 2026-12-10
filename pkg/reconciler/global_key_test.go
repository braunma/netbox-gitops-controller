// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// Work order 11 (G-GK): a slug-keyed kind is found by its second unique key
// (its name; a device type's manufacturer and model) when its slug changed
// in the YAML without rename_from or in the GUI.

// slugDecl is one declaration of a slug-keyed kind in these tests.
type slugDecl struct {
	name, slug, renameFrom string
}

// slugKind is one slug-keyed kind wired to the secondary key.
type slugKind struct {
	label         string
	app, endpoint string
	// nameField is the field the secondary key reads: "name", or "model"
	// for device types.
	nameField string
	// untaggable kinds (tags) carry no managed tag.
	untaggable bool
	// seedFields are fields a seeded object needs besides name and slug.
	seedFields func(f *fakeNetBox, c *client.NetBoxClient) client.Object
	apply      func(c *client.NetBoxClient, decls []slugDecl) error
}

func slugKinds() []slugKind {
	none := func(*fakeNetBox, *client.NetBoxClient) client.Object { return client.Object{} }
	return []slugKind{
		{label: "site", app: "dcim", endpoint: "sites", nameField: "name", seedFields: none,
			apply: func(c *client.NetBoxClient, decls []slugDecl) error {
				var out []*models.Site
				for _, d := range decls {
					out = append(out, &models.Site{Name: d.name, Slug: d.slug, RenameFrom: d.renameFrom})
				}
				return NewFoundationReconciler(c).ReconcileSites(out)
			}},
		{label: "role", app: "dcim", endpoint: "device-roles", nameField: "name", seedFields: none,
			apply: func(c *client.NetBoxClient, decls []slugDecl) error {
				var out []*models.Role
				for _, d := range decls {
					out = append(out, &models.Role{Name: d.name, Slug: d.slug, Color: "ff0000", RenameFrom: d.renameFrom})
				}
				return NewFoundationReconciler(c).ReconcileRoles(out)
			}},
		{label: "platform", app: "dcim", endpoint: "platforms", nameField: "name", seedFields: none,
			apply: func(c *client.NetBoxClient, decls []slugDecl) error {
				var out []*models.Platform
				for _, d := range decls {
					out = append(out, &models.Platform{Name: d.name, Slug: d.slug, RenameFrom: d.renameFrom})
				}
				return NewFoundationReconciler(c).ReconcilePlatforms(out)
			}},
		{label: "tenant group", app: "tenancy", endpoint: "tenant-groups", nameField: "name", seedFields: none,
			apply: func(c *client.NetBoxClient, decls []slugDecl) error {
				var out []*models.TenantGroup
				for _, d := range decls {
					out = append(out, &models.TenantGroup{Name: d.name, Slug: d.slug, RenameFrom: d.renameFrom})
				}
				return NewFoundationReconciler(c).ReconcileTenantGroups(out)
			}},
		{label: "tenant", app: "tenancy", endpoint: "tenants", nameField: "name", seedFields: none,
			apply: func(c *client.NetBoxClient, decls []slugDecl) error {
				var out []*models.Tenant
				for _, d := range decls {
					out = append(out, &models.Tenant{Name: d.name, Slug: d.slug, RenameFrom: d.renameFrom})
				}
				return NewFoundationReconciler(c).ReconcileTenants(out)
			}},
		{label: "tag", app: "extras", endpoint: "tags", nameField: "name", untaggable: true, seedFields: none,
			apply: func(c *client.NetBoxClient, decls []slugDecl) error {
				var out []*models.Tag
				for _, d := range decls {
					out = append(out, &models.Tag{Name: d.name, Slug: d.slug, Color: "00ff00", RenameFrom: d.renameFrom})
				}
				return NewFoundationReconciler(c).ReconcileTags(out)
			}},
		{label: "cluster type", app: "virtualization", endpoint: "cluster-types", nameField: "name", seedFields: none,
			apply: func(c *client.NetBoxClient, decls []slugDecl) error {
				var out []*models.ClusterType
				for _, d := range decls {
					out = append(out, &models.ClusterType{Name: d.name, Slug: d.slug, RenameFrom: d.renameFrom})
				}
				return NewVirtualizationReconciler(c).ReconcileClusterTypes(out)
			}},
		{label: "cluster group", app: "virtualization", endpoint: "cluster-groups", nameField: "name", seedFields: none,
			apply: func(c *client.NetBoxClient, decls []slugDecl) error {
				var out []*models.ClusterGroup
				for _, d := range decls {
					out = append(out, &models.ClusterGroup{Name: d.name, Slug: d.slug, RenameFrom: d.renameFrom})
				}
				return NewVirtualizationReconciler(c).ReconcileClusterGroups(out)
			}},
		{label: "RIR", app: "ipam", endpoint: "rirs", nameField: "name", seedFields: none,
			apply: func(c *client.NetBoxClient, decls []slugDecl) error {
				var out []*models.RIR
				for _, d := range decls {
					out = append(out, &models.RIR{Name: d.name, Slug: d.slug, RenameFrom: d.renameFrom})
				}
				return NewNetworkReconciler(c).ReconcileRIRs(out)
			}},
		{label: "device type", app: "dcim", endpoint: "device-types", nameField: "model",
			seedFields: func(f *fakeNetBox, c *client.NetBoxClient) client.Object {
				return client.Object{"manufacturer": map[string]interface{}{"id": testManufacturerID(f, c)}}
			},
			apply: func(c *client.NetBoxClient, decls []slugDecl) error {
				var out []*models.DeviceType
				for _, d := range decls {
					out = append(out, &models.DeviceType{Model: d.name, Slug: d.slug, Manufacturer: "Acme", UHeight: 1, RenameFrom: d.renameFrom})
				}
				return NewDeviceTypeReconciler(c).ReconcileDeviceTypes(out)
			}},
	}
}

// testManufacturerID returns the ID of manufacturer Acme, seeding it once
// (managed, as a run leaves it).
func testManufacturerID(f *fakeNetBox, c *client.NetBoxClient) int {
	for _, m := range f.objects("dcim", "manufacturers") {
		if m["slug"] == "acme" {
			return utils.GetIDFromObject(m)
		}
	}
	return utils.GetIDFromObject(f.seed("dcim", "manufacturers", client.Object{"name": "Acme", "slug": "acme",
		"tags": []interface{}{map[string]interface{}{"id": c.ManagedTagID(), "slug": constants.ManagedTagSlug}}}))
}

// seedSlugObject seeds an object of the kind, managed or not, and returns its ID.
func seedSlugObject(f *fakeNetBox, c *client.NetBoxClient, k slugKind, name, slug string, managed bool) int {
	obj := k.seedFields(f, c)
	obj[k.nameField] = name
	obj["slug"] = slug
	if managed && !k.untaggable {
		obj["tags"] = []interface{}{map[string]interface{}{"id": c.ManagedTagID(), "slug": constants.ManagedTagSlug}}
	}
	return utils.GetIDFromObject(f.seed(k.app, k.endpoint, obj))
}

// stored returns the object of the kind with the given ID.
func storedObject(t *testing.T, f *fakeNetBox, app, endpoint string, id int) client.Object {
	t.Helper()
	for _, obj := range f.objects(app, endpoint) {
		if utils.GetIDFromObject(obj) == id {
			return obj
		}
	}
	t.Fatalf("%s/%s %d is not in NetBox", app, endpoint, id)
	return nil
}

// ownObjects returns the objects of the kind except the managed tag itself.
func ownObjects(f *fakeNetBox, k slugKind) []client.Object {
	var out []client.Object
	for _, obj := range f.objects(k.app, k.endpoint) {
		if obj["slug"] != constants.ManagedTagSlug {
			out = append(out, obj)
		}
	}
	return out
}

// createOne applies one declaration and returns the ID of the object created.
func createOne(t *testing.T, f *fakeNetBox, c *client.NetBoxClient, k slugKind, d slugDecl) int {
	t.Helper()
	if err := k.apply(c, []slugDecl{d}); err != nil {
		t.Fatalf("first run: %v", err)
	}
	objs := ownObjects(f, k)
	if len(objs) != 1 {
		t.Fatalf("first run: %d %ss in NetBox, want 1", len(objs), k.label)
	}
	f.resetMutations()
	return utils.GetIDFromObject(objs[0])
}

// requireOnePatch checks that the run sent one PATCH, to the object, with body.
func requireOnePatch(t *testing.T, f *fakeNetBox, k slugKind, id int, body map[string]interface{}) {
	t.Helper()
	muts := f.requireMutationCount(t, 1)
	if want := fmt.Sprintf("/api/%s/%s/%d/", k.app, k.endpoint, id); muts[0].method != "PATCH" || muts[0].path != want {
		t.Fatalf("got %s %s, want PATCH %s", muts[0].method, muts[0].path, want)
	}
	if !reflect.DeepEqual(muts[0].body, body) {
		t.Errorf("PATCH body = %v, want %v", muts[0].body, body)
	}
}

// requireSecondRunUnchanged applies the declarations again: nothing is written.
func requireSecondRunUnchanged(t *testing.T, f *fakeNetBox, c *client.NetBoxClient, k slugKind, decls []slugDecl) {
	t.Helper()
	f.resetMutations()
	if err := k.apply(c, decls); err != nil {
		t.Fatalf("second run: %v", err)
	}
	f.requireMutationCount(t, 0)
}

func TestGlobalKeySlugChangedInYAMLIsUpdatedNotCreated(t *testing.T) {
	for _, k := range slugKinds() {
		t.Run(k.label, func(t *testing.T) {
			f, c := newFakeNetBox(t)
			id := createOne(t, f, c, k, slugDecl{name: "Core", slug: "core"})

			decls := []slugDecl{{name: "Core", slug: "core-new"}}
			if err := k.apply(c, decls); err != nil {
				t.Fatalf("slug changed: %v", err)
			}
			requireOnePatch(t, f, k, id, map[string]interface{}{"slug": "core-new"})
			if n := len(ownObjects(f, k)); n != 1 {
				t.Errorf("%d %ss in NetBox, want 1", n, k.label)
			}
			requireSecondRunUnchanged(t, f, c, k, decls)
		})
	}
}

func TestGlobalKeySlugEditedInGUIIsReverted(t *testing.T) {
	for _, k := range slugKinds() {
		t.Run(k.label, func(t *testing.T) {
			f, c := newFakeNetBox(t)
			decls := []slugDecl{{name: "Core", slug: "core"}}
			id := createOne(t, f, c, k, decls[0])
			storedObject(t, f, k.app, k.endpoint, id)["slug"] = "edited-in-gui"

			if err := k.apply(c, decls); err != nil {
				t.Fatalf("after the GUI edit: %v", err)
			}
			requireOnePatch(t, f, k, id, map[string]interface{}{"slug": "core"})
			requireSecondRunUnchanged(t, f, c, k, decls)
		})
	}
}

func TestGlobalKeyNameEditedInGUIIsReverted(t *testing.T) {
	for _, k := range slugKinds() {
		t.Run(k.label, func(t *testing.T) {
			f, c := newFakeNetBox(t)
			decls := []slugDecl{{name: "Core", slug: "core"}}
			id := createOne(t, f, c, k, decls[0])
			storedObject(t, f, k.app, k.endpoint, id)[k.nameField] = "Edited in GUI"

			if err := k.apply(c, decls); err != nil {
				t.Fatalf("after the GUI edit: %v", err)
			}
			requireOnePatch(t, f, k, id, map[string]interface{}{k.nameField: "Core"})
			requireSecondRunUnchanged(t, f, c, k, decls)
		})
	}
}

func TestGlobalKeyTwoNameHitsStopBeforeAnyWrite(t *testing.T) {
	for _, k := range slugKinds() {
		t.Run(k.label, func(t *testing.T) {
			f, c := newFakeNetBox(t)
			seedSlugObject(f, c, k, "Core", "core-a", true)
			seedSlugObject(f, c, k, "Core", "core-b", true)
			f.resetMutations()

			err := k.apply(c, []slugDecl{{name: "Core", slug: "core"}})
			if err == nil || !strings.Contains(err.Error(), "unclear which one is meant") {
				t.Fatalf("err = %v, want the ambiguity error", err)
			}
			f.requireMutationCount(t, 0)
		})
	}
}

func TestGlobalKeyCandidateWithAnotherDeclarationsSlugIsNotTaken(t *testing.T) {
	for _, k := range slugKinds() {
		t.Run(k.label, func(t *testing.T) {
			f, c := newFakeNetBox(t)
			// The object named Core holds the slug the second declaration
			// declares: taking it for the first would swap the two.
			seedSlugObject(f, c, k, "Core", "edge", true)
			f.resetMutations()

			err := k.apply(c, []slugDecl{{name: "Core", slug: "core"}, {name: "Edge", slug: "edge"}})
			if err == nil || !strings.Contains(err.Error(), "declares; not taking it") {
				t.Fatalf("err = %v, want the claimed-candidate error", err)
			}
			f.requireMutationCount(t, 0)
		})
	}
}

func TestGlobalKeyCandidateWithAnotherDeclarationsRenameFromIsNotTaken(t *testing.T) {
	k := slugKinds()[0] // sites
	f, c := newFakeNetBox(t)
	seedSlugObject(f, c, k, "Core", "old-edge", true)
	f.resetMutations()

	err := k.apply(c, []slugDecl{{name: "Core", slug: "core"}, {name: "Edge", slug: "edge", renameFrom: "old-edge"}})
	if err == nil || !strings.Contains(err.Error(), "declares; not taking it") {
		t.Fatalf("err = %v, want the claimed-candidate error", err)
	}
	f.requireMutationCount(t, 0)
}

func TestGlobalKeyUnmanagedCandidateIsNotTaken(t *testing.T) {
	for _, k := range slugKinds() {
		if k.untaggable {
			continue
		}
		t.Run(k.label, func(t *testing.T) {
			f, c := newFakeNetBox(t)
			seedSlugObject(f, c, k, "Core", "core-by-hand", false)
			f.resetMutations()

			err := k.apply(c, []slugDecl{{name: "Core", slug: "core"}})
			if err == nil || !strings.Contains(err.Error(), "is not managed by this tool") {
				t.Fatalf("err = %v, want the unmanaged-candidate error", err)
			}
			f.requireMutationCount(t, 0)
		})
	}
}

// Tags carry no managed tag, so a tag found by its name is taken like one
// found by rename_from.
func TestGlobalKeyTagFoundByNameWithoutManagedTag(t *testing.T) {
	var k slugKind
	for _, kind := range slugKinds() {
		if kind.endpoint == "tags" {
			k = kind
		}
	}
	f, c := newFakeNetBox(t)
	id := seedSlugObject(f, c, k, "Core", "core-by-hand", false)
	f.resetMutations()

	decls := []slugDecl{{name: "Core", slug: "core"}}
	if err := k.apply(c, decls); err != nil {
		t.Fatalf("apply: %v", err)
	}
	muts := f.requireMutationCount(t, 1)
	if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("/api/extras/tags/%d/", id) || muts[0].body["slug"] != "core" {
		t.Fatalf("got %s %s %v, want the tag's slug set back", muts[0].method, muts[0].path, muts[0].body)
	}
	requireSecondRunUnchanged(t, f, c, k, decls)
}

// A converged run asks NetBox exactly what it asked before the secondary key
// existed: one slug lookup per declaration, never the secondary lookup.
func TestGlobalKeyConvergedRunMakesNoAdditionalRequest(t *testing.T) {
	for _, k := range slugKinds() {
		t.Run(k.label, func(t *testing.T) {
			f, c := newFakeNetBox(t)
			decls := []slugDecl{{name: "Core", slug: "core"}, {name: "Edge", slug: "edge"}, {name: "Access", slug: "access"}}
			if err := k.apply(c, decls); err != nil {
				t.Fatalf("first run: %v", err)
			}
			f.resetMutations()
			before := c.RequestCount()
			if err := k.apply(c, decls); err != nil {
				t.Fatalf("converged run: %v", err)
			}
			f.requireMutationCount(t, 0)
			path := fmt.Sprintf("/api/%s/%s/", k.app, k.endpoint)
			queries := f.listQueries(path)
			if len(queries) != len(decls) {
				t.Errorf("%d lookups of %s, want one per declaration: %v", len(queries), path, queries)
			}
			for _, q := range queries {
				values, _ := url.ParseQuery(q)
				if values.Get("slug") == "" || values.Get(k.nameField) != "" {
					t.Errorf("lookup %q, want a slug lookup only", q)
				}
			}
			if k.endpoint != "device-types" {
				// A device type also reads its component templates.
				if got := c.RequestCount() - before; got != int64(len(decls)) {
					t.Errorf("converged run made %d requests, want %d (one slug lookup each)", got, len(decls))
				}
			}
		})
	}
}

// rename_from is asked before the secondary key and works as before.
func TestGlobalKeyRenameFromStillRenames(t *testing.T) {
	for _, k := range slugKinds() {
		t.Run(k.label, func(t *testing.T) {
			f, c := newFakeNetBox(t)
			id := createOne(t, f, c, k, slugDecl{name: "Core", slug: "core"})

			decls := []slugDecl{{name: "Core Two", slug: "core-two", renameFrom: "core"}}
			if err := k.apply(c, decls); err != nil {
				t.Fatalf("rename: %v", err)
			}
			requireOnePatch(t, f, k, id, map[string]interface{}{"slug": "core-two", k.nameField: "Core Two"})
			for _, q := range f.listQueries(fmt.Sprintf("/api/%s/%s/", k.app, k.endpoint)) {
				if values, _ := url.ParseQuery(q); values.Get(k.nameField) != "" {
					t.Errorf("lookup %q: the secondary key was asked although rename_from found the object", q)
				}
			}
			requireSecondRunUnchanged(t, f, c, k, decls)
		})
	}
}

// A secondary hit in --dry-run is planned as an update of that object.
func TestGlobalKeySecondaryHitIsPlannedInDryRun(t *testing.T) {
	k := slugKinds()[0] // sites
	f, c := newFakeNetBox(t)
	id := seedSlugObject(f, c, k, "Core", "core-old", true)
	f.resetMutations()
	c.SetDryRun(true)

	if err := k.apply(c, []slugDecl{{name: "Core", slug: "core"}}); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	f.requireMutationCount(t, 0)
	var planned bool
	for _, r := range c.Recorder().Changes() {
		if r.Endpoint != "sites" {
			continue // the managed tag, planned by NewClient
		}
		if r.Action == client.ActionCreate {
			t.Errorf("dry-run plans a create: %+v", r)
		}
		if r.Action == client.ActionUpdate && r.ID == id && r.Fields["slug"] == "core" {
			planned = true
		}
	}
	if !planned {
		t.Errorf("dry-run did not plan the slug update of site %d: %+v", id, c.Recorder().Changes())
	}
}

// --- VLAN groups: key scope + slug, secondary scope + name ---

type vlanGroupFixture struct {
	f            *fakeNetBox
	c            *client.NetBoxClient
	siteA, siteB int
}

func newVLANGroupFixture(t *testing.T) *vlanGroupFixture {
	f, c := newFakeNetBox(t)
	m := &vlanGroupFixture{f: f, c: c}
	m.siteA = utils.GetIDFromObject(f.seed("dcim", "sites", client.Object{"name": "Site A", "slug": "site-a"}))
	m.siteB = utils.GetIDFromObject(f.seed("dcim", "sites", client.Object{"name": "Site B", "slug": "site-b"}))
	c.Cache().Register("sites", m.siteA, "site-a")
	c.Cache().Register("sites", m.siteB, "site-b")
	return m
}

func (m *vlanGroupFixture) apply(groups ...*models.VLANGroup) error {
	return NewNetworkReconciler(m.c).ReconcileVLANGroups(groups)
}

func (m *vlanGroupFixture) seed(name, slug string, siteID int, managed bool) int {
	obj := client.Object{"name": name, "slug": slug}
	if siteID != 0 {
		obj["scope_type"] = siteScopeType
		obj["scope_id"] = siteID
	}
	if managed {
		obj["tags"] = []interface{}{map[string]interface{}{"id": m.c.ManagedTagID(), "slug": constants.ManagedTagSlug}}
	}
	return utils.GetIDFromObject(m.f.seed("ipam", "vlan-groups", obj))
}

func (m *vlanGroupFixture) secondRunUnchanged(t *testing.T, groups ...*models.VLANGroup) {
	t.Helper()
	m.f.resetMutations()
	if err := m.apply(groups...); err != nil {
		t.Fatalf("second run: %v", err)
	}
	m.f.requireMutationCount(t, 0)
}

func vlanGroupAt(name, slug, site string) *models.VLANGroup {
	return &models.VLANGroup{Name: name, Slug: slug, SiteSlug: site}
}

func TestVLANGroupSameSlugInTwoScopesIsTwoGroups(t *testing.T) {
	m := newVLANGroupFixture(t)
	groups := []*models.VLANGroup{vlanGroupAt("Core", "core", "site-a"), vlanGroupAt("Core", "core", "site-b"), vlanGroupAt("Core", "core", "")}
	if err := m.apply(groups...); err != nil {
		t.Fatalf("first run: %v", err)
	}
	muts := m.f.requireMutationCount(t, 3)
	for _, mut := range muts {
		if mut.method != "POST" {
			t.Errorf("got %s %s, want three creates", mut.method, mut.path)
		}
	}
	scopes := map[string]bool{}
	for _, g := range m.f.objects("ipam", "vlan-groups") {
		scopes[vlanGroupScope(g)] = true
	}
	if len(scopes) != 3 {
		t.Errorf("groups in scopes %v, want one at each site and one global", scopes)
	}
	m.secondRunUnchanged(t, groups...)
}

func TestVLANGroupSlugChangedInYAMLIsUpdatedNotCreated(t *testing.T) {
	m := newVLANGroupFixture(t)
	id := m.seed("Core", "core", m.siteA, true)
	m.seed("Core", "core-b", m.siteB, true) // the same name at another site
	m.f.resetMutations()

	group := vlanGroupAt("Core", "core-new", "site-a")
	if err := m.apply(group); err != nil {
		t.Fatalf("slug changed: %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("/api/ipam/vlan-groups/%d/", id) || muts[0].body["slug"] != "core-new" {
		t.Fatalf("got %s %s %v, want the slug of group %d updated", muts[0].method, muts[0].path, muts[0].body, id)
	}
	m.secondRunUnchanged(t, group)
}

func TestVLANGroupSlugEditedInGUIIsReverted(t *testing.T) {
	m := newVLANGroupFixture(t)
	group := vlanGroupAt("Core", "core", "site-a")
	if err := m.apply(group); err != nil {
		t.Fatalf("first run: %v", err)
	}
	g := m.f.objects("ipam", "vlan-groups")[0]
	g["slug"] = "edited-in-gui"
	m.f.resetMutations()

	if err := m.apply(group); err != nil {
		t.Fatalf("after the GUI edit: %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if !reflect.DeepEqual(muts[0].body, map[string]interface{}{"slug": "core"}) {
		t.Errorf("PATCH body = %v, want the slug set back", muts[0].body)
	}
	m.secondRunUnchanged(t, group)
}

func TestVLANGroupNameEditedInGUIIsReverted(t *testing.T) {
	m := newVLANGroupFixture(t)
	group := vlanGroupAt("Core", "core", "site-a")
	if err := m.apply(group); err != nil {
		t.Fatalf("first run: %v", err)
	}
	m.f.objects("ipam", "vlan-groups")[0]["name"] = "Edited in GUI"
	m.f.resetMutations()

	if err := m.apply(group); err != nil {
		t.Fatalf("after the GUI edit: %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if !reflect.DeepEqual(muts[0].body, map[string]interface{}{"name": "Core"}) {
		t.Errorf("PATCH body = %v, want the name set back", muts[0].body)
	}
	m.secondRunUnchanged(t, group)
}

// Moving a group to another site in the YAML updates it, as it did when the
// group was looked up by its slug alone.
func TestVLANGroupScopeChangedInYAMLMovesTheGroup(t *testing.T) {
	m := newVLANGroupFixture(t)
	id := m.seed("Core", "core", m.siteA, true)
	m.f.resetMutations()

	group := vlanGroupAt("Core", "core", "site-b")
	if err := m.apply(group); err != nil {
		t.Fatalf("scope changed: %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("/api/ipam/vlan-groups/%d/", id) {
		t.Fatalf("got %s %s, want group %d moved", muts[0].method, muts[0].path, id)
	}
	if got := utils.GetIDFromObject(muts[0].body["scope_id"]); got != m.siteB {
		t.Errorf("PATCH body = %v, want scope_id %d", muts[0].body, m.siteB)
	}
	m.secondRunUnchanged(t, group)
}

func TestVLANGroupTwoNameHitsInScopeStopBeforeAnyWrite(t *testing.T) {
	m := newVLANGroupFixture(t)
	m.seed("Core", "core-a", m.siteA, true)
	m.seed("Core", "core-b", m.siteA, true)
	m.f.resetMutations()

	err := m.apply(vlanGroupAt("Core", "core", "site-a"))
	if err == nil || !strings.Contains(err.Error(), "unclear which one is meant") {
		t.Fatalf("err = %v, want the ambiguity error", err)
	}
	m.f.requireMutationCount(t, 0)
}

func TestVLANGroupCandidateWithAnotherDeclarationsSlugIsNotTaken(t *testing.T) {
	m := newVLANGroupFixture(t)
	m.seed("Core", "edge", m.siteA, true)
	m.f.resetMutations()

	err := m.apply(vlanGroupAt("Core", "core", "site-a"), vlanGroupAt("Edge", "edge", "site-a"))
	if err == nil || !strings.Contains(err.Error(), "declares; not taking it") {
		t.Fatalf("err = %v, want the claimed-candidate error", err)
	}
	m.f.requireMutationCount(t, 0)
}

func TestVLANGroupConvergedRunMakesNoAdditionalRequest(t *testing.T) {
	m := newVLANGroupFixture(t)
	groups := []*models.VLANGroup{vlanGroupAt("Core", "core", "site-a"), vlanGroupAt("Core", "core", "site-b"), vlanGroupAt("Edge", "edge", "")}
	if err := m.apply(groups...); err != nil {
		t.Fatalf("first run: %v", err)
	}
	m.f.resetMutations()
	before := m.c.RequestCount()
	if err := m.apply(groups...); err != nil {
		t.Fatalf("converged run: %v", err)
	}
	m.f.requireMutationCount(t, 0)
	if got := m.c.RequestCount() - before; got != int64(len(groups)) {
		t.Errorf("converged run made %d requests, want %d (one slug lookup each): %v",
			got, len(groups), m.f.listQueries("/api/ipam/vlan-groups/"))
	}
}

// NetBox keeps a tenant's name unique within its group, not globally: a new
// tenant whose name a tenant of another group has is created, not refused
// for that one's sake. Within one group the name is still the second key.
func TestTenantNameIsAKeyWithinItsGroupOnly(t *testing.T) {
	f, c := newFakeNetBox(t)
	fr := NewFoundationReconciler(c)
	groups := []*models.TenantGroup{{Name: "A", Slug: "a"}, {Name: "B", Slug: "b"}}
	opsA := &models.Tenant{Name: "Ops", Slug: "ops-a", GroupSlug: "a"}
	if err := fr.ReconcileTenantGroups(groups); err != nil {
		t.Fatal(err)
	}
	if err := fr.ReconcileTenants([]*models.Tenant{opsA}); err != nil {
		t.Fatal(err)
	}
	f.resetMutations()

	if err := fr.ReconcileTenants([]*models.Tenant{opsA, {Name: "Ops", Slug: "ops-b", GroupSlug: "b"}}); err != nil {
		t.Fatalf("a tenant of the name in another group: %v", err)
	}
	if muts := f.requireMutationCount(t, 1); muts[0].method != "POST" || muts[0].body["slug"] != "ops-b" {
		t.Fatalf("expected ops-b to be created, got %+v", muts[0])
	}
	if n := len(f.objects("tenancy", "tenants")); n != 2 {
		t.Errorf("%d tenants, want 2", n)
	}

	// The same name in the same group under another slug is the same tenant
	// (or another declaration's): it is not created beside it.
	err := fr.ReconcileTenants([]*models.Tenant{opsA, {Name: "Ops", Slug: "ops-a2", GroupSlug: "a"}})
	if err == nil || !strings.Contains(err.Error(), "not taking it") {
		t.Fatalf("err = %v, want the claimed-candidate error within one group", err)
	}
}
