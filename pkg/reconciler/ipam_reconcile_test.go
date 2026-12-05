// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// On a fresh NetBox the network phase creates the registry before what is
// allocated from it, and the route targets before the VRF that uses them,
// so every reference resolves in the same run.
func TestReconcileIPAMOnAFreshNetBox(t *testing.T) {
	f, c := newFakeNetBox(t)
	site := f.seed("dcim", "sites", client.Object{"name": "Berlin DC", "slug": "berlin-dc"})
	pools := f.seed("ipam", "roles", client.Object{"name": "Pools", "slug": "pools"})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	nr := NewNetworkReconciler(c)
	steps := []func() error{
		func() error {
			return nr.ReconcileRIRs([]*models.RIR{{Name: "RFC 1918", Slug: "rfc1918", IsPrivate: true}})
		},
		func() error { return nr.ReconcileRouteTargets([]*models.RouteTarget{{Name: "65000:100"}}) },
		func() error {
			return nr.ReconcileVRFs([]*models.VRF{{Name: "Prod", ImportTargets: []string{"65000:100"}, ExportTargets: []string{"65000:100"}}})
		},
		func() error {
			return nr.ReconcileAggregates([]*models.Aggregate{{Prefix: "10.0.0.0/8", RIR: "rfc1918", DateAdded: "2024-01-15"}})
		},
		func() error {
			return nr.ReconcileASNs([]*models.ASN{{ASN: 4200000001, RIR: "rfc1918", Sites: []string{"berlin-dc"}}})
		},
		func() error {
			return nr.ReconcileIPRanges([]*models.IPRange{{StartAddress: "10.0.0.100/24", EndAddress: "10.0.0.150/24", VRF: "Prod", Role: "pools"}})
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}

	rir := f.objects("ipam", "rirs")[0]
	rt := f.objects("ipam", "route-targets")[0]
	vrf := f.objects("ipam", "vrfs")[0]
	if ids, _ := vrf["import_targets"].([]interface{}); len(ids) != 1 || utils.GetIDFromObject(ids[0]) != utils.GetIDFromObject(rt) {
		t.Errorf("VRF import_targets = %v, want the route target created this run", vrf["import_targets"])
	}
	if agg := f.objects("ipam", "aggregates")[0]; utils.GetIDFromObject(agg["rir"]) != utils.GetIDFromObject(rir) {
		t.Errorf("aggregate rir = %v, want %v", agg["rir"], rir["id"])
	}
	asn := f.objects("ipam", "asns")[0]
	if sites, _ := asn["sites"].([]interface{}); len(sites) != 1 || utils.GetIDFromObject(sites[0]) != utils.GetIDFromObject(site) {
		t.Errorf("ASN sites = %v, want Berlin DC", asn["sites"])
	}
	rng := f.objects("ipam", "ip-ranges")[0]
	if utils.GetIDFromObject(rng["role"]) != utils.GetIDFromObject(pools) || utils.GetIDFromObject(rng["vrf"]) != utils.GetIDFromObject(vrf) {
		t.Errorf("range = %v, want the pools role and VRF Prod", rng)
	}

	f.resetMutations()
	for _, step := range steps {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	f.requireMutationCount(t, 0)
}

// An aggregate whose RIR exists nowhere is skipped, and the endpoint marked
// incomplete so a prune cannot take a declared aggregate for an orphan.
func TestReconcileAggregateWithUnknownRIRIsSkipped(t *testing.T) {
	f, c := newFakeNetBox(t)
	if err := NewNetworkReconciler(c).ReconcileAggregates([]*models.Aggregate{{Prefix: "10.0.0.0/8", RIR: "nope"}}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.objects("ipam", "aggregates")); n != 0 {
		t.Errorf("created %d aggregates, want none", n)
	}
	if err := c.Prune([]client.PruneTarget{{App: "ipam", Endpoint: "aggregates"}}); err != nil {
		t.Fatal(err)
	}
}

// From NetBox 4.3 a service hangs off its parent through
// parent_object_type/parent_object_id; before, through device or
// virtual_machine. Both are written and found again.
func TestReconcileServicesByNetBoxVersion(t *testing.T) {
	for _, tc := range []struct {
		version   client.NetBoxVersion
		newShape  bool
		parentKey string
	}{
		{client.NetBoxVersion{Major: 4, Minor: 2}, false, "device"},
		{client.NetBoxVersion{Major: 4, Minor: 3}, true, "parent_object_id"},
	} {
		t.Run(tc.version.String(), func(t *testing.T) {
			f, c := newFakeNetBox(t)
			c.SetVersionForTesting(tc.version)
			seedDeviceFoundation(t, f, c)
			iface := testInterface("eth0", "1000base-t", withIP("10.0.0.5/24"))
			dev := testDevice("srv-01", withInterfaces(iface))
			dev.Services = []models.ServiceConfig{
				{Name: "ssh", Protocol: "tcp", Ports: []int{22}, IPAddresses: []string{"10.0.0.5/24"}},
				{Name: "dns", Protocol: "udp", Ports: []int{53}},
			}
			dr := NewDeviceReconciler(c)
			if err := dr.ReconcileDevices([]*models.DeviceConfig{dev}); err != nil {
				t.Fatalf("ReconcileDevices() error = %v", err)
			}

			services := f.objects("ipam", "services")
			if len(services) != 2 {
				t.Fatalf("expected 2 services, got %d", len(services))
			}
			devID := utils.GetIDFromObject(f.objects("dcim", "devices")[0])
			ip := f.objects("ipam", "ip-addresses")[0]
			for _, s := range services {
				if utils.GetIDFromObject(s[tc.parentKey]) != devID && s[tc.parentKey] != devID {
					t.Errorf("service %v: %s does not point at the device (%d)", s["name"], tc.parentKey, devID)
				}
				if _, set := s["parent_object_type"]; set != tc.newShape {
					t.Errorf("service %v: parent_object_type set = %v on %s", s["name"], set, tc.version)
				}
				if s["name"] == "ssh" {
					if ids, _ := s["ipaddresses"].([]interface{}); len(ids) != 1 || utils.GetIDFromObject(ids[0]) != utils.GetIDFromObject(ip) {
						t.Errorf("ssh ipaddresses = %v, want the device's address", s["ipaddresses"])
					}
				}
			}

			f.resetMutations()
			if err := dr.ReconcileDevices([]*models.DeviceConfig{dev}); err != nil {
				t.Fatal(err)
			}
			f.requireMutationCount(t, 0)
		})
	}
}

// A prefix's and a VLAN's role is an IPAM role, which NetBox takes as an ID;
// the slug sent as written was a 400 that stopped the whole sync. A role
// that exists nowhere skips the object instead.
func TestReconcilePrefixAndVLANRolesResolveToIDs(t *testing.T) {
	f, c := newFakeNetBox(t)
	f.seed("dcim", "sites", client.Object{"name": "Berlin DC", "slug": "berlin-dc"})
	pools := f.seed("ipam", "roles", client.Object{"name": "Pools", "slug": "pools"})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatal(err)
	}
	nr := NewNetworkReconciler(c)
	if err := nr.ReconcileVLANs([]*models.VLAN{{Name: "lab", VID: 66, SiteSlug: "berlin-dc", Role: "pools"}}); err != nil {
		t.Fatal(err)
	}
	if err := nr.ReconcilePrefixes([]*models.Prefix{
		{Prefix: "10.66.0.0/24", Role: "pools"},
		{Prefix: "10.67.0.0/24", Role: "nope"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := utils.GetIDFromObject(f.objects("ipam", "vlans")[0]["role"]); got != utils.GetIDFromObject(pools) {
		t.Errorf("VLAN role = %v, want the role's ID %v", f.objects("ipam", "vlans")[0]["role"], pools["id"])
	}
	prefixes := f.objects("ipam", "prefixes")
	if len(prefixes) != 1 || utils.GetIDFromObject(prefixes[0]["role"]) != utils.GetIDFromObject(pools) {
		t.Errorf("prefixes = %v, want only 10.66.0.0/24 with the role's ID", prefixes)
	}
}

// A VRF's targets and an ASN's sites follow the rule for every key: what the
// YAML does not write is left as NetBox has it. An explicit empty list is
// written, and removes them — otherwise taking the last target out of the
// YAML could never take it out of NetBox.
func TestReconcileEmptyListsRemoveTargetsAndSites(t *testing.T) {
	f, c := newFakeNetBox(t)
	f.seed("dcim", "sites", client.Object{"name": "Berlin DC", "slug": "berlin-dc"})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	nr := NewNetworkReconciler(c)
	count := func(endpoint, field string) int {
		list, _ := f.objects("ipam", endpoint)[0][field].([]interface{})
		return len(list)
	}
	run := func(vrf *models.VRF, asn *models.ASN) {
		t.Helper()
		if err := nr.ReconcileVRFs([]*models.VRF{vrf}); err != nil {
			t.Fatal(err)
		}
		if err := nr.ReconcileASNs([]*models.ASN{asn}); err != nil {
			t.Fatal(err)
		}
	}

	if err := nr.ReconcileRIRs([]*models.RIR{{Name: "RFC 1918", Slug: "rfc1918"}}); err != nil {
		t.Fatal(err)
	}
	if err := nr.ReconcileRouteTargets([]*models.RouteTarget{{Name: "65000:100"}}); err != nil {
		t.Fatal(err)
	}
	run(&models.VRF{Name: "Prod", ImportTargets: []string{"65000:100"}, ExportTargets: []string{"65000:100"}},
		&models.ASN{ASN: 65000, RIR: "rfc1918", Sites: []string{"berlin-dc"}})

	// Not written: left alone.
	run(&models.VRF{Name: "Prod"}, &models.ASN{ASN: 65000, RIR: "rfc1918"})
	if count("vrfs", "import_targets") != 1 || count("vrfs", "export_targets") != 1 || count("asns", "sites") != 1 {
		t.Fatalf("a key the YAML does not write changed NetBox: vrf %v, asn %v",
			f.objects("ipam", "vrfs")[0], f.objects("ipam", "asns")[0])
	}

	// Written as empty: removed.
	run(&models.VRF{Name: "Prod", ImportTargets: []string{}, ExportTargets: []string{}},
		&models.ASN{ASN: 65000, RIR: "rfc1918", Sites: []string{}})
	if count("vrfs", "import_targets") != 0 || count("vrfs", "export_targets") != 0 || count("asns", "sites") != 0 {
		t.Errorf("an explicit empty list left its entries: vrf %v, asn %v",
			f.objects("ipam", "vrfs")[0], f.objects("ipam", "asns")[0])
	}
}

// An address or range declared without a VRF lives in the global table. The
// same address in a VRF is a different object: it must not be found, updated
// and taken for the declared one.
func TestReconcileGlobalAddressIgnoresTheSameAddressInAVRF(t *testing.T) {
	f, c := newFakeNetBox(t)
	vrf := f.seed("ipam", "vrfs", client.Object{"name": "Tenant A"})
	inVRF := f.seed("ipam", "ip-addresses", client.Object{
		"address": "192.168.1.10/24", "vrf": map[string]interface{}{"id": vrf["id"]}, "dns_name": "theirs.example.com"})
	f.seed("ipam", "ip-ranges", client.Object{
		"start_address": "192.168.1.100/24", "end_address": "192.168.1.150/24", "vrf": map[string]interface{}{"id": vrf["id"]}})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	nr := NewNetworkReconciler(c)
	for i := 0; i < 2; i++ { // the second run must find the global ones, not create more
		if err := nr.ReconcileIPAddresses([]*models.IPAddress{{Address: "192.168.1.10/24", DNSName: "vip.example.com"}}); err != nil {
			t.Fatal(err)
		}
		if err := nr.ReconcileIPRanges([]*models.IPRange{{StartAddress: "192.168.1.100/24", EndAddress: "192.168.1.150/24"}}); err != nil {
			t.Fatal(err)
		}
	}

	addrs := f.objects("ipam", "ip-addresses")
	if len(addrs) != 2 {
		t.Fatalf("got %d addresses, want the VRF one and a new global one: %v", len(addrs), addrs)
	}
	for _, a := range addrs {
		if utils.GetIDFromObject(a) == utils.GetIDFromObject(inVRF) {
			if a["dns_name"] != "theirs.example.com" {
				t.Errorf("the address in VRF Tenant A was rewritten: %v", a)
			}
		} else if a["vrf"] != nil || a["dns_name"] != "vip.example.com" {
			t.Errorf("the declared address is not a global one of its own: %v", a)
		}
	}
	if ranges := f.objects("ipam", "ip-ranges"); len(ranges) != 2 {
		t.Errorf("got %d ranges, want the VRF one and a new global one: %v", len(ranges), ranges)
	}
}

// A VRF that does not resolve skips the object: filing it in the global
// table would put it apart from its network and leave a stray behind.
func TestReconcileAddressWithUnknownVRFIsSkipped(t *testing.T) {
	f, c := newFakeNetBox(t)
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	nr := NewNetworkReconciler(c)
	if err := nr.ReconcileIPAddresses([]*models.IPAddress{{Address: "10.0.0.10/24", VRF: "Nowhere"}}); err != nil {
		t.Fatal(err)
	}
	if err := nr.ReconcileIPRanges([]*models.IPRange{{StartAddress: "10.0.0.100/24", EndAddress: "10.0.0.150/24", VRF: "Nowhere"}}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.objects("ipam", "ip-addresses")) + len(f.objects("ipam", "ip-ranges")); n != 0 {
		t.Errorf("%d object(s) were created in the global table for a VRF that does not exist", n)
	}
}

// A routing table with many declared addresses is listed once, and the
// lookups are answered from that list: a run that changes nothing costs one
// request per table instead of one per address. That holds for a --dry-run
// too, which reads exactly what an apply reads.
func TestReconcileIPAddressesListsEachTableOnce(t *testing.T) {
	f, c := newFakeNetBox(t)
	f.seed("ipam", "vrfs", client.Object{"name": "Tenant A"})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	var declared []*models.IPAddress
	for i := 1; i <= 40; i++ {
		declared = append(declared,
			&models.IPAddress{Address: fmt.Sprintf("10.0.0.%d/24", i)},
			// The same address in a VRF is another object.
			&models.IPAddress{Address: fmt.Sprintf("10.0.0.%d/24", i), VRF: "Tenant A", DNSName: "a.example.com"})
	}
	nr := NewNetworkReconciler(c)
	if err := nr.ReconcileIPAddresses(declared); err != nil {
		t.Fatal(err)
	}
	if n := len(f.objects("ipam", "ip-addresses")); n != 80 {
		t.Fatalf("got %d addresses after the first run, want 80", n)
	}

	for _, dryRun := range []bool{false, true} {
		c.SetDryRun(dryRun)
		f.resetMutations()
		if err := nr.ReconcileIPAddresses(declared); err != nil {
			t.Fatal(err)
		}
		f.requireMutationCount(t, 0)
		// The dry run reads the tables the run before listed from the store;
		// the 40 hosts of both tables are one host chunk.
		want := 1
		if dryRun {
			want = 0
		}
		if n := f.listCount("/api/ipam/ip-addresses/"); n != want {
			t.Errorf("dry-run=%v: %d list requests for 80 unchanged addresses in two tables, want %d", dryRun, n, want)
		}
	}
	c.SetDryRun(false)

	// A change and a new address still arrive, each once.
	declared[1].DNSName = "b.example.com"
	declared = append(declared, &models.IPAddress{Address: "10.0.0.99/24"}, &models.IPAddress{Address: "10.0.0.99/24"})
	f.resetMutations()
	if err := nr.ReconcileIPAddresses(declared); err != nil {
		t.Fatal(err)
	}
	f.requireMutationCount(t, 2)
	if n := len(f.objects("ipam", "ip-addresses")); n != 81 {
		t.Errorf("got %d addresses, want 81: the address declared twice must be created once", n)
	}
	for _, a := range f.objects("ipam", "ip-addresses") {
		if a["address"] == "10.0.0.1/24" && a["vrf"] == nil && a["dns_name"] == "b.example.com" {
			t.Errorf("the change to the address in VRF Tenant A reached the global one: %v", a)
		}
	}
}

// With a few addresses in scope, as in a change-based sync, listing the whole
// table would cost more than looking them up.
func TestReconcileFewIPAddressesAreLookedUpOneByOne(t *testing.T) {
	f, c := newFakeNetBox(t)
	for i := 1; i <= 50; i++ {
		f.seed("ipam", "ip-addresses", client.Object{"address": fmt.Sprintf("10.9.0.%d/24", i)})
	}
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	declared := []*models.IPAddress{{Address: "10.9.0.1/24"}, {Address: "10.9.0.2/24"}}
	f.resetMutations()
	if err := NewNetworkReconciler(c).ReconcileIPAddresses(declared); err != nil {
		t.Fatal(err)
	}
	if n := f.listCount("/api/ipam/ip-addresses/"); n != 2 {
		t.Errorf("%d list requests for 2 addresses, want one lookup each", n)
	}
}
