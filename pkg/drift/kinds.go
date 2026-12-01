// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/export"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// kind describes one kind of object the YAML declares on its own, and how a
// change log entry about it is matched to its declaration.
type kind struct {
	// typ is NetBox's name for it ("dcim.device"), label the name an export
	// counts it under, endpoint where it is listed.
	typ, label, endpoint string
	// key is the identity the reconciler matches it by, read from an object
	// in either form NetBox hands out: the REST form (relations as nested
	// objects) or the change log's (relations as IDs).
	key func(d *detector, data map[string]interface{}) string
	// mapKey is the same identity, read from the YAML form.
	mapKey func(m map[string]interface{}) string
	// list returns the kind's objects in a dataset.
	list func(ds *loader.Dataset) []interface{}
	// fields maps a field as the change log names it to the YAML keys it is
	// written as, where the two differ.
	fields map[string][]string
	// keys are the YAML keys the kind has.
	keys map[string]bool
}

// part describes a kind of object that the YAML declares inside another
// one: an interface of a device.
type part struct {
	typ, label, endpoint string
	// parent is the kind it belongs to and parentField the field naming it.
	parent, parentField string
	// list is the key of the parent that holds the entries.
	list   string
	fields map[string][]string
	keys   map[string]bool
}

func each[T any](list []*T) []interface{} {
	out := make([]interface{}, 0, len(list))
	for _, item := range list {
		out = append(out, item)
	}
	return out
}

