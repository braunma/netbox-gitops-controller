// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// sentPayloads holds every body the reconciler tests sent to the fake
// NetBox, by kind, for the reference table check in TestMain.
var sentPayloads struct {
	mu     sync.Mutex
	bodies map[string][]map[string]interface{}
}

func notePayload(kind string, body map[string]interface{}) {
	if body == nil {
		return
	}
	sentPayloads.mu.Lock()
	defer sentPayloads.mu.Unlock()
	if sentPayloads.bodies == nil {
		sentPayloads.bodies = map[string][]map[string]interface{}{}
	}
	sentPayloads.bodies[kind] = append(sentPayloads.bodies[kind], body)
}

// TestMain runs the tests, then walks every payload they sent: a field that
// holds a number (an ID or a value) must be in the client's reference table,
// so a new kind or field cannot be sent without saying what it points at.
func TestMain(m *testing.M) {
	code := m.Run()
	if code == 0 {
		sentPayloads.mu.Lock()
		problems := unmappedFields(sentPayloads.bodies)
		sentPayloads.mu.Unlock()
		if len(problems) > 0 {
			fmt.Fprintf(os.Stderr, "FAIL: the reference table (pkg/client/references.go) does not say what these"+
				" payload fields hold; add each as a reference or a value:\n  %s\n", strings.Join(problems, "\n  "))
			code = 1
		}
	}
	os.Exit(code)
}

// holdsNumber reports whether a decoded JSON value is or holds a number: an
// ID, a list of IDs, an object given by its ID, or a numeric value.
func holdsNumber(v interface{}) bool {
	switch v := v.(type) {
	case float64, int:
		return true
	case map[string]interface{}:
		_, ok := v["id"]
		return ok
	case []interface{}:
		for _, item := range v {
			if _, isMap := item.(map[string]interface{}); !isMap && holdsNumber(item) {
				return true
			}
			if m, isMap := item.(map[string]interface{}); isMap && holdsNumber(m) {
				return true
			}
		}
	}
	return false
}

// unmappedFields returns, sorted, each "kind field" (or "kind field[].item")
// of the payloads that holds a number the reference table does not know.
func unmappedFields(bodies map[string][]map[string]interface{}) []string {
	seen := map[string]bool{}
	for kind, list := range bodies {
		for _, body := range list {
			for field, v := range body {
				if items, ok := v.([]interface{}); ok {
					for _, item := range items {
						m, ok := item.(map[string]interface{})
						if !ok {
							continue
						}
						for sub, sv := range m {
							if sub == "id" || !holdsNumber(sv) {
								continue
							}
							if _, known := client.ReferenceItemField(kind, field, sub); !known {
								seen[kind+" "+field+"[]."+sub] = true
							}
						}
					}
				}
				if !holdsNumber(v) {
					continue
				}
				if _, known := client.ReferenceField(kind, field); !known {
					seen[kind+" "+field] = true
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// The check catches a number field the table does not know, at the top
// level and in the objects of a list, and passes the ones it knows.
func TestUnmappedFieldsCatchesAnUnknownNumber(t *testing.T) {
	got := unmappedFields(map[string][]map[string]interface{}{
		"dcim/devices": {{"site": float64(1), "name": "x", "frobnicator": float64(3), "tags": []interface{}{float64(2)}}},
		"dcim/cables": {{"a_terminations": []interface{}{map[string]interface{}{
			"object_type": "dcim.interface", "object_id": float64(4), "weird": float64(5)}}}},
		"dcim/new-kind": {{"site": float64(1), "custom_fields": map[string]interface{}{"x": float64(1)}}},
	})
	want := []string{"dcim/cables a_terminations[].weird", "dcim/devices frobnicator", "dcim/new-kind site"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("unmapped = %v, want %v", got, want)
	}
}

// Every match in the reconcilers writes the run record: each matchInput
// literal outside the tests names the client (record) and the kind.
func TestEveryMatchWritesTheRecord(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	literals := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			index, ok := lit.Type.(*ast.IndexExpr)
			if !ok {
				return true
			}
			if id, ok := index.X.(*ast.Ident); !ok || id.Name != "matchInput" {
				return true
			}
			literals++
			keys := map[string]bool{}
			for _, elt := range lit.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok {
						keys[k.Name] = true
					}
				}
			}
			if !keys["record"] || !keys["kind"] {
				t.Errorf("%s: a matchInput without record and kind; the match would not write the run record", fset.Position(lit.Pos()))
			}
			return true
		})
	}
	if literals < 7 {
		t.Errorf("found %d matchInput literals, want at least 7 (devices, VMs, VLANs, IP ranges, IP addresses, racks, feeds)", literals)
	}
}

