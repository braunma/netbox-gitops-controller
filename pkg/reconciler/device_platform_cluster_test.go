// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// refOf returns the ID a reference field holds on the only device.
func refOf(t *testing.T, f *fakeNetBox, field string) int {
	t.Helper()
	objs := f.objects("dcim", "devices")
	if len(objs) != 1 {
		t.Fatalf("expected 1 device, got %d", len(objs))
	}
	return utils.GetIDFromObject(objs[0][field])
}

// A device's platform (by slug) and cluster (by name) are written to it, and
// the same YAML again changes nothing.
func TestDevicePlatformAndClusterAreSet(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, _, _ := seedDeviceFoundation(t, f, c)
	platform := f.seed("dcim", "platforms", client.Object{"name": "OS10", "slug": "os10"})
	ctype := f.seed("virtualization", "cluster-types", client.Object{"name": "Isilon", "slug": "isilon"})
	cluster := f.seed("virtualization", "clusters", client.Object{
		"name": "isi", "type": ctype["id"], "scope_type": "dcim.site", "scope_id": siteID,
	})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	if err := c.Cache().LoadSite(testSiteSlug); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}

	device := testDevice("node-01")
	device.Platform = "os10"
	device.Cluster = "isi"
	dr := NewDeviceReconciler(c)
	if err := dr.ReconcileDevices([]*models.DeviceConfig{device}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	if got, want := refOf(t, f, "platform"), utils.GetIDFromObject(platform); got != want {
		t.Errorf("device platform = %d, want %d", got, want)
	}
	if got, want := refOf(t, f, "cluster"), utils.GetIDFromObject(cluster); got != want {
		t.Errorf("device cluster = %d, want %d", got, want)
	}
	if later := dr.LaterClusters(); len(later) != 0 {
		t.Errorf("LaterClusters() = %v, want none for a cluster that exists", later)
	}

	f.resetMutations()
	if err := NewDeviceReconciler(c).ReconcileDevices([]*models.DeviceConfig{device}); err != nil {
		t.Fatalf("ReconcileDevices() second run error = %v", err)
	}
	f.requireMutationCount(t, 0)
}

// Clusters are reconciled after the devices. A device naming a cluster that
// is new in the run is created without it and assigned once the cluster
// exists; the next run then finds nothing to do.
func TestDeviceClusterNewInRunIsAssignedAfterClusters(t *testing.T) {
	f, c := newFakeNetBox(t)
	seedDeviceFoundation(t, f, c)
	if err := c.Cache().LoadSite(testSiteSlug); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}
	device := testDevice("node-01")
	device.Cluster = "isi"
	clusterTypes := []*models.ClusterType{{Name: "Isilon", Slug: "isilon"}}
	clusters := []*models.Cluster{{Name: "isi", TypeSlug: "isilon", SiteSlug: testSiteSlug}}

	run := func() {
		t.Helper()
		dr := NewDeviceReconciler(c)
		if err := dr.ReconcileDevices([]*models.DeviceConfig{device}); err != nil {
			t.Fatalf("ReconcileDevices() error = %v", err)
		}
		vr := NewVirtualizationReconciler(c)
		if err := vr.ReconcileClusterTypes(clusterTypes); err != nil {
			t.Fatalf("ReconcileClusterTypes() error = %v", err)
		}
		if err := vr.ReconcileClusters(clusters); err != nil {
			t.Fatalf("ReconcileClusters() error = %v", err)
		}
		if err := vr.AssignDeviceClusters(dr.LaterClusters()); err != nil {
			t.Fatalf("AssignDeviceClusters() error = %v", err)
		}
	}

	run()
	stored := f.objects("virtualization", "clusters")
	if len(stored) != 1 {
		t.Fatalf("expected the cluster to be created, got %d", len(stored))
	}
	if got, want := refOf(t, f, "cluster"), utils.GetIDFromObject(stored[0]); got != want {
		t.Errorf("device cluster = %d, want %d", got, want)
	}

	f.resetMutations()
	run()
	f.requireMutationCount(t, 0)
}

// A platform or cluster somebody set in the NetBox UI survives a sync whose
// YAML names neither: no request carries the field.
func TestUndeclaredPlatformAndClusterAreLeftAlone(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, roleID, typeID := seedDeviceFoundation(t, f, c)
	platform := f.seed("dcim", "platforms", client.Object{"name": "OS10", "slug": "os10"})
	ctype := f.seed("virtualization", "cluster-types", client.Object{"name": "Isilon", "slug": "isilon"})
	cluster := f.seed("virtualization", "clusters", client.Object{"name": "isi", "type": ctype["id"]})
	f.seed("dcim", "devices", client.Object{
		"name": "node-01", "site": siteID, "role": roleID, "device_type": typeID, "status": "active",
		"platform": platform["id"], "cluster": cluster["id"],
		"tags": []interface{}{map[string]interface{}{"id": c.ManagedTagID()}},
	})
	if err := c.Cache().LoadSite(testSiteSlug); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}

	device := testDevice("node-01")
	device.Serial = "ABC123"
	if err := NewDeviceReconciler(c).ReconcileDevices([]*models.DeviceConfig{device}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	for _, req := range f.mutationLog() {
		for _, field := range []string{"platform", "cluster"} {
			if value, sent := req.body[field]; sent {
				t.Errorf("%s %s sent %s=%v, which the YAML does not declare", req.method, req.path, field, value)
			}
		}
	}
	if got, want := refOf(t, f, "platform"), utils.GetIDFromObject(platform); got != want {
		t.Errorf("device platform = %d after a sync that never mentioned it, want %d", got, want)
	}
}

// An unknown platform does not fail the device: it is created without one.
func TestUnknownDevicePlatformIsLeftUnset(t *testing.T) {
	f, c := newFakeNetBox(t)
	seedDeviceFoundation(t, f, c)
	if err := c.Cache().LoadSite(testSiteSlug); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}
	device := testDevice("node-01")
	device.Platform = "does-not-exist"
	if err := NewDeviceReconciler(c).ReconcileDevices([]*models.DeviceConfig{device}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v, expected an unknown platform to be tolerated", err)
	}
	stored := f.objects("dcim", "devices")
	if len(stored) != 1 {
		t.Fatalf("expected the device to still be created, got %d", len(stored))
	}
	if _, set := stored[0]["platform"]; set {
		t.Errorf("device platform should be unset when the platform is unknown, got %v", stored[0]["platform"])
	}
}
