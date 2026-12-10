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

// vmMatchFixture is a NetBox with one site and two clusters there, "old" and
// "new".
type vmMatchFixture struct {
	f                *fakeNetBox
	c                *client.NetBoxClient
	siteID           int
	oldID, newID     int
	log              *bytes.Buffer
	reportUndeclared bool
}

func newVMMatchFixture(t *testing.T) *vmMatchFixture {
	t.Helper()
	// The client's logger writes where the default output was when it was
	// made.
	log := &bytes.Buffer{}
	previous := utils.DefaultOutput()
	utils.SetDefaultOutput(log)
	t.Cleanup(func() { utils.SetDefaultOutput(previous) })

	f, c := newFakeNetBox(t)
	site := f.seed("dcim", "sites", client.Object{"name": "Berlin DC", "slug": "berlin-dc"})
	siteID := utils.GetIDFromObject(site)
	ct := f.seed("virtualization", "cluster-types", client.Object{"name": "Proxmox", "slug": "proxmox"})
	old := f.seed("virtualization", "clusters", client.Object{"name": "old", "type": utils.GetIDFromObject(ct), "site": siteID})
	cnew := f.seed("virtualization", "clusters", client.Object{"name": "new", "type": utils.GetIDFromObject(ct), "site": siteID})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	return &vmMatchFixture{
		f: f, c: c, siteID: siteID, log: log,
		oldID: utils.GetIDFromObject(old), newID: utils.GetIDFromObject(cnew),
	}
}

// seedVM puts a VM into a cluster, rendered as NetBox renders a VM's
// cluster, and returns its ID.
func (m *vmMatchFixture) seedVM(name string, clusterID int, managed bool) int {
	cluster := "new"
	if clusterID == m.oldID {
		cluster = "old"
	}
	tags := []interface{}{}
	if managed {
		tags = append(tags, map[string]interface{}{"id": m.c.ManagedTagID(), "slug": constants.ManagedTagSlug})
	}
	vm := m.f.seed("virtualization", "virtual-machines", client.Object{
		"name": name, "cluster": map[string]interface{}{"id": clusterID, "name": cluster},
		"status": "active", "tags": tags,
	})
	return utils.GetIDFromObject(vm)
}

func (m *vmMatchFixture) vm(id int) client.Object {
	for _, vm := range m.f.objects("virtualization", "virtual-machines") {
		if utils.GetIDFromObject(vm) == id {
			return vm
		}
	}
	return nil
}

func (m *vmMatchFixture) reconcile(vms ...*models.VMConfig) error {
	vr := NewVirtualizationReconciler(m.c)
	vr.ReportUndeclared(m.reportUndeclared)
	return vr.ReconcileVMs(vms)
}

func testVM(name string) *models.VMConfig {
	return &models.VMConfig{Name: name, Cluster: "new", Status: "active"}
}

