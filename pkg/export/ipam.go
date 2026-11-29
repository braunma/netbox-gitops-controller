// SPDX-License-Identifier: Apache-2.0

package export

import (
	"sort"
	"strconv"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

func (e *exporter) exportRIRs() {
	var out []*models.RIR
	for _, o := range e.data["ipam/rirs"] {
		if e.declared.has(kindRIR, str(o, "slug")) {
			e.skipDeclared(kindRIR)
			continue
		}
		out = append(out, &models.RIR{Name: str(o, "name"), Slug: str(o, "slug"), IsPrivate: boolean(o, "is_private"),
			Description: str(o, "description"), Tags: e.tags(o)})
	}
	sortBy(out, func(r *models.RIR) string { return r.Slug })
	e.addFile(e.defsFile(kindRIR, "rirs", ""), kindRIR, out)
}

func (e *exporter) exportRouteTargets() {
	var out []*models.RouteTarget
	for _, o := range e.data["ipam/route-targets"] {
		if e.declared.has(kindRouteTarget, str(o, "name")) {
			e.skipDeclared(kindRouteTarget)
			continue
		}
		out = append(out, &models.RouteTarget{Name: str(o, "name"), Tenant: nestedStr(o, "tenant", "slug"),
			Description: str(o, "description"), Tags: e.tags(o)})
	}
	sortBy(out, func(r *models.RouteTarget) string { return r.Name })
	e.addFile(e.defsFile(kindRouteTarget, "route_targets", ""), kindRouteTarget, out)
}

func (e *exporter) exportAggregates() {
	var out []*models.Aggregate
	for _, o := range e.data["ipam/aggregates"] {
		if e.sites != nil {
			continue // an aggregate has no site
		}
		if e.declared.has(kindAggregate, str(o, "prefix")) {
			e.skipDeclared(kindAggregate)
			continue
		}
		out = append(out, &models.Aggregate{Prefix: str(o, "prefix"), RIR: nestedStr(o, "rir", "slug"),
			Tenant: nestedStr(o, "tenant", "slug"), DateAdded: str(o, "date_added"),
			Description: str(o, "description"), Tags: e.tags(o)})
	}
	sortBy(out, func(a *models.Aggregate) string { return a.Prefix })
	e.addFile(e.defsFile(kindAggregate, "aggregates", ""), kindAggregate, out)
}

func (e *exporter) exportASNs() {
	var out []*models.ASN
	for _, o := range e.data["ipam/asns"] {
		n, _, ok := whole(o, "asn")
		if !ok {
			continue
		}
		if e.declared.has(kindASN, strconv.Itoa(n)) {
			e.skipDeclared(kindASN)
			continue
		}
		a := &models.ASN{ASN: int64(n), RIR: nestedStr(o, "rir", "slug"), Tenant: nestedStr(o, "tenant", "slug"),
			Description: str(o, "description"), Tags: e.tags(o)}
		if list, ok := o["sites"].([]interface{}); ok {
			for _, s := range list {
				if slug := e.siteSlugByID[idOf(asMap(s))]; slug != "" {
					a.Sites = append(a.Sites, slug)
				}
			}
			sort.Strings(a.Sites)
		}
		if e.sites != nil && !e.anyInScope(a.Sites) {
			continue
		}
		out = append(out, a)
	}
	sortBy(out, func(a *models.ASN) string { return strconv.FormatInt(a.ASN+1e10, 10) })
	e.addFile(e.defsFile(kindASN, "asns", ""), kindASN, out)
}

func (e *exporter) anyInScope(sites []string) bool {
	for _, s := range sites {
		if e.inScope(s) {
			return true
		}
	}
	return false
}

func (e *exporter) exportIPRanges() {
	var out []*models.IPRange
	for _, o := range e.data["ipam/ip-ranges"] {
		if e.sites != nil {
			continue // a range has no site
		}
		r := &models.IPRange{
			StartAddress: str(o, "start_address"), EndAddress: str(o, "end_address"),
			VRF: nestedStr(o, "vrf", "name"), Status: status(o), Role: nestedStr(o, "role", "slug"),
			Tenant: nestedStr(o, "tenant", "slug"), MarkUtilized: boolean(o, "mark_utilized"),
			Description: str(o, "description"), Tags: e.tags(o),
		}
		if e.declared.has(kindIPRange, r.VRF+"/"+r.StartAddress+"-"+r.EndAddress) {
			e.skipDeclared(kindIPRange)
			continue
		}
		if r.VRF == "" {
			if vrf := e.globalIPInVRFPrefix(r.StartAddress); vrf != "" {
				e.warn("IP range %s-%s is in the global table but inside a prefix of VRF %s; the controller would look it up in that VRF and create a second copy, so it is not declared (it stays in NetBox, unmanaged)",
					r.StartAddress, r.EndAddress, vrf)
				continue
			}
		}
		out = append(out, r)
	}
	sortBy(out, func(r *models.IPRange) string { return r.VRF + "/" + r.StartAddress })
	e.addFile(e.defsFile(kindIPRange, "ip_ranges", ""), kindIPRange, out)
}

// vrfTargets reads a VRF's import or export targets by name.
func vrfTargets(o map[string]interface{}, field string) []string {
	var out []string
	if list, ok := o[field].([]interface{}); ok {
		for _, t := range list {
			if name := str(asMap(t), "name"); name != "" {
				out = append(out, name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// servicesOf returns the services NetBox has on a device or VM. NetBox 4.3
// moved a service's parent from the device/virtual_machine fields to
// parent_object_type/parent_object_id; both shapes are read.
func (e *exporter) servicesOf(objectType, legacyField string, id int) []models.ServiceConfig {
	var out []models.ServiceConfig
	for _, o := range e.data["ipam/services"] {
		parent := 0
		if str(o, "parent_object_type") == objectType {
			parent = utils.GetIDFromObject(o["parent_object_id"])
		} else if ref := nested(o, legacyField); ref != nil {
			parent = idOf(ref)
		}
		if parent != id || id == 0 {
			continue
		}
		s := models.ServiceConfig{Name: str(o, "name"), Protocol: choice(o, "protocol"),
			Description: str(o, "description"), Tags: e.tags(o)}
		if list, ok := o["ports"].([]interface{}); ok {
			for _, p := range list {
				if f, ok := p.(float64); ok {
					s.Ports = append(s.Ports, int(f))
				}
			}
		}
		if list, ok := o["ipaddresses"].([]interface{}); ok {
			for _, ip := range list {
				if addr := str(asMap(ip), "address"); addr != "" {
					s.IPAddresses = append(s.IPAddresses, addr)
				}
			}
			sort.Strings(s.IPAddresses)
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
