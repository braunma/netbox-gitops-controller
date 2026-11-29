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

const drawComment = "# measured"

// Each shape a device entry can have gets the measured draw in its own style,
// and the file still reads the same otherwise.
func TestAddDrawToInventory(t *testing.T) {
	in := `defaults:
  power: { feeds: ["A", "B"] }
devices:
  - name: srv-01
    role: server

  - name: srv-02
    power: { feeds: ["A"] }  # one PSU cabled
    role: server
  - name: srv-03
    power:
      feeds: ["B"]
    role: server
  - name: srv-04
    power: {}
  - name: srv-[05-06]
    role: server
`
	plans := []drawPlan{
		{name: "srv-01", maximum: 1100, allocated: 450},
		{name: "srv-02", maximum: 1400, allocated: 600},
		{name: "srv-03", maximum: 800, allocated: 300},
		{name: "srv-04", maximum: 2400},
		{name: "srv-05", maximum: 1100, allocated: 450},
	}
	out, edits := addDrawToInventory([]byte(in), plans, drawComment)
	want := `defaults:
  power: { feeds: ["A", "B"] }
devices:
  - name: srv-01
    role: server
    # measured
    power: { maximum_draw: 1100, allocated_draw: 450 }

  - name: srv-02
    # measured
    power: { feeds: ["A"], maximum_draw: 1400, allocated_draw: 600 }  # one PSU cabled
    role: server
  - name: srv-03
    # measured
    power:
      feeds: ["B"]
      maximum_draw: 800
      allocated_draw: 300
    role: server
  - name: srv-04
    # measured
    power: { maximum_draw: 2400 }
  - name: srv-[05-06]
    role: server
`
	if string(out) != want {
		t.Errorf("file =\n%s\nwant\n%s", out, want)
	}
	if len(edits) != len(plans) {
		t.Fatalf("edits = %+v", edits)
	}
	for _, e := range edits[:4] {
		if e.skipped != "" {
			t.Errorf("%s skipped: %s", e.name, e.skipped)
		}
	}
	if edits[4].skipped == "" {
		t.Errorf("srv-05 comes from a range and cannot be edited, but was not skipped")
	}
}

// A file that is a plain list works the same.
func TestAddDrawToInventoryList(t *testing.T) {
	in := "- name: srv-01\n  role: server\n"
	out, edits := addDrawToInventory([]byte(in), []drawPlan{{name: "srv-01", maximum: 750, allocated: 300}}, drawComment)
	want := "- name: srv-01\n  role: server\n  # measured\n  power: { maximum_draw: 750, allocated_draw: 300 }\n"
	if string(out) != want || edits[0].skipped != "" {
		t.Errorf("file =\n%s\nedits = %+v", out, edits)
	}
}

// A device that declares a draw already is not written; where the scan
// measured something else, the run says so.
func TestWriteScannedDrawLeavesDeclaredDraw(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "servers.yaml")
	content := "- name: srv-01\n  power: { allocated_draw: 400 }\n- name: srv-02\n  role: server\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	declared := &models.DeviceConfig{Name: "srv-01", DeviceTypeSlug: "r660", Power: &models.PowerDraw{AllocatedDraw: 400}}
	fed := &models.DeviceConfig{Name: "srv-02", DeviceTypeSlug: "r660", Power: &models.PowerDraw{Feeds: []string{"A"}}}
	bare := &models.DeviceConfig{Name: "srv-03", DeviceTypeSlug: "bare"}
	origins := map[any]loader.Origin{any(declared): {File: path}, any(fed): {File: path}, any(bare): {File: path}}
	psus := psuContext{catalog: newPSUCatalog(nil), deviceTypes: map[string]*models.DeviceType{
		"r660": {Slug: "r660", PowerPorts: []models.PowerPortTemplate{{Name: "PSU1"}, {Name: "PSU2"}}},
		"bare": {Slug: "bare"},
	}}

	lines, err := writeScannedDraw([]drawWish{
		{device: declared, maximum: 1100, allocated: 520},
		{device: fed, maximum: 1100, allocated: 450},
		{device: bare, maximum: 750, allocated: 200},
	}, origins, psus)
	if err != nil {
		t.Fatalf("writeScannedDraw() error = %v", err)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), "  power: { allocated_draw: 400 }\n") {
		t.Errorf("srv-01's declared draw was changed:\n%s", got)
	}
	if !strings.Contains(string(got), "  power: { maximum_draw: 1100, allocated_draw: 450 }\n") {
		t.Errorf("srv-02, which declares only feeds, did not get the draw:\n%s", got)
	}
	if strings.Contains(string(got), "750") {
		t.Errorf("srv-03 has no power ports and got a draw:\n%s", got)
	}
	report := strings.Join(lines, "\n")
	if !strings.Contains(report, "srv-03: no power ports in the YAML") {
		t.Errorf("report does not say why srv-03 got nothing:\n%s", report)
	}
	if !strings.Contains(report, "srv-01: the YAML declares allocated_draw: 400, the scan measured maximum_draw: 1100, allocated_draw: 520") {
		t.Errorf("report does not name the difference on srv-01:\n%s", report)
	}
}
