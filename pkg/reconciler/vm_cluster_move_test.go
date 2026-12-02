// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"testing"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// seedVMInOtherCluster sets up clusters "old" and "new" at one site and puts
// web-01 in "old", with or without the managed tag. It returns the VM's ID and
// the ID of cluster "new".
func seedVMInOtherCluster(t *testing.T, f *fakeNetBox, c *client.NetBoxClient, managed bool) (vmID, newClusterID int) {
	t.Helper()
	site := f.seed("dcim", "sites", client.Object{"name": "Berlin DC", "slug": "berlin-dc"})
	siteID := utils.GetIDFromObject(site)
	ct := f.seed("virtualization", "cluster-types", client.Object{"name": "Proxmox", "slug": "proxmox"})
	oldCluster := f.seed("virtualization", "clusters", client.Object{
		"name": "old", "type": utils.GetIDFromObject(ct), "site": siteID,
	})
	newCluster := f.seed("virtualization", "clusters", client.Object{
		"name": "new", "type": utils.GetIDFromObject(ct), "site": siteID,
	})
	tags := []interface{}{}
	if managed {
		tags = append(tags, map[string]interface{}{"id": c.ManagedTagID(), "slug": constants.ManagedTagSlug})
	}
	vm := f.seed("virtualization", "virtual-machines", client.Object{
		"name": "web-01", "cluster": utils.GetIDFromObject(oldCluster), "site": siteID,
		"status": "active", "tags": tags,
	})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	return utils.GetIDFromObject(vm), utils.GetIDFromObject(newCluster)
}

// A managed VM the YAML moved to another cluster is found there and moved,
// not created a second time (which failed on moving its primary address, or
// left a duplicate for prune to delete the original with all it holds).
func TestReconcileVMsMovesManagedVMToDeclaredCluster(t *testing.T) {
	f, c := newFakeNetBox(t)
	existingID, newClusterID := seedVMInOtherCluster(t, f, c, true)

	vms := []*models.VMConfig{{Name: "web-01", Cluster: "new", Status: "active"}}
	if err := NewVirtualizationReconciler(c).ReconcileVMs(vms); err != nil {
		t.Fatalf("ReconcileVMs() error = %v", err)
	}
	stored := f.objects("virtualization", "virtual-machines")
	if len(stored) != 1 {
		t.Fatalf("expected the existing VM to be moved, got %d VMs", len(stored))
	}
	if id := utils.GetIDFromObject(stored[0]); id != existingID {
		t.Errorf("VM id = %d, expected the existing VM %d", id, existingID)
	}
	if got := utils.GetIDFromObject(stored[0]["cluster"]); got != newClusterID {
		t.Errorf("VM cluster = %d, expected it moved to %d", got, newClusterID)
	}

	f.resetMutations()
	if err := NewVirtualizationReconciler(c).ReconcileVMs(vms); err != nil {
		t.Fatalf("second ReconcileVMs() error = %v", err)
	}
	f.requireMutationCount(t, 0)
}

// A VM of the same name in another cluster that this tool does not manage may
// be something unrelated, so it is not taken over.
func TestReconcileVMsLeavesUnmanagedVMInOtherCluster(t *testing.T) {
	f, c := newFakeNetBox(t)
	existingID, newClusterID := seedVMInOtherCluster(t, f, c, false)

	vms := []*models.VMConfig{{Name: "web-01", Cluster: "new", Status: "active"}}
	if err := NewVirtualizationReconciler(c).ReconcileVMs(vms); err != nil {
		t.Fatalf("ReconcileVMs() error = %v", err)
	}
	stored := f.objects("virtualization", "virtual-machines")
	if len(stored) != 2 {
		t.Fatalf("expected a new VM next to the unmanaged one, got %d VMs", len(stored))
	}
	for _, vm := range stored {
		if utils.GetIDFromObject(vm) == existingID && utils.GetIDFromObject(vm["cluster"]) == newClusterID {
			t.Errorf("the unmanaged VM was moved")
		}
	}
}
