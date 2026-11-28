// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

func TestIPAMChecks(t *testing.T) {
	rir := []*models.RIR{{Name: "RFC 1918", Slug: "rfc1918"}}
	cases := []struct {
		name  string
		edit  func(ds *Dataset)
		check string
		want  int
	}{
		{"aggregates that nest", func(ds *Dataset) {
			ds.RIRs = rir
			ds.Aggregates = []*models.Aggregate{{Prefix: "10.0.0.0/8", RIR: "rfc1918"}, {Prefix: "10.1.0.0/16", RIR: "rfc1918"}}
		}, "aggregate-overlap", 1},
		{"disjoint aggregates", func(ds *Dataset) {
			ds.RIRs = rir
			ds.Aggregates = []*models.Aggregate{{Prefix: "10.0.0.0/8", RIR: "rfc1918"}, {Prefix: "172.16.0.0/12", RIR: "rfc1918"}}
		}, "aggregate-overlap", 0},
		{"an unknown RIR", func(ds *Dataset) {
			ds.RIRs = rir
			ds.ASNs = []*models.ASN{{ASN: 65001, RIR: "arin"}}
		}, "unknown-rir", 1},
		{"no RIRs declared at all: silent", func(ds *Dataset) {
			ds.ASNs = []*models.ASN{{ASN: 65001, RIR: "arin"}}
		}, "unknown-rir", 0},
		{"an ASN twice", func(ds *Dataset) {
			ds.ASNs = []*models.ASN{{ASN: 65001, RIR: "x"}, {ASN: 65001, RIR: "x"}}
		}, "duplicate-asn", 1},
		{"an ASN at an unknown site", func(ds *Dataset) {
			ds.ASNs = []*models.ASN{{ASN: 65001, RIR: "x", Sites: []string{"nowhere"}}}
		}, "unknown-site", 1},
		{"a VRF importing an undeclared target", func(ds *Dataset) {
			ds.RouteTargets = []*models.RouteTarget{{Name: "65000:1"}}
			ds.VRFs[0].ImportTargets = []string{"65000:2"}
		}, "unknown-route-target", 1},
		{"overlapping ranges in one VRF", func(ds *Dataset) {
			ds.IPRanges = []*models.IPRange{
				{StartAddress: "10.0.20.100/24", EndAddress: "10.0.20.150/24"},
				{StartAddress: "10.0.20.150/24", EndAddress: "10.0.20.200/24"},
			}
		}, "ip-range-overlap", 1},
		{"the same range in two VRFs", func(ds *Dataset) {
			ds.IPRanges = []*models.IPRange{
				{StartAddress: "10.0.20.100/24", EndAddress: "10.0.20.150/24"},
				{StartAddress: "10.0.20.100/24", EndAddress: "10.0.20.150/24", VRF: ds.VRFs[0].Name},
			}
		}, "ip-range-overlap", 0},
		{"a range outside every prefix", func(ds *Dataset) {
			ds.IPRanges = []*models.IPRange{{StartAddress: "192.168.9.10/24", EndAddress: "192.168.9.20/24"}}
		}, "ip-range-outside-prefix", 1},
		{"a service on an address its device does not have", func(ds *Dataset) {
			srv := server("srv-01", 10)
			srv.Interfaces = []models.InterfaceConfig{{Name: "eth0", IP: &models.IPConfig{Address: "10.0.20.1/24"}}}
			srv.Services = []models.ServiceConfig{
				{Name: "ssh", Protocol: "tcp", Ports: []int{22}, IPAddresses: []string{"10.0.20.1/24"}},
				{Name: "web", Protocol: "tcp", Ports: []int{443}, IPAddresses: []string{"10.0.20.9"}},
			}
			ds.Devices = []*models.DeviceConfig{srv}
		}, "unknown-service-ip", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ds := baseDataset()
			tc.edit(&ds)
			assertCheck(t, Check(ds, Options{}), tc.check, tc.want)
		})
	}
}