// pruneRun is one run of a reconciler followed by a prune, on a fresh fake
// NetBox. seed fills the fake (with the real client, which owns the managed
// tag) and returns the IDs of the objects it seeded by name.
type pruneRun struct {
	seed      func(t *testing.T, f *fakeNetBox, c *client.NetBoxClient) map[string]int
	reconcile func(c *client.NetBoxClient) error
	targets   []client.PruneTarget
}

// deletes returns what the prune deleted (or, in a dry run, planned to
// delete) as API paths, and the seeded IDs.
func (r pruneRun) deletes(t *testing.T, dryRun bool) ([]string, map[string]int) {
	t.Helper()
	f, c := newFakeNetBox(t)
	ids := r.seed(t, f, c)
	if dryRun {
		dc, err := client.NewClient(f.srv.URL, "test-token", true)
		if err != nil {
			t.Fatal(err)
		}
		dc.SetPruneDecision(removedByCommit) // D13: as newFakeNetBox
		c = dc
	}
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatal(err)
	}
	f.resetMutations()
	if err := r.reconcile(c); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if err := c.Prune(r.targets); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	var out []string
	if !dryRun {
		for _, m := range f.mutationLog() {
			if m.method == "DELETE" {
				out = append(out, m.path)
			}
		}
		return out, ids
	}
	for _, m := range f.mutationLog() {
		t.Errorf("dry run wrote %s %s", m.method, m.path)
	}
	for _, ch := range c.Recorder().Changes() {
		if ch.Action == client.ActionDelete {
			out = append(out, "/api/"+ch.App+"/"+ch.Endpoint+"/"+strconv.Itoa(ch.ID)+"/")
		}
	}
	return out, ids
}

// check runs r for real and as a dry run: the real run deletes exactly want
// (paths built from the seeded IDs), and the dry run plans exactly that.
func (r pruneRun) check(t *testing.T, want func(ids map[string]int) []string) {
	t.Helper()
	real, ids := r.deletes(t, false)
	if w := want(ids); !reflect.DeepEqual(real, w) {
		t.Errorf("deletes = %v, want %v (seeded: %v)", real, w, ids)
	}
	plan, _ := r.deletes(t, true)
	if !reflect.DeepEqual(plan, real) {
		t.Errorf("the dry run plans %v, the real run deletes %v", plan, real)
	}
}

func seedID(f *fakeNetBox, app, endpoint string, obj client.Object) int {
	return utils.GetIDFromObject(f.seed(app, endpoint, obj))
}

func nothing(map[string]int) []string { return nil }

// Movable (VMs): the declared VM is kept, the undeclared managed one
// deleted, the untagged one never; a dry run plans exactly that.
func TestPruneRecordMovable(t *testing.T) {
	seed := func(t *testing.T, f *fakeNetBox, c *client.NetBoxClient) map[string]int {
		site := seedID(f, "dcim", "sites", client.Object{"name": "Berlin DC", "slug": "berlin-dc"})
		return map[string]int{
			"keep":   seedID(f, "virtualization", "virtual-machines", client.Object{"name": "keep-vm", "site": site, "status": "active", "tags": managedTags(c)}),
			"old":    seedID(f, "virtualization", "virtual-machines", client.Object{"name": "old-vm", "tags": managedTags(c)}),
			"manual": seedID(f, "virtualization", "virtual-machines", client.Object{"name": "manual-vm"}),
		}
	}
	vms := pruneRun{
		seed: seed,
		reconcile: func(c *client.NetBoxClient) error {
			return NewVirtualizationReconciler(c).ReconcileVMs([]*models.VMConfig{{Name: "keep-vm", SiteSlug: "berlin-dc", Status: "active"}})
		},
		targets: []client.PruneTarget{{App: "virtualization", Endpoint: "virtual-machines"}},
	}
	vms.check(t, func(ids map[string]int) []string {
		return []string{fmt.Sprintf("/api/virtualization/virtual-machines/%d/", ids["old"])}
	})
}

