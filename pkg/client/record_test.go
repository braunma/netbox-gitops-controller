// SPDX-License-Identifier: Apache-2.0

package client

import (
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// pruneKeeps reports, for a prune of target holding the managed objects 5
// and 6, which of them survive.
func pruneKeeps(t *testing.T, p *pruneTestServer, c *NetBoxClient, target string) []string {
	t.Helper()
	app, endpoint, _ := strings.Cut(target, "/")
	p.store[target] = []Object{
		managedObj(5, map[string]interface{}{"name": "referenced"}),
		managedObj(6, map[string]interface{}{"name": "orphan"}),
	}
	if err := c.Prune([]PruneTarget{{App: app, Endpoint: endpoint}}); err != nil {
		t.Fatalf("Prune(%s): %v", target, err)
	}
	return p.deletes
}

// referencedKinds lists the kinds under which the record holds id as
// referenced.
func referencedKinds(c *NetBoxClient, id int) []string {
	var out []string
	for key, k := range c.record.kinds {
		if k.referenced[id] {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// Every entry of the reference table keeps the object it points at, and
// only at its own endpoint: a payload referencing ID 5 keeps object 5 of the
// target, and an unreferenced managed object there is still deleted.
func TestEveryReferenceTableEntryKeepsItsTarget(t *testing.T) {
	type tcase struct {
		name, consumer, target string
		payload                map[string]interface{}
	}
	var cases []tcase
	add := func(consumer, field string, ref reference, wrap func(map[string]interface{}) map[string]interface{}) {
		switch {
		case ref.target != "":
			cases = append(cases, tcase{consumer + "." + field, consumer, ref.target, wrap(map[string]interface{}{field: 5})})
		case ref.typeField != "":
			for ct, target := range contentTypeEndpoints {
				cases = append(cases, tcase{consumer + "." + field + "(" + ct + ")", consumer, target,
					wrap(map[string]interface{}{field: 5, ref.typeField: ct})})
			}
		}
	}
	for consumer, fields := range referenceTable {
		for field, ref := range fields {
			add(consumer, field, ref, func(m map[string]interface{}) map[string]interface{} { return m })
			for item, sub := range ref.items {
				field := field
				add(consumer, field+"[]."+item, sub, func(m map[string]interface{}) map[string]interface{} {
					entry := map[string]interface{}{}
					for k, v := range m {
						entry[strings.TrimPrefix(k, field+"[].")] = v
					}
					return map[string]interface{}{field: []interface{}{entry}}
				})
			}
		}
	}
	for field, ref := range anyKind {
		add("dcim/devices", field, ref, func(m map[string]interface{}) map[string]interface{} { return m })
	}
	if len(cases) < 100 {
		t.Fatalf("only %d table entries walked; the walk is broken", len(cases))
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, c := newPruneTestServer(t, false)
			app, endpoint, _ := strings.Cut(tc.consumer, "/")
			c.markReferenced(app, endpoint, tc.payload)
			if got := referencedKinds(c, 5); !reflect.DeepEqual(got, []string{tc.target}) {
				t.Fatalf("payload %v of %s references ID 5 at %v, want only %s", tc.payload, tc.consumer, got, tc.target)
			}
			want := []string{"/api/" + tc.target + "/6/"}
			if got := pruneKeeps(t, p, c, tc.target); !reflect.DeepEqual(got, want) {
				t.Errorf("deletes = %v, want %v (the referenced object kept, the orphan deleted)", got, want)
			}
		})
	}
}

// A field's target is decided per kind: a prefix's role is an IPAM role, so
// the device role of the same ID is not kept by it (the old field-name map
// read it as a device role).
func TestAReferenceKeepsTheRightKind(t *testing.T) {
	p, c := newPruneTestServer(t, false)
	c.markReferenced("ipam", "prefixes", map[string]interface{}{"role": 5, "vlan": 7})
	if got := pruneKeeps(t, p, c, "dcim/device-roles"); !reflect.DeepEqual(got, []string{"/api/dcim/device-roles/5/", "/api/dcim/device-roles/6/"}) {
		t.Errorf("device roles deleted = %v, want both: a prefix role points at an IPAM role", got)
	}
	p.deletes = nil
	if got := pruneKeeps(t, p, c, "ipam/roles"); !reflect.DeepEqual(got, []string{"/api/ipam/roles/6/"}) {
		t.Errorf("IPAM roles deleted = %v, want only the unreferenced one", got)
	}

	// A device's role is a device role.
	p2, c2 := newPruneTestServer(t, false)
	c2.markReferenced("dcim", "devices", map[string]interface{}{"role": 5})
	if got := pruneKeeps(t, p2, c2, "dcim/device-roles"); !reflect.DeepEqual(got, []string{"/api/dcim/device-roles/6/"}) {
		t.Errorf("device roles deleted = %v, want only the unreferenced one", got)
	}

	// A field the kind does not have marks nothing, and a name is no ID.
	c3 := &NetBoxClient{}
	c3.markReferenced("dcim", "sites", map[string]interface{}{"device": 5, "lag": 5, "role": "core"})
	if got := referencedKinds(c3, 5); len(got) != 0 {
		t.Errorf("unlisted fields referenced ID 5 at %v", got)
	}
}

// The payload of every Apply path marks its references for its own kind.
func TestApplyMarksReferencesPerKind(t *testing.T) {
	ats := newApplyTestServer(t, nil)
	c := newApplyTestClient(ats.srv, 7)
	if _, err := c.Apply("virtualization", "clusters", map[string]interface{}{"name": "prod"},
		map[string]interface{}{"name": "prod", "type": 11, "group": 12}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateNew("tenancy", "tenants", map[string]interface{}{"slug": "acme"},
		map[string]interface{}{"name": "Acme", "slug": "acme", "group": 13}); err != nil {
		t.Fatal(err)
	}
	for target, id := range map[string]int{
		"virtualization/cluster-types":  11,
		"virtualization/cluster-groups": 12,
		"tenancy/tenant-groups":         13,
	} {
		app, endpoint, _ := strings.Cut(target, "/")
		if !c.isReferenced(app, endpoint, id) {
			t.Errorf("%s %d not referenced", target, id)
		}
	}
}

// Create, the raw create path, records the object it created as declared,
// so a cable the reconcilers create is never taken for an orphan.
func TestCreateRecordsTheCreatedObject(t *testing.T) {
	ats := newApplyTestServer(t, nil)
	c := newApplyTestClient(ats.srv, 7)
	if _, err := c.Create("dcim", "cables", map[string]interface{}{"status": "connected"}); err != nil {
		t.Fatal(err)
	}
	if !c.IsSeen("dcim", "cables", 999) {
		t.Error("the created cable (ID 999) is not in the record")
	}
}

// What a match records: the matched IDs are declared, also of a declaration
// skipped later, and the listed managed objects the record does not hold are
// the undeclared ones, in the order they were listed.
func TestRecordMatchDeclaresTheMatchedAndListsTheRest(t *testing.T) {
	p, c := newPruneTestServer(t, false)
	managed := []Object{
		managedObj(3, map[string]interface{}{"name": "c"}),
		managedObj(1, map[string]interface{}{"name": "a"}),
		managedObj(2, map[string]interface{}{"name": "b"}),
	}
	c.RecordMatch("dcim", "devices", managed, []int{1, 0, -1})
	// A second match of the kind (another phase) adds to the record.
	c.RecordMatch("dcim", "devices", managed[:1], nil)

	var names []string
	for _, obj := range c.UndeclaredManaged("dcim", "devices") {
		names = append(names, obj["name"].(string))
	}
	if !reflect.DeepEqual(names, []string{"c", "b"}) {
		t.Errorf("undeclared = %v, want [c b]", names)
	}
	if c.UndeclaredManaged("dcim", "racks") != nil {
		t.Error("a kind no match listed has undeclared objects")
	}

	p.store["dcim/devices"] = managed
	if err := c.Prune([]PruneTarget{{App: "dcim", Endpoint: "devices"}}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/api/dcim/devices/3/", "/api/dcim/devices/2/"}; !reflect.DeepEqual(p.deletes, want) {
		t.Errorf("deletes = %v, want %v (the matched device kept)", p.deletes, want)
	}
}

// A dry run plans exactly the deletes the real run makes from the same
// record: declared, referenced, not complete, untagged and Also all alike.
func TestDryRunPlansExactlyTheRealDeletes(t *testing.T) {
	run := func(dryRun bool) []string {
		p, c := newPruneTestServer(t, dryRun)
		ends := []interface{}{map[string]interface{}{"object_id": float64(1)}}
		p.store["dcim/devices"] = []Object{
			managedObj(1, map[string]interface{}{"name": "declared"}),
			managedObj(2, map[string]interface{}{"name": "matched-skipped"}),
			managedObj(3, map[string]interface{}{"name": "orphan"}),
			{"id": float64(4), "name": "by hand"},
		}
		p.store["dcim/sites"] = []Object{
			managedObj(5, map[string]interface{}{"name": "referenced", "slug": "referenced"}),
			managedObj(6, map[string]interface{}{"name": "orphan", "slug": "orphan"}),
		}
		p.store["ipam/vlans"] = []Object{managedObj(7, map[string]interface{}{"name": "incomplete"})}
		p.store["dcim/cables"] = []Object{
			{"id": float64(8), "a_terminations": []interface{}{}, "b_terminations": []interface{}{}},
			managedObj(9, map[string]interface{}{"a_terminations": ends, "b_terminations": ends}),
		}
		c.markSeen("dcim", "devices", 1)
		c.RecordMatch("dcim", "devices", nil, []int{2})
		c.markReferenced("dcim", "devices", map[string]interface{}{"site": 5})
		c.MarkReconcileIncomplete("ipam", "vlans")
		err := c.Prune([]PruneTarget{
			{App: "dcim", Endpoint: "cables", Also: map[string]interface{}{"unterminated": "true"}, AlsoReason: "shell"},
			{App: "dcim", Endpoint: "devices"},
			{App: "ipam", Endpoint: "vlans"},
			{App: "dcim", Endpoint: "sites"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !dryRun {
			return p.deletes
		}
		if len(p.deletes) != 0 {
			t.Errorf("dry run deleted %v", p.deletes)
		}
		var planned []string
		for _, ch := range c.Recorder().Changes() {
			if ch.Action == ActionDelete {
				planned = append(planned, "/api/"+ch.App+"/"+ch.Endpoint+"/"+strconv.Itoa(ch.ID)+"/")
			}
		}
		return planned
	}
	real, plan := run(false), run(true)
	want := []string{"/api/dcim/cables/9/", "/api/dcim/cables/8/", "/api/dcim/devices/3/", "/api/dcim/sites/6/"}
	if !reflect.DeepEqual(real, want) {
		t.Errorf("real deletes = %v, want %v", real, want)
	}
	if !reflect.DeepEqual(plan, real) {
		t.Errorf("dry run plans %v, the real run deletes %v", plan, real)
	}
}

// Raw Create and Update mark what their payload points at, through the same
// table, so prune keeps it; Update does so also for an object that is not
// declared, and does not declare the updated object itself. A dry run plans
// exactly the deletes the real run makes.
func TestRawCreateAndUpdateKeepWhatTheyReference(t *testing.T) {
	run := func(dryRun bool) []string {
		ats := newApplyTestServer(t, nil)
		c := newApplyTestClient(ats.srv, 7)
		c.dryRun = dryRun
		c.decide = removedByCommit // D13: as in newPruneTestServer
		c.logger = utils.NewLogger(dryRun)
		if _, err := c.Create("dcim", "cables", map[string]interface{}{
			"a_terminations": []map[string]interface{}{{"object_type": "dcim.interface", "object_id": 5}},
			"b_terminations": []map[string]interface{}{{"object_type": "dcim.powerport", "object_id": 15}},
		}); err != nil {
			t.Fatal(err)
		}
		// The site is not declared this run; the ASN it is given is kept.
		if err := c.Update("dcim", "sites", 40, map[string]interface{}{"asns": []int{7}}); err != nil {
			t.Fatal(err)
		}

		p, _ := newPruneTestServer(t, dryRun)
		c.baseURL, c.httpClient = p.srv.URL, p.srv.Client()
		p.store["dcim/interfaces"] = []Object{managedObj(5, nil), managedObj(8, nil)}
		p.store["dcim/power-ports"] = []Object{managedObj(15, nil), managedObj(16, nil)}
		p.store["ipam/asns"] = []Object{managedObj(7, nil), managedObj(9, nil)}
		p.store["dcim/sites"] = []Object{managedObj(40, map[string]interface{}{"slug": "gone"})}
		if err := c.Prune([]PruneTarget{
			{App: "dcim", Endpoint: "interfaces"}, {App: "dcim", Endpoint: "power-ports"},
			{App: "ipam", Endpoint: "asns"}, {App: "dcim", Endpoint: "sites"},
		}); err != nil {
			t.Fatal(err)
		}
		if !dryRun {
			return p.deletes
		}
		if len(p.deletes) != 0 {
			t.Errorf("dry run deleted %v", p.deletes)
		}
		var planned []string
		for _, ch := range c.Recorder().Changes() {
			if ch.Action == ActionDelete {
				planned = append(planned, "/api/"+ch.App+"/"+ch.Endpoint+"/"+strconv.Itoa(ch.ID)+"/")
			}
		}
		return planned
	}
	real, plan := run(false), run(true)
	want := []string{"/api/dcim/interfaces/8/", "/api/dcim/power-ports/16/", "/api/ipam/asns/9/", "/api/dcim/sites/40/"}
	if !reflect.DeepEqual(real, want) {
		t.Errorf("real deletes = %v, want %v (referenced kept, the updated undeclared site deleted)", real, want)
	}
	if !reflect.DeepEqual(plan, real) {
		t.Errorf("the dry run plans %v, the real run deletes %v", plan, real)
	}
}
