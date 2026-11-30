// SPDX-License-Identifier: Apache-2.0

package loader

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// `ips` takes the same two spellings as `ip` for each entry, and an `ip`
// default of the file applies to every entry the way it applies to `ip`.
func TestIPsListLoads(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "vms", "x.yaml", `
defaults:
  cluster: "c"
  interfaces:
    eth0: { ip: { vrf: "Prod", status: "active" } }
devices:
  - name: "vm-01"
    interfaces:
      - name: "eth0"
        ips:
          - "10.0.0.5/24"
          - address: "2001:db8::5/64"
            dns_name: "vm-01.example.com"
            vrf: "Prod6"
`)
	vms, err := NewDataLoader(dir, utils.NewLogger(false)).LoadVMs("vms")
	if err != nil {
		t.Fatalf("LoadVMs() error = %v", err)
	}
	eth0 := vms[0].Interfaces[0]
	if eth0.IP != nil {
		t.Errorf("ip = %+v; a default with no address must not create one", eth0.IP)
	}
	if len(eth0.IPs) != 2 {
		t.Fatalf("ips = %+v, want two entries", eth0.IPs)
	}
	if v4 := eth0.IPs[0]; v4.Address != "10.0.0.5/24" || v4.VRF != "Prod" || v4.Status != "active" {
		t.Errorf("ips[0] = %+v, want the short form widened with the default's vrf and status", v4)
	}
	if v6 := eth0.IPs[1]; v6.DNSName != "vm-01.example.com" || v6.VRF != "Prod6" || v6.Status != "active" {
		t.Errorf("ips[1] = %+v, want its own vrf to win and the default's status", v6)
	}
}

func TestIPAndIPsTogetherIsAnError(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "vms", "x.yaml", `
- name: "vm-01"
  cluster: "c"
  interfaces:
    - name: "eth0"
      ip: "10.0.0.5/24"
      ips: ["10.0.0.6/24"]
`)
	_, err := NewDataLoader(dir, utils.NewLogger(false)).LoadVMs("vms")
	if err == nil || !strings.Contains(err.Error(), "set ip or ips, not both") {
		t.Errorf("want the both-set error, got %v", err)
	}
}

func TestDeriveVRFForEachAddress(t *testing.T) {
	ds := deriveDataset()
	vm := &models.VMConfig{Name: "web-01", Cluster: "c", Interfaces: []models.VMInterfaceConfig{{
		Name: "eth0",
		IPs:  []models.IPConfig{{Address: "10.0.10.7/24"}, {Address: "10.9.9.9/24"}, {Address: "10.0.10.8/24", VRF: "Other"}},
	}}}
	ds.VMs = []*models.VMConfig{vm}
	lines, err := DeriveDefaults(&ds)
	if err != nil {
		t.Fatalf("DeriveDefaults: %v", err)
	}
	got := vm.Interfaces[0].IPs
	if got[0].VRF != "Management" || got[1].VRF != "" || got[2].VRF != "Other" {
		t.Errorf("VRFs = %q, %q, %q; want Management from the prefix, none from the /8, and the written one kept",
			got[0].VRF, got[1].VRF, got[2].VRF)
	}
	want := `Derived: virtual machine web-01 interface eth0 address 10.0.10.7/24: vrf "Management" (from prefix 10.0.10.0/24)`
	if !strings.Contains(strings.Join(lines, "\n"), want) {
		t.Errorf("missing %q in:\n%s", want, strings.Join(lines, "\n"))
	}
}

// A network declared in two VRFs does not say which one an address is in, so
// no VRF is derived from it.
func TestDeriveNoVRFFromPrefixInSeveralVRFs(t *testing.T) {
	ds := deriveDataset()
	ds.Prefixes = append(ds.Prefixes,
		&models.Prefix{Prefix: "10.0.20.0/24", VRFName: "Management"},
		&models.Prefix{Prefix: "10.0.20.0/24", VRFName: "Other"})
	vm := &models.VMConfig{Name: "web-01", Cluster: "c", Interfaces: []models.VMInterfaceConfig{{
		Name: "eth0",
		IPs:  []models.IPConfig{{Address: "10.0.20.7/24"}, {Address: "10.0.10.7/24"}},
	}}}
	ds.VMs = []*models.VMConfig{vm}
	if _, err := DeriveDefaults(&ds); err != nil {
		t.Fatalf("DeriveDefaults: %v", err)
	}
	got := vm.Interfaces[0].IPs
	if got[0].VRF != "" || got[1].VRF != "Management" {
		t.Errorf("VRFs = %q, %q; want none from the shared prefix and Management from the other", got[0].VRF, got[1].VRF)
	}
}