// Movable, matched but skipped: a VM the match paired with its NetBox VM and
// that is then skipped (no cluster or site resolves) is in the record, and
// nothing it declares is deleted: not the VM, not its interfaces.
func TestPruneRecordMovableMatchedButSkipped(t *testing.T) {
	run := pruneRun{
		seed: func(t *testing.T, f *fakeNetBox, c *client.NetBoxClient) map[string]int {
			vm := seedID(f, "virtualization", "virtual-machines", client.Object{"name": "skipped-vm", "tags": managedTags(c)})
			return map[string]int{
				"vm":    vm,
				"eth0":  seedID(f, "virtualization", "interfaces", client.Object{"name": "eth0", "virtual_machine": vm, "tags": managedTags(c)}),
				"other": seedID(f, "virtualization", "virtual-machines", client.Object{"name": "old-vm", "tags": managedTags(c)}),
			}
		},
		reconcile: func(c *client.NetBoxClient) error {
			return NewVirtualizationReconciler(c).ReconcileVMs([]*models.VMConfig{{
				Name: "skipped-vm", Cluster: "nowhere", Status: "active",
				Interfaces: []models.VMInterfaceConfig{{Name: "eth0"}},
			}})
		},
		targets: []client.PruneTarget{
			{App: "virtualization", Endpoint: "interfaces"},
			{App: "virtualization", Endpoint: "virtual-machines"},
		},
	}
	run.check(t, nothing)

	// The skipped VM is in the record: the match recorded it.
	f, c := newFakeNetBox(t)
	ids := run.seed(t, f, c)
	if err := run.reconcile(c); err != nil {
		t.Fatal(err)
	}
	if !c.IsSeen("virtualization", "virtual-machines", ids["vm"]) {
		t.Error("the matched, skipped VM is not in the record")
	}
	if c.IsSeen("virtualization", "virtual-machines", ids["other"]) {
		t.Error("an undeclared VM is in the record")
	}
}

// The record alone keeps a matched declaration that is never written: with
// no endpoint marked not complete, the matched object stays and the other
// managed one goes.
func TestPruneRecordMatchedIsKeptWithoutAWrite(t *testing.T) {
	f, c := newFakeNetBox(t)
	a := seedID(f, "virtualization", "virtual-machines", client.Object{"name": "a", "tags": managedTags(c)})
	b := seedID(f, "virtualization", "virtual-machines", client.Object{"name": "b", "tags": managedTags(c)})
	res, err := matchObjects(matchInput[string]{
		record: c, kind: vmKind,
		declared:  []string{"a"},
		managed:   f.objects("virtualization", "virtual-machines"),
		key:       func(s string) string { return s },
		objectKey: objectName,
	})
	if err != nil || res.ids[0] != a {
		t.Fatalf("match = %v, %v; want a (ID %d)", res.ids, err, a)
	}
	if err := c.Prune([]client.PruneTarget{{App: "virtualization", Endpoint: "virtual-machines"}}); err != nil {
		t.Fatal(err)
	}
	var deleted []string
	for _, m := range f.mutationLog() {
		deleted = append(deleted, m.method+" "+m.path)
	}
	if want := []string{fmt.Sprintf("DELETE /api/virtualization/virtual-machines/%d/", b)}; !reflect.DeepEqual(deleted, want) {
		t.Errorf("mutations = %v, want %v", deleted, want)
	}
}

