// SPDX-License-Identifier: Apache-2.0

package ingest

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/discovery"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

const vmFile = "inventory/virtual/prod/vms.yaml"

// vms holds the shapes an ip takes in hand-written VM files: the short form
// with a trailing comment, the mapping form with and without a name, and an
// interface with no ip at all.
const vms = `# Production VMs

- name: "web-01"
  cluster: "berlin-prod-cluster"
  status: "active"
  interfaces:
    - name: "eth0"
      ip: "10.0.100.21/24" # front end
    - name: "eth1"
      ip:
        address: "10.0.200.21/24"
        vrf: "Storage"

- name: "db-01"
  cluster: "berlin-prod-cluster"
  interfaces:
    - name: "eth0"
      ip:
        address: "10.0.100.31/24"
        dns_name: "db-01.old.example.com"
    - name: "eth1"
`

func dnsSnapshot(records ...discovery.DNSRecord) *discovery.Snapshot {
	return &discovery.Snapshot{Source: "dns-ansible", DNSRecords: records}
}

func a(name, addr string) discovery.DNSRecord {
	return discovery.DNSRecord{Name: name, Type: discovery.DNSTypeA, Address: addr}
}

func ptr(name, addr string) discovery.DNSRecord {
	return discovery.DNSRecord{Name: name, Type: discovery.DNSTypePTR, Address: addr}
}

func TestDNSNamesWrittenOntoDeclaredAddresses(t *testing.T) {
	root := repo(t, map[string]string{vmFile: vms})

	plan := run(t, root, dnsSnapshot(
		a("web-01.example.com", "10.0.100.21"),
		a("web-01-storage.example.com", "10.0.200.21"),
		a("db-01.example.com", "10.0.100.31"),
		a("printer.example.com", "10.0.100.99"),
	), true)

	want := `# Production VMs

- name: "web-01"
  cluster: "berlin-prod-cluster"
  status: "active"
  interfaces:
    - name: "eth0"
      ip: # front end
        address: "10.0.100.21/24"
        dns_name: "web-01.example.com"
    - name: "eth1"
      ip:
        address: "10.0.200.21/24"
        vrf: "Storage"
        dns_name: "web-01-storage.example.com"

- name: "db-01"
  cluster: "berlin-prod-cluster"
  interfaces:
    - name: "eth0"
      ip:
        address: "10.0.100.31/24"
        dns_name: "db-01.example.com"
    - name: "eth1"
`
	if got := read(t, root, vmFile); got != want {
		t.Errorf("file after ingest:\n%s\nwant:\n%s", got, want)
	}
	if plan.Summary.FactsUpdated != 2 {
		t.Errorf("FactsUpdated = %d, want 2 (web-01 once for both names, db-01)", plan.Summary.FactsUpdated)
	}
	if plan.Summary.DNSNamesUnmatched != 1 || !strings.Contains(plan.DNSUnmatched[0], "10.0.100.99 (printer.example.com)") {
		t.Errorf("unmatched = %v, want the printer reported", plan.DNSUnmatched)
	}
	if len(plan.Changes) != 1 || strings.Join(plan.Changes[0].Keys, ",") != writtenIPNameKey {
		t.Errorf("changes = %+v, want one file with only %s written", plan.Changes, writtenIPNameKey)
	}

	// A second run over the same records finds nothing to do.
	again := run(t, root, dnsSnapshot(
		a("web-01.example.com", "10.0.100.21"),
		a("web-01-storage.example.com", "10.0.200.21"),
		a("db-01.example.com", "10.0.100.31"),
	), false)
	if again.Summary.HasChanges() || again.Summary.Unchanged != 3 {
		t.Errorf("re-run summary = %+v, want no changes and three unchanged", again.Summary)
	}
}

