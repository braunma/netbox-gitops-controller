// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// A dual-stack interface marked primary claims one primary per family, which
// is exactly what NetBox holds: nothing to report.
func TestDualStackPrimaryIsClean(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{{
		Name: "eth0", AddressRole: "primary",
		IPs: []models.IPConfig{{Address: "10.0.20.1/24"}, {Address: "2001:db8::1/64"}},
	}}
	ds.Devices = []*models.DeviceConfig{srv}

	findings := Check(ds, Options{})
	assertCheck(t, findings, "duplicate-primary-ip", 0)
	assertCheck(t, findings, "ambiguous-primary-ip", 0)
}

func TestIPsListChecks(t *testing.T) {
	cases := []struct {
		name  string
		iface []models.InterfaceConfig
		check string
		want  int
	}{
		{
			name: "two IPv4 addresses on a primary interface, neither marked",
			iface: []models.InterfaceConfig{{Name: "eth0", AddressRole: "primary",
				IPs: []models.IPConfig{{Address: "10.0.20.1/24"}, {Address: "10.0.20.2/24"}}}},
			check: "ambiguous-primary-ip", want: 1,
		},
		{
			name: "marking one of them resolves it",
			iface: []models.InterfaceConfig{{Name: "eth0", AddressRole: "primary",
				IPs: []models.IPConfig{{Address: "10.0.20.1/24"}, {Address: "10.0.20.2/24", AddressRole: "primary"}}}},
			check: "ambiguous-primary-ip", want: 0,
		},
		{
			name: "two addresses of one family marked primary",
			iface: []models.InterfaceConfig{{Name: "eth0",
				IPs: []models.IPConfig{{Address: "10.0.20.1/24", AddressRole: "primary"}, {Address: "10.0.20.2/24", AddressRole: "primary"}}}},
			check: "duplicate-primary-ip", want: 1,
		},
		{
			name: "IPv6 primary on two interfaces",
			iface: []models.InterfaceConfig{
				{Name: "eth0", AddressRole: "primary", IPs: []models.IPConfig{{Address: "10.0.20.1/24"}, {Address: "2001:db8::1/64"}}},
				{Name: "eth1", IP: &models.IPConfig{Address: "2001:db8::2/64", AddressRole: "primary"}},
			},
			check: "duplicate-primary-ip", want: 1,
		},
		{
			name: "one address twice on one interface",
			iface: []models.InterfaceConfig{{Name: "eth0",
				IPs: []models.IPConfig{{Address: "10.0.20.1/24"}, {Address: "10.0.20.1/24"}}}},
			check: "duplicate-ip", want: 1,
		},
		{
			name: "an ips entry duplicating another interface's ip",
			iface: []models.InterfaceConfig{
				{Name: "eth0", IP: &models.IPConfig{Address: "10.0.20.1/24"}},
				{Name: "eth1", IPs: []models.IPConfig{{Address: "2001:db8::2/64"}, {Address: "10.0.20.1/24"}}},
			},
			check: "duplicate-ip", want: 1,
		},
		{
			name: "an unknown VRF on an ips entry",
			iface: []models.InterfaceConfig{{Name: "eth0",
				IPs: []models.IPConfig{{Address: "10.0.20.1/24"}, {Address: "10.0.21.1/24", VRF: "nope"}}}},
			check: "unknown-vrf", want: 1,
		},
		{
			name: "a network address in ips",
			iface: []models.InterfaceConfig{{Name: "eth0",
				IPs: []models.IPConfig{{Address: "10.0.20.1/24"}, {Address: "10.0.20.0/24"}}}},
			check: "network-address", want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ds := baseDataset()
			srv := server("srv-01", 10)
			srv.Interfaces = tc.iface
			ds.Devices = []*models.DeviceConfig{srv}
			assertCheck(t, Check(ds, Options{}), tc.check, tc.want)
		})
	}
}

// The same primary rules hold for a VM, which before had no primary check.
func TestVMPrimaryIPChecks(t *testing.T) {
	ds := baseDataset()
	ds.VMs = []*models.VMConfig{{
		Name: "web-01", SiteSlug: "berlin-dc",
		Interfaces: []models.VMInterfaceConfig{
			{Name: "eth0", AddressRole: "primary", IP: &models.IPConfig{Address: "10.0.20.21/24"}},
			{Name: "eth1", AddressRole: "primary", IP: &models.IPConfig{Address: "10.0.20.22/24"}},
		},
	}}
	got := assertCheck(t, Check(ds, Options{}), "duplicate-primary-ip", 1)
	if len(got) == 1 && !strings.Contains(got[0].Message, "eth0 (10.0.20.21/24) and eth1 (10.0.20.22/24)") {
		t.Errorf("message %q does not name both claims", got[0].Message)
	}
}

func TestStandaloneIPAddressChecks(t *testing.T) {
	cases := []struct {
		name  string
		addr  models.IPAddress
		check string
		want  int
	}{
		{"an address also on an interface", models.IPAddress{Address: "10.0.20.1/24"}, "duplicate-ip", 1},
		{"the same address in another VRF is fine", models.IPAddress{Address: "10.0.20.1/24", VRF: "Other"}, "duplicate-ip", 0},
		{"an unknown VRF", models.IPAddress{Address: "10.0.20.9/24", VRF: "Other"}, "unknown-vrf", 1},
		{"a network address", models.IPAddress{Address: "10.0.20.0/24"}, "network-address", 1},
		{"an unknown tenant", models.IPAddress{Address: "10.0.20.9/24", Tenant: "nobody"}, "unknown-tenant", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ds := baseDataset()
			srv := server("srv-01", 10)
			srv.Interfaces = []models.InterfaceConfig{{Name: "eth0", IP: &models.IPConfig{Address: "10.0.20.1/24"}}}
			ds.Devices = []*models.DeviceConfig{srv}
			// A tenant reference is only checked in a repository that
			// declares tenants at all.
			ds.Tenants = []*models.Tenant{{Name: "Platform", Slug: "platform"}}
			addr := tc.addr
			ds.IPAddresses = []*models.IPAddress{&addr}
			assertCheck(t, Check(ds, Options{}), tc.check, tc.want)
		})
	}
}