// Global key (VRFs): declared kept, undeclared managed deleted, untagged
// never; a VRF a declared prefix points at is kept; a VRF whose route target
// does not resolve leaves the endpoint not complete, and nothing is deleted.
func TestPruneRecordGlobalKey(t *testing.T) {
	seed := func(t *testing.T, f *fakeNetBox, c *client.NetBoxClient) map[string]int {
		return map[string]int{
			"prod":   seedID(f, "ipam", "vrfs", client.Object{"name": "Prod", "tags": managedTags(c)}),
			"old":    seedID(f, "ipam", "vrfs", client.Object{"name": "Old", "tags": managedTags(c)}),
			"used":   seedID(f, "ipam", "vrfs", client.Object{"name": "Used", "tags": managedTags(c)}),
			"manual": seedID(f, "ipam", "vrfs", client.Object{"name": "Manual"}),
		}
	}
	targets := []client.PruneTarget{{App: "ipam", Endpoint: "vrfs"}}
	declared := pruneRun{seed: seed, targets: targets, reconcile: func(c *client.NetBoxClient) error {
		nr := NewNetworkReconciler(c)
		if err := nr.ReconcileVRFs([]*models.VRF{{Name: "Prod"}}); err != nil {
			return err
		}
		// A declared prefix still points at VRF Used.
		return nr.ReconcilePrefixes([]*models.Prefix{{Prefix: "10.0.0.0/24", VRFName: "Used"}})
	}}
	declared.check(t, func(ids map[string]int) []string {
		return []string{fmt.Sprintf("/api/ipam/vrfs/%d/", ids["old"])}
	})

	incomplete := pruneRun{seed: seed, targets: targets, reconcile: func(c *client.NetBoxClient) error {
		return NewNetworkReconciler(c).ReconcileVRFs([]*models.VRF{{Name: "Prod", ImportTargets: []string{"65000:999"}}})
	}}
	incomplete.check(t, nothing)
}

// Component (device interfaces): declared kept, undeclared managed deleted,
// untagged never; a LAG member that does not exist leaves the endpoint not
// complete, and nothing is deleted there.
func TestPruneRecordComponent(t *testing.T) {
	seed := func(t *testing.T, f *fakeNetBox, c *client.NetBoxClient) map[string]int {
		siteID, roleID, typeID := seedDeviceFoundation(t, f, c)
		dev := seedID(f, "dcim", "devices", client.Object{
			"name": "sw-01", "site": siteID, "role": roleID, "device_type": typeID, "tags": managedTags(c)})
		return map[string]int{
			"device": dev,
			"eth0":   seedID(f, "dcim", "interfaces", client.Object{"name": "eth0", "device": dev, "type": "1000base-t", "tags": managedTags(c)}),
			"eth1":   seedID(f, "dcim", "interfaces", client.Object{"name": "eth1", "device": dev, "type": "1000base-t", "tags": managedTags(c)}),
			"mgmt0":  seedID(f, "dcim", "interfaces", client.Object{"name": "mgmt0", "device": dev, "type": "1000base-t"}),
		}
	}
	targets := []client.PruneTarget{{App: "dcim", Endpoint: "interfaces"}, {App: "dcim", Endpoint: "devices"}}
	reconcile := func(iface models.InterfaceConfig) func(c *client.NetBoxClient) error {
		return func(c *client.NetBoxClient) error {
			if err := c.Cache().LoadSite("berlin-dc"); err != nil {
				return err
			}
			return NewDeviceReconciler(c).ReconcileDevices([]*models.DeviceConfig{testDevice("sw-01", withInterfaces(iface))})
		}
	}
	declared := pruneRun{seed: seed, targets: targets, reconcile: reconcile(testInterface("eth0", "1000base-t"))}
	declared.check(t, func(ids map[string]int) []string {
		return []string{fmt.Sprintf("/api/dcim/interfaces/%d/", ids["eth1"])}
	})

	lag := testInterface("eth0", "lag")
	lag.Members = []string{"no-such-port"}
	incomplete := pruneRun{seed: seed, targets: targets, reconcile: reconcile(lag)}
	incomplete.check(t, nothing)
}

