// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// A port the device type template defines is the hardware's, not the YAML's:
// once listed (and so tagged), then dropped from the YAML again, it must
// survive a prune. A port the YAML created beside the template is pruned.
func TestPruneKeepsTemplatePorts(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, _, _ := seedDeviceFoundation(t, f, c)
	if err := c.Cache().LoadSite("berlin-dc"); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}
	dev := f.seed("dcim", "devices", client.Object{"name": "sw-01", "site": siteID, "tags": managedTags(c)})
	devID := utils.GetIDFromObject(dev)
	// eth0 is a template port that an earlier apply tagged; eth9 is not in
	// the template and was created by an earlier YAML that no longer lists it.
	eth0 := f.seed("dcim", "interfaces", client.Object{"name": "eth0", "device": devID, "type": "1000base-t", "tags": managedTags(c)})
	eth9 := f.seed("dcim", "interfaces", client.Object{"name": "eth9", "device": devID, "type": "virtual", "tags": managedTags(c)})

	dr := NewDeviceReconciler(c)
	dr.SetDeviceTypes([]*models.DeviceType{{Slug: testDeviceTypeSlug, Interfaces: []models.InterfaceTemplate{{Name: "eth0", Type: "1000base-t"}}}})
	if err := dr.ReconcileDevices([]*models.DeviceConfig{testDevice("sw-01")}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	if err := c.Prune([]client.PruneTarget{{App: "dcim", Endpoint: "interfaces"}}); err != nil {
		t.Fatalf("Prune() error = %v", err)
	}
	left := map[int]bool{}
	for _, iface := range f.objects("dcim", "interfaces") {
		left[utils.GetIDFromObject(iface)] = true
	}
	if !left[utils.GetIDFromObject(eth0)] {
		t.Error("template port eth0 was pruned although the device type defines it")
	}
	if left[utils.GetIDFromObject(eth9)] {
		t.Error("eth9, created by the YAML and no longer listed, should have been pruned")
	}
}

// A declared template port without a type is sent with the template's type,
// so it can be created again should it ever be missing in NetBox.
func TestTemplatePortTypeFallback(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, _, _ := seedDeviceFoundation(t, f, c)
	if err := c.Cache().LoadSite("berlin-dc"); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}
	f.seed("dcim", "devices", client.Object{"name": "pp-01", "site": siteID, "tags": managedTags(c)})
	dr := NewDeviceReconciler(c)
	dr.SetDeviceTypes([]*models.DeviceType{{Slug: testDeviceTypeSlug,
		FrontPorts: []models.PortTemplate{{Name: "1", Type: "lc", RearPort: "1"}},
		RearPorts:  []models.PortTemplate{{Name: "1", Type: "lc"}}}})
	panel := testDevice("pp-01")
	panel.RearPorts = []models.RearPortConfig{{Name: "1"}}
	panel.FrontPorts = []models.FrontPortConfig{{Name: "1", RearPort: "1"}}
	if err := dr.ReconcileDevices([]*models.DeviceConfig{panel}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	for _, kind := range []string{"rear-ports", "front-ports"} {
		ports := f.objects("dcim", kind)
		if len(ports) != 1 || ports[0]["type"] != "lc" {
			t.Errorf("%s = %v, want one port with type lc from the template", kind, ports)
		}
	}
}

// A device the dry run skips (its parent is not in NetBox yet) keeps its own
// tagged ports, and only those: the plan still deletes another device's
// undeclared port, as the apply will.
func TestPruneKeepsOnlyTheSkippedDevicesParts(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, _, _ := seedDeviceFoundation(t, f, c)
	if err := c.Cache().LoadSite("berlin-dc"); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}
	sw := f.seed("dcim", "devices", client.Object{"name": "sw-01", "site": siteID, "tags": managedTags(c)})
	eth9 := f.seed("dcim", "interfaces", client.Object{"name": "eth9", "device": utils.GetIDFromObject(sw), "type": "virtual", "tags": managedTags(c)})
	blade := f.seed("dcim", "devices", client.Object{"name": "blade-01", "site": siteID, "tags": managedTags(c)})
	bladeNIC := f.seed("dcim", "interfaces", client.Object{"name": "nic0", "device": utils.GetIDFromObject(blade), "type": "virtual", "tags": managedTags(c)})

	c.SetDryRun(true)
	child := testDevice("blade-01")
	child.ParentDevice, child.DeviceBay = "chassis-new", "Bay 1"
	dr := NewDeviceReconciler(c)
	if err := dr.ReconcileDevices([]*models.DeviceConfig{testDevice("sw-01"), child}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	c.SetDryRun(false) // so the prune's deletions can be read off the fake
	if err := c.Prune([]client.PruneTarget{{App: "dcim", Endpoint: "interfaces"}, {App: "dcim", Endpoint: "devices"}}); err != nil {
		t.Fatalf("Prune() error = %v", err)
	}
	left := map[int]bool{}
	for _, kind := range []string{"interfaces", "devices"} {
		for _, obj := range f.objects("dcim", kind) {
			left[utils.GetIDFromObject(obj)] = true
		}
	}
	if !left[utils.GetIDFromObject(bladeNIC)] || !left[utils.GetIDFromObject(blade)] {
		t.Error("the skipped blade or its port was pruned")
	}
	if left[utils.GetIDFromObject(eth9)] {
		t.Error("sw-01's undeclared eth9 was kept; a skipped device must not stop prune for other devices")
	}
}

// The untagged template components of many devices are listed in one request
// per kind, and tagged.
func TestTemplateComponentsTaggedInOneRequest(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, _, _ := seedDeviceFoundation(t, f, c)
	if err := c.Cache().LoadSite("berlin-dc"); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}
	var devices []*models.DeviceConfig
	for _, name := range []string{"sw-01", "sw-02", "sw-03"} {
		dev := f.seed("dcim", "devices", client.Object{"name": name, "site": siteID, "tags": managedTags(c)})
		f.seed("dcim", "console-ports", client.Object{"name": "con0", "device": utils.GetIDFromObject(dev)})
		devices = append(devices, testDevice(name))
	}
	f.resetMutations()
	dr := NewDeviceReconciler(c)
	dr.SetDeviceTypes([]*models.DeviceType{{Slug: testDeviceTypeSlug, ConsolePorts: []models.ConsolePortTemplate{{Name: "con0"}}}})
	if err := dr.ReconcileDevices(devices); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	if n := f.listCount("/api/dcim/console-ports/"); n != 1 {
		t.Errorf("console ports were listed %d times, want once for all three devices", n)
	}
	for _, p := range f.objects("dcim", "console-ports") {
		if !cableHasTag(p, c.ManagedTagID()) {
			t.Errorf("console port of device %v has tags %v, want the managed tag", p["device"], p["tags"])
		}
	}
}
