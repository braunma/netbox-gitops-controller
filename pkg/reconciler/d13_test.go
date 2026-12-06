// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/changeset"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/export"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// removedByCommit is the PruneDecision of a run in which a commit removed
// every undeclared object: what Prune did with each of them before D13.
func removedByCommit(app, endpoint string, managed []client.Object) func(client.Object) (string, string) {
	return func(client.Object) (string, string) { return "", "" }
}

// genericTypes maps the content types of the generic references the keys
// read to their endpoints.
var genericTypes = map[string]string{
	"dcim.site": "dcim/sites", "dcim.device": "dcim/devices", "dcim.interface": "dcim/interfaces",
	"dcim.frontport": "dcim/front-ports", "dcim.rearport": "dcim/rear-ports",
	"virtualization.virtualmachine": "virtualization/virtual-machines",
	"virtualization.vminterface":    "virtualization/interfaces",
}

// nested renders a stored object the way NetBox returns it: references
// nested (depth levels deep, generic ones and cable ends included) and a
// reference the payload left out as null. The fake stores what was sent.
func (f *fakeNetBox) nested(kind string, o client.Object, depth int) client.Object {
	out := client.Object{}
	for k, v := range o {
		out[k] = v
	}
	for _, k := range []string{"vrf", "site", "group", "scope_type"} {
		if _, ok := out[k]; !ok {
			out[k] = nil
		}
	}
	lookup := func(target string, id interface{}) interface{} {
		app, ep, _ := strings.Cut(target, "/")
		for _, x := range f.objects(app, ep) {
			if utils.GetIDFromObject(x["id"]) == utils.GetIDFromObject(id) && depth > 0 {
				return map[string]interface{}(f.nested(target, x, depth-1))
			}
		}
		return id
	}
	for k, v := range o {
		if utils.GetIDFromObject(v) != 0 && !isMap(v) {
			if target, _ := client.ReferenceField(kind, k); target != "" {
				out[k] = lookup(target, v)
			}
		}
		if base, ok := strings.CutSuffix(k, "_id"); ok && genericTypes[toString(o[base+"_type"])] != "" {
			if base == "parent_object" {
				base = "parent"
			}
			out[base] = lookup(genericTypes[toString(o[strings.TrimSuffix(k, "_id")+"_type"])], v)
		}
		if ends, ok := v.([]interface{}); ok && strings.HasSuffix(k, "_terminations") {
			var rendered []interface{}
			for _, e := range ends {
				end, _ := e.(map[string]interface{})
				r := map[string]interface{}{}
				for ek, ev := range end {
					r[ek] = ev
				}
				r["object"] = lookup(genericTypes[toString(end["object_type"])], end["object_id"])
				rendered = append(rendered, r)
			}
			out[k] = rendered
		}
	}
	return out
}

func isMap(v interface{}) bool { _, ok := v.(map[string]interface{}); return ok }

// asNetBox lets a decision see the objects as NetBox returns them.
func (f *fakeNetBox) asNetBox(decide client.PruneDecision) client.PruneDecision {
	return func(app, endpoint string, managed []client.Object) func(client.Object) (string, string) {
		kind := app + "/" + endpoint
		var shown []client.Object
		for _, o := range managed {
			shown = append(shown, f.nested(kind, o, 2))
		}
		d := decide(app, endpoint, shown)
		return func(o client.Object) (string, string) { return d(f.nested(kind, o, 2)) }
	}
}

