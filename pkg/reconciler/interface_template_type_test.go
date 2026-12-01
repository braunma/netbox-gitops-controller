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
