// SPDX-License-Identifier: Apache-2.0

// Package schema derives a JSON Schema for every kind of YAML file in the data
// directory from the Go models the loader decodes them into, so an editor can
// offer the field names, flag an unknown key and list the allowed values
// while the file is being typed — the same checks the loader makes, a few
// seconds earlier.
//
// A schema is generated, never written by hand: the models are the one source
// of what a file may contain. `go run ./cmd/schemagen` writes them to schema/,
// and a test fails when the committed files are behind the models.
//
// The file shapes the loader accepts are all described — a list of objects,
// a single object, or the grouped form with `defaults:` and `items:` — as are
// the short field names, the `interfaces:` mapping form, the `ip:` and
// `via:` string shorthands and `always:` on a per-interface default.
package schema

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// Kind is one kind of data file: its schema name, its model, and the folders
// under definitions/ or inventory/ its files live in (for the editor header).
type Kind struct {
	Name    string
	Model   reflect.Type
	Folders []string
	// ListKeys are the keys the grouped form accepts for its list.
	ListKeys []string
}

// Kinds lists every kind of file the loader reads.
var Kinds = []Kind{
	{"device", reflect.TypeOf(models.DeviceConfig{}), []string{"inventory/hardware"}, []string{"items", "devices"}},
	{"virtual-machine", reflect.TypeOf(models.VMConfig{}), []string{"inventory/virtual", "inventory/discovered/virtual"}, []string{"items", "devices"}},
	{"device-type", reflect.TypeOf(models.DeviceType{}), []string{"definitions/device_types"}, []string{"items", "devices"}},
	{"module-type", reflect.TypeOf(models.ModuleType{}), []string{"definitions/module_types"}, []string{"items", "devices"}},
	{"site", reflect.TypeOf(models.Site{}), []string{"definitions/sites"}, []string{"items", "devices"}},
	{"rack", reflect.TypeOf(models.Rack{}), []string{"definitions/racks"}, []string{"items", "devices"}},
	{"role", reflect.TypeOf(models.Role{}), []string{"definitions/roles"}, []string{"items", "devices"}},
	{"tag", reflect.TypeOf(models.Tag{}), []string{"definitions/extras"}, []string{"items", "devices"}},
	{"vlan", reflect.TypeOf(models.VLAN{}), []string{"definitions/vlans"}, []string{"items", "devices"}},
	{"vlan-group", reflect.TypeOf(models.VLANGroup{}), []string{"definitions/vlan_groups"}, []string{"items", "devices"}},
	{"vrf", reflect.TypeOf(models.VRF{}), []string{"definitions/vrfs"}, []string{"items", "devices"}},
	{"prefix", reflect.TypeOf(models.Prefix{}), []string{"definitions/prefixes"}, []string{"items", "devices"}},
	{"ip-address", reflect.TypeOf(models.IPAddress{}), []string{"definitions/ip_addresses"}, []string{"items", "devices"}},
	{"ip-range", reflect.TypeOf(models.IPRange{}), []string{"definitions/ip_ranges"}, []string{"items", "devices"}},
	{"rir", reflect.TypeOf(models.RIR{}), []string{"definitions/rirs"}, []string{"items", "devices"}},
	{"aggregate", reflect.TypeOf(models.Aggregate{}), []string{"definitions/aggregates"}, []string{"items", "devices"}},
	{"asn", reflect.TypeOf(models.ASN{}), []string{"definitions/asns"}, []string{"items", "devices"}},
	{"route-target", reflect.TypeOf(models.RouteTarget{}), []string{"definitions/route_targets"}, []string{"items", "devices"}},
	{"platform", reflect.TypeOf(models.Platform{}), []string{"definitions/platforms"}, []string{"items", "devices"}},
	{"tenant-group", reflect.TypeOf(models.TenantGroup{}), []string{"definitions/tenant_groups"}, []string{"items", "devices"}},
	{"tenant", reflect.TypeOf(models.Tenant{}), []string{"definitions/tenants"}, []string{"items", "devices"}},
	{"custom-field", reflect.TypeOf(models.CustomField{}), []string{"definitions/custom_fields"}, []string{"items", "devices"}},
	{"cluster-type", reflect.TypeOf(models.ClusterType{}), []string{"definitions/virtualization/cluster_types"}, []string{"items", "devices"}},
	{"cluster-group", reflect.TypeOf(models.ClusterGroup{}), []string{"definitions/virtualization/cluster_groups"}, []string{"items", "devices"}},
	{"cluster", reflect.TypeOf(models.Cluster{}), []string{"definitions/virtualization/clusters"}, []string{"items", "devices"}},
	{"deletion", reflect.TypeOf(models.Deletion{}), []string{"deletions.yaml"}, []string{"items", "devices"}},
}

