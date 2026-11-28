// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"fmt"
	"net/netip"
	"strconv"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// checkIPAM covers the IPAM definitions beyond prefixes and addresses: RIRs,
// aggregates, ASNs, route targets, IP ranges, and the services of devices
// and VMs.
func (c *checker) checkIPAM() {
	rirs := map[string]bool{}
	for _, r := range c.ds.RIRs {
		if rirs[r.Slug] {
			c.add(Error, "duplicate-rir", "RIR "+r.Slug, "declared more than once")
		}
		rirs[r.Slug] = true
	}
	targets := map[string]bool{}
	for _, rt := range c.ds.RouteTargets {
		if targets[rt.Name] {
			c.add(Error, "duplicate-route-target", "route target "+rt.Name, "declared more than once")
		}
		targets[rt.Name] = true
	}
	for _, v := range c.ds.VRFs {
		for _, name := range append(append([]string(nil), v.ImportTargets...), v.ExportTargets...) {
			if !targets[name] {
				c.reference("VRF "+v.Name, "unknown-route-target", "route target", name, len(c.ds.RouteTargets), keys(targets)...)
			}
		}
	}

	// Aggregates: NetBox refuses two that overlap, nested or equal.
	var aggregates []netip.Prefix
	for _, a := range c.ds.Aggregates {
		ref := "aggregate " + a.Prefix
		if !rirs[a.RIR] {
			c.reference(ref, "unknown-rir", "RIR", a.RIR, len(c.ds.RIRs), keys(rirs)...)
		}
		p, err := netip.ParsePrefix(a.Prefix)
		if err != nil {
			continue
		}
		for _, other := range aggregates {
			if p.Overlaps(other) {
				c.add(Error, "aggregate-overlap", ref, "overlaps aggregate %s; NetBox allows no aggregate inside or equal to another", other)
			}
		}
		aggregates = append(aggregates, p)
	}

	asns := map[int64]bool{}
	for _, a := range c.ds.ASNs {
		ref := "ASN " + strconv.FormatInt(a.ASN, 10)
		if asns[a.ASN] {
			c.add(Error, "duplicate-asn", ref, "declared more than once")
		}
		asns[a.ASN] = true
		if !rirs[a.RIR] {
			c.reference(ref, "unknown-rir", "RIR", a.RIR, len(c.ds.RIRs), keys(rirs)...)
		}
		for _, site := range a.Sites {
			if !c.sites[site] {
				c.reference(ref, "unknown-site", "site", site, len(c.ds.Sites), keys(c.sites)...)
			}
		}
	}

	c.checkIPRanges()
	c.checkServices()
}

// checkIPRanges reports ranges that overlap within one VRF (NetBox refuses
// them), name an undeclared VRF, or lie outside every declared prefix.
func (c *checker) checkIPRanges() {
	type span struct {
		start, end netip.Addr
		name       string
	}
	byVRF := map[string][]span{}
	for _, r := range c.ds.IPRanges {
		name := r.StartAddress + "-" + r.EndAddress
		ref := "IP range " + name
		c.checkAddressVRFs(ref, []*models.IPConfig{{VRF: r.VRF}})
		start, end, ok := r.Bounds()
		if !ok || end.Addr().Less(start.Addr()) {
			continue // the model validation reports it
		}
		s := span{start.Addr(), end.Addr(), name}
		for _, other := range byVRF[r.VRF] {
			if !s.end.Less(other.start) && !other.end.Less(s.start) {
				c.add(Error, "ip-range-overlap", ref, "overlaps IP range %s in the same VRF; NetBox refuses overlapping ranges", other.name)
			}
		}
		byVRF[r.VRF] = append(byVRF[r.VRF], s)

		if len(c.prefixes) > 0 {
			inside := false
			for _, p := range c.prefixes {
				if p.Contains(s.start) && p.Contains(s.end) {
					inside = true
					break
				}
			}
			if !inside {
				c.add(Warning, "ip-range-outside-prefix", ref, "lies in no single prefix declared in definitions/prefixes")
			}
		}
	}
}

// checkServices reports a service address the object does not declare.
func (c *checker) checkServices() {
	check := func(object string, services []models.ServiceConfig, addrs []*models.IPConfig) {
		declared := map[netip.Addr]bool{}
		for _, ip := range addrs {
			if a, ok := hostOf(ip.Address); ok {
				declared[a] = true
			}
		}
		for _, s := range services {
			for _, want := range s.IPAddresses {
				if a, ok := hostOf(want); !ok || !declared[a] {
					c.add(Error, "unknown-service-ip", fmt.Sprintf("%s service %s", object, s.Name),
						"address %s is not declared on any interface of %s; a service listens on its object's own addresses", want, object)
				}
			}
		}
	}
	for _, d := range c.ds.Devices {
		var addrs []*models.IPConfig
		for _, iface := range d.Interfaces {
			addrs = append(addrs, iface.Addresses()...)
		}
		check(deviceRef(d.Name), d.Services, addrs)
	}
	for _, vm := range c.ds.VMs {
		var addrs []*models.IPConfig
		for _, iface := range vm.Interfaces {
			addrs = append(addrs, iface.Addresses()...)
		}
		check("virtual machine "+vm.Name, vm.Services, addrs)
	}
}

func hostOf(s string) (netip.Addr, bool) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Addr().Unmap(), true
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Unmap(), true
	}
	return netip.Addr{}, false
}
