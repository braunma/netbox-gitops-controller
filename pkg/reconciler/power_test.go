// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// psuType is a device type with two PSUs rated 1100 W.
var psuType = &models.DeviceType{Slug: testDeviceTypeSlug, PowerPorts: []models.PowerPortTemplate{
	{Name: "PSU1", Type: "iec-60320-c14", MaximumDraw: 1100},
	{Name: "PSU2", Type: "iec-60320-c14", MaximumDraw: 1100},
}}

// seedPowerDevice seeds an existing device that has PSU1 with the given draws
// and no PSU2, as a device created before the type declared its PSUs would.
func seedPowerDevice(t *testing.T, f *fakeNetBox, c *client.NetBoxClient, maximum, allocated interface{}) int {
	t.Helper()
	siteID, _, _ := seedDeviceFoundation(t, f, c)
	if err := c.Cache().LoadSite("berlin-dc"); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}
	dev := f.seed("dcim", "devices", client.Object{"name": "srv-01", "site": siteID, "tags": managedTags(c)})
	devID := utils.GetIDFromObject(dev)
	f.seed("dcim", "power-ports", client.Object{"name": "PSU1", "device": devID, "type": "iec-60320-c14",
		"maximum_draw": maximum, "allocated_draw": allocated})
	return devID
}

func powerPorts(f *fakeNetBox) map[string]client.Object {
	out := map[string]client.Object{}
	for _, p := range f.objects("dcim", "power-ports") {
		out[p["name"].(string)] = p
	}
	return out
}

func reconcilePower(t *testing.T, c *client.NetBoxClient, dev *models.DeviceConfig) {
	t.Helper()
	dr := NewDeviceReconciler(c)
	dr.SetDeviceTypes([]*models.DeviceType{psuType})
	if err := dr.ReconcileDevices([]*models.DeviceConfig{dev}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
}

// Without a power block, the template fills what NetBox holds nothing for and
// the missing PSU is created; both carry the managed tag afterwards, and a
// second run changes nothing.
func TestPowerPortsFromTemplate(t *testing.T) {
	f, c := newFakeNetBox(t)
	seedPowerDevice(t, f, c, nil, nil)

	reconcilePower(t, c, testDevice("srv-01"))
	ports := powerPorts(f)
	if len(ports) != 2 {
		t.Fatalf("expected PSU1 and PSU2, got %v", ports)
	}
	for _, name := range []string{"PSU1", "PSU2"} {
		if got := drawValue(ports[name]["maximum_draw"]); got != 1100 {
			t.Errorf("%s maximum_draw = %v, want 1100 from the template", name, ports[name]["maximum_draw"])
		}
	}
	// PSU2 is created with the managed tag; PSU1, which NetBox created
	// untagged with the device, gets it added.
	for _, name := range []string{"PSU1", "PSU2"} {
		if !cableHasTag(ports[name], c.ManagedTagID()) {
			t.Errorf("%s has tags %v, want the managed tag", name, ports[name]["tags"])
		}
	}

	f.resetMutations()
	reconcilePower(t, c, testDevice("srv-01"))
	for _, m := range f.mutationLog() {
		if strings.Contains(m.path, "power-ports") {
			t.Errorf("second run wrote a power port: %+v", m)
		}
	}
}

// A value somebody else set (a scan) is not the YAML's to overwrite.
func TestPowerPortsKeepScannedValues(t *testing.T) {
	f, c := newFakeNetBox(t)
	seedPowerDevice(t, f, c, float64(1400), float64(660))

	reconcilePower(t, c, testDevice("srv-01"))
	psu1 := powerPorts(f)["PSU1"]
	if drawValue(psu1["maximum_draw"]) != 1400 || drawValue(psu1["allocated_draw"]) != 660 {
		t.Errorf("PSU1 = %v / %v, want the scanned 1400 / 660 kept", psu1["maximum_draw"], psu1["allocated_draw"])
	}
}

// A power block owns the values and sets them on every port.
func TestPowerPortsFromYAML(t *testing.T) {
	f, c := newFakeNetBox(t)
	seedPowerDevice(t, f, c, float64(1400), float64(660))

	dev := testDevice("srv-01")
	dev.Power = &models.PowerDraw{MaximumDraw: 750, AllocatedDraw: 420}
	reconcilePower(t, c, dev)
	for name, p := range powerPorts(f) {
		if drawValue(p["maximum_draw"]) != 750 || drawValue(p["allocated_draw"]) != 420 {
			t.Errorf("%s = %v / %v, want 750 / 420 from the YAML", name, p["maximum_draw"], p["allocated_draw"])
		}
	}
}

// Only the declared field is owned; the other keeps its value.
func TestPowerPortsPartialYAML(t *testing.T) {
	f, c := newFakeNetBox(t)
	seedPowerDevice(t, f, c, float64(1400), nil)

	dev := testDevice("srv-01")
	dev.Power = &models.PowerDraw{AllocatedDraw: 500}
	reconcilePower(t, c, dev)
	psu1 := powerPorts(f)["PSU1"]
	if drawValue(psu1["maximum_draw"]) != 1400 || drawValue(psu1["allocated_draw"]) != 500 {
		t.Errorf("PSU1 = %v / %v, want 1400 kept and 500 set", psu1["maximum_draw"], psu1["allocated_draw"])
	}
}

// A module bay the device type gained after the device was created is
// created from the template, tagged, and the module goes into it. A bay
// the type does not define is still skipped.
func TestModuleIntoBayAddedToTheTypeLater(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, roleID, deviceTypeID := seedDeviceFoundation(t, f, c)
	f.seed("dcim", "module-types", client.Object{"model": "7DWXY", "slug": "7dwxy"})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	f.seed("dcim", "devices", client.Object{
		"name": "srv-01", "site": siteID, "role": roleID, "device_type": deviceTypeID,
		"status": "active", "tags": managedTags(c),
	})

	dr := NewDeviceReconciler(c)
	dr.SetDeviceTypes([]*models.DeviceType{{Slug: testDeviceTypeSlug, ModuleBays: []models.ModuleBayTemplate{
		{Name: "PSU-1", Position: "1"},
	}}})
	dev := testDevice("srv-01", withStatus("active"), withModules(
		models.ModuleConfig{Name: "PSU-1", ModuleTypeSlug: "7dwxy"},
		models.ModuleConfig{Name: "PSU-9", ModuleTypeSlug: "7dwxy"}, // not a bay of the type
	))
	if err := dr.ReconcileDevices([]*models.DeviceConfig{dev}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}

	bays := f.objects("dcim", "module-bays")
	if len(bays) != 1 || bays[0]["name"] != "PSU-1" || bays[0]["position"] != "1" {
		t.Fatalf("module bays = %v; want PSU-1 at position 1 only", bays)
	}
	if !cableHasTag(bays[0], c.ManagedTagID()) {
		t.Errorf("PSU-1 was created with tags %v, want the managed tag", bays[0]["tags"])
	}
	modules := f.objects("dcim", "modules")
	if len(modules) != 1 || utils.GetIDFromObject(modules[0]["module_bay"]) != utils.GetIDFromObject(bays[0]) {
		t.Errorf("modules = %v; want one, in the created bay", modules)
	}
}