// KindForPath returns the kind whose folder a data-directory-relative path
// falls under, or false.
func KindForPath(rel string) (Kind, bool) {
	rel = strings.TrimPrefix(strings.ReplaceAll(rel, "\\", "/"), "./")
	var best Kind
	found := false
	for _, k := range Kinds {
		for _, f := range k.Folders {
			if strings.HasPrefix(rel, f+"/") && (!found || len(f) > len(best.Folders[0])) {
				best, found = k, true
			}
		}
	}
	return best, found
}

// minimums names, per model field, the smallest value the loader accepts, so
// the editor refuses a negative number of watts as the loader does.
var minimums = map[string]int{
	"PowerDraw.maximum_draw":           0,
	"PowerDraw.allocated_draw":         0,
	"PowerPortTemplate.maximum_draw":   0,
	"PowerPortTemplate.allocated_draw": 0,
	"RackPower.voltage":                1,
	"RackPower.watts":                  1,
	"RackPower.amperage":               1,
}

// enums names, per model field, the list of values the loader accepts, so the
// editor can offer them. The lists are the ones validation uses.
var enums = map[string][]string{
	"Site.status":               models.SiteStatuses,
	"Rack.status":               models.RackStatuses,
	"DeviceConfig.status":       models.DeviceStatuses,
	"DeviceConfig.face":         models.DeviceFaces,
	"ModuleConfig.status":       models.DeviceStatuses,
	"VLAN.status":               models.VLANStatuses,
	"Prefix.status":             models.PrefixStatuses,
	"IPConfig.status":           models.IPAddressStatuses,
	"IPConfig.role":             models.IPAddressRoles,
	"IPAddress.status":          models.IPAddressStatuses,
	"IPAddress.role":            models.IPAddressRoles,
	"IPRange.status":            models.IPRangeStatuses,
	"ServiceConfig.protocol":    models.ServiceProtocols,
	"VMConfig.status":           models.VMStatuses,
	"DeviceType.subdevice_role": models.SubdeviceRoles,
	"RackPower.phase":           models.FeedPhases,
	"RackPower.supply":          models.FeedSupplies,
	"DeviceType.weight_unit":    models.WeightUnits,
	"ModuleType.weight_unit":    models.WeightUnits,
	"DeviceType.airflow":        models.DeviceTypeAirflows,
	"ModuleType.airflow":        models.DeviceTypeAirflows,
	"CableAttrs.length_unit":    {"km", "m", "cm", "mi", "ft", "in"},
	"LinkConfig.length_unit":    {"km", "m", "cm", "mi", "ft", "in"},
	"ViaHop.length_unit":        {"km", "m", "cm", "mi", "ft", "in"},
}

