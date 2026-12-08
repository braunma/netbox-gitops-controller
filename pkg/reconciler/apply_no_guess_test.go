// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

const devicesPath = "/api/dcim/devices/"

// 3. A device the match classified as new is created without a lookup of
// its own: the only lookup by its name is the match's fallback. Also in a
// --dry-run, which plans the same create.
func TestNewDeviceIsCreatedWithoutASecondLookup(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		t.Run(fmt.Sprintf("dryRun=%v", dryRun), func(t *testing.T) {
			m := newMatchFixture(t)
			m.c.SetDryRun(dryRun)

			if err := m.reconcile(t, testDevice("sw-01")); err != nil {
				t.Fatalf("ReconcileDevices() error = %v", err)
			}
			var byName []string
			for _, q := range m.f.listQueries(devicesPath) {
				if strings.Contains(q, "name=sw-01") {
					byName = append(byName, q)
				}
			}
			if len(byName) != 1 {
				t.Errorf("lookups of sw-01 = %v, want only the match's fallback", byName)
			}
			var creates []client.ChangeRecord
			for _, r := range m.c.Recorder().Changes() {
				if r.Endpoint == "devices" {
					creates = append(creates, r)
				}
			}
			if len(creates) != 1 || creates[0].Action != client.ActionCreate || creates[0].Object != "name=sw-01" {
				t.Fatalf("plan = %+v, want one create of name=sw-01", creates)
			}
			if dryRun {
				m.f.requireMutationCount(t, 0)
			} else if muts := m.f.mutationLog(); countMethod(muts, "POST") != 1 || len(m.f.objects("dcim", "devices")) != 1 {
				t.Errorf("expected one device created, got %+v", muts)
			}
		})
	}
}

// 2. A prefix NetBox holds twice in one VRF: ensure cannot tell which one
// the YAML means, so the run stops, naming both, and nothing is written.
func TestEnsureStopsOnTwoPrefixesInOneVRF(t *testing.T) {
	f, c := newFakeNetBox(t)
	vrf := utils.GetIDFromObject(f.seed("ipam", "vrfs", client.Object{"name": "Prod"}))
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	var ids []int
	for range 2 {
		ids = append(ids, utils.GetIDFromObject(f.seed("ipam", "prefixes", client.Object{
			"prefix": "10.0.0.0/24", "status": "active", "vrf": map[string]interface{}{"id": vrf, "name": "Prod"},
		})))
	}

	err := NewNetworkReconciler(c).ReconcilePrefixes([]*models.Prefix{{Prefix: "10.0.0.0/24", VRFName: "Prod", Description: "servers"}})
	if err == nil {
		t.Fatal("expected an error for the two matching prefixes")
	}
	f.requireMutationCount(t, 0)
	for _, want := range []string{"prefix 10.0.0.0/24", fmt.Sprintf("IDs %d, %d", ids[0], ids[1])} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
}