// 1. Two managed VMs of one name: the YAML's VM could be either, so the run
// stops before it writes and names both.
func TestVMMatchTwoManagedVMsOfOneNameStopTheRun(t *testing.T) {
	m := newVMMatchFixture(t)
	a := m.seedVM("web-01", m.newID, true)
	b := m.seedVM("web-01", m.oldID, true)

	err := m.reconcile(testVM("web-02"), testVM("web-01"))
	if err == nil {
		t.Fatal("expected an error for the duplicate VMs")
	}
	m.f.requireMutationCount(t, 0)
	for _, want := range []string{
		fmt.Sprintf("web-01 (ID %d, cluster new)", a), fmt.Sprintf("web-01 (ID %d, cluster old)", b),
		"nothing was changed in the VM phase", "remove the " + constants.ManagedTagSlug + " tag",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
}

// 2. A VM NetBox holds in the declared cluster without the managed tag is
// found by the fallback and adopted, not created a second time.
func TestVMMatchAdoptsUntaggedVMInDeclaredCluster(t *testing.T) {
	m := newVMMatchFixture(t)
	id := m.seedVM("web-01", m.newID, false)

	if err := m.reconcile(testVM("web-01")); err != nil {
		t.Fatalf("ReconcileVMs() error = %v", err)
	}
	if got := len(m.f.objects("virtualization", "virtual-machines")); got != 1 {
		t.Fatalf("expected the VM to be adopted, got %d VMs", got)
	}
	if !m.c.HasManagedTag(m.vm(id)) {
		t.Errorf("the adopted VM is not tagged %s: %v", constants.ManagedTagSlug, m.vm(id)["tags"])
	}
}

// Two untagged VMs of the declared name in the declared cluster: the
// fallback cannot tell which is meant, and the run stops before it writes.
func TestVMMatchTwoUntaggedVMsInDeclaredClusterStopTheRun(t *testing.T) {
	m := newVMMatchFixture(t)
	a := m.seedVM("web-01", m.newID, false)
	b := m.seedVM("web-01", m.newID, false)

	err := m.reconcile(testVM("web-01"))
	if err == nil {
		t.Fatal("expected an error for two untagged VMs of one name")
	}
	m.f.requireMutationCount(t, 0)
	for _, want := range []string{fmt.Sprintf("ID %d", a), fmt.Sprintf("ID %d", b), "in cluster new"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
}

// 3. An untagged VM of the same name in another cluster may be unrelated: it
// is left alone and the declared VM is created.
func TestVMMatchLeavesUntaggedVMInOtherCluster(t *testing.T) {
	m := newVMMatchFixture(t)
	id := m.seedVM("web-01", m.oldID, false)

	if err := m.reconcile(testVM("web-01")); err != nil {
		t.Fatalf("ReconcileVMs() error = %v", err)
	}
	if got := len(m.f.objects("virtualization", "virtual-machines")); got != 2 {
		t.Fatalf("expected a new VM next to the untagged one, got %d VMs", got)
	}
	for _, mut := range m.f.mutationLog() {
		if mut.path == fmt.Sprintf("/api/virtualization/virtual-machines/%d/", id) {
			t.Errorf("the untagged VM was written to: %+v", mut)
		}
	}
}

// 4. A managed VM the YAML moved to another cluster: one update moves it.
func TestVMMatchMovesManagedVMWithOneUpdate(t *testing.T) {
	m := newVMMatchFixture(t)
	id := m.seedVM("web-01", m.oldID, true)

	if err := m.reconcile(testVM("web-01")); err != nil {
		t.Fatalf("ReconcileVMs() error = %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("/api/virtualization/virtual-machines/%d/", id) {
		t.Fatalf("expected one update of VM %d, got %+v", id, muts[0])
	}
	if got := utils.GetIDFromObject(m.vm(id)["cluster"]); got != m.newID {
		t.Errorf("VM cluster = %d, want %d", got, m.newID)
	}
	if want := fmt.Sprintf("Moving VM web-01 (ID: %d) from cluster old to cluster new", id); !strings.Contains(m.log.String(), want) {
		t.Errorf("log does not contain %q:\n%s", want, m.log.String())
	}
}

// 5. rename_from: the managed VM under the old name is renamed; with a new
// cluster in the same run, one update does both.
func TestVMMatchRenameFrom(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(fmt.Sprintf("move=%v", move), func(t *testing.T) {
			m := newVMMatchFixture(t)
			cluster := m.newID
			if move {
				cluster = m.oldID
			}
			id := m.seedVM("web-old", cluster, true)

			vm := testVM("web-01")
			vm.RenameFrom = "web-old"
			if err := m.reconcile(vm); err != nil {
				t.Fatalf("ReconcileVMs() error = %v", err)
			}
			muts := m.f.requireMutationCount(t, 1)
			if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("/api/virtualization/virtual-machines/%d/", id) {
				t.Fatalf("expected one update of VM %d, got %+v", id, muts[0])
			}
			got := m.vm(id)
			if got["name"] != "web-01" || utils.GetIDFromObject(got["cluster"]) != m.newID {
				t.Errorf("VM = name %v, cluster %v; want web-01 in %d", got["name"], got["cluster"], m.newID)
			}
		})
	}
}

// 6. rename_from while managed VMs exist under both names: the one under the
// new name is the VM, the old one is not touched.
func TestVMMatchRenameFromWithBothNamesManaged(t *testing.T) {
	m := newVMMatchFixture(t)
	oldID := m.seedVM("web-old", m.newID, true)
	newID := m.seedVM("web-01", m.oldID, true)

	vm := testVM("web-01")
	vm.RenameFrom = "web-old"
	if err := m.reconcile(vm); err != nil {
		t.Fatalf("ReconcileVMs() error = %v", err)
	}
	if got := m.vm(oldID)["name"]; got != "web-old" {
		t.Errorf("the VM under the old name was renamed to %v", got)
	}
	if got := utils.GetIDFromObject(m.vm(newID)["cluster"]); got != m.newID {
		t.Errorf("the VM under the new name is in cluster %d, want %d", got, m.newID)
	}
	for _, mut := range m.f.mutationLog() {
		if mut.path == fmt.Sprintf("/api/virtualization/virtual-machines/%d/", oldID) {
			t.Errorf("the VM under the old name was written to: %+v", mut)
		}
	}
	if !strings.Contains(m.log.String(), "managed VMs exist under both names") {
		t.Errorf("no warning about the two names:\n%s", m.log.String())
	}
}

// 7. rename_from naming a VM NetBox holds only without the managed tag: the
// run stops before the VM phase writes.
func TestVMMatchRenameFromUnmanagedVMStopsTheRun(t *testing.T) {
	m := newVMMatchFixture(t)
	id := m.seedVM("web-old", m.oldID, false)

	vm := testVM("web-01")
	vm.RenameFrom = "web-old"
	err := m.reconcile(testVM("web-02"), vm)
	if err == nil {
		t.Fatal("expected an error for a rename_from onto an unmanaged VM")
	}
	m.f.requireMutationCount(t, 0)
	for _, want := range []string{
		"rename_from web-old matches an object that is not managed by this tool",
		fmt.Sprintf("web-old (ID %d, cluster old)", id),
		"nothing was changed in the VM phase",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
	if got := len(m.f.objects("virtualization", "virtual-machines")); got != 1 {
		t.Errorf("expected only the untagged VM, got %d VMs", got)
	}
}

// 8. A second run over what the first one made changes nothing.
func TestVMMatchSecondRunRecordsNoChanges(t *testing.T) {
	m := newVMMatchFixture(t)
	m.seedVM("web-old", m.oldID, true)
	m.seedVM("web-02", m.newID, false)
	m.seedVM("web-04", m.oldID, true)

	vms := func() []*models.VMConfig {
		renamed := testVM("web-01")
		renamed.RenameFrom = "web-old"
		return []*models.VMConfig{renamed, testVM("web-02"), testVM("web-03"), testVM("web-04")}
	}
	if err := m.reconcile(vms()...); err != nil {
		t.Fatalf("first ReconcileVMs() error = %v", err)
	}

	m.f.resetMutations()
	before := len(m.c.Recorder().Records())
	if err := m.reconcile(vms()...); err != nil {
		t.Fatalf("second ReconcileVMs() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	for _, r := range m.c.Recorder().Records()[before:] {
		if r.Action != client.ActionUnchanged {
			t.Errorf("second run recorded %s %s %s", r.Action, r.Endpoint, r.Object)
		}
	}
	if got := len(m.f.objects("virtualization", "virtual-machines")); got != 4 {
		t.Errorf("expected 4 VMs, got %d", got)
	}
}

// 9. A managed VM the YAML does not declare is named only by a run over
// every declared VM, and never deleted. A declared VM skipped for an
// unresolved cluster still claims its managed counterpart.
func TestVMMatchReportsUndeclaredVMsOnlyWhenAsked(t *testing.T) {
	for _, report := range []bool{false, true} {
		t.Run(fmt.Sprintf("report=%v", report), func(t *testing.T) {
			m := newVMMatchFixture(t)
			gone := m.seedVM("web-gone", m.newID, true)
			skipped := m.seedVM("web-skipped", m.oldID, true)
			m.reportUndeclared = report

			lost := &models.VMConfig{Name: "web-skipped", Cluster: "ghost"}
			if err := m.reconcile(testVM("web-01"), lost); err != nil {
				t.Fatalf("ReconcileVMs() error = %v", err)
			}
			named := strings.Contains(m.log.String(), fmt.Sprintf("web-gone (ID %d, cluster new)", gone))
			if named != report {
				t.Errorf("undeclared VM named = %v, want %v:\n%s", named, report, m.log.String())
			}
			if strings.Contains(m.log.String(), fmt.Sprintf("web-skipped (ID %d", skipped)) {
				t.Errorf("the skipped VM's counterpart was reported as undeclared:\n%s", m.log.String())
			}
			for _, mut := range m.f.mutationLog() {
				if mut.method == "DELETE" {
					t.Errorf("a VM was deleted: %+v", mut)
				}
			}
			if m.vm(gone) == nil || m.vm(skipped) == nil {
				t.Error("a managed VM is gone")
			}
		})
	}
}

// 10. The plan of a dry run, and the console, name a matched VM by its name:
// the same match as the apply, nothing written.
func TestVMMatchPlanNamesTheVM(t *testing.T) {
	m := newVMMatchFixture(t)
	id := m.seedVM("web-old", m.oldID, true)
	m.c.SetDryRun(true)

	vm := testVM("web-01")
	vm.RenameFrom = "web-old"
	if err := m.reconcile(vm); err != nil {
		t.Fatalf("ReconcileVMs() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	var changes []client.ChangeRecord
	for _, r := range m.c.Recorder().Changes() {
		if r.Endpoint == "virtual-machines" {
			changes = append(changes, r)
		}
	}
	if len(changes) != 1 || changes[0].Action != client.ActionUpdate || changes[0].ID != id || changes[0].Object != "name=web-01" {
		t.Fatalf("plan = %+v, want one update of VM %d named name=web-01", changes, id)
	}
	if strings.Contains(m.log.String(), fmt.Sprintf("id=%d", id)) {
		t.Errorf("log names the VM by its ID:\n%s", m.log.String())
	}
}
