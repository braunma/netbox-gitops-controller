// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

const rackLine = `power: { panel: "berlin", feeds: ["A", "B"], voltage: 230, watts: 15000 }`

func powerPlans(line string, names ...string) []powerPlan {
	var plans []powerPlan
	for _, n := range names {
		plans = append(plans, powerPlan{name: n, line: line, comment: "# written"})
	}
	return plans
}

const rackFile = `# racks of berlin
defaults:
  site: "berlin"
  u_height: 42

items:
  - { name: "r01", slug: "r01" }
  - { name: "r02", slug: "r02" }
`

// Every rack of the file lacks the block: it goes into defaults, once, even
// though the racks themselves are written on one line each.
func TestPowerIntoRackDefaults(t *testing.T) {
	updated, edits := addPowerLines([]byte(rackFile), powerPlans(rackLine, "r01", "r02"), 2)
	if len(edits) != 1 || !edits[0].inDefaults || edits[0].skipped != "" {
		t.Fatalf("edits = %+v", edits)
	}
	want := "  u_height: 42\n  # written\n  " + rackLine + "\n\nitems:\n"
	if !strings.Contains(string(updated), want) {
		t.Errorf("the line is not at the end of defaults:\n%s", updated)
	}
}

// Only some racks lack it, and they are written on one line: the block goes
// inside the entry's braces, the comment on a line above it.
func TestPowerIntoOneLineRack(t *testing.T) {
	updated, edits := addPowerLines([]byte(rackFile), powerPlans(rackLine, "r02"), 2)
	if len(edits) != 1 || edits[0].skipped != "" {
		t.Fatalf("edits = %+v", edits)
	}
	want := "  - { name: \"r01\", slug: \"r01\" }\n  # written\n  - { name: \"r02\", slug: \"r02\", " + rackLine + " }\n"
	if !strings.Contains(string(updated), want) {
		t.Errorf("r02 did not get the block in its braces:\n%s", updated)
	}
	// One that has a power block already is named, not given a second.
	withPower := strings.Replace(rackFile, `slug: "r02" }`, `slug: "r02", power: { watts: 9000 } }`, 1)
	if updated, edits := addPowerLines([]byte(withPower), powerPlans(rackLine, "r02"), 2); updated != nil || !strings.Contains(edits[0].skipped, "power block already") {
		t.Errorf("updated = %s, edits = %+v", updated, edits)
	}
}

// The draw goes into a one-line entry too: into its power block, or as one.
func TestDrawIntoOneLineEntries(t *testing.T) {
	content := []byte(`devices:
  - { name: "pdu-a" }
  - { name: "srv-01", power: { pdus: ["pdu-a"] } }
`)
	updated, edits := addDrawToInventory(content, []drawPlan{{name: "srv-01", allocated: 400}, {name: "pdu-a", allocated: 50}}, "# draw")
	for _, e := range edits {
		if e.skipped != "" {
			t.Fatalf("edits = %+v", edits)
		}
	}
	for _, want := range []string{
		"  # draw\n  - { name: \"pdu-a\", power: { allocated_draw: 50 } }",
		"  # draw\n  - { name: \"srv-01\", power: { pdus: [\"pdu-a\"], allocated_draw: 400 } }",
	} {
		if !strings.Contains(string(updated), want) {
			t.Errorf("file lacks %q:\n%s", want, updated)
		}
	}
}

const serverFile = `defaults:
  device_type: "r7615"
  power: { allocated_draw: 600 }

devices:
  - name: "srv-01"
    position: 10
  - name: "srv-02"
    position: 12
    power: { allocated_draw: 900 }
`

// Defaults that hold a power block already are not given a second key.
func TestPowerIntoDefaultsWithPower(t *testing.T) {
	updated, edits := addPowerLines([]byte(serverFile), powerPlans(`power: { feeds: ["A", "B"] }`, "srv-01", "srv-02"), 2)
	if updated != nil || len(edits) != 1 || !strings.Contains(edits[0].skipped, "power block already") {
		t.Fatalf("updated = %s, edits = %+v", updated, edits)
	}
}