// 4. The step 03 edge case: a VLAN declared without a group whose VID exists
// at its site only in a group that another declaration owns is new for the
// match, and is created; the grouped VLAN is not touched.
func TestVLANWithoutGroupIsCreatedBesideGroupedVLANWithItsVID(t *testing.T) {
	m := newVLANMatchFixture(t)
	grouped := m.seedVLAN("mgmt", 100, m.berlin, m.groupID, true)
	vlans := []*models.VLAN{testVLAN("mgmt", 100, "berlin-dc", "fabric"), testVLAN("users", 100, "berlin-dc", "")}

	if err := m.reconcile(vlans...); err != nil {
		t.Fatalf("ReconcileVLANs() error = %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if muts[0].method != "POST" || muts[0].body["name"] != "users" {
		t.Fatalf("expected the ungrouped VLAN to be created, got %+v", muts[0])
	}
	if v := m.vlan(grouped); v["name"] != "mgmt" || utils.GetIDFromObject(v["group"]) != m.groupID {
		t.Errorf("the grouped VLAN changed: %v", v)
	}

	m.f.resetMutations()
	if err := m.reconcile(vlans...); err != nil {
		t.Fatalf("second ReconcileVLANs() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
}

// 6. A matched IP range is named by its declared addresses, not by its ID,
// in the plan and in the update log line.
func TestIPRangeMatchedRangeIsLabelledByItsAddresses(t *testing.T) {
	m := newRangeMatchFixture(t)
	id := m.seedRange("10.0.0.10/24", "10.0.0.40/24", m.prod, true)

	if err := m.reconcile(testRange("10.0.0.10/24", "10.0.0.50/24", "Prod")); err != nil {
		t.Fatalf("ReconcileIPRanges() error = %v", err)
	}
	m.f.requireMutationCount(t, 1)
	const label = "10.0.0.10/24-10.0.0.50/24"
	var changes []client.ChangeRecord
	for _, r := range m.c.Recorder().Changes() {
		if r.Endpoint == "ip-ranges" {
			changes = append(changes, r)
		}
	}
	if len(changes) != 1 || changes[0].Action != client.ActionUpdate || changes[0].ID != id || changes[0].Object != label {
		t.Fatalf("plan = %+v, want one update of range %d labelled %s", changes, id, label)
	}
	if want := fmt.Sprintf("Updating ip-ranges (ID: %d): %s", id, label); !strings.Contains(m.log.String(), want) {
		t.Errorf("log does not contain %q:\n%s", want, m.log.String())
	}
	if strings.Contains(m.log.String(), fmt.Sprintf("id=%d", id)) {
		t.Errorf("log names the range by its ID:\n%s", m.log.String())
	}
}

// A prefix declared without a VRF that NetBox holds in the global table and
// in a VRF (each its own declaration) is the one in the global table: the run
// does not stop, and the one in the VRF is not touched.
func TestPrefixWithoutVRFIsTheGlobalOneBesideOneInAVRF(t *testing.T) {
	f, c := newFakeNetBox(t)
	vrf := utils.GetIDFromObject(f.seed("ipam", "vrfs", client.Object{"name": "Prod"}))
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	inVRF := utils.GetIDFromObject(f.seed("ipam", "prefixes", client.Object{
		"prefix": "10.0.0.0/24", "status": "active", "vrf": map[string]interface{}{"id": vrf, "name": "Prod"},
	}))
	global := utils.GetIDFromObject(f.seed("ipam", "prefixes", client.Object{"prefix": "10.0.0.0/24", "status": "active", "vrf": nil}))

	err := NewNetworkReconciler(c).ReconcilePrefixes([]*models.Prefix{{Prefix: "10.0.0.0/24", Description: "servers"}})
	if err != nil {
		t.Fatalf("ReconcilePrefixes() error = %v", err)
	}
	for _, m := range f.mutationLog() {
		if m.method != "PATCH" || !strings.HasSuffix(m.path, fmt.Sprintf("/prefixes/%d/", global)) {
			t.Errorf("unexpected write %s %s (global prefix %d, in VRF %d)", m.method, m.path, global, inVRF)
		}
	}
	if len(f.mutationLog()) == 0 {
		t.Error("the global prefix was not updated")
	}
}

// A prefix declared without a VRF, whose CIDR NetBox holds only in a VRF the
// YAML also declares it in, is created in the global table: the VRF one is
// the other declaration's and is not touched.
func TestPrefixWithoutVRFLeavesTheDeclaredVRFOne(t *testing.T) {
	f, c := newFakeNetBox(t)
	vrf := utils.GetIDFromObject(f.seed("ipam", "vrfs", client.Object{"name": "Prod"}))
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	f.seed("ipam", "prefixes", client.Object{"prefix": "10.0.0.0/24", "status": "active", "description": "prod",
		"vrf": map[string]interface{}{"id": vrf, "name": "Prod"}})
	f.resetMutations()
	err := NewNetworkReconciler(c).ReconcilePrefixes([]*models.Prefix{
		{Prefix: "10.0.0.0/24", VRFName: "Prod", Description: "prod"}, {Prefix: "10.0.0.0/24", Description: "global"}})
	if err != nil {
		t.Fatalf("ReconcilePrefixes() error = %v", err)
	}
	posts := 0
	for _, m := range f.mutationLog() {
		switch {
		case m.method == "POST" && m.body["description"] == "global":
			posts++
		case m.body["description"] != nil || m.body["vrf"] != nil:
			t.Errorf("the VRF prefix was changed: %+v", m)
		}
	}
	if posts != 1 {
		t.Errorf("writes %+v, want one create of the global prefix", f.mutationLog())
	}
}

// Two tenants under one slug, or a rename_from naming another declaration's
// slug, stop the tenants before any is written.
func TestSlugKindsDeclaredTwiceStopBeforeAnyWrite(t *testing.T) {
	for name, tenants := range map[string][]*models.Tenant{
		"twice": {{Name: "A", Slug: "a"}, {Name: "B", Slug: "a"}},
		"swap":  {{Name: "A", Slug: "a"}, {Name: "B", Slug: "b", RenameFrom: "a"}},
	} {
		f, c := newFakeNetBox(t)
		f.resetMutations()
		err := NewFoundationReconciler(c).ReconcileTenants(tenants)
		if err == nil || !strings.Contains(err.Error(), "no tenant was written") {
			t.Errorf("%s: err = %v, want the declared-twice error", name, err)
		}
		f.requireMutationCount(t, 0)
	}
}
