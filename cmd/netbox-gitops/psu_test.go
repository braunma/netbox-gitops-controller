// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/discovery"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

func TestDellPartCore(t *testing.T) {
	cases := map[string]string{
		"07DWXYA02": "7DWXY", // as an iDRAC reports it
		"7DWXY":     "7DWXY", // as the library names one file
		"0CMPGMA03": "CMPGM", // and another
		"0GDPF3":    "GDPF3",
		"7DWXYA02":  "7DWXY", // a revision without the leading zero
		"0V1YJ6X30": "V1YJ6", // a revision that is not an A
		"0x3x6":     "0X3X6", // five characters are a part number already
		"L40S":      "",      // too short to be one
		"D1400E-S0": "",      // a supplier part number, not Dell's
		"450-BCGR":  "",      // a Dell order code
		"":          "",
	}
	for in, want := range cases {
		if got := dellPartCore(in); got != want {
			t.Errorf("dellPartCore(%q) = %q, want %q", in, got, want)
		}
	}
}

func psuFixture() (*models.DeviceType, *psuCatalog) {
	dt := &models.DeviceType{Slug: "r7615", ModuleBays: []models.ModuleBayTemplate{
		{Name: "PSU-1", Position: "1"}, {Name: "PSU-2", Position: "2"}, {Name: "OCP-1"},
	}}
	catalog := newPSUCatalog([]*models.ModuleType{
		{Model: "7DWXY", Slug: "7dwxy", Manufacturer: "Dell", PartNumber: "D1400E-S0"},
		{Model: "0CMPGMA00", Slug: "0cmpgma00", Manufacturer: "Dell"},
		{Model: "0CMPGMA03", Slug: "0cmpgma03", Manufacturer: "Dell"},
		{Model: "7DWXY", Slug: "7dwxy-other", Manufacturer: "Not Dell"},
	})
	return dt, catalog
}

func TestReportPSUsSuggestsModules(t *testing.T) {
	dt, catalog := psuFixture()
	dev := &models.DeviceConfig{Name: "srv-01", DeviceTypeSlug: "r7615"}
	psus := []discovery.PowerSupply{
		{Slot: 1, Present: true, PartNumber: "07DWXYA02", Model: "PWR SPLY,1400W", Serial: "CN123"},
		{Slot: 2, Present: true, PartNumber: "0CMPGMA03", Model: "PWR SPLY,1100W"},
	}
	got := reportPSUs(dev, dt, psus, catalog, nil)
	if len(got) != 1 || got[0].warning {
		t.Fatalf("findings = %+v; want one suggestion", got)
	}
	for _, want := range []string{
		`- { name: "PSU-1", module_type: "7DWXY", serial: "CN123" } # 07DWXYA02, PWR SPLY,1400W`,
		`- { name: "PSU-2", module_type: "0CMPGMA03" } # 0CMPGMA03, PWR SPLY,1100W (other revisions: 0CMPGMA00)`,
	} {
		if !strings.Contains(got[0].text, want) {
			t.Errorf("suggestion lacks %q:\n%s", want, got[0].text)
		}
	}
}

func TestReportPSUsUnknownPart(t *testing.T) {
	dt, catalog := psuFixture()
	dev := &models.DeviceConfig{Name: "srv-01", DeviceTypeSlug: "r7615"}
	got := reportPSUs(dev, dt, []discovery.PowerSupply{{Slot: 1, Present: true, PartNumber: "01CW9GA05"}}, catalog, nil)
	if len(got) != 1 || !strings.Contains(got[0].text, `module_type: "TODO" } # 01CW9GA05 — no module type for it in this repository; copy the file for 1CW9G`) {
		t.Errorf("findings = %+v; want a TODO naming the part", got)
	}
}

