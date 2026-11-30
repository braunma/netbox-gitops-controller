// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// useExampleDefaults makes the power defaults shipped in example/ those of
// the test, and puts back the ones before when it ends.
func useExampleDefaults(t *testing.T) {
	t.Helper()
	before := defaults
	t.Cleanup(func() { defaults = before })
	if err := loadPowerDefaults(filepath.Join("..", "..", "example")); err != nil {
		t.Fatalf("example power defaults: %v", err)
	}
	if len(defaults.PSUs) == 0 {
		t.Fatal("the example power defaults declare no PSU")
	}
}

// The shipped file and the repository's copy say the same.
func TestPowerDefaultsShippedCopiesAgree(t *testing.T) {
	a, errA := os.ReadFile(filepath.Join("..", "..", "example", powerDefaultsFile))
	b, errB := os.ReadFile(filepath.Join("..", "..", powerDefaultsFile))
	if errA != nil || errB != nil {
		t.Skipf("a copy is missing: %v, %v", errA, errB)
	}
	if string(a) != string(b) {
		t.Errorf("%s and example/%s differ", powerDefaultsFile, powerDefaultsFile)
	}
}

// Everything the tool knows about a model comes from the file: without one,
// nothing is known.
func TestPowerDefaultsLookups(t *testing.T) {
	xe := &models.DeviceType{Model: "PowerEdge XE9680", Slug: "poweredge-xe9680", Manufacturer: "Dell"}
	isilon := &models.DeviceType{Model: "Isilon A300 Chassis", Slug: "isilon-a300-chassis", Manufacturer: "Dell"}
	r7725 := &models.DeviceType{Model: "PowerEdge R7725", Slug: "poweredge-r7725", Manufacturer: "Dell"}

	before := defaults
	defaults = powerDefaults{}
	if knownPSUFor(xe) != nil || psuCountFor(xe) != 0 || usualPSUFor(r7725) != "" || modelCore(isilon.Model) != "isilona300chassis" {
		t.Error("something is known without a power defaults file")
	}
	defaults = before

	useExampleDefaults(t)
	if mt := knownPSUFor(xe); mt == nil || mt.Model != "PowerEdge XE9680 PSU 2800W" {
		t.Errorf("knownPSUFor(XE9680) = %v", mt)
	}
	if mt := knownPSUFor(isilon); mt == nil || mt.Model != "PowerScale A300 PSU" {
		t.Errorf("knownPSUFor(Isilon A300 Chassis) = %v: ships_in names the PowerScale A300", mt)
	}
	if n := psuCountFor(xe); n != 6 {
		t.Errorf("psuCountFor(XE9680) = %d", n)
	}
	if u := usualPSUFor(r7725); u != "7DWXY" {
		t.Errorf("usualPSUFor(R7725) = %q", u)
	}
	if c := modelCore(isilon.Model); c != "powerscalea300" {
		t.Errorf("modelCore(%q) = %q", isilon.Model, c)
	}
	// Another maker's model of the same name is not this one.
	if knownPSUFor(&models.DeviceType{Model: "PowerEdge XE9680", Manufacturer: "Acme"}) != nil {
		t.Error("a PSU was proposed across manufacturers")
	}
}

// A file that is wrong says where, rather than being a default that does
// nothing.
func TestParsePowerDefaultsErrors(t *testing.T) {
	for name, content := range map[string]string{
		"unknown key":    "psu:\n  - model: x\n",
		"no ports":       "psus:\n  - { model: \"X PSU\", manufacturer: \"Dell\", ships_in: [\"X\"] }\n",
		"no maker":       "psus:\n  - { model: \"X PSU\", power_ports: [{ name: \"PSU-{module}\" }] }\n",
		"draw over max":  "psus:\n  - { model: \"X PSU\", manufacturer: \"Dell\", power_ports: [{ name: \"P\", maximum_draw: 100, allocated_draw: 200 }] }\n",
		"bad count":      "psu_counts: { \"X\": 0 }\n",
		"half usual psu": "usual_psus:\n  - { model_prefix: \"PowerEdge\" }\n",
	} {
		if _, err := parsePowerDefaults([]byte(content)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if d, err := parsePowerDefaults([]byte("# nothing yet\n")); err != nil || len(d.PSUs) != 0 {
		t.Errorf("an empty file: %v, %+v", err, d)
	}
	dir := t.TempDir()
	if err := loadPowerDefaults(dir); err != nil {
		t.Errorf("a data directory without the file: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "definitions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, powerDefaultsFile), []byte("psu_counts: { \"X\": -1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := loadPowerDefaults(dir); err == nil || !strings.Contains(err.Error(), powerDefaultsFile) {
		t.Errorf("error does not name the file: %v", err)
	}
	defaults = powerDefaults{}
}
