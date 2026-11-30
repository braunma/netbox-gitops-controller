// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

var psuItems = []string{`- { name: "PSU-1", module_type: "7DWXY" }`, `- { name: "PSU-2", module_type: "7DWXY" }`}

func plansFor(devices ...string) []psuModulePlan {
	var plans []psuModulePlan
	for _, d := range devices {
		plans = append(plans, psuModulePlan{device: d, items: psuItems, comment: "# PSUs: a guess", what: "7DWXY — a guess"})
	}
	return plans
}

const batchFile = `# the ceph nodes
defaults:
  device_type: "poweredge-r7615"
  interfaces:
    "idrac":
      label: "oob mgmt"

devices:
  - name: "ceph-01"
    position: 34
  - name: "ceph-02"
    position: 32
`

// Every device of the file lacks the same PSUs: the lines go into defaults,
// once, and before the blank line that ends them.
func TestModulesIntoDefaults(t *testing.T) {
	got, edits := addModulesToInventory([]byte(batchFile), plansFor("ceph-01", "ceph-02"), 2)
	if len(edits) != 1 || !edits[0].inDefaults || edits[0].skipped != "" {
		t.Fatalf("edits = %+v", edits)
	}
	want := strings.Replace(batchFile, `      label: "oob mgmt"
`, `      label: "oob mgmt"
  # PSUs: a guess
  modules:
    - { name: "PSU-1", module_type: "7DWXY" }
    - { name: "PSU-2", module_type: "7DWXY" }
`, 1)
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// The modules defaults already has (the GPUs) keep their place; the PSUs are
// added to that list.
func TestModulesIntoDefaultsList(t *testing.T) {
	file := strings.Replace(batchFile, `  interfaces:`, `  modules:
    - { name: "GPU Slot {1-8}", module_type: "H200" }
  interfaces:`, 1)
	got, edits := addModulesToInventory([]byte(file), plansFor("ceph-01", "ceph-02"), 2)
	if len(edits) != 1 || !edits[0].inDefaults {
		t.Fatalf("edits = %+v", edits)
	}
	if !strings.Contains(string(got), `    - { name: "GPU Slot {1-8}", module_type: "H200" }
    # PSUs: a guess
    - { name: "PSU-1", module_type: "7DWXY" }
    - { name: "PSU-2", module_type: "7DWXY" }
  interfaces:`) {
		t.Errorf("got:\n%s", got)
	}
}

// Only some devices of the file lack PSUs: each gets the lines itself, at the
// end of its entry or of the modules it has.
func TestModulesIntoDevices(t *testing.T) {
	file := `defaults:
  device_type: "poweredge-r7615"
devices:
  - name: "ceph-01"
    position: 34
  - name: "ceph-02"
    modules:
      - { name: "OCP-1", module_type: "nic" }
    position: 32
  - name: "ceph-03"
    position: 30
`
	got, edits := addModulesToInventory([]byte(file), plansFor("ceph-01", "ceph-02"), 3)
	if len(edits) != 2 || edits[0].inDefaults || edits[0].skipped != "" || edits[1].skipped != "" {
		t.Fatalf("edits = %+v", edits)
	}
	want := `defaults:
  device_type: "poweredge-r7615"
devices:
  - name: "ceph-01"
    position: 34
    # PSUs: a guess
    modules:
      - { name: "PSU-1", module_type: "7DWXY" }
      - { name: "PSU-2", module_type: "7DWXY" }
  - name: "ceph-02"
    modules:
      - { name: "OCP-1", module_type: "nic" }
      # PSUs: a guess
      - { name: "PSU-1", module_type: "7DWXY" }
      - { name: "PSU-2", module_type: "7DWXY" }
    position: 32
  - name: "ceph-03"
    position: 30
`
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// A device that takes its modules from defaults cannot get a list of its own:
// that would drop the ones in defaults. It is named, and the file left alone.
func TestModulesRefusedWhenDefaultsWouldBeReplaced(t *testing.T) {
	file := `defaults:
  modules:
    - { name: "GPU Slot 1", module_type: "H200" }
devices:
  - name: "gpu-01"
  - name: "gpu-02"
`
	got, edits := addModulesToInventory([]byte(file), plansFor("gpu-01"), 2)
	if got != nil || len(edits) != 1 || !strings.Contains(edits[0].skipped, "takes its modules from the file's defaults") {
		t.Fatalf("got %q, edits = %+v", got, edits)
	}
	// A plain list of devices, without defaults, takes the lines per device.
	got, edits = addModulesToInventory([]byte("- name: \"a\"\n  position: 1\n"), plansFor("a"), 1)
	if len(edits) != 1 || edits[0].skipped != "" || !strings.Contains(string(got), "  modules:\n    - { name: \"PSU-1\"") {
		t.Fatalf("got %q, edits = %+v", got, edits)
	}
}

// A PSU whose description names the model beats the usual one, and a type
// nothing is known about gets no guess.
func TestGuessPSUModule(t *testing.T) {
	useExampleDefaults(t)
	port := []models.PowerPortTemplate{{Name: "{module}", MaximumDraw: 200}}
	lib := &loader.ReferenceLibrary{ModuleTypes: []loader.LibraryModuleType{
		{ModuleType: &models.ModuleType{Model: "0X3X6", Manufacturer: "Dell", Description: "S3048-ON 200W AC PSU, reverse airflow (PSU to I/O)", PowerPorts: port}},
		{ModuleType: &models.ModuleType{Model: "4282W", Manufacturer: "Dell", Description: "S3048-ON 200W AC PSU, normal airflow (I/O to PSU)", PowerPorts: port}},
		{ModuleType: &models.ModuleType{Model: "7DWXY", Manufacturer: "Dell", PowerPorts: port}},
		{ModuleType: &models.ModuleType{Model: "NOPORT", Manufacturer: "Dell", Description: "for the S3048-ON"}},
	}}
	cases := map[string]string{
		"S3048-ON":        "4282W",
		"PowerEdge R7725": "7DWXY",
		"Z9432F-ON":       "",
		// Known to ship with a PSU the library does not have.
		"PowerEdge XE9680": "PowerEdge XE9680 PSU 2800W",
	}
	for model, want := range cases {
		got, why := guessPSUModule(&models.DeviceType{Model: model, Manufacturer: "Dell"}, nil, lib)
		if got != want || (want != "" && why == "") {
			t.Errorf("guessPSUModule(%q) = %q, %q; want %q", model, got, why, want)
		}
	}
	if got, _ := guessPSUModule(&models.DeviceType{Model: "PowerEdge R7725", Manufacturer: "Dell"}, nil, nil); got != "" {
		t.Errorf("a guess without a library or a declared PSU: %q", got)
	}
}

// The XE9680's PSU is not in the library: --write declares it in the data
// directory, once, and the file loads as native module types.
func TestDeclareKnownPSU(t *testing.T) {
	useExampleDefaults(t)
	data := t.TempDir()
	report := &psuReport{copies: []*psuCopy{{ref: "PowerEdge XE9680 PSU 2800W", devices: 6, known: knownPSU("poweredge xe9680 psu 2800w")}}}
	if report.copies[0].known == nil {
		t.Fatal("knownPSU() did not find the XE9680 PSU")
	}
	if err := report.copyModuleTypes(data, "unused"); err != nil {
		t.Fatalf("copyModuleTypes() error = %v", err)
	}
	dl := loader.NewDataLoader(data, utils.NewDiscardLogger())
	types, err := dl.LoadModuleTypes("definitions/module_types")
	if err != nil || len(types) != 1 {
		t.Fatalf("LoadModuleTypes() = %v, %v", types, err)
	}
	if types[0].Slug != "poweredge-xe9680-psu-2800w" {
		t.Errorf("slug = %q, want one so yamlcheck has nothing to warn about", types[0].Slug)
	}
	if p := types[0].PowerPorts; types[0].Model != "PowerEdge XE9680 PSU 2800W" || len(p) != 1 || p[0].MaximumDraw != 2800 || p[0].Name != "PSU-{module}" {
		t.Errorf("declared module type = %+v", types[0])
	}
	lines, changed := report.copyLines("unused")
	if !changed || len(lines) != 1 || !strings.Contains(lines[0], "declared in definitions/module_types/psu-guessed.yaml (2800 W, iec-60320-c20) — a guess") {
		t.Errorf("copyLines() = %v, %v", lines, changed)
	}
}