func TestReportPSUsMismatch(t *testing.T) {
	dt, catalog := psuFixture()
	dev := &models.DeviceConfig{Name: "srv-01", DeviceTypeSlug: "r7615", Modules: []models.ModuleConfig{
		{Name: "PSU-1", ModuleTypeSlug: "7DWXY"},     // right
		{Name: "PSU-2", ModuleTypeSlug: "0CMPGMA00"}, // wrong part
	}}
	psus := []discovery.PowerSupply{
		{Slot: 1, Present: true, PartNumber: "07DWXYA01"},
		{Slot: 2, Present: true, PartNumber: "07DWXYA02", Model: "PWR SPLY,1400W"},
	}
	got := reportPSUs(dev, dt, psus, catalog, nil)
	if len(got) != 1 || !got[0].warning || !strings.Contains(got[0].text, "PSU-2 MISMATCH — the YAML installs 0CMPGMA00, the BMC reports part 07DWXYA02") {
		t.Errorf("findings = %+v; want one mismatch on PSU-2 only", got)
	}

	// A module in a bay the BMC reports empty is a mismatch too.
	psus[1] = discovery.PowerSupply{Slot: 2}
	got = reportPSUs(dev, dt, psus, catalog, nil)
	if len(got) != 1 || !strings.Contains(got[0].text, "PSU-2 MISMATCH — the YAML installs 0CMPGMA00, the BMC reports the bay empty") {
		t.Errorf("findings = %+v; want the empty bay reported", got)
	}
}

func TestReportPSUsIgnoresTypesWithoutPSUBays(t *testing.T) {
	_, catalog := psuFixture()
	dt := &models.DeviceType{Slug: "x", PowerPorts: []models.PowerPortTemplate{{Name: "PSU1"}}}
	dev := &models.DeviceConfig{Name: "srv-01", DeviceTypeSlug: "x"}
	if got := reportPSUs(dev, dt, []discovery.PowerSupply{{Slot: 1, Present: true, PartNumber: "07DWXYA02"}}, catalog, nil); len(got) != 0 {
		t.Errorf("findings = %+v; want none for a type whose PSUs are power ports", got)
	}
}

// A BMC that leaves a bay out of its list, and a part number that cannot be
// read as Dell's: both are said, neither passes for a match.
func TestReportPSUsUnlistedBayAndUnreadablePart(t *testing.T) {
	dt, catalog := psuFixture()
	dev := &models.DeviceConfig{Name: "srv-01", DeviceTypeSlug: "r7615", Modules: []models.ModuleConfig{
		{Name: "PSU-1", ModuleTypeSlug: "7DWXY"}, {Name: "PSU-2", ModuleTypeSlug: "7DWXY"},
	}}
	got := reportPSUs(dev, dt, []discovery.PowerSupply{
		{Slot: 1, Present: true, PartNumber: "D1400E-S0", Model: "PWR SPLY,1400W"},
	}, catalog, nil)
	if len(got) != 2 {
		t.Fatalf("findings = %+v; want two", got)
	}
	if got[0].warning || !strings.Contains(got[0].text, "not shaped like a Dell part number") {
		t.Errorf("unreadable part: %+v", got[0])
	}
	if !got[1].warning || !strings.Contains(got[1].text, "PSU-2 MISMATCH") || !strings.Contains(got[1].text, "does not list a PSU in slot 2") {
		t.Errorf("unlisted bay: %+v", got[1])
	}
}

// Module types declared under another of Dell's names take part.
func TestPSUCatalogDellNames(t *testing.T) {
	catalog := newPSUCatalog([]*models.ModuleType{{Model: "7DWXY", Slug: "7dwxy", Manufacturer: "Dell EMC"}})
	if got := catalog.match("07DWXYA02"); len(got) != 1 {
		t.Errorf("match() = %v; want the Dell EMC module type", got)
	}
}

func psuSupply(part string) discovery.PowerSupply {
	return discovery.PowerSupply{Slot: 2, Present: true, PartNumber: part, Model: "PWR SPLY"}
}
