// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// writeLibrary lays out a small clone of the community library.
func writeLibrary(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"device-types/Dell/PowerEdge-R7725.yaml": `manufacturer: Dell
model: PowerEdge R7725
slug: dell-poweredge-r7725
module-bays:
  - { name: OCP-1, position: OCP-1 }
  - { name: PSU-2, position: PSU-2 }
  - { name: PSU1, position: PSU1 }
`,
		"device-types/Dell/PowerSwitch-s5248f-on.yaml": `manufacturer: Dell
model: PowerSwitch S5248F-ON
slug: dell-powerswitch-s5248f-on
power-ports:
  - { name: PS1, type: iec-60320-c14, maximum_draw: 647 }
  - { name: PS2, type: iec-60320-c14, maximum_draw: 647 }
`,
		"device-types/Dell/broken.yaml": "manufacturer: Dell\nno_such_field: 1\n",
		"device-types/Other/thing.yaml": "manufacturer: Other\nmodel: PowerEdge R7725\nslug: other-thing\n",
		"module-types/Dell/7DWXY.yml": `manufacturer: Dell
model: 7DWXY
part_number: D1400E-S0
power-ports:
  - { name: "PSU-{module}", type: iec-60320-c14, maximum_draw: 1400 }
`,
	}
	for rel, content := range files {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func psuCheckDataset() loader.Dataset {
	iface := []models.InterfaceTemplate{{Name: "eth0", Type: "1000base-t"}}
	psuBays := []models.ModuleBayTemplate{{Name: "PSU-1", Position: "1"}, {Name: "PSU-2", Position: "2"}}
	return loader.Dataset{
		DeviceTypes: []*models.DeviceType{
			{Slug: "poweredge-r7725", Model: "PowerEdge R7725", Manufacturer: "Dell", Interfaces: iface},
			{Slug: "dell-s5248f-on", Model: "S5248F-ON", Manufacturer: "Dell", Interfaces: iface},
			{Slug: "poweredge-r7615", Model: "PowerEdge R7615", Manufacturer: "Dell", Interfaces: iface, ModuleBays: psuBays},
			{Slug: "poweredge-r740", Model: "PowerEdge R740", Manufacturer: "Dell", Interfaces: iface, ModuleBays: psuBays},
			{Slug: "panel", Model: "Panel", Manufacturer: "Generic"},
			{Slug: "unused", Model: "Unused", Manufacturer: "Dell", Interfaces: iface},
		},
		ModuleTypes: []*models.ModuleType{
			{Model: "0CMPGMA03", Slug: "0cmpgma03", Manufacturer: "Dell",
				PowerPorts: []models.PowerPortTemplate{{Name: "PSU-{module}", Type: "iec-60320-c14", MaximumDraw: 1100}}},
		},
		Devices: []*models.DeviceConfig{
			{Name: "mem-01", DeviceTypeSlug: "poweredge-r7725"},
			{Name: "leaf-01", DeviceTypeSlug: "dell-s5248f-on"},
			{Name: "ceph-01", DeviceTypeSlug: "poweredge-r7615", Modules: []models.ModuleConfig{
				{Name: "PSU-1", ModuleTypeSlug: "7DWXY"}, {Name: "PSU-2", ModuleTypeSlug: "7DWXY"}}},
			{Name: "ceph-02", DeviceTypeSlug: "poweredge-r7615", Modules: []models.ModuleConfig{
				{Name: "PSU-1", ModuleTypeSlug: "7DWXY"}}},
			{Name: "ceph-03", DeviceTypeSlug: "poweredge-r7615"},
			{Name: "pve-01", DeviceTypeSlug: "poweredge-r740"},
			{Name: "pp-01", DeviceTypeSlug: "panel"},
		},
	}
}

func renderPSUCheck(t *testing.T, ds loader.Dataset, lib *loader.ReferenceLibrary) string {
	t.Helper()
	var b strings.Builder
	checkPSUs(ds, lib).render(&b, "data/definitions/module_type_library")
	return b.String()
}

func wantLines(t *testing.T, out string, lines ...string) {
	t.Helper()
	for _, want := range lines {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q\n%s", want, out)
		}
	}
}