// descriptions are shown by the editor on hover, for the fields whose
// meaning is not obvious from the name.
var descriptions = map[string]string{
	"DeviceConfig.rename_from":     "The object's previous name. Set it to correct a typo so the existing object is renamed instead of a second one being created; remove it once the sync has run.",
	"DeviceConfig.face":            "Rack face. Implied as front when a position is given and no face.",
	"DeviceConfig.custom_fields":   "Values for NetBox custom fields, by field name. Only the fields named here are written.",
	"DeviceConfig.platform":        "Slug of the device's platform (operating system or firmware, e.g. os10), declared in definitions/platforms. A platform with a manufacturer fits only device types of that manufacturer.",
	"DeviceConfig.cluster":         "Name of the cluster the device is a host of, declared in definitions/virtualization/clusters. A cluster at a site holds only devices of that site.",
	"DeviceConfig.power":           "Draw of every power port (PSU) of the device, in watts: maximum_draw and allocated_draw. Owned by the YAML once declared; netbox-gitops scan then leaves it alone. feeds: the feeds of the rack the ports are cabled to.",
	"PowerDraw.feeds":              "Feeds of the device's rack its power ports are cabled to, in turn: with [\"A\", \"B\"], PSU-1 goes to feed A, PSU-2 to B, PSU-3 to A again.",
	"PowerDraw.pdus":               "PDUs (device names) the device's power ports are cabled to, in turn, each port to a free outlet: with [\"pdu-a\", \"pdu-b\"], PSU-1 goes to pdu-a, PSU-2 to pdu-b. Set this or feeds.",
	"Rack.power":                   "The rack's power feeds and what each delivers. The sync creates the power panel and one feed per name, called \"<rack name>-<feed>\".",
	"RackPower.panel":              "Name of the power panel the feeds come from; created at the rack's site.",
	"RackPower.feeds":              "Names of the rack's feeds, e.g. [\"A\", \"B\"]. Devices name them in power.feeds.",
	"RackPower.watts":              "What each feed delivers, in watts. NetBox stores volts and whole amperes, so the feed shows the nearest value. Set this or amperage.",
	"RackPower.amperage":           "Rating of each feed in amperes, when the circuit is known. Set this or watts.",
	"RackPower.voltage":            "Voltage of each feed, e.g. 230.",
	"RackPower.phase":              "single-phase (NetBox's default when left out) or three-phase.",
	"RackPower.max_utilization":    "Share of the circuit that may be drawn, in percent: 80 for the usual derating of a breaker. Left out, 100. With watts, the feed is sized so NetBox still shows the watts.",
	"RackPower.supply":             "ac (NetBox's default when left out) or dc. A dc feed is single-phase.",
	"DeviceConfig.cable_defaults":  "On a patch panel: type and colour of the cables a path (link.via) gets at this panel. front: patch cords into the front ports, rear: backbones out of the rear ports.",
	"InterfaceConfig.address_role": "\"primary\" makes this interface's address the device's primary IP; with several addresses, the first of each family (one primary per family).",
	"InterfaceConfig.ip":           "The address: a string \"10.0.0.1/24\" or a mapping with address, vrf, dns_name, status, tags.",
	"InterfaceConfig.ips":          "Several addresses (IPv4 and IPv6, secondaries), each a string or a mapping like ip. Set ip or ips, not both.",
	"VMInterfaceConfig.ips":        "Several addresses (IPv4 and IPv6, secondaries), each a string or a mapping like ip. Set ip or ips, not both.",
	"IPConfig.address_role":        "\"primary\" makes this address the primary IP of its family, even when the interface has several.",
	"InterfaceConfig.link":         "The cable from this interface: peer_device and peer_port, or with via: the whole path through patch panels.",
	"InterfaceConfig.type":         "Only for an interface the device type has no template for (virtual, lag, ...). A template port's type is not repeated.",
	"LinkConfig.via":               "Patch panels the cable runs through, in order, each as the front port the cord lands on: \"pp-a01:2\" or { device, port, color }. One or two panels.",
	"LinkConfig.color":             "Colour name (yellow, purple, blue, ...) or hex without #.",
	"ViaHop.color":                 "Colour of the cable leaving this panel toward the peer.",
	"IPConfig.vrf":                 "VRF name. The lint checks it against the VRF of the prefix the address falls into.",
	"IPConfig.role":                "NetBox IP role: loopback, secondary, anycast, vip, vrrp, hsrp, glbp or carp. Not address_role, which picks the primary IP.",
	"IPAddress.address":            "An address on no interface (a VIP, a gateway, a reservation) with its prefix length, e.g. \"10.0.100.10/24\". Addresses on an interface are declared there.",
	"IPAddress.vrf":                "VRF name. Derived from the enclosing prefix when not given.",
	"IPAddress.role":               "NetBox IP role: loopback, secondary, anycast, vip, vrrp, hsrp, glbp or carp.",
	"IPRange.start_address":        "First address of the range with its prefix length, e.g. \"10.0.100.100/24\".",
	"IPRange.end_address":          "Last address of the range, same prefix length as start_address.",
	"IPRange.role":                 "Slug of an IPAM role (as prefixes and VLANs use); it must exist in NetBox.",
	"IPRange.vrf":                  "VRF name. Derived from the prefix the range starts in when not given.",
	"Aggregate.rir":                "Slug of the RIR (definitions/rirs) the block was allocated from.",
	"ASN.rir":                      "Slug of the RIR (definitions/rirs) the number was allocated from.",
	"ASN.sites":                    "Slugs of the sites that use this ASN.",
	"VRF.import_targets":           "Route targets (definitions/route_targets) this VRF imports, by value, e.g. \"65000:100\".",
	"VRF.export_targets":           "Route targets (definitions/route_targets) this VRF exports, by value.",
	"ServiceConfig.ports":          "Port numbers, e.g. [80, 443].",
	"ServiceConfig.ip_addresses":   "Addresses this object declares on its interfaces that the service listens on; omit for all.",
	"PortTemplate.rear_port":       "Front port only: the rear port it is bridged to. A range counts along with a range in name.",
	"FrontPortConfig.rear_port":    "The rear port this front port is bridged to; only needed when the device type does not define it.",
}

// plural is a kind's name as a list of them is called: a name ending in a
// sibilant takes "es" ("ip-addresses"), every other one "s".
func plural(name string) string {
	for _, end := range []string{"s", "x", "ch", "sh"} {
		if strings.HasSuffix(name, end) {
			return name + "es"
		}
	}
	return name + "s"
}

