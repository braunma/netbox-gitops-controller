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

var bayBlock = []string{"module_bays:", `  - { name: "PSU-1", position: "1" }`, `  - { name: "PSU-2", position: "2" }`}

// A block goes to the end of its entry: before the next entry and the comment
// that heads it, and after a last line without a newline.
func TestAddToDeviceTypeAppends(t *testing.T) {
	file := `# yaml-language-server: $schema=../../schema/device-type.json
- model: "PowerEdge R7725"
  slug: "poweredge-r7725"
  manufacturer: "Dell"
  interfaces:
    - name: "idrac"   # as the iDRAC names it
      type: "1000base-t"

# The next one.
- model: "PowerEdge R440"
  slug: "poweredge-r440"
  manufacturer: "Dell"
  interfaces:
    - name: "idrac"
      type: "1000base-t"`

	got, err := addToDeviceType([]byte(file), "poweredge-r7725", bayBlock, "# 2 PSU bays, from the library")
	if err != nil {
		t.Fatalf("addToDeviceType() error = %v", err)
	}
	want := strings.Replace(file, `      type: "1000base-t"

# The next one.`, `      type: "1000base-t"
  # 2 PSU bays, from the library
  module_bays:
    - { name: "PSU-1", position: "1" }
    - { name: "PSU-2", position: "2" }

# The next one.`, 1) + "\n"
	if string(got) != want {
		t.Errorf("first entry:\n%s\nwant:\n%s", got, want)
	}

	// The last entry of a file that does not end in a newline.
	got, err = addToDeviceType([]byte(file), "poweredge-r440", bayBlock, "# c")
	if err != nil {
		t.Fatalf("addToDeviceType() error = %v", err)
	}
	if !strings.HasSuffix(string(got), `      type: "1000base-t"
  # c
  module_bays:
    - { name: "PSU-1", position: "1" }
    - { name: "PSU-2", position: "2" }
`) {
		t.Errorf("last entry:\n%s", got)
	}
}