// With a library, a type that declares nothing gets the block to add, a
// device with empty bays the modules its siblings install, and an undeclared
// module type the file it is in.
func TestPSUCheckWithLibrary(t *testing.T) {
	useExampleDefaults(t)
	ds := psuCheckDataset()
	lib, err := loader.LoadReferenceLibrary(writeLibrary(t), makersInUse(ds))
	if err != nil {
		t.Fatalf("LoadReferenceLibrary() error = %v", err)
	}
	if len(lib.Unreadable) != 1 || len(lib.DeviceTypes) != 2 {
		t.Fatalf("library: %d device types, unreadable %v; want 2 and the broken file", len(lib.DeviceTypes), lib.Unreadable)
	}
	out := renderPSUCheck(t, ds, lib)

	wantLines(t, out,
		// The library's bays, renamed to PSU-<n> with the slot as position.
		"✗ poweredge-r7725 (1 device): no PSU bays and no power ports",
		"The library's Dell PowerEdge R7725 (device-types/Dell/PowerEdge-R7725.yaml) has 2 PSU bays. Add to the device type:",
		`          - { name: "PSU-1", position: "1" }`,
		`          - { name: "PSU-2", position: "2" }`,
		// A switch has fixed ports, found on the end of its model name.
		"has 2 fixed power ports — matched on part of the model name",
		`          - { name: "PS1", type: "iec-60320-c14", maximum_draw: 647 }`,
		"✓ poweredge-r7615 (3 devices): 2 PSU bays",
		// Devices with empty bays get what the others install.
		"✗ poweredge-r7615: 2 of 3 devices with an empty PSU bay: ceph-02, ceph-03",
		"Installed on this type so far: 7DWXY ×3.",
		`          - { name: "PSU-2", module_type: "7DWXY" }`,
		// No sibling to learn from: the usual PSU of the server line, a guess.
		"✗ poweredge-r740: 1 of 1 device with an empty PSU bay: pve-01",
		"None of this type installs a PSU yet. A guess: 7DWXY, the usual PSU of that server line (1400 W, iec-60320-c14).",
		`          - { name: "PSU-1", module_type: "7DWXY" }`,
		// The module type devices install and nobody declares.
		"✗ 7DWXY (installed 3 times): not declared. The library has it as module-types/Dell/7DWXY.yml (1400 W, iec-60320-c14).",
		"--write copies it to data/definitions/module_type_library/Dell/7DWXY.yml",
		"1 device type without interfaces or in a parent's bay not looked at.",
		"1 file of the library could not be read and were left out: device-types/Dell/broken.yaml",
	)
	if strings.Contains(out, "unused") || strings.Contains(out, "other-thing") {
		t.Errorf("an unused type or another manufacturer was reported:\n%s", out)
	}
}

// Without a library the same gaps are named, without the defaults.
func TestPSUCheckWithoutLibrary(t *testing.T) {
	out := renderPSUCheck(t, psuCheckDataset(), nil)
	wantLines(t, out,
		"✗ poweredge-r7725 (1 device): no PSU bays and no power ports",
		"or run this with --library to take them from the community library.",
		"✗ 7DWXY (installed 3 times): not declared. Run this with --library",
		// Nothing to go on without the library: the part stays open.
		`          - { name: "PSU-1", module_type: "TODO" }`,
		"PSU module types in this repository: 0CMPGMA03 (1100 W, iec-60320-c14)",
	)
}

