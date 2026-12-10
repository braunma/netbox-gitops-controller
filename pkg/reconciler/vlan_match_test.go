// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// vlanMatchFixture is a NetBox with two sites, "berlin-dc" and "munich", and
// one global VLAN group, "fabric".
type vlanMatchFixture struct {
	f                *fakeNetBox
	c                *client.NetBoxClient
	berlin, munich   int
	groupID          int
	log              *bytes.Buffer
	reportUndeclared bool
}

func newVLANMatchFixture(t *testing.T) *vlanMatchFixture {
	t.Helper()
	log := &bytes.Buffer{}
	previous := utils.DefaultOutput()
	utils.SetDefaultOutput(log)
	t.Cleanup(func() { utils.SetDefaultOutput(previous) })

	f, c := newFakeNetBox(t)
	berlin := f.seed("dcim", "sites", client.Object{"name": "Berlin DC", "slug": "berlin-dc"})
	munich := f.seed("dcim", "sites", client.Object{"name": "Munich", "slug": "munich"})
	group := f.seed("ipam", "vlan-groups", client.Object{"name": "Fabric", "slug": "fabric"})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	groupID := utils.GetIDFromObject(group)
	c.Cache().Register("vlan_groups", groupID, "fabric", "Fabric")
	return &vlanMatchFixture{
		f: f, c: c, log: log, groupID: groupID,
		berlin: utils.GetIDFromObject(berlin), munich: utils.GetIDFromObject(munich),
	}
}

// seedVLAN puts a VLAN at a site and, with a groupID, into the group,
// rendered as NetBox renders its references, and returns its ID.
func (m *vlanMatchFixture) seedVLAN(name string, vid, siteID, groupID int, managed bool) int {
	slug := "munich"
	if siteID == m.berlin {
		slug = "berlin-dc"
	}
	tags := []interface{}{}
	if managed {
		tags = append(tags, map[string]interface{}{"id": m.c.ManagedTagID(), "slug": constants.ManagedTagSlug})
	}
	obj := client.Object{
		"name": name, "vid": vid, "status": "active", "tags": tags,
		"site": map[string]interface{}{"id": siteID, "slug": slug},
	}
	if groupID != 0 {
		obj["group"] = map[string]interface{}{"id": groupID, "slug": "fabric"}
	}
	return utils.GetIDFromObject(m.f.seed("ipam", "vlans", obj))
}

func (m *vlanMatchFixture) vlan(id int) client.Object {
	for _, v := range m.f.objects("ipam", "vlans") {
		if utils.GetIDFromObject(v) == id {
			return v
		}
	}
	return nil
}

func (m *vlanMatchFixture) reconcile(vlans ...*models.VLAN) error {
	nr := NewNetworkReconciler(m.c)
	nr.ReportUndeclared(m.reportUndeclared)
	return nr.ReconcileVLANs(vlans)
}

func testVLAN(name string, vid int, site, group string) *models.VLAN {
	return &models.VLAN{Name: name, VID: vid, SiteSlug: site, GroupSlug: group, Status: "active"}
}

