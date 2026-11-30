// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// Each device on a feed gets the most exact draw there is: its own, the
// scan's, its type's, the library's, then a share of the PSU rating. PDUs
// and devices with nothing to go on get none.
func TestCheckDraw(t *testing.T) {
	psu := &models.ModuleType{Model: "7DWXY", Slug: "7dwxy", Manufacturer: "Dell",
		PowerPorts: []models.PowerPortTemplate{{Name: "PSU-{module}", MaximumDraw: 1400}}}
	server := &models.DeviceType{Model: "PowerEdge R7615", Slug: "r7615", Manufacturer: "Dell",
		ModuleBays: []models.ModuleBayTemplate{{Name: "PSU-1"}, {Name: "PSU-2"}}}
	typical := &models.DeviceType{Model: "S5248F-ON", Slug: "s5248", Manufacturer: "Dell",
		PowerPorts: []models.PowerPortTemplate{{Name: "PS1", MaximumDraw: 647, AllocatedDraw: 310}}}
	inLibrary := &models.DeviceType{Model: "S5232F-ON", Slug: "s5232", Manufacturer: "Dell",
		PowerPorts: []models.PowerPortTemplate{{Name: "PS1", MaximumDraw: 650}}}
	unrated := &models.DeviceType{Model: "Box", Slug: "box", Manufacturer: "Acme",
		PowerPorts: []models.PowerPortTemplate{{Name: "PSU1"}}}
	pdu := &models.DeviceType{Model: "AP8941", Slug: "ap8941", Manufacturer: "APC",
		PowerPorts:   []models.PowerPortTemplate{{Name: "Input", MaximumDraw: 3680}},
		PowerOutlets: []models.PowerOutletTemplate{{Name: "1", PowerPort: "Input"}}}
	lib := &loader.ReferenceLibrary{DeviceTypes: []loader.LibraryDeviceType{{DeviceType: &models.DeviceType{
		Model: "PowerSwitch S5232F-ON", Slug: "dell-s5232f-on", Manufacturer: "Dell",
		PowerPorts: []models.PowerPortTemplate{{Name: "PS1", MaximumDraw: 650, AllocatedDraw: 280}}}}}}

	dev := func(name, dt string) *models.DeviceConfig {
		return &models.DeviceConfig{Name: name, DeviceTypeSlug: dt, Power: &models.PowerDraw{Feeds: []string{"A", "B"}}}
	}
	declared := dev("declared", "r7615")
	declared.Power.AllocatedDraw = 450
	scanned := dev("scanned", "r7615")
	scanned.Modules = []models.ModuleConfig{{Name: "PSU-1", ModuleTypeSlug: "7DWXY"}}
	guessed := dev("guessed", "r7615")
	guessed.Modules = []models.ModuleConfig{{Name: "PSU-1", ModuleTypeSlug: "7DWXY"}}
	devices := []*models.DeviceConfig{declared, scanned, guessed, dev("switch", "s5248"),
		dev("library", "s5232"), dev("unrated", "box"), dev("pdu-01", "ap8941")}
	ds := loader.Dataset{
		Devices:     devices,
		DeviceTypes: []*models.DeviceType{server, typical, inLibrary, unrated, pdu},
		ModuleTypes: []*models.ModuleType{psu},
		Origins:     map[any]loader.Origin{},
	}
	for _, d := range devices {
		ds.Origins[any(d)] = loader.Origin{File: "inventory/hardware/active/s.yaml"}
	}

	c := checkDraw(ds, devices, drawContext{scanned: map[string]bool{"scanned": true}, lib: lib}, 50)
	if c.declared != 1 || strings.Join(c.scanned, ",") != "scanned" || strings.Join(c.fromTypes, ",") != "switch" ||
		strings.Join(c.pdus, ",") != "pdu-01" || strings.Join(c.noRating, ",") != "unrated" {
		t.Fatalf("check = %+v", c)
	}
	if len(c.gaps) != 2 {
		t.Fatalf("gaps = %+v", c.gaps)
	}
	byName := map[string]drawGap{}
	for _, g := range c.gaps {
		byName[g.name] = g
	}
	if g := byName["guessed"]; g.allocated != 700 || g.source != drawFromRating || g.rating != 1400 {
		t.Errorf("guessed = %+v, want 50 %% of the 1400 W PSU", g)
	}
	if g := byName["library"]; g.allocated != 280 || g.source != drawFromLibrary {
		t.Errorf("library = %+v, want the library's 280 W", g)
	}

	var out bytes.Buffer
	c.render(&out)
	for _, want := range []string{"measured by `scan`", "guessed: allocated_draw: 700 (PSU 7DWXY)",
		"library: allocated_draw: 280 (the library's PowerSwitch S5232F-ON)", "nothing to take one from: 1 device: unrated", "PDUs"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}

	// Without a share of the rating there is no guess.
	if c := checkDraw(ds, devices, drawContext{scanned: map[string]bool{}, lib: lib}, 0); len(c.gaps) != 1 || c.gaps[0].name != "library" {
		t.Errorf("--draw-percent 0 still guessed: %+v", c.gaps)
	}
	// Unknown scan coverage proposes nothing: a guess could hide a measurement.
	if c := checkDraw(ds, devices, drawContext{scanNote: "broken"}, 50); len(c.gaps) != 0 || c.open() {
		t.Errorf("unknown coverage proposed %+v", c.gaps)
	}
}

