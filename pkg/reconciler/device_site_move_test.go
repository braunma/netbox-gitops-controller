// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"testing"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// seedDeviceAtOtherSite puts sw-01 at site "old", with or without the
// managed tag, and returns its ID.
func seedDeviceAtOtherSite(t *testing.T, f *fakeNetBox, c *client.NetBoxClient, roleID, typeID int, managed bool) int {
	t.Helper()
	old := f.seed("dcim", "sites", client.Object{"name": "Old", "slug": "old"})
	tags := []interface{}{}
	if managed {
		tags = append(tags, map[string]interface{}{"id": c.ManagedTagID(), "slug": constants.ManagedTagSlug})
	}
	dev := f.seed("dcim", "devices", client.Object{
		"name": "sw-01", "site": utils.GetIDFromObject(old), "role": roleID,
		"device_type": typeID, "status": "active", "asset_tag": "A-1", "tags": tags,
	})
	return utils.GetIDFromObject(dev)
}

// A managed device the YAML moved to another site is found there and moved,
// not created a second time (which failed on its asset tag, or without one
// left a duplicate for prune to delete the original with all it holds).
func TestReconcileDevicesMovesManagedDeviceToDeclaredSite(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, roleID, typeID := seedDeviceFoundation(t, f, c)
	existingID := seedDeviceAtOtherSite(t, f, c, roleID, typeID, true)

	devices := []*models.DeviceConfig{testDevice("sw-01")}
	devices[0].AssetTag = "A-1"
	if err := NewDeviceReconciler(c).ReconcileDevices(devices); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	stored := f.objects("dcim", "devices")
	if len(stored) != 1 {
		t.Fatalf("expected the existing device to be moved, got %d devices", len(stored))
	}
	if id := utils.GetIDFromObject(stored[0]); id != existingID {
		t.Errorf("device id = %d, expected the existing device %d", id, existingID)
	}
	if got := utils.GetIDFromObject(stored[0]["site"]); got != siteID {
		t.Errorf("device site = %d, expected it moved to %d", got, siteID)
	}

	f.resetMutations()
	if err := NewDeviceReconciler(c).ReconcileDevices(devices); err != nil {
		t.Fatalf("second ReconcileDevices() error = %v", err)
	}
	f.requireMutationCount(t, 0)
}

// A device of the same name at another site that this tool does not manage
// may be something unrelated, so it is not taken over.
func TestReconcileDevicesLeavesUnmanagedDeviceAtOtherSite(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, roleID, typeID := seedDeviceFoundation(t, f, c)
	existingID := seedDeviceAtOtherSite(t, f, c, roleID, typeID, false)

	if err := NewDeviceReconciler(c).ReconcileDevices([]*models.DeviceConfig{testDevice("sw-01")}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	stored := f.objects("dcim", "devices")
	if len(stored) != 2 {
		t.Fatalf("expected a new device next to the unmanaged one, got %d devices", len(stored))
	}
	for _, d := range stored {
		if utils.GetIDFromObject(d) == existingID && utils.GetIDFromObject(d["site"]) == siteID {
			t.Errorf("the unmanaged device was moved")
		}
	}
}