// Generate returns the JSON Schema document for one kind, indented.
func Generate(kind Kind) ([]byte, error) {
	g := &generator{defs: map[string]interface{}{}, model: kind.Model}
	objectRef := g.ref(kind.Model, full)
	looseRef := g.ref(kind.Model, loose)
	defaultsRef := g.ref(kind.Model, defaults)

	list := map[string]interface{}{"type": "array", "items": objectRef,
		"description": fmt.Sprintf("A list of %s.", plural(kind.Name))}
	groupedProps := map[string]interface{}{
		"defaults": map[string]interface{}{
			"allOf":       []interface{}{defaultsRef},
			"description": "Fields merged into every entry below. Entry values win; tags are combined.",
		},
	}
	for _, key := range kind.ListKeys {
		// An entry of the grouped form may leave to `defaults` what the
		// loader otherwise requires, so nothing is required of it here.
		groupedProps[key] = map[string]interface{}{"type": "array", "items": looseRef}
	}
	grouped := map[string]interface{}{
		"type": "object", "properties": groupedProps, "additionalProperties": false,
		"description": "Grouped form: shared fields under defaults, the objects under items (or devices).",
	}
	doc := map[string]interface{}{
		"$schema":     "http://json-schema.org/draft-07/schema#",
		"$id":         "https://github.com/braunma/netbox-gitops-controller/schema/" + kind.Name + ".json",
		"title":       kind.Name + " file",
		"description": fmt.Sprintf("netbox-gitops: a file under %s. Generated from the Go models by `go run ./cmd/schemagen`; do not edit.", strings.Join(kind.Folders, " or ")),
		"anyOf":       []interface{}{list, grouped, objectRef},
		"definitions": g.defs,
	}
	return json.MarshalIndent(doc, "", "  ")
}

type generator struct {
	defs  map[string]interface{}
	model reflect.Type
}

// variant is how strictly an object is described. A listed object must carry
// its required fields (full). An entry of the grouped form may get them from
// `defaults:` (loose). The `defaults:` block itself requires nothing and
// describes `interfaces` as per-name defaults (defaults).
type variant int

const (
	full variant = iota
	loose
	defaults
)

func (v variant) suffix() string {
	switch v {
	case loose:
		return "Entry"
	case defaults:
		return "Defaults"
	}
	return ""
}

// ref returns a $ref to the definition of a struct type in a variant,
// generating it on first use.
func (g *generator) ref(t reflect.Type, v variant) map[string]interface{} {
	t = deref(t)
	name := t.Name() + v.suffix()
	if _, done := g.defs[name]; !done {
		g.defs[name] = nil // placeholder against recursion
		g.defs[name] = g.object(t, v)
	}
	return map[string]interface{}{"$ref": "#/definitions/" + name}
}

func (g *generator) object(t reflect.Type, v variant) map[string]interface{} {
	props := map[string]interface{}{}
	var required []string
	var requiredAny []interface{}
	aliases := aliasesOf(t)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("yaml")
		key := strings.Split(tag, ",")[0]
		if key == "-" {
			continue
		}
		if key == "" {
			key = strings.ToLower(f.Name)
		}
		schema := g.field(t, f, key, v)
		props[key] = schema
		short := ""
		for s, canonical := range aliases {
			if canonical == key {
				short = s
			}
		}
		if short != "" {
			alias := map[string]interface{}{}
			for k, v := range schema {
				alias[k] = v
			}
			alias["description"] = fmt.Sprintf("Short for %s.", key)
			props[short] = alias
		}
		if v == full && !strings.Contains(tag, "omitempty") {
			if short != "" {
				requiredAny = append(requiredAny, map[string]interface{}{
					"anyOf": []interface{}{map[string]interface{}{"required": []string{key}}, map[string]interface{}{"required": []string{short}}},
				})
			} else {
				required = append(required, key)
			}
		}
	}
	// Both spellings of one field in one mapping are rejected by the loader.
	shorts := make([]string, 0, len(aliases))
	for short := range aliases {
		shorts = append(shorts, short)
	}
	sort.Strings(shorts)
	for _, short := range shorts {
		requiredAny = append(requiredAny, map[string]interface{}{
			"not": map[string]interface{}{"required": []string{short, aliases[short]}},
		})
	}
	out := map[string]interface{}{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		sort.Strings(required)
		out["required"] = required
	}
	if len(requiredAny) > 0 {
		out["allOf"] = requiredAny
	}
	return out
}

