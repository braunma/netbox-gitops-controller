// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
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