// --write copies a missing module type once, into the library's layout.
func TestPSUCheckWrite(t *testing.T) {
	ds := psuCheckDataset()
	lib, err := loader.LoadReferenceLibrary(writeLibrary(t), makersInUse(ds))
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "module_type_library")

	report := checkPSUs(ds, lib)
	if err := report.copyModuleTypes(t.TempDir(), target); err != nil {
		t.Fatalf("copyModuleTypes() error = %v", err)
	}
	copied, err := os.ReadFile(filepath.Join(target, "Dell", "7DWXY.yml"))
	if err != nil || !strings.Contains(string(copied), "maximum_draw: 1400") {
		t.Fatalf("copied file: %q, %v", copied, err)
	}
	var b strings.Builder
	report.render(&b, target)
	wantLines(t, b.String(), "✓ 7DWXY (installed 3 times): copied module-types/Dell/7DWXY.yml to")

	// A second run leaves the file alone.
	again := checkPSUs(ds, lib)
	if err := again.copyModuleTypes(t.TempDir(), target); err != nil {
		t.Fatal(err)
	}
	if again.copies[0].copied || !again.copies[0].exists {
		t.Errorf("second run: %+v; want the existing file left alone", again.copies[0])
	}
}

// A directory that is not a clone of the library is refused.
func TestReferenceLibraryNotAClone(t *testing.T) {
	if _, err := loader.LoadReferenceLibrary(t.TempDir(), func(string) bool { return true }); err == nil {
		t.Error("LoadReferenceLibrary() = nil error for an empty directory")
	}
}

// The scan names the library's module type for a part the repository lacks.
func TestSuggestPSUFromLibrary(t *testing.T) {
	_, catalog := psuFixture()
	library := newPSUCatalog([]*models.ModuleType{{Model: "1CW9G", Slug: "1cw9g", Manufacturer: "Dell"}})
	got := suggestPSU("PSU-2", psuSupply("01CW9GA05"), catalog, library)
	if !strings.Contains(got, `module_type: "1CW9G"`) || !strings.Contains(got, "psu --library <clone> --write") {
		t.Errorf("suggestPSU() = %q", got)
	}
	got = suggestPSU("PSU-2", psuSupply("0ABCDEA00"), catalog, library)
	if !strings.Contains(got, `module_type: "TODO"`) || !strings.Contains(got, "or in the library") {
		t.Errorf("suggestPSU() for an unknown part = %q", got)
	}
}

// Passive hardware has no PSU: a device declared under
// inventory/hardware/passive is not looked at, even on a type that has
// interfaces, and a type only passive devices use is not reported at all.
func TestPSUCheckLeavesPassiveDevicesOut(t *testing.T) {
	iface := []models.InterfaceTemplate{{Name: "eth0", Type: "1000base-t"}}
	panel := &models.DeviceConfig{Name: "pp-01", DeviceTypeSlug: "managed-panel"}
	converter := &models.DeviceConfig{Name: "mc-01", DeviceTypeSlug: "poweredge-r7725"}
	server := &models.DeviceConfig{Name: "mem-01", DeviceTypeSlug: "poweredge-r7725"}
	ds := loader.Dataset{
		DeviceTypes: []*models.DeviceType{
			{Slug: "managed-panel", Model: "Managed Panel", Manufacturer: "Dell", Interfaces: iface},
			{Slug: "poweredge-r7725", Model: "PowerEdge R7725", Manufacturer: "Dell", Interfaces: iface},
		},
		Devices: []*models.DeviceConfig{panel, converter, server},
		Origins: map[any]loader.Origin{
			any(panel):     {File: "inventory/hardware/passive/panels.yaml", Line: 2},
			any(converter): {File: "/data/inventory/hardware/passive/racks/misc.yaml", Line: 2},
			any(server):    {File: "inventory/hardware/active/highmem.yaml", Line: 2},
		},
	}
	lib, err := loader.LoadReferenceLibrary(writeLibrary(t), makersInUse(ds))
	if err != nil {
		t.Fatal(err)
	}
	report := checkPSUs(ds, lib)
	var b strings.Builder
	report.render(&b, "lib")
	out := b.String()
	wantLines(t, out,
		"✗ poweredge-r7725 (1 device): no PSU bays and no power ports",
		"2 devices under inventory/hardware/passive not looked at: passive hardware has no PSU.",
	)
	if strings.Contains(out, "managed-panel") || strings.Contains(out, "A guess") {
		t.Errorf("a passive device was looked at:\n%s", out)
	}
	if plans, _ := report.modulePlans(ds); len(plans) != 0 {
		t.Errorf("modulePlans() = %v; want none for a type without bays", plans)
	}
}