// field returns the schema of one struct field, with the shorthands the
// loader accepts and the enum of a choice field.
func (g *generator) field(owner reflect.Type, f reflect.StructField, key string, v variant) map[string]interface{} {
	out := g.typeSchema(f.Type, owner, key, v)
	if d, ok := descriptions[owner.Name()+"."+key]; ok {
		out["description"] = d
	}
	return out
}

func (g *generator) typeSchema(t reflect.Type, owner reflect.Type, key string, v variant) map[string]interface{} {
	// Nested objects inherit the strictness: under `defaults:` an `ip` may
	// carry a VRF and no address, so nothing nested is required there either.
	nested := v
	if nested == defaults {
		nested = loose
	}
	switch deref(t) {
	case reflect.TypeOf(models.IPConfig{}):
		return map[string]interface{}{"anyOf": []interface{}{
			map[string]interface{}{"type": "string", "description": "The address with prefix length, e.g. 10.0.0.1/24."},
			g.ref(deref(t), nested),
		}}
	case reflect.TypeOf(models.ViaHop{}):
		return map[string]interface{}{"anyOf": []interface{}{
			map[string]interface{}{"type": "string", "pattern": "^[^:]+:.+$", "description": "device:port"},
			g.ref(deref(t), nested),
		}}
	}
	switch t.Kind() {
	case reflect.Ptr:
		return g.typeSchema(t.Elem(), owner, key, v)
	case reflect.String:
		out := map[string]interface{}{"type": "string"}
		if e, ok := enums[owner.Name()+"."+key]; ok {
			out["enum"] = toInterfaces(e)
		}
		return out
	case reflect.Bool:
		return map[string]interface{}{"type": "boolean"}
	case reflect.Int, reflect.Int64, reflect.Int32:
		out := map[string]interface{}{"type": "integer"}
		if m, ok := minimums[owner.Name()+"."+key]; ok {
			out["minimum"] = m
		}
		return out
	case reflect.Float64, reflect.Float32:
		return map[string]interface{}{"type": "number"}
	case reflect.Map:
		return map[string]interface{}{"type": "object"}
	case reflect.Interface:
		return map[string]interface{}{}
	case reflect.Slice:
		elem := deref(t.Elem())
		if elem.Kind() == reflect.Struct && key == "interfaces" {
			return g.interfaces(elem, v)
		}
		return map[string]interface{}{"type": "array", "items": g.typeSchema(elem, owner, key, nested)}
	case reflect.Struct:
		return g.ref(t, nested)
	}
	return map[string]interface{}{}
}

// interfaces is the schema of an `interfaces:` field: on an object, a list or
// a mapping keyed by name (address string, fields, or nothing); under
// `defaults:`, a mapping keyed by name of per-interface defaults that may
// carry `always: true`.
func (g *generator) interfaces(elem reflect.Type, v variant) map[string]interface{} {
	if v == defaults {
		return map[string]interface{}{
			"type":                 "object",
			"description":          "Per-interface defaults, keyed by interface name. They apply to the interfaces an entry lists; with always: true the interface is added to every entry.",
			"additionalProperties": g.interfaceDefaults(elem),
		}
	}
	byName := map[string]interface{}{
		"type":        "object",
		"description": "Interfaces keyed by name: an address alone, a mapping of fields, or nothing (listed for its defaults).",
		"additionalProperties": map[string]interface{}{"anyOf": []interface{}{
			map[string]interface{}{"type": "string", "description": "The interface's address, e.g. 10.0.0.1/24."},
			map[string]interface{}{"type": "null"},
			g.ref(elem, loose),
		}},
	}
	return map[string]interface{}{"anyOf": []interface{}{
		map[string]interface{}{"type": "array", "items": g.ref(elem, v)},
		byName,
	}}
}

func (g *generator) interfaceDefaults(elem reflect.Type) map[string]interface{} {
	name := elem.Name() + "PerNameDefaults"
	if _, done := g.defs[name]; !done {
		g.defs[name] = nil
		obj := g.object(elem, defaults)
		props := obj["properties"].(map[string]interface{})
		delete(props, "name")
		props["always"] = map[string]interface{}{"type": "boolean",
			"description": "Add this interface to every entry of the file that does not list it."}
		g.defs[name] = obj
	}
	return map[string]interface{}{"$ref": "#/definitions/" + name}
}

func aliasesOf(t reflect.Type) map[string]string {
	if a, ok := reflect.New(t).Interface().(models.FieldAliases); ok {
		return a.YAMLAliases()
	}
	return nil
}

func deref(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	return t
}

func toInterfaces(s []string) []interface{} {
	out := make([]interface{}, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}
