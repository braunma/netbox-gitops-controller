// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"sort"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// powerJob is one device whose power ports and outlets are reconciled once
// every device exists.
type powerJob struct {
	device   *models.DeviceConfig
	deviceID int
}

// componentsOf returns the components of one kind of a device: from the read
// store, listed for many devices per request (loadComponents), or listed for
// this device on its own. A device the run gave new ones is listed again.
func (dr *DeviceReconciler) componentsOf(endpoint string, deviceID int) ([]client.Object, error) {
	dr.client.Load("dcim", endpoint, "device_id", deviceID)
	if objs, ok := dr.client.Listed("dcim", endpoint, "device_id", deviceID); ok {
		return objs, nil
	}
	return dr.client.Filter("dcim", endpoint, map[string]interface{}{"device_id": deviceID})
}

// cable returns a cable: from the read store, where loadCables read it with
// others, or from NetBox.
func (dr *DeviceReconciler) cable(id int) (client.Object, error) {
	if objs, err := dr.client.Filter("dcim", "cables", map[string]interface{}{"id": id}); err == nil && len(objs) == 1 {
		return objs[0], nil
	}
	return dr.client.Get("dcim", "cables", id)
}

// reconciledIDs returns the IDs of the devices this run reconciled, sorted.
func (dr *DeviceReconciler) reconciledIDs() []int {
	ids := make([]int, 0, len(dr.reconciled))
	for id := range dr.reconciled {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids
}
