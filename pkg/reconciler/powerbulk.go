// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"sort"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// powerChunk is how many IDs one listing of power ports, outlets or cables
// names: they go into the URL.
const powerChunk = 50

// powerJob is one device whose power ports and outlets are reconciled once
// every device exists.
type powerJob struct {
	device   *models.DeviceConfig
	deviceID int
}

// powerLists holds what the power steps read from NetBox for the devices of
// the run: their power ports and outlets, and the cables on them. Listing
// them for many devices per request replaces a listing per device and a read
// per cable.
//
// It is an optimisation only. A device whose listing failed is not in
// loaded, and is listed on its own exactly as before; a cable that is not in
// cables is read on its own.
type powerLists struct {
	ports         map[int][]client.Object // device ID → its power ports
	portsLoaded   map[int]bool
	outlets       map[int][]client.Object // device ID → its power outlets
	outletsLoaded map[int]bool
	cables        map[int]client.Object
}

func newPowerLists() *powerLists {
	return &powerLists{
		ports: map[int][]client.Object{}, portsLoaded: map[int]bool{},
		outlets: map[int][]client.Object{}, outletsLoaded: map[int]bool{},
		cables: map[int]client.Object{},
	}
}

// listByDevice lists the components of one kind of the given devices, a
// chunk of devices per request, into byDevice and loaded.
func (dr *DeviceReconciler) listByDevice(endpoint string, ids []int, byDevice map[int][]client.Object, loaded map[int]bool) {
	var todo []int
	for _, id := range ids {
		if id > 0 && !loaded[id] {
			todo = append(todo, id)
		}
	}
	sort.Ints(todo)
	for start := 0; start < len(todo); start += powerChunk {
		chunk := todo[start:min(start+powerChunk, len(todo))]
		objs, err := dr.client.Filter("dcim", endpoint, map[string]interface{}{"device_id": chunk})
		if err != nil {
			dr.logger.Debug("  → could not list the %s of %d devices at once, listing them one by one: %v", endpoint, len(chunk), err)
			continue
		}
		for _, id := range chunk {
			loaded[id] = true
		}
		for _, obj := range objs {
			id := utils.GetIDFromObject(obj["device"])
			byDevice[id] = append(byDevice[id], obj)
		}
	}
}

// loadPowerPorts lists the power ports of the devices that are not loaded yet.
func (dr *DeviceReconciler) loadPowerPorts(ids []int) {
	dr.listByDevice("power-ports", ids, dr.power.ports, dr.power.portsLoaded)
}

// loadPowerOutlets lists the power outlets of the devices that are not
// loaded yet.
func (dr *DeviceReconciler) loadPowerOutlets(ids []int) {
	dr.listByDevice("power-outlets", ids, dr.power.outlets, dr.power.outletsLoaded)
}

// powerPortsOf returns the power ports of a device: from the listing of the
// run, or from NetBox where that has none for it.
func (dr *DeviceReconciler) powerPortsOf(deviceID int) ([]client.Object, error) {
	if dr.power.portsLoaded[deviceID] {
		return dr.power.ports[deviceID], nil
	}
	ports, err := dr.client.Filter("dcim", "power-ports", map[string]interface{}{"device_id": deviceID})
	if err != nil {
		return nil, err
	}
	dr.power.ports[deviceID], dr.power.portsLoaded[deviceID] = ports, true
	return ports, nil
}

// forgetPowerPorts drops the listed ports of a device the run just gave new
// ones, so the next reader lists them again.
func (dr *DeviceReconciler) forgetPowerPorts(deviceID int) {
	delete(dr.power.ports, deviceID)
	delete(dr.power.portsLoaded, deviceID)
}

// powerOutletsOf is powerPortsOf for a device's outlets.
func (dr *DeviceReconciler) powerOutletsOf(deviceID int) ([]client.Object, error) {
	if dr.power.outletsLoaded[deviceID] {
		return dr.power.outlets[deviceID], nil
	}
	outlets, err := dr.client.Filter("dcim", "power-outlets", map[string]interface{}{"device_id": deviceID})
	if err != nil {
		return nil, err
	}
	dr.power.outlets[deviceID], dr.power.outletsLoaded[deviceID] = outlets, true
	return outlets, nil
}

// loadCables reads the cables with these IDs, a chunk per request.
func (dr *DeviceReconciler) loadCables(ids []int) {
	seen := map[int]bool{}
	var todo []int
	for _, id := range ids {
		if _, have := dr.power.cables[id]; id > 0 && !have && !seen[id] {
			seen[id] = true
			todo = append(todo, id)
		}
	}
	sort.Ints(todo)
	for start := 0; start < len(todo); start += powerChunk {
		chunk := todo[start:min(start+powerChunk, len(todo))]
		objs, err := dr.client.Filter("dcim", "cables", map[string]interface{}{"id": chunk})
		if err != nil {
			dr.logger.Debug("  → could not read %d cables at once, reading them one by one: %v", len(chunk), err)
			continue
		}
		for _, obj := range objs {
			dr.power.cables[utils.GetIDFromObject(obj)] = obj
		}
	}
}

// cable returns a cable: from the ones loadCables read, or from NetBox.
func (dr *DeviceReconciler) cable(id int) (client.Object, error) {
	if c, ok := dr.power.cables[id]; ok {
		return c, nil
	}
	c, err := dr.client.Get("dcim", "cables", id)
	if err != nil {
		return nil, err
	}
	dr.power.cables[id] = c
	return c, nil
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