// modelKeys lists the YAML keys of a model, in their short form.
func modelKeys(model interface{}) map[string]bool {
	t := reflect.TypeOf(model)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	keys := map[string]bool{}
	for i := 0; i < t.NumField(); i++ {
		name := strings.Split(t.Field(i).Tag.Get("yaml"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		keys[export.ShortKey(name)] = true
	}
	return keys
}

func text(m map[string]interface{}, key string) string {
	switch v := m[key].(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func bySlug(m map[string]interface{}) string { return text(m, "slug") }
func byName(m map[string]interface{}) string { return text(m, "name") }

func slugKey(d *detector, data map[string]interface{}) string { return text(data, "slug") }
func nameKey(d *detector, data map[string]interface{}) string { return text(data, "name") }

// ref resolves a relation — a nested object of the REST form or the bare ID
// of the change log's — to a field of what it points at.
func (d *detector) ref(endpoint string, value interface{}, field string) string {
	switch v := value.(type) {
	case map[string]interface{}:
		if s, ok := v[field].(string); ok && s != "" {
			return s
		}
		if o := d.raw[endpoint][utils.GetIDFromObject(v["id"])]; o != nil {
			return text(o, field)
		}
	case float64, int:
		if o := d.raw[endpoint][utils.GetIDFromObject(v)]; o != nil {
			return text(o, field)
		}
	}
	return ""
}

// choiceText reads a choice in either form.
func choiceText(value interface{}) string {
	switch v := value.(type) {
	case string:
		return v
	case map[string]interface{}:
		s, _ := v["value"].(string)
		return s
	}
	return ""
}

var kinds = []*kind{
	{
		typ: "dcim.site", label: "site", endpoint: "dcim/sites",
		key: slugKey, mapKey: bySlug,
		list: func(ds *loader.Dataset) []interface{} { return each(ds.Sites) },
		keys: modelKeys(models.Site{}),
	},
	{
		typ: "dcim.rack", label: "rack", endpoint: "dcim/racks",
		key: func(d *detector, data map[string]interface{}) string {
			return d.ref("dcim/sites", data["site"], "slug") + "/" + text(data, "name")
		},
		mapKey: func(m map[string]interface{}) string { return text(m, "site") + "/" + text(m, "name") },
		list:   func(ds *loader.Dataset) []interface{} { return each(ds.Racks) },
		keys:   modelKeys(models.Rack{}),
	},
	{
		typ: "dcim.devicerole", label: "device role", endpoint: "dcim/device-roles",
		key: slugKey, mapKey: bySlug,
		list: func(ds *loader.Dataset) []interface{} { return each(ds.Roles) },
		keys: modelKeys(models.Role{}),
	},
	{
		typ: "dcim.platform", label: "platform", endpoint: "dcim/platforms",
		key: slugKey, mapKey: bySlug,
		list: func(ds *loader.Dataset) []interface{} { return each(ds.Platforms) },
		keys: modelKeys(models.Platform{}),
	},
	{
		typ: "tenancy.tenantgroup", label: "tenant group", endpoint: "tenancy/tenant-groups",
		key: slugKey, mapKey: bySlug,
		list: func(ds *loader.Dataset) []interface{} { return each(ds.TenantGroups) },
		keys: modelKeys(models.TenantGroup{}),
	},
	{
		typ: "tenancy.tenant", label: "tenant", endpoint: "tenancy/tenants",
		key: slugKey, mapKey: bySlug,
		list: func(ds *loader.Dataset) []interface{} { return each(ds.Tenants) },
		keys: modelKeys(models.Tenant{}),
	},
	{
		typ: "extras.tag", label: "tag", endpoint: "extras/tags",
		key: slugKey, mapKey: bySlug,
		list: func(ds *loader.Dataset) []interface{} { return each(ds.Tags) },
		keys: modelKeys(models.Tag{}),
	},
	{
		typ: "ipam.vrf", label: "VRF", endpoint: "ipam/vrfs",
		key: nameKey, mapKey: byName,
		list: func(ds *loader.Dataset) []interface{} { return each(ds.VRFs) },
		keys: modelKeys(models.VRF{}),
	},
	{
		typ: "ipam.vlangroup", label: "VLAN group", endpoint: "ipam/vlan-groups",
		key: slugKey, mapKey: bySlug,
		list:   func(ds *loader.Dataset) []interface{} { return each(ds.VLANGroups) },
		fields: map[string][]string{"scope_id": {"site"}, "scope_type": {"site"}, "vid_ranges": {"min_vid", "max_vid"}},
		keys:   modelKeys(models.VLANGroup{}),
	},
	{
		typ: "ipam.vlan", label: "VLAN", endpoint: "ipam/vlans",
		// The reconciler tells VLANs with the same VID at one site apart by
		// their group.
		key: func(d *detector, data map[string]interface{}) string {
			return vlanKey(d.ref("dcim/sites", data["site"], "slug"), d.ref("ipam/vlan-groups", data["group"], "slug"), text(data, "vid"))
		},
		mapKey: func(m map[string]interface{}) string {
			return vlanKey(text(m, "site"), text(m, "group"), text(m, "vid"))
		},
		list: func(ds *loader.Dataset) []interface{} { return each(ds.VLANs) },
		keys: modelKeys(models.VLAN{}),
	},
	{
		typ: "ipam.prefix", label: "prefix", endpoint: "ipam/prefixes",
		// The reconciler finds a prefix by its CIDR and VRF: the same CIDR
		// in two VRFs is two objects.
		key: func(d *detector, data map[string]interface{}) string {
			return d.ref("ipam/vrfs", data["vrf"], "name") + "/" + text(data, "prefix")
		},
		mapKey: func(m map[string]interface{}) string { return text(m, "vrf") + "/" + text(m, "prefix") },
		list:   func(ds *loader.Dataset) []interface{} { return each(ds.Prefixes) },
		fields: map[string][]string{"scope_id": {"site"}, "scope_type": {"site"}},
		keys:   modelKeys(models.Prefix{}),
	},
	{
		typ: "ipam.ipaddress", label: "IP address", endpoint: "ipam/ip-addresses",
		key: func(d *detector, data map[string]interface{}) string {
			return d.ref("ipam/vrfs", data["vrf"], "name") + "/" + text(data, "address")
		},
		mapKey: func(m map[string]interface{}) string { return text(m, "vrf") + "/" + text(m, "address") },
		list:   func(ds *loader.Dataset) []interface{} { return each(ds.IPAddresses) },
		keys:   modelKeys(models.IPAddress{}),
	},
	{
		typ: "virtualization.clustertype", label: "cluster type", endpoint: "virtualization/cluster-types",
		key: slugKey, mapKey: bySlug,
		list: func(ds *loader.Dataset) []interface{} { return each(ds.ClusterTypes) },
		keys: modelKeys(models.ClusterType{}),
	},
	{
		typ: "virtualization.clustergroup", label: "cluster group", endpoint: "virtualization/cluster-groups",
		key: slugKey, mapKey: bySlug,
		list: func(ds *loader.Dataset) []interface{} { return each(ds.ClusterGroups) },
		keys: modelKeys(models.ClusterGroup{}),
	},
	{
		typ: "virtualization.cluster", label: "cluster", endpoint: "virtualization/clusters",
		key: nameKey, mapKey: byName,
		list:   func(ds *loader.Dataset) []interface{} { return each(ds.Clusters) },
		fields: map[string][]string{"scope_id": {"site"}, "scope_type": {"site"}},
		keys:   modelKeys(models.Cluster{}),
	},
	{
		typ: "dcim.device", label: "device", endpoint: "dcim/devices",
		key: func(d *detector, data map[string]interface{}) string {
			return d.ref("dcim/sites", data["site"], "slug") + "/" + text(data, "name")
		},
		mapKey: func(m map[string]interface{}) string { return text(m, "site") + "/" + text(m, "name") },
		list:   func(ds *loader.Dataset) []interface{} { return each(ds.Devices) },
		fields: map[string][]string{"device_role": {"role"}},
		keys:   modelKeys(models.DeviceConfig{}),
	},
	{
		typ: "virtualization.virtualmachine", label: "virtual machine", endpoint: "virtualization/virtual-machines",
		key: nameKey, mapKey: byName,
		list: func(ds *loader.Dataset) []interface{} { return each(ds.VMs) },
		// The Proxmox IDs are keys of the VM in the YAML and custom fields
		// in NetBox.
		fields: map[string][]string{
			"device": {"node"}, "custom_fields.vmid": {"vmid"}, "custom_fields.vm_template_id": {"vm_template_id"},
		},
		keys: modelKeys(models.VMConfig{}),
	},
}

var parts = []*part{
	{
		typ: "dcim.interface", label: "interface", endpoint: "dcim/interfaces",
		parent: "dcim.device", parentField: "device", list: "interfaces",
		keys: modelKeys(models.InterfaceConfig{}),
	},
	{
		typ: "virtualization.vminterface", label: "interface", endpoint: "virtualization/interfaces",
		parent: "virtualization.virtualmachine", parentField: "virtual_machine", list: "interfaces",
		fields: map[string][]string{"primary_mac_address": {"mac_address"}},
		keys:   modelKeys(models.VMInterfaceConfig{}),
	},
}

func kindOf(typ string) *kind {
	for _, k := range kinds {
		if k.typ == typ {
			return k
		}
	}
	return nil
}

func partOf(typ string) *part {
	for _, p := range parts {
		if p.typ == typ {
			return p
		}
	}
	return nil
}

// siteOf returns the site an object's interfaces look their VLANs up at.
func siteOf(k *kind, values map[string]interface{}) string {
	return text(values, "site")
}

// idOf reads the ID out of a relation in either form.
func idOf(value interface{}) int {
	switch v := value.(type) {
	case map[string]interface{}:
		return utils.GetIDFromObject(v["id"])
	case client.Object:
		return utils.GetIDFromObject(v["id"])
	}
	return utils.GetIDFromObject(value)
}

// findEntry returns the entry of a list (in the YAML form) with a name.
func findEntry(list interface{}, name string) map[string]interface{} {
	items, _ := list.([]interface{})
	for _, item := range items {
		if m, ok := item.(map[string]interface{}); ok && text(m, "name") == name {
			return m
		}
	}
	return nil
}

func itoa(n int) string { return strconv.Itoa(n) }

// vlanKey is a VLAN's identity: site/vid, or site/group/vid in a group.
func vlanKey(site, group, vid string) string {
	if group == "" {
		return site + "/" + vid
	}
	return site + "/" + group + "/" + vid
}