func TestLoadStandaloneIPAddresses(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, IPAddressFolder, "vips.yaml", `
defaults:
  role: "vip"
items:
  - address: "10.0.200.10/24"
    vrf_name: "Production"
    dns_name: "web.example.com"
  - { address: "10.0.200.1/24", role: "vrrp" }
`)
	got, err := NewDataLoader(dir, utils.NewLogger(false)).LoadIPAddresses(IPAddressFolder)
	if err != nil {
		t.Fatalf("LoadIPAddresses() error = %v", err)
	}
	if len(got) != 2 || got[0].VRF != "Production" || got[0].Role != "vip" || got[1].Role != "vrrp" {
		t.Errorf("loaded %+v, want the vrf_name alias read and the default role overridden by the item", got)
	}

	writeFile(t, dir, IPAddressFolder, "bad.yaml", `- { address: "10.0.200.2/24", role: "primary" }`)
	if _, err := NewDataLoader(dir, utils.NewLogger(false)).LoadIPAddresses(IPAddressFolder); err == nil ||
		!strings.Contains(err.Error(), "role") {
		t.Errorf("want a role choice error, got %v", err)
	}
}

// Each IPAM kind loads from its own folder, with the short spellings the
// models accept, and a range's VRF comes from its prefix.
func TestLoadIPAMDefinitions(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "definitions/rirs", "rirs.yaml", `- { name: "RFC 1918", slug: "rfc1918", is_private: true }`)
	writeFile(t, dir, "definitions/aggregates", "a.yaml", `- { prefix: "10.0.0.0/8", rir: "rfc1918" }`)
	writeFile(t, dir, "definitions/asns", "a.yaml", `- { asn: 4200000001, rir: "rfc1918" }`)
	writeFile(t, dir, "definitions/route_targets", "a.yaml", `- { name: "65000:100" }`)
	writeFile(t, dir, "definitions/vrfs", "a.yaml", `- { name: "Prod", import_targets: ["65000:100"] }`)
	writeFile(t, dir, "definitions/prefixes", "a.yaml", `- { prefix: "10.0.10.0/24", vrf: "Prod" }`)
	writeFile(t, dir, "definitions/ip_ranges", "a.yaml", `- { start: "10.0.10.100/24", end: "10.0.10.150/24", role: "pools" }`)

	ds, err := NewDataLoader(dir, utils.NewLogger(false)).LoadDataset(DatasetOptions{})
	if err != nil {
		t.Fatalf("LoadDataset() error = %v", err)
	}
	if len(ds.RIRs) != 1 || len(ds.Aggregates) != 1 || len(ds.ASNs) != 1 || len(ds.RouteTargets) != 1 || len(ds.IPRanges) != 1 {
		t.Fatalf("loaded RIRs %d, aggregates %d, ASNs %d, route targets %d, ranges %d; want one each",
			len(ds.RIRs), len(ds.Aggregates), len(ds.ASNs), len(ds.RouteTargets), len(ds.IPRanges))
	}
	if ds.ASNs[0].ASN != 4200000001 || !ds.RIRs[0].IsPrivate || ds.VRFs[0].ImportTargets[0] != "65000:100" {
		t.Errorf("loaded %+v %+v %+v", ds.ASNs[0], ds.RIRs[0], ds.VRFs[0])
	}
	if r := ds.IPRanges[0]; r.StartAddress != "10.0.10.100/24" || r.VRF != "Prod" {
		t.Errorf("range = %+v, want the start/end aliases read and VRF Prod derived from its prefix", r)
	}
}

// A list written as empty must reach the reconciler as empty, not as absent:
// `import_targets: []` removes a VRF's targets, no key leaves them alone.
func TestLoadKeepsAnExplicitEmptyListApartFromNoKey(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "definitions/rirs", "rirs.yaml", `- { name: "RFC 1918", slug: "rfc1918" }`)
	writeFile(t, dir, "definitions/vrfs", "a.yaml", "- name: Cleared\n  import_targets: []\n  export_targets: []\n- name: Silent\n")
	writeFile(t, dir, "definitions/asns", "a.yaml", "- { asn: 65000, rir: rfc1918, sites: [] }\n- { asn: 65001, rir: rfc1918 }\n")

	ds, err := NewDataLoader(dir, utils.NewLogger(false)).LoadDataset(DatasetOptions{})
	if err != nil {
		t.Fatalf("LoadDataset() error = %v", err)
	}
	byName := map[string]*models.VRF{}
	for _, v := range ds.VRFs {
		byName[v.Name] = v
	}
	if v := byName["Cleared"]; v.ImportTargets == nil || v.ExportTargets == nil {
		t.Errorf("an explicit empty list was loaded as absent: %+v", v)
	}
	if v := byName["Silent"]; v.ImportTargets != nil || v.ExportTargets != nil {
		t.Errorf("an absent list was loaded as empty: %+v", v)
	}
	for _, a := range ds.ASNs {
		if (a.ASN == 65000) != (a.Sites != nil) {
			t.Errorf("ASN %d: sites = %#v", a.ASN, a.Sites)
		}
	}
}
