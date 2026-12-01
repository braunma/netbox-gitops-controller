// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// A device whose device type was changed lacks the new template's interfaces,
// since NetBox does not re-apply templates. A template interface declared
// without a type is then created with the template's type: NetBox requires
// one. An interface the device already has keeps its own type.
func TestReconcileDevicesCreatesMissingTemplateInterfaceWithItsType(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, roleID, typeID := seedDeviceFoundation(t, f, c)
	dev := f.seed("dcim", "devices", client.Object{
		"name": "sw-01", "site": siteID, "role": roleID, "device_type": typeID, "status": "active",
	})
	f.seed("dcim", "interfaces", client.Object{
		"name": "eth0", "device": utils.GetIDFromObject(dev), "type": "1000base-t", "enabled": true,
	})

	dr := NewDeviceReconciler(c)
	dr.SetDeviceTypes([]*models.DeviceType{{Slug: testDeviceTypeSlug, Interfaces: []models.InterfaceTemplate{
		{Name: "idrac", Type: "1000base-t"},
		{Name: "eth0", Type: "10gbase-x-sfpp"},
	}}})
	devices := []*models.DeviceConfig{testDevice("sw-01", withInterfaces(
		models.InterfaceConfig{Name: "idrac", Label: "oob mgmt"},
		models.InterfaceConfig{Name: "eth0", Label: "uplink"},
	))}
	if err := dr.ReconcileDevices(devices); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}

	types := map[string]interface{}{}
	for _, i := range f.objects("dcim", "interfaces") {
		types[i["name"].(string)] = i["type"]
	}
	if types["idrac"] != "1000base-t" {
		t.Errorf("idrac type = %v, expected the template's 1000base-t", types["idrac"])
	}
	if types["eth0"] != "1000base-t" {
		t.Errorf("eth0 type = %v, expected its own type to be kept", types["eth0"])
	}
}

// A template interface renamed with rename_from is looked up under its old
// name too: the old interface exists, so it keeps its type through the rename.
func TestReconcileDevicesRenamedTemplateInterfaceKeepsItsType(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, roleID, typeID := seedDeviceFoundation(t, f, c)
	dev := f.seed("dcim", "devices", client.Object{
		"name": "sw-01", "site": siteID, "role": roleID, "device_type": typeID, "status": "active",
	})
	f.seed("dcim", "interfaces", client.Object{
		"name": "eth-old", "device": utils.GetIDFromObject(dev), "type": "1000base-t", "enabled": true,
		"tags": managedTags(c),
	})

	dr := NewDeviceReconciler(c)
	dr.SetDeviceTypes([]*models.DeviceType{{Slug: testDeviceTypeSlug, Interfaces: []models.InterfaceTemplate{
		{Name: "eth0", Type: "10gbase-x-sfpp"},
	}}})
	devices := []*models.DeviceConfig{testDevice("sw-01", withInterfaces(
		models.InterfaceConfig{Name: "eth0", RenameFrom: "eth-old"},
	))}
	if err := dr.ReconcileDevices(devices); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}

	ifaces := f.objects("dcim", "interfaces")
	if len(ifaces) != 1 {
		t.Fatalf("got %d interfaces, expected the one renamed in place", len(ifaces))
	}
	if ifaces[0]["name"] != "eth0" || ifaces[0]["type"] != "1000base-t" {
		t.Errorf("interface = %v %v, expected eth0 keeping 1000base-t", ifaces[0]["name"], ifaces[0]["type"])
	}
}

// Rear ports follow the interfaces' rule: a missing template port is created
// with the template's type, an existing one keeps its own.
func TestReconcileDevicesTemplateRearPortTypes(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, roleID, typeID := seedDeviceFoundation(t, f, c)
	dev := f.seed("dcim", "devices", client.Object{
		"name": "sw-01", "site": siteID, "role": roleID, "device_type": typeID, "status": "active",
	})
	f.seed("dcim", "rear-ports", client.Object{
		"name": "rp1", "device": utils.GetIDFromObject(dev), "type": "sc", "positions": 1,
	})

	dr := NewDeviceReconciler(c)
	dr.SetDeviceTypes([]*models.DeviceType{{Slug: testDeviceTypeSlug, RearPorts: []models.PortTemplate{
		{Name: "rp1", Type: "lc"},
		{Name: "rp2", Type: "lc"},
	}}})
	device := testDevice("sw-01")
	device.RearPorts = []models.RearPortConfig{{Name: "rp1", Label: "a"}, {Name: "rp2", Label: "b"}}
	if err := dr.ReconcileDevices([]*models.DeviceConfig{device}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}

	types := map[string]interface{}{}
	for _, p := range f.objects("dcim", "rear-ports") {
		types[p["name"].(string)] = p["type"]
	}
	if types["rp1"] != "sc" {
		t.Errorf("rp1 type = %v, expected its own sc to be kept", types["rp1"])
	}
	if types["rp2"] != "lc" {
		t.Errorf("rp2 type = %v, expected the template's lc", types["rp2"])
	}
}