func TestDNSNameChoice(t *testing.T) {
	cases := []struct {
		name     string
		records  []discovery.DNSRecord
		wantName string // empty: nothing written, reported as skipped
	}{
		{"one forward name", []discovery.DNSRecord{a("web-01.example.com", "10.0.100.21")}, "web-01.example.com"},
		{"names compare case-insensitively", []discovery.DNSRecord{
			a("Web-01.Example.com.", "10.0.100.21"), ptr("web-01.example.com", "10.0.100.21"),
		}, "web-01.example.com"},
		{"PTR decides between several names", []discovery.DNSRecord{
			a("www.example.com", "10.0.100.21"), a("web-01.example.com", "10.0.100.21"), ptr("web-01.example.com", "10.0.100.21"),
		}, "web-01.example.com"},
		{"a PTR alone is enough", []discovery.DNSRecord{ptr("web-01.example.com", "10.0.100.21")}, "web-01.example.com"},
		{"a wildcard alone is the address's name", []discovery.DNSRecord{
			a("*.apps.example.com", "10.0.100.21"),
		}, "*.apps.example.com"},
		{"a wildcard stands back for a host name", []discovery.DNSRecord{
			a("*.apps.example.com", "10.0.100.21"), a("web-01.example.com", "10.0.100.21"), a("*.web.example.com", "10.0.100.21"),
		}, "web-01.example.com"},
		{"two wildcards and no host name", []discovery.DNSRecord{
			a("*.apps.example.com", "10.0.100.21"), a("*.web.example.com", "10.0.100.21"),
		}, ""},
		{"several names and no PTR", []discovery.DNSRecord{
			a("www.example.com", "10.0.100.21"), a("web-01.example.com", "10.0.100.21"),
		}, ""},
		{"two PTRs", []discovery.DNSRecord{
			ptr("www.example.com", "10.0.100.21"), ptr("web-01.example.com", "10.0.100.21"),
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := repo(t, map[string]string{vmFile: vms})
			plan := run(t, root, dnsSnapshot(tc.records...), true)
			got := read(t, root, vmFile)
			if tc.wantName == "" {
				if got != vms || plan.Summary.DNSNamesSkipped != 1 {
					t.Errorf("want the file untouched and one skip, got skips %v and:\n%s", plan.DNSSkipped, got)
				}
				return
			}
			if !strings.Contains(got, `dns_name: "`+tc.wantName+`"`) {
				t.Errorf("want dns_name %q written, got:\n%s", tc.wantName, got)
			}
		})
	}
}

func TestDNSNameSkipsWhatItCannotPlace(t *testing.T) {
	cases := map[string]string{
		"address declared twice": vms + `
- name: "web-01-clone"
  cluster: "berlin-prod-cluster"
  interfaces:
    - name: "eth0"
      ip: "10.0.100.21/24"
`,
		"flow-style ip": `- name: "web-01"
  cluster: "berlin-prod-cluster"
  interfaces:
    - name: "eth0"
      ip: { address: "10.0.100.21/24" }
`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			root := repo(t, map[string]string{vmFile: content})
			plan := run(t, root, dnsSnapshot(a("web-01.example.com", "10.0.100.21")), true)
			if got := read(t, root, vmFile); got != content {
				t.Errorf("file was rewritten:\n%s", got)
			}
			if plan.Summary.DNSNamesSkipped != 1 {
				t.Errorf("skipped = %v, want one entry", plan.DNSSkipped)
			}
		})
	}
}

// A DNS source after a collector that wrote other facts into the same object
// is one object edit, so the file is rewritten once with both.
func TestDNSNameMergesWithOtherFacts(t *testing.T) {
	root := repo(t, map[string]string{vmFile: vms})
	snap := &discovery.Snapshot{
		Source:     "mixed",
		VMs:        []discovery.VM{{Name: "web-01", Cluster: "berlin-prod-cluster", VCPUs: 8}},
		DNSRecords: []discovery.DNSRecord{a("web-01.example.com", "10.0.100.21")},
	}
	plan := run(t, root, snap, true)
	got := read(t, root, vmFile)
	if !strings.Contains(got, "vcpus: 8") || !strings.Contains(got, `dns_name: "web-01.example.com"`) {
		t.Errorf("want both facts written, got:\n%s", got)
	}
	if plan.Summary.FactsUpdated != 1 {
		t.Errorf("FactsUpdated = %d, want 1", plan.Summary.FactsUpdated)
	}
}

// handWrittenDevices is a device file in the shape real inventory takes:
// interfaces with addresses, one of them already named.
const handWrittenDevices = `# Server Inventory - Berlin DC
#
# One defaults block per rack keeps each device down to its own facts.

defaults:
  site_slug: "berlin-dc"
  role_slug: "server"
  device_type_slug: "example-server"
  rack_slug: "rack-a-01"
  face: "front"
  status: "active"
  tags: ["gitops", "production"]

devices:
  - name: "srv-01"
    position: 10 # lowest rack unit
    serial: "OLD-SERIAL"

    interfaces:
      - name: "idrac"
        description: "Dell iDRAC interface"
        ip:
          address: "10.0.1.11/24"
          dns_name: "srv-01-idrac.example.com"

      - name: "eth0"
        description: "Primary production interface"
        ip:
          address: "10.0.100.11/24"
        address_role: "primary"
        link:
          peer_device: "sw-01"
          peer_port: "Eth1/1"

  - name: "srv-02"
    position: 12
    serial: "S2"
`