// exportedInstance is the hand-made instance exported to YAML and loaded
// back: a declaration of every kind the export knows.
func exportedInstance(t *testing.T) loader.Dataset {
	t.Helper()
	src, sc := newFakeNetBox(t)
	seedHandMadeInstance(src)
	res, err := export.Export(sc, export.Options{})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for _, file := range res.Files {
		p := filepath.Join(root, file.Path)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, file.Data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := loader.NewDataLoader(root, utils.NewLogger(false)).LoadDataset(loader.DatasetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// The key round trip: every object a declaration makes in NetBox, read back
// as NetBox returns it, has the key Compare gives the declaration in Gone,
// and no two objects share one. Every kind with a key function must be
// declared here, so a new one cannot go without this check; a cable at a
// removed device counts as removed.
func TestPruneKeysRoundTrip(t *testing.T) {
	ds := exportedInstance(t)
	ds.ClusterGroups = append(ds.ClusterGroups, &models.ClusterGroup{Name: "Edge", Slug: "edge"})
	// The export leaves template ports to the device type; declare a pair.
	pp := ds.Devices[len(ds.Devices)-1]
	pp.RearPorts = append(pp.RearPorts, models.RearPortConfig{Name: "R9", Type: "8p8c", Positions: 1})
	pp.FrontPorts = append(pp.FrontPorts, models.FrontPortConfig{Name: "F9", Type: "8p8c", RearPort: "R9"})
	// The cable to the panel is declared on its front port: the fake leaves a
	// device's role unnested, so the sync finds the panel's port only from
	// the panel's side (TestGoneElsewhere covers the other).
	for _, d := range ds.Devices {
		for i := range d.Interfaces {
			if l := d.Interfaces[i].Link; l != nil && l.PeerDevice == pp.Name {
				pp.FrontPorts[len(pp.FrontPorts)-1].Link = &models.LinkConfig{PeerDevice: d.Name, PeerPort: d.Interfaces[i].Name}
				d.Interfaces[i].Link = nil
			}
		}
	}
	ds.Racks[0].Power = &models.RackPower{Panel: "P1", Feeds: []string{"A", "B"}, Voltage: 230, Watts: 3000}
	f, c := newFakeNetBox(t)
	f.seed("ipam", "roles", client.Object{"name": "Pools", "slug": "pools"}) // the IP range's role
	syncDataset(t, c, ds)

	gone := changeset.Compare(&ds, &loader.Dataset{}, nil).Gone
	want := map[string][]string{}
	for _, k := range gone {
		want[k.Kind] = append(want[k.Kind], changeset.Display(k.Key))
	}
	for kind := range changeset.NetBoxKeys {
		app, ep, _ := strings.Cut(kind, "/")
		var got []string
		for _, o := range f.objects(app, ep) {
			key, _, err := changeset.NetBoxKey(kind, f.nested(kind, o, 2))
			if err != nil {
				t.Errorf("%s %v: %v", kind, o, err)
			}
			got = append(got, changeset.Display(key))
		}
		sort.Strings(got)
		sort.Strings(want[kind])
		if len(got) == 0 {
			t.Errorf("%s: nothing declared; add a declaration of this kind to the round trip", kind)
		} else if !reflect.DeepEqual(got, want[kind]) {
			t.Errorf("%s: NetBox keys %q, Gone keys %q", kind, got, want[kind])
		}
	}
	cables := f.objects("dcim", "cables")
	decide := f.asNetBox(changeset.NewGate(gone, &loader.Dataset{}).Decide)("dcim", "cables", cables)
	for _, o := range cables {
		if _, why := decide(o); why != "" {
			t.Errorf("cable %v at removed ports is kept: %s", o["id"], why)
		}
	}
	if len(cables) == 0 {
		t.Error("no cable declared")
	}
}

// d13Run is a pruning run (D13): base is what the last pruning run's commit
// declared and is in NetBox; between, when set, is synced by a change-based
// run in the meantime; never seeds managed objects no commit declared; head
// is the data now. noBase prunes without a base.
type d13Run struct {
	base, head loader.Dataset
	between    *loader.Dataset
	never      func(f *fakeNetBox, c *client.NetBoxClient)
	noBase     bool
	targets    []client.PruneTarget
}

// prune returns what the run deleted (or planned to) and kept, as
// "endpoint label", sorted.
func (r d13Run) prune(t *testing.T, dryRun bool) (deleted, kept []string) {
	t.Helper()
	f, c := newFakeNetBox(t)
	seedDeviceFoundation(t, f, c)
	syncDataset(t, c, r.base)
	if r.between != nil {
		syncDataset(t, c, *r.between)
	}
	if r.never != nil {
		r.never(f, c)
	}
	run, err := client.NewClient(f.srv.URL, "test-token", dryRun)
	if err != nil {
		t.Fatal(err)
	}
	var gone []changeset.Key
	if !r.noBase {
		gone = changeset.Compare(&r.base, &r.head, nil).Gone
	}
	gate := changeset.NewGate(gone, &r.head)
	run.SetPruneDecision(f.asNetBox(gate.Decide))
	syncDataset(t, run, r.head)
	f.resetMutations()
	if err := run.Prune(r.targets); err != nil {
		t.Fatal(err)
	}
	for _, ch := range run.Recorder().Records() {
		switch ch.Action {
		case client.ActionDelete:
			deleted = append(deleted, ch.Endpoint+" "+ch.Object)
		case client.ActionKeep:
			kept = append(kept, ch.Endpoint+" "+ch.Object)
		}
	}
	deletes := 0
	for _, m := range f.mutationLog() {
		if m.method != "DELETE" || dryRun {
			t.Errorf("dry run %v: %s %s", dryRun, m.method, m.path)
		}
		deletes++
	}
	if !dryRun && deletes != len(deleted) {
		t.Errorf("%d DELETEs sent, %d recorded", deletes, len(deleted))
	}
	sort.Strings(deleted)
	sort.Strings(kept)
	return deleted, kept
}

// check runs r for real and as a dry run: both delete exactly wantDeleted
// and keep exactly wantKept.
func (r d13Run) check(t *testing.T, wantDeleted, wantKept []string) {
	t.Helper()
	for _, dryRun := range []bool{false, true} {
		deleted, kept := r.prune(t, dryRun)
		if !reflect.DeepEqual(deleted, wantDeleted) || !reflect.DeepEqual(kept, wantKept) {
			t.Errorf("dry run %v: deleted %q kept %q; want deleted %q kept %q", dryRun, deleted, kept, wantDeleted, wantKept)
		}
	}
}

var testSite = []*models.Site{{Name: "Berlin DC", Slug: testSiteSlug}}

// d13Cases runs a class's scenario four ways: removed by a commit (and a
// dry run alike), never declared, no base, and a change-based run between.
func d13Cases(t *testing.T, base, head loader.Dataset, never func(f *fakeNetBox, c *client.NetBoxClient),
	targets []client.PruneTarget, removed, undeclared []string) {
	t.Helper()
	run := d13Run{base: base, head: head, never: never, targets: targets}
	run.check(t, removed, undeclared)
	run.noBase = true
	run.check(t, nil, sortedJoin(removed, undeclared))
	between := d13Run{base: base, head: head, between: &head, never: never, targets: targets}
	between.check(t, removed, undeclared)
}

func sortedJoin(a ...[]string) []string {
	var out []string
	for _, x := range a {
		out = append(out, x...)
	}
	sort.Strings(out)
	return out
}

// Movable (VMs): the VM a commit removed is deleted, the managed one no
// commit declared is kept and reported; without a base neither goes.
func TestD13Movable(t *testing.T) {
	vm := func(name string) *models.VMConfig {
		return &models.VMConfig{Name: name, SiteSlug: testSiteSlug, Status: "active"}
	}
	base := loader.Dataset{Sites: testSite, VMs: []*models.VMConfig{vm("keep-vm"), vm("old-vm")}}
	head := loader.Dataset{Sites: testSite, VMs: []*models.VMConfig{vm("keep-vm")}}
	never := func(f *fakeNetBox, c *client.NetBoxClient) {
		f.seed("virtualization", "virtual-machines", client.Object{"name": "never-vm", "tags": managedTags(c)})
	}
	d13Cases(t, base, head, never, []client.PruneTarget{{App: "virtualization", Endpoint: "virtual-machines"}},
		[]string{"virtual-machines name=old-vm"}, []string{"virtual-machines name=never-vm"})
}

// Global key (VRFs).
func TestD13GlobalKey(t *testing.T) {
	base := loader.Dataset{VRFs: []*models.VRF{{Name: "Prod"}, {Name: "Old"}}}
	head := loader.Dataset{VRFs: []*models.VRF{{Name: "Prod"}}}
	never := func(f *fakeNetBox, c *client.NetBoxClient) {
		f.seed("ipam", "vrfs", client.Object{"name": "Never", "tags": managedTags(c)})
	}
	d13Cases(t, base, head, never, []client.PruneTarget{{App: "ipam", Endpoint: "vrfs"}},
		[]string{"vrfs name=Old"}, []string{"vrfs name=Never"})
}

// Special (prefixes): the key carries the VRF, so the same prefix in another
// VRF is another object.
func TestD13Special(t *testing.T) {
	base := loader.Dataset{VRFs: []*models.VRF{{Name: "Prod"}},
		Prefixes: []*models.Prefix{{Prefix: "10.0.0.0/24"}, {Prefix: "10.9.0.0/24"}, {Prefix: "10.9.0.0/24", VRFName: "Prod"}}}
	head := loader.Dataset{VRFs: base.VRFs, Prefixes: base.Prefixes[:1]}
	never := func(f *fakeNetBox, c *client.NetBoxClient) {
		f.seed("ipam", "prefixes", client.Object{"prefix": "10.8.0.0/24", "status": "active", "tags": managedTags(c)})
	}
	d13Cases(t, base, head, never, []client.PruneTarget{{App: "ipam", Endpoint: "prefixes"}},
		[]string{"prefixes prefix=10.9.0.0/24", "prefixes prefix=10.9.0.0/24"}, []string{"prefixes prefix=10.8.0.0/24"})
}

// devicePruneTargets are the device phase's targets, in the sync's order.
var devicePruneTargets = []client.PruneTarget{
	{App: "ipam", Endpoint: "ip-addresses"},
	{App: "dcim", Endpoint: "cables", Also: map[string]interface{}{"unterminated": "true"}, AlsoReason: "has no terminations"},
	{App: "dcim", Endpoint: "interfaces"},
	{App: "dcim", Endpoint: "devices"},
}

// Component (device interfaces): the interface a commit removed goes, the
// managed one no commit declared stays. A removed device takes its
// interfaces, addresses and the cable at them along, also the cable to a
// device that stays.
func TestD13Component(t *testing.T) {
	sw1 := func(ifaces ...models.InterfaceConfig) *models.DeviceConfig {
		return testDevice("sw-01", withInterfaces(ifaces...))
	}
	sw2 := testDevice("sw-02", withInterfaces(
		testInterface("eth0", "1000base-t", withIP("10.0.0.2/24"), linkedTo("sw-01", "eth1", "cat6"))))
	eth0, eth1, eth2 := testInterface("eth0", "1000base-t"), testInterface("eth1", "1000base-t"), testInterface("eth2", "1000base-t")
	never := func(f *fakeNetBox, c *client.NetBoxClient) {
		dev := utils.GetIDFromObject(f.objects("dcim", "devices")[0])
		f.seed("dcim", "interfaces", client.Object{"name": "never0", "device": dev, "type": "1000base-t", "tags": managedTags(c)})
	}
	base := loader.Dataset{Sites: testSite, Devices: []*models.DeviceConfig{sw1(eth0, eth1, eth2), sw2}}
	head := loader.Dataset{Sites: testSite, Devices: []*models.DeviceConfig{sw1(eth0, eth1)}}
	removed := []string{"devices name=sw-02", "interfaces name=eth0", "interfaces name=eth2", "ip-addresses address=10.0.0.2/24"}
	cables := d13Cables(t, base)
	d13Cases(t, base, head, never, devicePruneTargets, sortedJoin(removed, cables), []string{"interfaces name=never0"})
}

// d13Cables returns the labels the prune gives the cables base makes.
func d13Cables(t *testing.T, base loader.Dataset) []string {
	t.Helper()
	f, c := newFakeNetBox(t)
	seedDeviceFoundation(t, f, c)
	syncDataset(t, c, base)
	var out []string
	for _, cable := range f.objects("dcim", "cables") {
		out = append(out, fmt.Sprintf("cables id=%v", cable["id"]))
	}
	if len(out) != 1 {
		t.Fatalf("base makes %d cables, want 1", len(out))
	}
	return out
}

// deletions.yaml: a listed, managed, undeclared VM goes when its key matches,
// with or without a base, in a dry run alike; one listed under another key stays.
func TestD13DeletionsYAML(t *testing.T) {
	listed := &models.Deletion{Kind: "virtualization/virtual-machines", Key: "listed-vm"}
	wrong := &models.Deletion{Kind: "virtualization/virtual-machines", Key: "not-its-name"}
	head := loader.Dataset{Sites: testSite, VMs: []*models.VMConfig{{Name: "keep-vm", SiteSlug: testSiteSlug, Status: "active"}},
		Deletions: []*models.Deletion{listed, wrong}}
	never := func(f *fakeNetBox, c *client.NetBoxClient) {
		listed.ID = utils.GetIDFromObject(f.seed("virtualization", "virtual-machines", client.Object{"name": "listed-vm", "tags": managedTags(c)}))
		wrong.ID = utils.GetIDFromObject(f.seed("virtualization", "virtual-machines", client.Object{"name": "other-vm", "tags": managedTags(c)}))
	}
	run := d13Run{base: head, head: head, never: never, targets: []client.PruneTarget{{App: "virtualization", Endpoint: "virtual-machines"}}}
	run.check(t, []string{"virtual-machines name=listed-vm"}, []string{"virtual-machines name=other-vm"})
	run.noBase = true
	run.check(t, []string{"virtual-machines name=listed-vm"}, []string{"virtual-machines name=other-vm"})
}

// Cables (D13): the link a commit took out between two devices that stay is
// deleted; a managed cable no commit declared stays.
func TestD13Cable(t *testing.T) {
	ifaces := func(link bool) []*models.DeviceConfig {
		eth1 := testInterface("eth1", "1000base-t")
		if link {
			eth1 = testInterface("eth1", "1000base-t", linkedTo("sw-02", "eth1", "cat6"))
		}
		return []*models.DeviceConfig{
			testDevice("sw-01", withInterfaces(eth1, testInterface("eth2", "1000base-t"))),
			testDevice("sw-02", withInterfaces(testInterface("eth1", "1000base-t"), testInterface("eth2", "1000base-t"))),
		}
	}
	base := loader.Dataset{Sites: testSite, Devices: ifaces(true)}
	head := loader.Dataset{Sites: testSite, Devices: ifaces(false)}
	never := func(f *fakeNetBox, c *client.NetBoxClient) {
		var ends []interface{}
		for _, i := range f.objects("dcim", "interfaces") {
			if i["name"] == "eth2" {
				ends = append(ends, []interface{}{map[string]interface{}{"object_type": "dcim.interface", "object_id": i["id"]}})
			}
		}
		f.seed("dcim", "cables", client.Object{"a_terminations": ends[0], "b_terminations": ends[1], "tags": managedTags(c)})
	}
	cables := d13Cables(t, base)
	d13Cases(t, base, head, never, []client.PruneTarget{{App: "dcim", Endpoint: "cables"}},
		cables, []string{"cables id=12"}) // the fake labels a cable by its ID
}

// Power (D13): the feeds and the panel of a rack whose power block a commit
// removed are deleted.
func TestD13Power(t *testing.T) {
	rack := func(power bool) *models.Rack {
		r := &models.Rack{Name: "R01", Slug: "r01", SiteSlug: testSiteSlug}
		if power {
			r.Power = &models.RackPower{Panel: "P1", Feeds: []string{"A", "B"}, Voltage: 230, Watts: 3000}
		}
		return r
	}
	base := loader.Dataset{Sites: testSite, Racks: []*models.Rack{rack(true)}}
	head := loader.Dataset{Sites: testSite, Racks: []*models.Rack{rack(false)}}
	d13Cases(t, base, head, nil, []client.PruneTarget{{App: "dcim", Endpoint: "power-feeds"}, {App: "dcim", Endpoint: "power-panels"}},
		[]string{"power-feeds name=R01-A", "power-feeds name=R01-B", "power-panels name=P1"}, nil)
}