// A type that has module bays already gets the PSU bays at the end of that
// list, in the list's own indentation, and the keys after it stay after it.
func TestAddToDeviceTypeExtendsList(t *testing.T) {
	file := `- model: "PowerEdge XE9680"
  slug: "poweredge-xe9680"
  manufacturer: "Dell"
  module_bays:
      - name: "GPU Slot 1"
      - name: "GPU Slot 2"
        position: "2"
  # the ports
  interfaces:
    - name: "idrac"
      type: "1000base-t"
`
	got, err := addToDeviceType([]byte(file), "poweredge-xe9680", bayBlock, "# PSUs")
	if err != nil {
		t.Fatalf("addToDeviceType() error = %v", err)
	}
	want := strings.Replace(file, `        position: "2"
`, `        position: "2"
      # PSUs
      - { name: "PSU-1", position: "1" }
      - { name: "PSU-2", position: "2" }
`, 1)
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// A flow-style list cannot take a line; the file is refused, not mangled.
func TestAddToDeviceTypeRefusesFlowList(t *testing.T) {
	file := `- model: "X"
  slug: "x"
  manufacturer: "Dell"
  module_bays: [{ name: "OCP-1" }]
`
	if _, err := addToDeviceType([]byte(file), "x", bayBlock, "# c"); err == nil || !strings.Contains(err.Error(), "by hand") {
		t.Errorf("addToDeviceType() error = %v; want a refusal", err)
	}
	if _, err := addToDeviceType([]byte(file), "nope", bayBlock, "# c"); err == nil {
		t.Error("addToDeviceType() = nil error for an unknown slug")
	}
}

// --write adds the library's block to the type's own file, and the next
// check finds the type declared.
func TestPSUWriteDeviceTypes(t *testing.T) {
	useExampleDefaults(t)
	data := t.TempDir()
	typeFile := filepath.Join(data, "definitions", "device_types", "servers", "r7725.yaml")
	if err := os.MkdirAll(filepath.Dir(typeFile), 0o755); err != nil {
		t.Fatal(err)
	}
	original := `- model: "PowerEdge R7725"
  slug: "poweredge-r7725"
  manufacturer: "Dell"
  interfaces:
    - name: "eth0"
      type: "1000base-t"
`
	if err := os.WriteFile(typeFile, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}

	ds := psuCheckDataset()
	lib, err := loader.LoadReferenceLibrary(writeLibrary(t), makersInUse(ds))
	if err != nil {
		t.Fatal(err)
	}
	report := checkPSUs(ds, lib)
	edits, err := report.writeDeviceTypes(data)
	if err != nil {
		t.Fatalf("writeDeviceTypes() error = %v", err)
	}

	bySlug := map[string]psuTypeEdit{}
	for _, e := range edits {
		bySlug[e.slug] = e
	}
	if e := bySlug["poweredge-r7725"]; e.skipped != "" || e.path != typeFile || e.guessed {
		t.Errorf("r7725 edit = %+v", e)
	}
	// The switch has no file in this data directory: said, not written.
	if e := bySlug["dell-s5248f-on"]; !strings.Contains(e.skipped, "no file under") || !e.guessed {
		t.Errorf("switch edit = %+v", e)
	}
	written, _ := os.ReadFile(typeFile)
	want := original + `  # 2 PSU bays, from devicetype-library device-types/Dell/PowerEdge-R7725.yaml
  module_bays:
    - { name: "PSU-1", position: "1" }
    - { name: "PSU-2", position: "2" }
`
	if string(written) != want {
		t.Errorf("file:\n%s\nwant:\n%s", written, want)
	}

	lines, changed := typeEditLines(edits)
	if !changed {
		t.Error("typeEditLines() reports no change after a write")
	}
	var b strings.Builder
	printWritten(&b, lines)
	wantLines(t, b.String(),
		"✓ poweredge-r7725: added 2 PSU bays to "+typeFile,
		"⚠ dell-s5248f-on: not written: no file under",
	)
}

// A model the library has nothing on gets a guess, said to be one: two PSU
// bays, or the number the model is known to have. It is appended to the
// module bays the type already has.
func TestPSUWriteAssumedBays(t *testing.T) {
	useExampleDefaults(t)
	data := t.TempDir()
	typeFile := filepath.Join(data, "definitions", "device_types", "types.yaml")
	if err := os.MkdirAll(filepath.Dir(typeFile), 0o755); err != nil {
		t.Fatal(err)
	}
	original := `- model: "PowerEdge XE9680"
  slug: "poweredge-xe9680"
  manufacturer: "Dell"
  interfaces:
    - { name: "idrac", type: "1000base-t" }
  module_bays:
    - name: "GPU Slot 1"
- model: "Z9432F-ON"
  slug: "z-9432f-on"
  manufacturer: "Dell"
  interfaces:
    - { name: "mgmt", type: "1000base-t" }
`
	if err := os.WriteFile(typeFile, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	iface := []models.InterfaceTemplate{{Name: "idrac", Type: "1000base-t"}}
	ds := loader.Dataset{
		DeviceTypes: []*models.DeviceType{
			{Slug: "poweredge-xe9680", Model: "PowerEdge XE9680", Manufacturer: "Dell", Interfaces: iface,
				ModuleBays: []models.ModuleBayTemplate{{Name: "GPU Slot 1"}}},
			{Slug: "z-9432f-on", Model: "Z9432F-ON", Manufacturer: "Dell", Interfaces: iface},
		},
		Devices: []*models.DeviceConfig{
			{Name: "gpu-01", DeviceTypeSlug: "poweredge-xe9680"},
			{Name: "spine-01", DeviceTypeSlug: "z-9432f-on"},
		},
	}
	lib, err := loader.LoadReferenceLibrary(writeLibrary(t), makersInUse(ds))
	if err != nil {
		t.Fatal(err)
	}

	report := checkPSUs(ds, lib)
	var b strings.Builder
	report.render(&b, "lib")
	wantLines(t, b.String(),
		"The library has no Dell PowerEdge XE9680. A guess: 6 PSU bays. Add to the device type, and correct the number if it is wrong:",
		`          - { name: "PSU-6", position: "6" }`,
		"The library has no Dell Z9432F-ON. A guess: 2 PSU bays.",
	)
	// Without a library nothing is guessed: the library is the better source.
	b.Reset()
	checkPSUs(ds, nil).render(&b, "lib")
	if strings.Contains(b.String(), "A guess") {
		t.Errorf("a guess without a library:\n%s", b.String())
	}

	edits, err := report.writeDeviceTypes(data)
	if err != nil || len(edits) != 2 || !edits[0].assumed || edits[0].skipped != "" || edits[1].skipped != "" {
		t.Fatalf("writeDeviceTypes() = %+v, %v", edits, err)
	}
	written, _ := os.ReadFile(typeFile)
	wantLines(t, string(written),
		`    - name: "GPU Slot 1"
    # 6 PSU bays: a guess, the community library has nothing on this model's PSUs. Correct the number if it is wrong.
    - { name: "PSU-1", position: "1" }`,
		`    - { name: "PSU-6", position: "6" }
- model: "Z9432F-ON"`,
		`    - { name: "mgmt", type: "1000base-t" }
  # 2 PSU bays: a guess, the community library has nothing on this model's PSUs. Correct the number if it is wrong.
  module_bays:
    - { name: "PSU-1", position: "1" }
    - { name: "PSU-2", position: "2" }
`)
	b.Reset()
	lines, _ := typeEditLines(edits)
	printWritten(&b, lines)
	wantLines(t, b.String(), "✓ poweredge-xe9680: added 6 PSU bays to "+typeFile+" — a guess")
}

// A file that is one device type, not a list of one: the loader reads it, and
// exports before the layout change wrote every device type that way.
func TestAddToDeviceTypeSingleObjectFile(t *testing.T) {
	file := "# Exported.\nmodel: PowerEdge R660\nslug: poweredge-r660\nmanufacturer: Dell\ninterfaces:\n  - name: idrac\n    type: 1000base-t\n"
	got, err := addToDeviceType([]byte(file), "poweredge-r660", bayBlock, "# PSUs")
	if err != nil {
		t.Fatalf("addToDeviceType() error = %v", err)
	}
	if !strings.HasPrefix(string(got), file+"# PSUs\nmodule_bays:\n") {
		t.Errorf("the block was not added at the end:\n%s", got)
	}
}