// 1. A managed VLAN in a group whose site changed (the #111 case) is found
// by group and VID, and moved with one update.
func TestVLANMatchMovesVLANInGroupWithOneUpdate(t *testing.T) {
	m := newVLANMatchFixture(t)
	id := m.seedVLAN("mgmt", 100, m.munich, m.groupID, true)

	if err := m.reconcile(testVLAN("mgmt", 100, "berlin-dc", "fabric")); err != nil {
		t.Fatalf("ReconcileVLANs() error = %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("/api/ipam/vlans/%d/", id) {
		t.Fatalf("expected one update of VLAN %d, got %+v", id, muts[0])
	}
	if got := utils.GetIDFromObject(m.vlan(id)["site"]); got != m.berlin {
		t.Errorf("VLAN site = %d, want %d", got, m.berlin)
	}
}

// 2. The same VID at two sites without a group is two VLANs: both are
// matched, and nothing is a duplicate.
func TestVLANMatchSameVIDAtTwoSites(t *testing.T) {
	m := newVLANMatchFixture(t)
	a := m.seedVLAN("mgmt", 100, m.berlin, 0, true)
	b := m.seedVLAN("mgmt", 100, m.munich, 0, true)
	m.reportUndeclared = true

	if err := m.reconcile(testVLAN("mgmt", 100, "berlin-dc", ""), testVLAN("mgmt", 100, "munich", "")); err != nil {
		t.Fatalf("ReconcileVLANs() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	if got := len(m.f.objects("ipam", "vlans")); got != 2 {
		t.Errorf("expected 2 VLANs, got %d", got)
	}
	if m.vlan(a) == nil || m.vlan(b) == nil {
		t.Error("a VLAN is gone")
	}
	if strings.Contains(m.log.String(), "not declared in the YAML") {
		t.Errorf("a matched VLAN was reported as undeclared:\n%s", m.log.String())
	}
}

// 3. Two managed VLANs with one group and VID: the YAML's VLAN could be
// either, so the run stops before any VLAN is written and names both.
func TestVLANMatchTwoManagedVLANsInOneGroupStopTheRun(t *testing.T) {
	m := newVLANMatchFixture(t)
	a := m.seedVLAN("mgmt", 100, m.berlin, m.groupID, true)
	b := m.seedVLAN("mgmt-old", 100, m.munich, m.groupID, true)

	err := m.reconcile(testVLAN("storage", 200, "berlin-dc", ""), testVLAN("mgmt", 100, "berlin-dc", "fabric"))
	if err == nil {
		t.Fatal("expected an error for the duplicate VLANs")
	}
	m.f.requireMutationCount(t, 0)
	for _, want := range []string{
		"VID 100 in group fabric",
		fmt.Sprintf("mgmt (ID %d, group fabric, site berlin-dc)", a),
		fmt.Sprintf("mgmt-old (ID %d, group fabric, site munich)", b),
		"nothing was changed in the VLAN phase", "remove the " + constants.ManagedTagSlug + " tag",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
}

// 4. A managed VLAN at its site that the YAML now puts into a group has
// another key; the fallback finds it at its site, and the update gives it
// the group. It is not created twice, and not reported as undeclared.
func TestVLANMatchVLANThatGainsAGroup(t *testing.T) {
	m := newVLANMatchFixture(t)
	id := m.seedVLAN("mgmt", 100, m.berlin, 0, true)
	m.reportUndeclared = true

	vlan := testVLAN("mgmt", 100, "berlin-dc", "fabric")
	if err := m.reconcile(vlan); err != nil {
		t.Fatalf("ReconcileVLANs() error = %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("/api/ipam/vlans/%d/", id) {
		t.Fatalf("expected one update of VLAN %d, got %+v", id, muts[0])
	}
	if got := utils.GetIDFromObject(m.vlan(id)["group"]); got != m.groupID {
		t.Errorf("VLAN group = %d, want %d", got, m.groupID)
	}
	if strings.Contains(m.log.String(), "not declared in the YAML") {
		t.Errorf("the VLAN was reported as undeclared:\n%s", m.log.String())
	}

	m.f.resetMutations()
	if err := m.reconcile(vlan); err != nil {
		t.Fatalf("second ReconcileVLANs() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
}

// 5. rename_from holds the previous VID: the managed VLAN under it, in the
// same scope, is renumbered, not created again.
func TestVLANMatchRenameFrom(t *testing.T) {
	for _, group := range []string{"", "fabric"} {
		t.Run("group="+group, func(t *testing.T) {
			m := newVLANMatchFixture(t)
			groupID := 0
			if group != "" {
				groupID = m.groupID
			}
			id := m.seedVLAN("storage", 201, m.berlin, groupID, true)

			vlan := testVLAN("storage", 210, "berlin-dc", group)
			vlan.RenameFrom = "201"
			if err := m.reconcile(vlan); err != nil {
				t.Fatalf("ReconcileVLANs() error = %v", err)
			}
			muts := m.f.requireMutationCount(t, 1)
			if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("/api/ipam/vlans/%d/", id) {
				t.Fatalf("expected one update of VLAN %d, got %+v", id, muts[0])
			}
			if got := utils.GetIDFromObject(m.vlan(id)["vid"]); got != 210 {
				t.Errorf("vid = %d, want 210", got)
			}
		})
	}
}

// rename_from naming a VID NetBox holds only without the managed tag: the
// run stops before any VLAN is written.
func TestVLANMatchRenameFromUnmanagedVLANStopsTheRun(t *testing.T) {
	m := newVLANMatchFixture(t)
	id := m.seedVLAN("storage", 201, m.berlin, 0, false)

	vlan := testVLAN("storage", 210, "berlin-dc", "")
	vlan.RenameFrom = "201"
	err := m.reconcile(testVLAN("mgmt", 100, "berlin-dc", ""), vlan)
	if err == nil {
		t.Fatal("expected an error for a rename_from onto an unmanaged VLAN")
	}
	m.f.requireMutationCount(t, 0)
	for _, want := range []string{
		"rename_from 201 matches an object that is not managed by this tool",
		fmt.Sprintf("storage (ID %d, site berlin-dc)", id),
		"nothing was changed in the VLAN phase",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
}

// 6. An untagged VLAN at the declared site and VID is adopted; one of the
// same VID at another site is left alone and a new VLAN is created.
func TestVLANMatchAdoptsUntaggedVLANAtDeclaredSite(t *testing.T) {
	m := newVLANMatchFixture(t)
	id := m.seedVLAN("mgmt", 100, m.berlin, 0, false)
	other := m.seedVLAN("mgmt", 200, m.munich, 0, false)

	if err := m.reconcile(testVLAN("mgmt", 100, "berlin-dc", ""), testVLAN("mgmt", 200, "berlin-dc", "")); err != nil {
		t.Fatalf("ReconcileVLANs() error = %v", err)
	}
	if got := len(m.f.objects("ipam", "vlans")); got != 3 {
		t.Fatalf("expected the adopted VLAN, the untouched one and a new one, got %d VLANs", got)
	}
	if !m.c.HasManagedTag(m.vlan(id)) {
		t.Errorf("the adopted VLAN is not tagged %s: %v", constants.ManagedTagSlug, m.vlan(id)["tags"])
	}
	for _, mut := range m.f.mutationLog() {
		if mut.path == fmt.Sprintf("/api/ipam/vlans/%d/", other) {
			t.Errorf("the untagged VLAN at the other site was written to: %+v", mut)
		}
	}
}

// 7. A second run over what the first one made changes nothing.
func TestVLANMatchSecondRunRecordsNoChanges(t *testing.T) {
	m := newVLANMatchFixture(t)
	m.seedVLAN("storage", 201, m.berlin, 0, true)
	m.seedVLAN("mgmt", 100, m.munich, m.groupID, true)
	m.seedVLAN("backup", 300, m.berlin, 0, false)
	m.seedVLAN("voice", 400, m.berlin, 0, true)

	vlans := func() []*models.VLAN {
		renamed := testVLAN("storage", 210, "berlin-dc", "")
		renamed.RenameFrom = "201"
		return []*models.VLAN{
			renamed,
			testVLAN("mgmt", 100, "berlin-dc", "fabric"),
			testVLAN("backup", 300, "berlin-dc", ""),
			testVLAN("voice", 400, "berlin-dc", "fabric"),
			testVLAN("new", 500, "munich", ""),
		}
	}
	if err := m.reconcile(vlans()...); err != nil {
		t.Fatalf("first ReconcileVLANs() error = %v", err)
	}

	m.f.resetMutations()
	before := len(m.c.Recorder().Records())
	if err := m.reconcile(vlans()...); err != nil {
		t.Fatalf("second ReconcileVLANs() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	for _, r := range m.c.Recorder().Records()[before:] {
		if r.Action != client.ActionUnchanged {
			t.Errorf("second run recorded %s %s %s", r.Action, r.Endpoint, r.Object)
		}
	}
	if got := len(m.f.objects("ipam", "vlans")); got != 5 {
		t.Errorf("expected 5 VLANs, got %d", got)
	}
}

// 8. A managed VLAN the YAML does not declare is named only by a run over
// every declared VLAN, and never deleted.
func TestVLANMatchReportsUndeclaredVLANsOnlyWhenAsked(t *testing.T) {
	for _, report := range []bool{false, true} {
		t.Run(fmt.Sprintf("report=%v", report), func(t *testing.T) {
			m := newVLANMatchFixture(t)
			gone := m.seedVLAN("gone", 999, m.berlin, 0, true)
			m.seedVLAN("mgmt", 100, m.berlin, 0, true)
			m.reportUndeclared = report

			if err := m.reconcile(testVLAN("mgmt", 100, "berlin-dc", "")); err != nil {
				t.Fatalf("ReconcileVLANs() error = %v", err)
			}
			named := strings.Contains(m.log.String(), fmt.Sprintf("gone (ID %d, site berlin-dc)", gone))
			if named != report {
				t.Errorf("undeclared VLAN named = %v, want %v:\n%s", named, report, m.log.String())
			}
			for _, mut := range m.f.mutationLog() {
				if mut.method == "DELETE" {
					t.Errorf("a VLAN was deleted: %+v", mut)
				}
			}
			if m.vlan(gone) == nil {
				t.Error("the undeclared VLAN is gone")
			}
		})
	}
}

// The plan of a dry run names a matched VLAN by its name, as the
// changelog says.
func TestVLANMatchPlanNamesTheVLAN(t *testing.T) {
	m := newVLANMatchFixture(t)
	id := m.seedVLAN("mgmt", 100, m.munich, m.groupID, true)
	m.c.SetDryRun(true)

	if err := m.reconcile(testVLAN("mgmt", 100, "berlin-dc", "fabric")); err != nil {
		t.Fatalf("ReconcileVLANs() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	var changes []client.ChangeRecord
	for _, r := range m.c.Recorder().Changes() {
		if r.Endpoint == "vlans" {
			changes = append(changes, r)
		}
	}
	if len(changes) != 1 || changes[0].Action != client.ActionUpdate || changes[0].ID != id || changes[0].Object != "name=mgmt" {
		t.Fatalf("plan = %+v, want one update of VLAN %d named name=mgmt", changes, id)
	}
}

// Two declared VLANs whose adopt lookups find the one untagged VLAN (A by
// its group, B by its site) stop the run: each would take it from the other
// on every sync.
func TestVLANMatchOneUntaggedVLANAdoptedTwiceStopsTheRun(t *testing.T) {
	m := newVLANMatchFixture(t)
	m.seedVLAN("shared", 100, m.berlin, m.groupID, false)
	m.f.resetMutations()

	err := m.reconcile(testVLAN("a", 100, "berlin-dc", "fabric"), testVLAN("b", 100, "berlin-dc", ""))
	if err == nil || !strings.Contains(err.Error(), "both find the VLAN") {
		t.Fatalf("ReconcileVLANs() error = %v, want both declarations named", err)
	}
	m.f.requireMutationCount(t, 0)
}