// Special (prefixes): declared kept, undeclared managed deleted, untagged
// never; a prefix whose VRF does not resolve leaves the endpoint not
// complete, and nothing is deleted there.
func TestPruneRecordSpecial(t *testing.T) {
	seed := func(t *testing.T, f *fakeNetBox, c *client.NetBoxClient) map[string]int {
		return map[string]int{
			"keep":   seedID(f, "ipam", "prefixes", client.Object{"prefix": "10.0.0.0/24", "status": "active", "tags": managedTags(c)}),
			"old":    seedID(f, "ipam", "prefixes", client.Object{"prefix": "10.9.0.0/24", "status": "active", "tags": managedTags(c)}),
			"manual": seedID(f, "ipam", "prefixes", client.Object{"prefix": "10.8.0.0/24", "status": "active"}),
		}
	}
	targets := []client.PruneTarget{{App: "ipam", Endpoint: "prefixes"}}
	declared := pruneRun{seed: seed, targets: targets, reconcile: func(c *client.NetBoxClient) error {
		return NewNetworkReconciler(c).ReconcilePrefixes([]*models.Prefix{{Prefix: "10.0.0.0/24"}})
	}}
	declared.check(t, func(ids map[string]int) []string {
		return []string{fmt.Sprintf("/api/ipam/prefixes/%d/", ids["old"])}
	})

	incomplete := pruneRun{seed: seed, targets: targets, reconcile: func(c *client.NetBoxClient) error {
		return NewNetworkReconciler(c).ReconcilePrefixes([]*models.Prefix{
			{Prefix: "10.0.0.0/24"}, {Prefix: "10.7.0.0/24", VRFName: "Nowhere"}})
	}}
	incomplete.check(t, nothing)
}

// The undeclared report covers racks: a run over every declared rack names
// the managed rack none of them is, and deletes nothing.
func TestRackMatchReportsUndeclaredRacksOnlyWhenAsked(t *testing.T) {
	for _, report := range []bool{false, true} {
		t.Run(fmt.Sprintf("report=%v", report), func(t *testing.T) {
			m := newRackMatchFixture(t)
			m.seedRack("R01", m.berlin, true)
			gone := m.seedRack("R-gone", m.berlin, true)
			m.seedRack("R-hand", m.berlin, false)
			fr := NewFoundationReconciler(m.c)
			fr.ReportUndeclared(report)
			if err := fr.ReconcileRacks([]*models.Rack{{Name: "R01", SiteSlug: "berlin-dc"}}); err != nil {
				t.Fatal(err)
			}
			log := m.log.String()
			named := strings.Contains(log, fmt.Sprintf("R-gone (ID %d,", gone))
			if named != report {
				t.Errorf("undeclared rack named = %v, want %v:\n%s", named, report, log)
			}
			if strings.Contains(log, "R01 (ID") || strings.Contains(log, "R-hand (ID") {
				t.Errorf("a declared or untagged rack is named undeclared:\n%s", log)
			}
			for _, mut := range m.f.mutationLog() {
				if mut.method == "DELETE" {
					t.Errorf("a rack was deleted: %+v", mut)
				}
			}
		})
	}
}

// The undeclared report covers IP addresses, after the phases that declare
// them: a managed copy of a declared host in another VRF is named, the
// declared address is not.
func TestUndeclaredAddressesAreReported(t *testing.T) {
	log := &bytes.Buffer{}
	previous := utils.DefaultOutput()
	utils.SetDefaultOutput(log)
	t.Cleanup(func() { utils.SetDefaultOutput(previous) })

	x := newIPFixture(t)
	dev := testDevice("sw-01", withInterfaces(ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24", VRF: "Prod"})))
	x.devices(t, dev)
	declared := utils.GetIDFromObject(x.address(t, "10.0.0.1"))
	stale := seedID(x.f, "ipam", "ip-addresses", client.Object{
		"address": "10.0.0.1/24", "vrf": map[string]interface{}{"id": x.lab, "name": "Lab"}, "status": "active",
		"tags": managedTags(x.c)})

	c, err := client.NewClient(x.f.srv.URL, "test-token", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatal(err)
	}
	if err := NewDeviceReconciler(c).ReconcileDevices([]*models.DeviceConfig{dev}); err != nil {
		t.Fatal(err)
	}
	log.Reset()
	ReportUndeclaredAddresses(c)
	out := log.String()
	if !strings.Contains(out, fmt.Sprintf("10.0.0.1/24 (ID %d, VRF Lab)", stale)) {
		t.Errorf("the stale address (ID %d) is not named:\n%s", stale, out)
	}
	if strings.Contains(out, fmt.Sprintf("(ID %d,", declared)) {
		t.Errorf("the declared address (ID %d) is named undeclared:\n%s", declared, out)
	}
}