// Per entry: the one without a power block gets the line at its end, the one
// with a block is named.
func TestPowerIntoEntries(t *testing.T) {
	updated, edits := addPowerLines([]byte(serverFile), powerPlans(`power: { feeds: ["A", "B"] }`, "srv-01", "srv-02"), 3)
	if len(edits) != 2 || edits[0].skipped != "" || !strings.Contains(edits[1].skipped, "power block already") {
		t.Fatalf("edits = %+v", edits)
	}
	want := "  - name: \"srv-01\"\n    position: 10\n    # written\n    power: { feeds: [\"A\", \"B\"] }\n  - name: \"srv-02\"\n"
	if !strings.Contains(string(updated), want) {
		t.Errorf("srv-01 did not get the line at its end:\n%s", updated)
	}
}

// The report proposes the rack block from the flags, and the rack's feeds
// to the devices with PSUs; passive hardware, devices without PSUs and
// devices whose rack has no power yet are sorted out.
func TestCheckRackPower(t *testing.T) {
	psu := &models.ModuleType{Model: "7DWXY", Slug: "7dwxy", Manufacturer: "Dell",
		PowerPorts: []models.PowerPortTemplate{{Name: "PSU-{module}"}}}
	powered := &models.Rack{Name: "r01", Slug: "r01", SiteSlug: "berlin",
		Power: &models.RackPower{Panel: "berlin", Feeds: []string{"L1", "L2"}, Voltage: 230, Watts: 9000}}
	bare := &models.Rack{Name: "r02", Slug: "r02", SiteSlug: "berlin"}
	dev := func(name, rack string, withPSU bool) *models.DeviceConfig {
		d := &models.DeviceConfig{Name: name, SiteSlug: "berlin", RackSlug: rack, DeviceTypeSlug: "r7615"}
		if withPSU {
			d.Modules = []models.ModuleConfig{{Name: "PSU-1", ModuleTypeSlug: "7DWXY"}}
		}
		return d
	}
	gap, noPSU, waiting, panel := dev("srv-gap", "r01", true), dev("srv-nopsu", "r01", false), dev("srv-wait", "r02", true), dev("pp-01", "r01", true)
	fed := dev("srv-fed", "r01", true)
	fed.Power = &models.PowerDraw{Feeds: []string{"L1", "L2"}}
	ds := loader.Dataset{
		Racks:       []*models.Rack{powered, bare},
		ModuleTypes: []*models.ModuleType{psu},
		Devices:     []*models.DeviceConfig{gap, noPSU, waiting, panel, fed},
		Origins: map[any]loader.Origin{
			any(powered): {File: "definitions/racks/a.yaml"}, any(bare): {File: "definitions/racks/b.yaml"},
			any(gap): {File: "inventory/hardware/active/s.yaml"}, any(noPSU): {File: "inventory/hardware/active/s.yaml"},
			any(waiting): {File: "inventory/hardware/active/s.yaml"}, any(fed): {File: "inventory/hardware/active/s.yaml"},
			any(panel): {File: "inventory/hardware/passive/p.yaml"},
		},
	}

	r := checkRackPower(ds, rackPowerOptions{watts: 15000, voltage: 230, feeds: []string{"A", "B"}}, drawContext{scanned: map[string]bool{}})
	if len(r.rackGaps) != 1 || r.rackGaps[0].name != "r02" || r.rackGaps[0].line != rackLine {
		t.Errorf("rackGaps = %+v", r.rackGaps)
	}
	if len(r.deviceGaps) != 1 || r.deviceGaps[0].name != "srv-gap" || r.deviceGaps[0].line != `power: { feeds: ["L1", "L2"] }` {
		t.Errorf("deviceGaps = %+v", r.deviceGaps)
	}
	if strings.Join(r.noPSU, ",") != "srv-nopsu" || strings.Join(r.waiting, ",") != "srv-wait" || r.fed != 1 {
		t.Errorf("noPSU = %v, waiting = %v, fed = %d", r.noPSU, r.waiting, r.fed)
	}

	var out bytes.Buffer
	r.render(&out)
	for _, want := range []string{"power declared: 1 rack", "srv-gap", "waiting for their rack's power block: 1 device: srv-wait"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}

	// Without --watts the proposal says what is missing instead of a number.
	r = checkRackPower(ds, rackPowerOptions{voltage: 230, feeds: []string{"A", "B"}}, drawContext{scanned: map[string]bool{}})
	if !strings.Contains(r.rackGaps[0].line, "watts: TODO") {
		t.Errorf("line without --watts = %s", r.rackGaps[0].line)
	}
}