func TestDNSNamesOnDevices(t *testing.T) {
	const file = "inventory/hardware/active/servers.yaml"
	root := repo(t, map[string]string{file: handWrittenDevices})
	plan := run(t, root, dnsSnapshot(
		a("srv-01.example.com", "10.0.100.11"),
		a("srv-01-idrac.example.com", "10.0.1.11"), // already says so
	), true)
	got := read(t, root, file)
	if !strings.Contains(got, "          address: \"10.0.100.11/24\"\n          dns_name: \"srv-01.example.com\"\n") {
		t.Errorf("want the name under eth0's ip, got:\n%s", got)
	}
	if plan.Summary.FactsUpdated != 1 || plan.Summary.Unchanged != 1 {
		t.Errorf("summary = %+v, want one updated and one unchanged", plan.Summary)
	}
}

// Two sources of one run writing different names onto one address is
// reported like any other cross-source conflict.
func TestDNSNameCrossSourceConflict(t *testing.T) {
	root := repo(t, map[string]string{vmFile: vms})
	tracker := NewConflictTracker()
	planWith := func(source, name string) *Plan {
		snap := dnsSnapshot(a(name, "10.0.100.21"))
		snap.Source = source
		inv := loadInventory(t, root)
		plan, err := BuildPlan(snap, inv, Options{DataDir: root, Conflicts: tracker})
		if err != nil {
			t.Fatal(err)
		}
		if err := Apply(plan); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	planWith("dns-a", "web-01.example.com")
	second := planWith("dns-b", "web-01.other.example.com")
	if len(second.Conflicts) != 1 || second.Conflicts[0].Key != "interfaces[eth0].ip[10.0.100.21/24].dns_name" {
		t.Errorf("conflicts = %+v, want one on eth0's dns_name", second.Conflicts)
	}
}

func loadInventory(t *testing.T, root string) loader.Inventory {
	t.Helper()
	inv, err := loader.NewDataLoader(root, utils.NewLogger(true)).LoadInventoryWithProvenance()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return inv
}

// A dual-stack interface written with ips gets each name on its own entry,
// the short form of an entry expanded where a name is added.
func TestDNSNamesOnIPsEntries(t *testing.T) {
	const content = `- name: "web-01"
  cluster: "berlin-prod-cluster"
  interfaces:
    - name: "eth0"
      ips:
        - "10.0.100.21/24" # v4
        - address: "2001:db8::21/64"
          vrf: "Prod"
        - "10.0.100.99/24"
`
	root := repo(t, map[string]string{vmFile: content})
	plan := run(t, root, dnsSnapshot(
		a("web-01.example.com", "10.0.100.21"),
		discovery.DNSRecord{Name: "web-01.example.com", Type: discovery.DNSTypeAAAA, Address: "2001:db8::21"},
	), true)

	want := `- name: "web-01"
  cluster: "berlin-prod-cluster"
  interfaces:
    - name: "eth0"
      ips:
        - address: "10.0.100.21/24" # v4
          dns_name: "web-01.example.com"
        - address: "2001:db8::21/64"
          vrf: "Prod"
          dns_name: "web-01.example.com"
        - "10.0.100.99/24"
`
	if got := read(t, root, vmFile); got != want {
		t.Errorf("file after ingest:\n%s\nwant:\n%s", got, want)
	}
	if plan.Summary.FactsUpdated != 1 {
		t.Errorf("FactsUpdated = %d, want 1", plan.Summary.FactsUpdated)
	}
	if again := run(t, root, dnsSnapshot(a("web-01.example.com", "10.0.100.21")), false); again.Summary.HasChanges() {
		t.Errorf("re-run summary = %+v, want no changes", again.Summary)
	}
}

func TestDNSNameSkipsFlowStyleIPs(t *testing.T) {
	const content = `- name: "web-01"
  cluster: "berlin-prod-cluster"
  interfaces:
    - name: "eth0"
      ips: ["10.0.100.21/24", "2001:db8::21/64"]
`
	root := repo(t, map[string]string{vmFile: content})
	plan := run(t, root, dnsSnapshot(a("web-01.example.com", "10.0.100.21")), true)
	if got := read(t, root, vmFile); got != content {
		t.Errorf("file was rewritten:\n%s", got)
	}
	if plan.Summary.DNSNamesSkipped != 1 || !strings.Contains(plan.DNSSkipped[0], "not a plain block list") {
		t.Errorf("skipped = %v, want the flow list named", plan.DNSSkipped)
	}
}

// A guest Proxmox reports with several addresses on one NIC is generated with
// all of them, as ips.
func TestGeneratedVMWritesEveryAddress(t *testing.T) {
	root := repo(t, map[string]string{vmFile: vms})
	snap := &discovery.Snapshot{Source: "pve-prod", VMs: []discovery.VM{{
		Name: "app-01", Cluster: "berlin-prod-cluster", VMID: 105,
		Interfaces: []discovery.NIC{{Name: "eth0", Enabled: true, IPs: []string{"10.0.100.55/24", "2001:db8::55/64"}}},
	}}}
	plan := run(t, root, snap, true)
	if plan.Summary.NewVMs != 1 {
		t.Fatalf("summary = %+v, want one new VM", plan.Summary)
	}
	got := read(t, root, "inventory/discovered/virtual/pve-prod/berlin-prod-cluster.yaml")
	if !strings.Contains(got, "      ips:\n        - address: \"10.0.100.55/24\"\n        - address: \"2001:db8::55/64\"\n") {
		t.Errorf("want both addresses under ips, got:\n%s", got)
	}

	// The generated file loads, and a DNS source names both addresses in it.
	named := run(t, root, dnsSnapshot(
		a("app-01.example.com", "10.0.100.55"),
		discovery.DNSRecord{Name: "app-01.example.com", Type: discovery.DNSTypeAAAA, Address: "2001:db8::55"},
	), true)
	if named.Summary.FactsUpdated != 1 {
		t.Errorf("summary = %+v, want the generated VM named", named.Summary)
	}
	if got := read(t, root, "inventory/discovered/virtual/pve-prod/berlin-prod-cluster.yaml"); strings.Count(got, `dns_name: "app-01.example.com"`) != 2 {
		t.Errorf("want both addresses named, got:\n%s", got)
	}
}

// An address on no interface (a VIP) gets its name as a key of its own
// block, inserted or rewritten in place.
func TestDNSNamesOnStandaloneAddresses(t *testing.T) {
	const file = "definitions/ip_addresses/vips.yaml"
	const content = `# VIPs
- address: "10.0.200.10/24"
  role: "vip" # keepalived

- address: "10.0.200.11/24"
  role: "vip"
  dns_name: "old.example.com" # renamed soon
`
	root := repo(t, map[string]string{file: content})
	plan := run(t, root, dnsSnapshot(
		a("web.example.com", "10.0.200.10"),
		a("api.example.com", "10.0.200.11"),
	), true)

	want := `# VIPs
- address: "10.0.200.10/24"
  role: "vip" # keepalived
  dns_name: "web.example.com"

- address: "10.0.200.11/24"
  role: "vip"
  dns_name: "api.example.com" # renamed soon
`
	if got := read(t, root, file); got != want {
		t.Errorf("file after ingest:\n%s\nwant:\n%s", got, want)
	}
	if plan.Summary.FactsUpdated != 2 || plan.Summary.DNSNamesUnmatched != 0 {
		t.Errorf("summary = %+v, want both VIPs named", plan.Summary)
	}
}

// An address declared on an interface and again on no interface is the
// duplicate the lint reports; DNS leaves both alone.
func TestDNSNameSkipsAddressDeclaredOnInterfaceAndStandalone(t *testing.T) {
	root := repo(t, map[string]string{
		vmFile:                               vms,
		"definitions/ip_addresses/vips.yaml": "- address: \"10.0.100.21/24\"\n  role: \"vip\"\n",
	})
	plan := run(t, root, dnsSnapshot(a("web-01.example.com", "10.0.100.21")), true)
	if plan.Summary.DNSNamesSkipped != 1 || !strings.Contains(plan.DNSSkipped[0], "declared 2 times") {
		t.Errorf("skipped = %v, want the double declaration named", plan.DNSSkipped)
	}
}