// A storage chassis has no interfaces of its own and an older product name
// than the library's. It is still looked at and found under its new name.
// The A300 gets the library's PSU bays and the PSU known for it, which
// carries the chassis's draw; a chassis no PSU can be named for gets a fixed
// power port per bay instead, as bays nothing can be installed in would
// leave it without the ports its rack's feeds are cabled to.
func TestPSUStorageChassis(t *testing.T) {
	useExampleDefaults(t)
	bays := []models.ModuleBayTemplate{{Name: "PSU1", Position: "PSU1"}, {Name: "PSU2", Position: "PSU2"}}
	lib := &loader.ReferenceLibrary{DeviceTypes: []loader.LibraryDeviceType{
		{Path: "device-types/Dell/PowerScale-A300.yaml", DeviceType: &models.DeviceType{
			Model: "PowerScale A300", Slug: "dell-powerscale-a300", Manufacturer: "Dell", ModuleBays: bays}},
		{Path: "device-types/Dell/Unity-XT-380.yaml", DeviceType: &models.DeviceType{
			Model: "Unity XT 380", Slug: "dell-unity-xt-380", Manufacturer: "Dell", SubdeviceRole: "parent", ModuleBays: bays}},
	}}
	check := func(model, slug string) *psuTypeCheck {
		t.Helper()
		chassis := &models.DeviceType{Model: model, Slug: slug, Manufacturer: "Dell",
			SubdeviceRole: "parent", DeviceBays: []models.DeviceBayTemplate{{Name: "Node 1"}}}
		node := &models.DeviceType{Model: model + " Node", Slug: slug + "-node", Manufacturer: "Dell",
			SubdeviceRole: "child", Interfaces: []models.InterfaceTemplate{{Name: "idrac", Type: "1000base-t"}}}
		ds := loader.Dataset{
			DeviceTypes: []*models.DeviceType{chassis, node},
			Devices: []*models.DeviceConfig{
				{Name: "stor-01", DeviceTypeSlug: slug, RackSlug: "r01"},
				{Name: "stor-01-n1", DeviceTypeSlug: slug + "-node", ParentDevice: "stor-01"},
			},
			Origins: map[any]loader.Origin{},
		}
		r := checkPSUs(ds, lib)
		if len(r.types) != 1 || r.types[0].dt.Slug != slug || r.skipped != 1 {
			t.Fatalf("%s: types = %d, skipped = %d", model, len(r.types), r.skipped)
		}
		if r.types[0].lib == nil {
			t.Fatalf("%s: no library entry", model)
		}
		return r.types[0]
	}

	a300 := check("Isilon A300 Chassis", "isilon-a300-chassis")
	if a300.exact || a300.fixed || a300.guess != "PowerScale A300 PSU" {
		t.Errorf("A300: exact = %v, fixed = %v, guess = %q", a300.exact, a300.fixed, a300.guess)
	}
	want := []string{"module_bays:", `  - { name: "PSU-1", position: "1" }`, `  - { name: "PSU-2", position: "2" }`}
	if strings.Join(a300.proposal, "\n") != strings.Join(want, "\n") {
		t.Errorf("A300 proposal = %q", a300.proposal)
	}
	if p := knownPSU("PowerScale A300 PSU").PowerPorts[0]; p.AllocatedDraw == 0 || p.AllocatedDraw > p.MaximumDraw {
		t.Errorf("A300 PSU port = %+v", p)
	}

	unity := check("Unity XT 380", "unity-xt-380")
	want = []string{"power_ports:", `  - { name: "PSU-1" }`, `  - { name: "PSU-2" }`}
	if !unity.fixed || strings.Join(unity.proposal, "\n") != strings.Join(want, "\n") {
		t.Errorf("Unity: fixed = %v, proposal = %q", unity.fixed, unity.proposal)
	}
}