// writePowerLines edits the files on disk and leaves a file alone when
// nothing in it could be written.
func TestWritePowerLines(t *testing.T) {
	dir := t.TempDir()
	racks := filepath.Join(dir, "racks.yaml")
	if err := os.WriteFile(racks, []byte(rackFile), 0o644); err != nil {
		t.Fatal(err)
	}
	edits, err := writePowerLines([]powerFilePlan{{path: racks, plans: powerPlans(rackLine, "r01", "r02"), total: 2}})
	if err != nil || len(edits) != 1 || edits[0].path != racks {
		t.Fatalf("edits = %+v, err = %v", edits, err)
	}
	got, _ := os.ReadFile(racks)
	if !strings.Contains(string(got), rackLine) {
		t.Errorf("the file was not written:\n%s", got)
	}
	lines, changed := powerEditLines(edits, "rack")
	if !changed || len(lines) != 1 || !strings.Contains(lines[0], "defaults, for 2 racks (r01, r02)") {
		t.Errorf("lines = %v, changed = %v", lines, changed)
	}
}

// Every rack power field has a flag; a field left at its default is not
// written, and what is written is a block the YAML accepts.
func TestRackPowerLineFields(t *testing.T) {
	base := rackPowerOptions{voltage: 230, feeds: []string{"A", "B"}}
	cases := []struct {
		change func(*rackPowerOptions)
		want   string
	}{
		{func(o *rackPowerOptions) { o.watts = 15000 },
			`power: { panel: "berlin", feeds: ["A", "B"], voltage: 230, watts: 15000 }`},
		{func(o *rackPowerOptions) {
			o.voltage, o.phase, o.amperage, o.maxUtilization = 400, "three-phase", 32, 80
		},
			`power: { panel: "berlin", feeds: ["A", "B"], voltage: 400, phase: "three-phase", amperage: 32, max_utilization: 80 }`},
		{func(o *rackPowerOptions) { o.voltage, o.supply, o.watts, o.feeds = 48, "dc", 3840, []string{"L1"} },
			`power: { panel: "berlin", feeds: ["L1"], voltage: 48, supply: "dc", watts: 3840 }`},
		{func(o *rackPowerOptions) {}, `power: { panel: "berlin", feeds: ["A", "B"], voltage: 230, watts: TODO }`},
	}
	for _, tc := range cases {
		o := base
		tc.change(&o)
		if err := o.validateRackFlags(); err != nil {
			t.Errorf("%+v: %v", o, err)
		}
		line := rackPowerLine("berlin", o)
		if line != tc.want {
			t.Errorf("line = %s\nwant   %s", line, tc.want)
		}
		if !o.sized() {
			continue
		}
		var rack struct {
			Power models.RackPower `yaml:"power"`
		}
		if err := yaml.Unmarshal([]byte(line), &rack); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		r := &models.Rack{Name: "r01", Slug: "r01", SiteSlug: "berlin", Power: &rack.Power}
		if err := r.Validate(); err != nil {
			t.Errorf("%s does not validate: %v", line, err)
		}
	}

	for _, bad := range []func(*rackPowerOptions){
		func(o *rackPowerOptions) { o.watts, o.amperage = 15000, 32 },
		func(o *rackPowerOptions) { o.phase = "two-phase" },
		func(o *rackPowerOptions) { o.supply = "battery" },
		func(o *rackPowerOptions) { o.supply, o.phase = "dc", "three-phase" },
		func(o *rackPowerOptions) { o.maxUtilization = 101 },
		func(o *rackPowerOptions) { o.voltage = 0 },
	} {
		o := base
		bad(&o)
		if o.validateRackFlags() == nil {
			t.Errorf("%+v was accepted", o)
		}
	}
}

