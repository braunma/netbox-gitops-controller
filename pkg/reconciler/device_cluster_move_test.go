// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// clusterMoveFixture is an existing device at testSiteSlug and its cluster,
// which NetBox still holds at another site while the YAML declares it at
// the device's site.
type clusterMoveFixture struct {
	f         *fakeNetBox
	c         *client.NetBoxClient
	siteID    int
	clusterID int
	device    *models.DeviceConfig
	types     []*models.ClusterType
	clusters  []*models.Cluster
}

func newClusterMoveFixture(t *testing.T) *clusterMoveFixture {
	t.Helper()
	f, c := newFakeNetBox(t)
	siteID, roleID, typeID := seedDeviceFoundation(t, f, c)
	other := f.seed("dcim", "sites", client.Object{"name": "Steglitz", "slug": "steglitz"})
	managed := []interface{}{map[string]interface{}{"id": c.ManagedTagID()}}
	f.seed("extras", "tags", client.Object{"name": "Production", "slug": "production"})
	ctype := f.seed("virtualization", "cluster-types", client.Object{"name": "Elastic", "slug": "elastic", "tags": managed})
	cluster := f.seed("virtualization", "clusters", client.Object{
		"name": "es", "type": ctype["id"], "scope_type": "dcim.site", "scope_id": other["id"], "tags": managed,
	})
	f.seed("dcim", "devices", client.Object{
		"name": "node-01", "site": siteID, "role": roleID, "device_type": typeID, "status": "active",
		"tags": managed,
	})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	if err := c.Cache().LoadSite(testSiteSlug); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}
	device := testDevice("node-01")
	device.Cluster = "es"
	device.Tags = []string{"production"}
	return &clusterMoveFixture{
		f: f, c: c, siteID: siteID, clusterID: utils.GetIDFromObject(cluster), device: device,
		types:    []*models.ClusterType{{Name: "Elastic", Slug: "elastic"}},
		clusters: []*models.Cluster{{Name: "es", TypeSlug: "elastic", SiteSlug: testSiteSlug}},
	}
}

// run reconciles the device, then the clusters, then assigns the devices the
// device phase left to them, as a sync does.
func (fx *clusterMoveFixture) run(t *testing.T) *DeviceReconciler {
	t.Helper()
	dr := NewDeviceReconciler(fx.c)
	dr.SetClusters(fx.clusters)
	if err := dr.ReconcileDevices([]*models.DeviceConfig{fx.device}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	vr := NewVirtualizationReconciler(fx.c)
	if err := vr.ReconcileClusterTypes(fx.types); err != nil {
		t.Fatalf("ReconcileClusterTypes() error = %v", err)
	}
	if err := vr.ReconcileClusters(fx.clusters); err != nil {
		t.Fatalf("ReconcileClusters() error = %v", err)
	}
	if err := vr.AssignDeviceClusters(dr.LaterClusters()); err != nil {
		t.Fatalf("AssignDeviceClusters() error = %v", err)
	}
	return dr
}

// NetBox refuses a device whose cluster belongs to another site. A sync that
// moves the cluster to the device's site and assigns the device to it must
// therefore leave the cluster off the device until the cluster has moved,
// then assign it, keeping the device's tags; the next run finds nothing to
// do.
func TestDeviceClusterMovedInRunIsAssignedAfterClusters(t *testing.T) {
	fx := newClusterMoveFixture(t)

	dr := fx.run(t)
	if later := dr.LaterClusters(); len(later) != 1 || later[0].Device != "node-01" || later[0].Cluster != "es" {
		t.Fatalf("LaterClusters() = %v, want node-01 waiting for es", later)
	}

	clusterMoved, deviceAssigned := -1, -1
	for i, req := range fx.f.mutationLog() {
		switch {
		case strings.Contains(req.path, "/virtualization/clusters/") && req.body["scope_id"] != nil:
			clusterMoved = i
		case strings.Contains(req.path, "/dcim/devices/") && req.body["cluster"] != nil:
			if deviceAssigned >= 0 {
				t.Errorf("the device's cluster was sent twice")
			}
			deviceAssigned = i
		}
	}
	if clusterMoved < 0 || deviceAssigned < 0 {
		t.Fatalf("expected the cluster to move and the device to be assigned; requests: %v", fx.f.mutationLog())
	}
	if deviceAssigned < clusterMoved {
		t.Errorf("the device was assigned (request %d) before its cluster moved to its site (request %d); NetBox refuses that", deviceAssigned, clusterMoved)
	}
	if got := siteIDFromScope(fx.f.objects("virtualization", "clusters")[0]); got != fx.siteID {
		t.Errorf("cluster site = %d, want %d", got, fx.siteID)
	}
	if got := refOf(t, fx.f, "cluster"); got != fx.clusterID {
		t.Errorf("device cluster = %d, want %d", got, fx.clusterID)
	}
	stored := fx.f.objects("dcim", "devices")[0]
	fx.f.mu.Lock()
	kept := fx.f.objectHasTagSlugLocked(stored, "production")
	fx.f.mu.Unlock()
	if !kept {
		t.Errorf("device tags = %v after the cluster was assigned, want production kept", stored["tags"])
	}

	fx.f.resetMutations()
	if dr := fx.run(t); len(dr.LaterClusters()) != 0 {
		t.Errorf("LaterClusters() = %v on the second run, want none once the cluster is at the device's site", dr.LaterClusters())
	}
	fx.f.requireMutationCount(t, 0)
}

// A dry run plans the same: the device waits for its cluster, the cluster
// move and the assignment are reported, and nothing is written.
func TestDeviceClusterMovedInRunDryRun(t *testing.T) {
	fx := newClusterMoveFixture(t)
	fx.c.SetDryRun(true)

	dr := fx.run(t)
	if later := dr.LaterClusters(); len(later) != 1 || later[0].DeviceID == 0 {
		t.Errorf("LaterClusters() = %v, want the existing node-01 waiting for es", later)
	}
	fx.f.requireMutationCount(t, 0)
	if _, set := fx.f.objects("dcim", "devices")[0]["cluster"]; set {
		t.Errorf("a dry run assigned the cluster")
	}
}

// A cluster the YAML does not declare at the device's site is not one this
// run moves there: the device gets it straight away, as before, and NetBox
// (or the lint rule cluster-site) reports the conflict.
func TestDeviceClusterAtOtherSiteNotMovedIsSetDirectly(t *testing.T) {
	for name, clusters := range map[string][]*models.Cluster{
		"declared elsewhere": {{Name: "es", TypeSlug: "elastic", SiteSlug: "steglitz"}},
		"not declared":       nil,
	} {
		t.Run(name, func(t *testing.T) {
			fx := newClusterMoveFixture(t)
			dr := NewDeviceReconciler(fx.c)
			dr.SetClusters(clusters)
			if err := dr.ReconcileDevices([]*models.DeviceConfig{fx.device}); err != nil {
				t.Fatalf("ReconcileDevices() error = %v", err)
			}
			if later := dr.LaterClusters(); len(later) != 0 {
				t.Errorf("LaterClusters() = %v, want none", later)
			}
			if got := refOf(t, fx.f, "cluster"); got != fx.clusterID {
				t.Errorf("device cluster = %d, want %d", got, fx.clusterID)
			}
		})
	}
}
