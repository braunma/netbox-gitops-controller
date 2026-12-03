// SPDX-License-Identifier: Apache-2.0

package client

import (
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// reference says what one payload field of one kind holds: the endpoint of
// the object it points at, or nothing (a number that is a value, such as a
// VID or a height). Prune keeps an object a payload of this run points at
// (see markReferenced), so a field mapped to the wrong endpoint keeps the
// wrong object and lets the right one be deleted. Every field is therefore
// mapped per kind, never by its name alone: a prefix's role is an IPAM role,
// a device's role a device role.
type reference struct {
	// target is the "app/endpoint" the field's IDs live at; "" for a value.
	target string
	// typeField names the sibling field that holds the content type of a
	// generic reference ("scope_type" for "scope_id"); target is then
	// derived from it.
	typeField string
	// items describes the fields of the objects of a list field (cable
	// terminations, a front port's rear port mappings).
	items map[string]reference
}

// value marks a number field that is no reference.
var value = reference{}

// to is a reference to the objects at an endpoint.
func to(target string) reference { return reference{target: target} }

// generic is a reference whose endpoint its sibling typeField names.
func generic(typeField string) reference { return reference{typeField: typeField} }

// cableEnds are the ends of a cable: generic references, per item.
var cableEnds = reference{items: map[string]reference{"object_id": generic("object_type")}}

// referenceTable maps every field the reconcilers send that holds a number
// (an ID or a value), per consumer kind ("app/endpoint"), to what it holds.
// anyKind applies to every kind. A field of a kind not listed here marks no
// reference; the reconciler tests fail on one that holds a number (see
// ReferenceField).
var referenceTable = map[string]map[string]reference{
	"dcim/cables": {
		"a_terminations": cableEnds,
		"b_terminations": cableEnds,
		"length":         value,
	},
	"dcim/console-port-templates":        {"device_type": to("dcim/device-types"), "module_type": to("dcim/module-types")},
	"dcim/console-server-port-templates": {"device_type": to("dcim/device-types"), "module_type": to("dcim/module-types")},
	"dcim/console-ports":                 {"device": to("dcim/devices"), "module": to("dcim/modules")},
	"dcim/console-server-ports":          {"device": to("dcim/devices"), "module": to("dcim/modules")},
	"dcim/device-bay-templates":          {"device_type": to("dcim/device-types")},
	"dcim/device-bays": {
		"device":           to("dcim/devices"),
		"installed_device": to("dcim/devices"),
	},
	"dcim/device-roles": {},
	"dcim/device-types": {
		"manufacturer": to("dcim/manufacturers"),
		"u_height":     value,
		"weight":       value,
	},
	"dcim/devices": {
		"cluster":     to("virtualization/clusters"),
		"device_type": to("dcim/device-types"),
		"location":    to("dcim/locations"),
		"platform":    to("dcim/platforms"),
		"position":    value,
		"primary_ip4": to("ipam/ip-addresses"),
		"primary_ip6": to("ipam/ip-addresses"),
		"oob_ip":      to("ipam/ip-addresses"),
		"rack":        to("dcim/racks"),
		"role":        to("dcim/device-roles"),
		"site":        to("dcim/sites"),
		"tenant":      to("tenancy/tenants"),
		"vc_position": value,
		"vc_priority": value,
	},
	"dcim/front-port-templates": {
		"device_type":        to("dcim/device-types"),
		"module_type":        to("dcim/module-types"),
		"rear_port":          to("dcim/rear-port-templates"),
		"rear_port_position": value,
		"rear_ports": {items: map[string]reference{
			"position": value, "rear_port": to("dcim/rear-port-templates"), "rear_port_position": value,
		}},
	},
	"dcim/front-ports": {
		"device":             to("dcim/devices"),
		"module":             to("dcim/modules"),
		"rear_port":          to("dcim/rear-ports"),
		"rear_port_position": value,
		// NetBox 4.5 nests the rear port in a list of mappings.
		"rear_ports": {items: map[string]reference{
			"position": value, "rear_port": to("dcim/rear-ports"), "rear_port_position": value,
		}},
	},
	"dcim/interface-templates": {"device_type": to("dcim/device-types"), "module_type": to("dcim/module-types")},
	"dcim/interfaces": {
		"bridge":              to("dcim/interfaces"),
		"device":              to("dcim/devices"),
		"lag":                 to("dcim/interfaces"),
		"module":              to("dcim/modules"),
		"mtu":                 value,
		"parent":              to("dcim/interfaces"),
		"primary_mac_address": to("dcim/mac-addresses"),
		"speed":               value,
		"tagged_vlans":        to("ipam/vlans"),
		"untagged_vlan":       to("ipam/vlans"),
		"vrf":                 to("ipam/vrfs"),
	},
	"dcim/locations": {
		"parent": to("dcim/locations"),
		"site":   to("dcim/sites"),
		"tenant": to("tenancy/tenants"),
	},
	"dcim/mac-addresses": {"assigned_object_id": generic("assigned_object_type")},
	"dcim/manufacturers": {},
	"dcim/module-bay-templates": {
		"device_type": to("dcim/device-types"),
		"module_type": to("dcim/module-types"),
	},
	"dcim/module-bays": {"device": to("dcim/devices"), "module": to("dcim/modules")},
	"dcim/module-types": {
		"manufacturer": to("dcim/manufacturers"),
		"weight":       value,
	},
	"dcim/modules": {
		"device":      to("dcim/devices"),
		"module_bay":  to("dcim/module-bays"),
		"module_type": to("dcim/module-types"),
	},
	"dcim/platforms": {"manufacturer": to("dcim/manufacturers")},
	"dcim/power-feeds": {
		"amperage":        value,
		"max_utilization": value,
		"power_panel":     to("dcim/power-panels"),
		"rack":            to("dcim/racks"),
		"tenant":          to("tenancy/tenants"),
		"voltage":         value,
	},
	"dcim/power-outlet-templates": {
		"device_type": to("dcim/device-types"),
		"module_type": to("dcim/module-types"),
		"power_port":  to("dcim/power-port-templates"),
	},
	"dcim/power-outlets": {
		"device":     to("dcim/devices"),
		"module":     to("dcim/modules"),
		"power_port": to("dcim/power-ports"),
	},
	"dcim/power-panels": {
		"location": to("dcim/locations"),
		"site":     to("dcim/sites"),
	},
	"dcim/power-port-templates": {
		"allocated_draw": value,
		"device_type":    to("dcim/device-types"),
		"maximum_draw":   value,
		"module_type":    to("dcim/module-types"),
	},
	"dcim/power-ports": {
		"allocated_draw": value,
		"device":         to("dcim/devices"),
		"maximum_draw":   value,
		"module":         to("dcim/modules"),
	},
	"dcim/racks": {
		"location":      to("dcim/locations"),
		"role":          to("dcim/rack-roles"),
		"site":          to("dcim/sites"),
		"starting_unit": value,
		"tenant":        to("tenancy/tenants"),
		"u_height":      value,
		"width":         value,
	},
	"dcim/rear-port-templates": {
		"device_type": to("dcim/device-types"),
		"module_type": to("dcim/module-types"),
		"positions":   value,
	},
	"dcim/rear-ports": {
		"device":    to("dcim/devices"),
		"module":    to("dcim/modules"),
		"positions": value,
	},
	"dcim/sites": {
		"asns":   to("ipam/asns"),
		"group":  to("dcim/site-groups"),
		"region": to("dcim/regions"),
		"tenant": to("tenancy/tenants"),
	},
	"ipam/aggregates": {
		"rir":    to("ipam/rirs"),
		"tenant": to("tenancy/tenants"),
	},
	"ipam/asns": {
		"asn":    value,
		"rir":    to("ipam/rirs"),
		"sites":  to("dcim/sites"),
		"tenant": to("tenancy/tenants"),
	},
	"ipam/ip-addresses": {
		"assigned_object_id": generic("assigned_object_type"),
		"nat_inside":         to("ipam/ip-addresses"),
		"tenant":             to("tenancy/tenants"),
		"vrf":                to("ipam/vrfs"),
	},
	"ipam/ip-ranges": {
		"role":   to("ipam/roles"),
		"tenant": to("tenancy/tenants"),
		"vrf":    to("ipam/vrfs"),
	},
	"ipam/prefixes": {
		"role":     to("ipam/roles"),
		"scope_id": generic("scope_type"),
		"tenant":   to("tenancy/tenants"),
		"vlan":     to("ipam/vlans"),
		"vrf":      to("ipam/vrfs"),
	},
	"ipam/rirs":  {},
	"ipam/roles": {"weight": value},
	"ipam/route-targets": {
		"tenant": to("tenancy/tenants"),
	},
	"ipam/services": {
		"device":           to("dcim/devices"),
		"ipaddresses":      to("ipam/ip-addresses"),
		"parent_object_id": generic("parent_object_type"),
		"ports":            value,
		"virtual_machine":  to("virtualization/virtual-machines"),
	},
	"ipam/vlan-groups": {
		"scope_id":   generic("scope_type"),
		"vid_ranges": value,
	},
	"ipam/vlans": {
		"group":  to("ipam/vlan-groups"),
		"role":   to("ipam/roles"),
		"site":   to("dcim/sites"),
		"tenant": to("tenancy/tenants"),
		"vid":    value,
	},
	"ipam/vrfs": {
		"export_targets": to("ipam/route-targets"),
		"import_targets": to("ipam/route-targets"),
		"tenant":         to("tenancy/tenants"),
	},
	"tenancy/tenant-groups":         {"parent": to("tenancy/tenant-groups")},
	"tenancy/tenants":               {"group": to("tenancy/tenant-groups")},
	"virtualization/cluster-groups": {},
	"virtualization/cluster-types":  {},
	"virtualization/clusters": {
		"group":    to("virtualization/cluster-groups"),
		"scope_id": generic("scope_type"),
		"site":     to("dcim/sites"),
		"tenant":   to("tenancy/tenants"),
		"type":     to("virtualization/cluster-types"),
	},
	"virtualization/interfaces": {
		"bridge":              to("virtualization/interfaces"),
		"mtu":                 value,
		"parent":              to("virtualization/interfaces"),
		"primary_mac_address": to("dcim/mac-addresses"),
		"tagged_vlans":        to("ipam/vlans"),
		"untagged_vlan":       to("ipam/vlans"),
		"virtual_machine":     to("virtualization/virtual-machines"),
		"vrf":                 to("ipam/vrfs"),
	},
	"virtualization/virtual-machines": {
		"cluster":     to("virtualization/clusters"),
		"device":      to("dcim/devices"),
		"disk":        value,
		"memory":      value,
		"platform":    to("dcim/platforms"),
		"primary_ip4": to("ipam/ip-addresses"),
		"primary_ip6": to("ipam/ip-addresses"),
		"role":        to("dcim/device-roles"),
		"site":        to("dcim/sites"),
		"tenant":      to("tenancy/tenants"),
		"vcpus":       value,
	},
}

// anyKind are the fields every kind carries alike.
var anyKind = map[string]reference{
	"tags": to("extras/tags"),
	// Custom field values are the operator's data, not references the
	// controller resolves.
	"custom_fields": value,
}

// contentTypeEndpoints maps the content type of a generic reference
// ("dcim.site") to the endpoint its objects live at. A type not listed marks
// no reference.
var contentTypeEndpoints = map[string]string{
	"dcim.consoleport":              "dcim/console-ports",
	"dcim.consoleserverport":        "dcim/console-server-ports",
	"dcim.device":                   "dcim/devices",
	"dcim.frontport":                "dcim/front-ports",
	"dcim.interface":                "dcim/interfaces",
	"dcim.location":                 "dcim/locations",
	"dcim.powerfeed":                "dcim/power-feeds",
	"dcim.poweroutlet":              "dcim/power-outlets",
	"dcim.powerport":                "dcim/power-ports",
	"dcim.rack":                     "dcim/racks",
	"dcim.rearport":                 "dcim/rear-ports",
	"dcim.region":                   "dcim/regions",
	"dcim.site":                     "dcim/sites",
	"dcim.sitegroup":                "dcim/site-groups",
	"ipam.ipaddress":                "ipam/ip-addresses",
	"virtualization.cluster":        "virtualization/clusters",
	"virtualization.clustergroup":   "virtualization/cluster-groups",
	"virtualization.virtualmachine": "virtualization/virtual-machines",
	"virtualization.vminterface":    "virtualization/interfaces",
}

// lookupReference returns what a field of a kind holds, and whether the
// table knows the field.
func lookupReference(consumer, field string) (reference, bool) {
	if ref, ok := referenceTable[consumer][field]; ok {
		return ref, true
	}
	ref, ok := anyKind[field]
	return ref, ok
}

// ReferenceField reports what a payload field of a kind ("app/endpoint")
// holds: the endpoint its IDs point at ("" for a value that is no
// reference, or for a generic reference whose endpoint its type field
// names), and whether the reference table knows the field at all. It is for
// the test that every number the reconcilers send is accounted for.
func ReferenceField(consumer, field string) (target string, known bool) {
	ref, ok := lookupReference(consumer, field)
	return ref.target, ok
}

// ReferenceItemField is ReferenceField for a field of the objects of a list
// field (a cable termination's object_id).
func ReferenceItemField(consumer, field, item string) (target string, known bool) {
	ref, ok := lookupReference(consumer, field)
	if !ok {
		return "", false
	}
	sub, ok := ref.items[item]
	return sub.target, ok
}

// ReferenceEntry is one entry of the reference table: a field of a kind
// that points at objects of Target.
type ReferenceEntry struct {
	Consumer, Field, Target string
}

// ReferenceEntries lists every entry of the reference table that points at
// a fixed endpoint, sorted, for tests that walk the table.
func ReferenceEntries() []ReferenceEntry {
	var out []ReferenceEntry
	for consumer, fields := range referenceTable {
		for field, ref := range fields {
			if ref.target != "" {
				out = append(out, ReferenceEntry{consumer, field, ref.target})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Consumer != out[j].Consumer {
			return out[i].Consumer < out[j].Consumer
		}
		return out[i].Field < out[j].Field
	})
	return out
}

// markReferenced records every object reference an outgoing payload of the
// kind app/endpoint carries, as the reference table maps it. A string value
// is ignored: some fields (a prefix's `role` in older data) are sent as a
// name rather than an ID.
func (c *NetBoxClient) markReferenced(app, endpoint string, payload map[string]interface{}) {
	consumer := app + "/" + endpoint
	for field, v := range payload {
		ref, ok := lookupReference(consumer, field)
		if !ok {
			continue
		}
		c.markReference(ref, payload, v)
	}
}

// markReference records the IDs one field holds, per its table entry;
// siblings are the fields beside it (for a generic reference's type).
func (c *NetBoxClient) markReference(ref reference, siblings map[string]interface{}, v interface{}) {
	switch {
	case ref.items != nil:
		for _, item := range listItems(v) {
			for field, sub := range ref.items {
				c.markReference(sub, item, item[field])
			}
		}
	case ref.typeField != "":
		typ, _ := siblings[ref.typeField].(string)
		if target, ok := contentTypeEndpoints[strings.ToLower(typ)]; ok {
			for _, id := range referenceIDs(v) {
				c.markReferencedID(target, id)
			}
		}
	case ref.target != "":
		for _, id := range referenceIDs(v) {
			c.markReferencedID(ref.target, id)
		}
	}
}

// listItems returns the objects of a list field, in either form the
// reconcilers build it.
func listItems(v interface{}) []map[string]interface{} {
	switch list := v.(type) {
	case []map[string]interface{}:
		return list
	case []interface{}:
		out := make([]map[string]interface{}, 0, len(list))
		for _, item := range list {
			if m, ok := item.(map[string]interface{}); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// referenceIDs extracts the object IDs a payload value refers to, covering the
// scalar and list forms the reconcilers send.
func referenceIDs(v interface{}) []int {
	switch v := v.(type) {
	case int:
		if v > 0 {
			return []int{v}
		}
	case float64:
		if v > 0 && v == float64(int(v)) {
			return []int{int(v)}
		}
	case []int:
		out := make([]int, 0, len(v))
		for _, id := range v {
			if id > 0 {
				out = append(out, id)
			}
		}
		return out
	case []interface{}:
		out := make([]int, 0, len(v))
		for _, item := range v {
			if id := utils.GetIDFromObject(item); id > 0 {
				out = append(out, id)
			}
		}
		return out
	case map[string]interface{}:
		if id := utils.GetIDFromObject(v); id > 0 {
			return []int{id}
		}
	}
	return nil
}