// The draw goes into the device's own power block, next to its feeds, under
// a comment that says where it comes from.
func TestWriteDraw(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "servers.yaml")
	content := `defaults:
  device_type: "r7615"

devices:
  - name: "srv-01"
    position: 10
    power: { feeds: ["A", "B"] }
  - name: "srv-02"
    position: 12
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &drawCheck{percent: 50, gaps: []drawGap{
		{name: "srv-01", file: path, allocated: 700, rating: 1400, source: drawFromRating, from: "PSU 7DWXY"},
		{name: "srv-02", file: path, allocated: 280, source: drawFromLibrary, from: "the library's X"},
	}}
	lines, changed, err := c.writeDraw()
	if err != nil || !changed {
		t.Fatalf("changed = %v, err = %v, lines = %v", changed, err, lines)
	}
	got, _ := os.ReadFile(path)
	for _, want := range []string{
		"    # Power draw: a guess by `rackpower --write`, 50 % of the 1400 W rating (PSU 7DWXY).",
		`    power: { feeds: ["A", "B"], allocated_draw: 700 }`,
		"    # Power draw: the typical draw of the library's X",
		"    power: { allocated_draw: 280 }",
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("file lacks %q:\n%s", want, got)
		}
	}
}

// A --draw-default gives a device without any figure its draw: by its device
// type before its role.
func TestDrawDefault(t *testing.T) {
	defaults, err := parseDrawDefaults([]string{"storage=550", "isilon-a300-chassis=600"})
	if err != nil {
		t.Fatal(err)
	}
	chassis := &models.DeviceType{Model: "Isilon A300 Chassis", Slug: "isilon-a300-chassis", Manufacturer: "Dell",
		PowerPorts: []models.PowerPortTemplate{{Name: "PSU-1"}, {Name: "PSU-2"}}}
	unity := &models.DeviceType{Model: "Unity XT 380", Slug: "unity-xt-380", Manufacturer: "Dell",
		PowerPorts: []models.PowerPortTemplate{{Name: "PSU-1"}}}
	a := &models.DeviceConfig{Name: "stor-a", DeviceTypeSlug: "isilon-a300-chassis", RoleSlug: "storage"}
	b := &models.DeviceConfig{Name: "stor-b", DeviceTypeSlug: "unity-xt-380", RoleSlug: "storage"}
	ds := loader.Dataset{Devices: []*models.DeviceConfig{a, b}, DeviceTypes: []*models.DeviceType{chassis, unity},
		Origins: map[any]loader.Origin{}}

	c := checkDraw(ds, ds.Devices, drawContext{scanned: map[string]bool{}, defaults: defaults}, 50)
	if len(c.gaps) != 2 || c.gaps[0].allocated != 600 || c.gaps[1].allocated != 550 || c.gaps[1].source != drawFromDefault {
		t.Fatalf("gaps = %+v", c.gaps)
	}
	if !strings.Contains(c.gaps[1].comment(50), "--draw-default storage=550") {
		t.Errorf("comment = %s", c.gaps[1].comment(50))
	}
	// A default above the device's declared maximum_draw is cut to it: the
	// YAML refuses an allocated draw over the maximum.
	b.Power = &models.PowerDraw{MaximumDraw: 400}
	c = checkDraw(ds, ds.Devices, drawContext{scanned: map[string]bool{}, defaults: defaults}, 50)
	if g := c.gaps[1]; g.allocated != 400 || !g.capped || !strings.Contains(g.comment(50), "maximum_draw") {
		t.Errorf("gap = %+v, comment = %s", g, g.comment(50))
	}
	b.Power = nil
	// Without one, they are named.
	if c := checkDraw(ds, ds.Devices, drawContext{scanned: map[string]bool{}}, 50); len(c.noRating) != 2 {
		t.Errorf("noRating = %v", c.noRating)
	}
	for _, bad := range []string{"storage", "storage=", "=550", "storage=-1", "storage=x"} {
		if _, err := parseDrawDefaults([]string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