// In a rack with PDUs, the PDUs (passive hardware or not) go on the feeds in
// turn, the second PDU's inlet on the second feed, and every other device
// with PSUs behind the PDUs; a rack without PDUs keeps its devices on the
// feeds.
func TestCheckRackPowerWithPDUs(t *testing.T) {
	psu := &models.ModuleType{Model: "7DWXY", Slug: "7dwxy", Manufacturer: "Dell",
		PowerPorts: []models.PowerPortTemplate{{Name: "PSU-{module}", MaximumDraw: 1400}}}
	pduType := &models.DeviceType{Slug: "ap8941", PowerPorts: []models.PowerPortTemplate{{Name: "Power Port 1"}},
		PowerOutlets: []models.PowerOutletTemplate{{Name: "Outlet 1", PowerPort: "Power Port 1"}}}
	feeds := &models.RackPower{Panel: "berlin", Feeds: []string{"A", "B"}, Voltage: 230, Watts: 15000}
	withPDUs := &models.Rack{Name: "r01", Slug: "r01", SiteSlug: "berlin", Power: feeds}
	without := &models.Rack{Name: "r02", Slug: "r02", SiteSlug: "berlin", Power: feeds}
	srv := func(name, rack string) *models.DeviceConfig {
		return &models.DeviceConfig{Name: name, SiteSlug: "berlin", RackSlug: rack, DeviceTypeSlug: "r7615",
			Modules: []models.ModuleConfig{{Name: "PSU-1", ModuleTypeSlug: "7DWXY"}}}
	}
	pdu := func(name string) *models.DeviceConfig {
		return &models.DeviceConfig{Name: name, SiteSlug: "berlin", RackSlug: "r01", DeviceTypeSlug: "ap8941"}
	}
	// pdu-10 sorts after pdu-2: the order is natural.
	devices := []*models.DeviceConfig{srv("srv-01", "r01"), srv("srv-02", "r02"), pdu("pdu-10"), pdu("pdu-2")}
	ds := loader.Dataset{
		Racks:       []*models.Rack{withPDUs, without},
		DeviceTypes: []*models.DeviceType{pduType},
		ModuleTypes: []*models.ModuleType{psu},
		Devices:     devices,
		Origins: map[any]loader.Origin{
			any(withPDUs): {File: "definitions/racks/a.yaml"}, any(without): {File: "definitions/racks/a.yaml"},
			any(devices[0]): {File: "inventory/hardware/active/s.yaml"}, any(devices[1]): {File: "inventory/hardware/active/s.yaml"},
			any(devices[2]): {File: "inventory/hardware/passive/pdus.yaml"}, any(devices[3]): {File: "inventory/hardware/passive/pdus.yaml"},
		},
	}
	r := checkRackPower(ds, rackPowerOptions{watts: 15000, voltage: 230, feeds: []string{"A", "B"}, drawPercent: 50}, drawContext{scanned: map[string]bool{}})
	got := map[string]string{}
	for _, g := range r.deviceGaps {
		got[g.name] = g.line
	}
	want := map[string]string{
		"pdu-2":  `power: { feeds: ["A", "B"] }`,
		"pdu-10": `power: { feeds: ["B", "A"] }`,
		"srv-01": `power: { pdus: ["pdu-2", "pdu-10"] }`,
		"srv-02": `power: { feeds: ["A", "B"] }`,
	}
	for name, line := range want {
		if got[name] != line {
			t.Errorf("%s: %q, want %q", name, got[name], line)
		}
	}
	// The draw is looked at for the servers, behind PDUs or not; a PDU's is
	// what is plugged into it.
	if len(r.draw.gaps) != 2 {
		t.Errorf("draw gaps = %+v, want srv-01 and srv-02", r.draw.gaps)
	}
	if strings.Join(r.draw.pdus, ",") != "" {
		t.Errorf("PDUs in the draw step: %v", r.draw.pdus)
	}
}
