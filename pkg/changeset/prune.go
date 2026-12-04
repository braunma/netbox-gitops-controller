// SPDX-License-Identifier: Apache-2.0

package changeset

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// Key names an object of a prune target kind ("dcim/devices") by its key
// (D6). A part's key is its owner's name and its own joined by NUL.
type Key struct{ Kind, Key string }

// Display is a key as the log writes it.
func Display(key string) string { return strings.ReplaceAll(key, "\x00", "/") }

type keyFunc func(o map[string]interface{}) (string, error)

// NetBoxKeys gives, per prune target kind, the key of a NetBox object as the
// API returns it (references nested): the key Compare gives its declaration
// in Gone. A kind without one (power feeds and panels, module types; cables
// go by their ends) never counts as removed by a commit. An error means the
// key cannot be read for certain.
var NetBoxKeys = map[string]keyFunc{
	"dcim/sites": req("slug"), "dcim/device-roles": req("slug"), "dcim/platforms": req("slug"),
	"tenancy/tenants": req("slug"), "tenancy/tenant-groups": req("slug"), "ipam/rirs": req("slug"),
	"dcim/device-types": req("slug"), "virtualization/cluster-types": req("slug"),
	"virtualization/cluster-groups": req("slug"), "virtualization/clusters": req("name"),
	"ipam/vrfs": req("name"), "ipam/route-targets": req("name"),
	"dcim/devices": req("name"), "virtualization/virtual-machines": req("name"),
	"ipam/aggregates": req("prefix"), "ipam/asns": req("asn"),
	"dcim/racks":                join("/", req("site", "slug"), req("name")),
	"ipam/prefixes":             join("/", opt("vrf", "name"), req("prefix")),
	"ipam/ip-addresses":         join("/", opt("vrf", "name"), req("address")),
	"ipam/ip-ranges":            join("/", opt("vrf", "name"), join("-", req("start_address"), req("end_address"))),
	"ipam/vlans":                join("/", opt("site", "slug"), opt("group", "slug"), req("vid")),
	"ipam/vlan-groups":          join("/", siteScope, req("slug")),
	"dcim/interfaces":           join("\x00", req("device", "name"), req("name")),
	"dcim/front-ports":          join("\x00", req("device", "name"), req("name")),
	"dcim/rear-ports":           join("\x00", req("device", "name"), req("name")),
	"dcim/modules":              join("\x00", req("device", "name"), req("module_bay", "name")),
	"virtualization/interfaces": join("\x00", req("virtual_machine", "name"), req("name")),
	"dcim/mac-addresses": join("\x00", req("assigned_object", "virtual_machine", "name"), req("assigned_object", "name"),
		func(o map[string]interface{}) (string, error) {
			m, err := req("mac_address")(o)
			return utils.CanonicalMAC(m), err
		}),
	"ipam/services": serviceKey,
}

// NetBoxKey returns the key of a NetBox object; ok is false for a kind
// without a key function.
func NetBoxKey(kind string, o map[string]interface{}) (key string, ok bool, err error) {
	if f := NetBoxKeys[kind]; f != nil {
		key, err = f(o)
		return key, true, err
	}
	return "", false, nil
}

// Gate decides what a prune deletes (D13): an undeclared managed object goes
// only when a commit removed its key (Gone of the last pruning run's commit
// against the data now).
type Gate struct{ gone map[Key]bool }

// NewGate returns the gate for the keys a commit removed; with none (no
// base) nothing counts as removed.
func NewGate(gone []Key) *Gate {
	g := &Gate{map[Key]bool{}}
	for _, k := range gone {
		g.gone[k] = true
	}
	return g
}

// Decide is a client.PruneDecision. A key two managed objects of the kind
// share decides nothing: it is not known which one the commit removed.
func (g *Gate) Decide(app, endpoint string, managed []client.Object) func(client.Object) (string, string) {
	kind, count := app+"/"+endpoint, map[string]int{}
	for _, o := range managed {
		if key, ok, err := NetBoxKey(kind, o); ok && err == nil {
			count[key]++
		}
	}
	return func(o client.Object) (string, string) {
		key, ok, err := NetBoxKey(kind, o)
		switch {
		case kind == "dcim/cables":
			return g.cable(o)
		case !ok:
			return "", "no key to compare for this kind, so no commit can be said to have removed it"
		case err != nil:
			return "", "its key cannot be read (" + err.Error() + ")"
		case count[key] > 1:
			return Display(key), "another managed object has the same key"
		case g.gone[Key{kind, key}]:
			return Display(key), ""
		}
		return Display(key), "not removed by a commit; see drift"
	}
}

// cable decides a cable, which has no key: it goes when a commit removed a
// port at one of its ends (alone or with its device), which it cannot
// outlive. A cable between ports that stay is kept.
func (g *Gate) cable(o client.Object) (string, string) {
	ports := map[string]string{"dcim.interface": "dcim/interfaces", "dcim.frontport": "dcim/front-ports", "dcim.rearport": "dcim/rear-ports"}
	for _, side := range []string{"a_terminations", "b_terminations"} {
		ends, _ := o[side].([]interface{})
		for _, e := range ends {
			end, _ := e.(map[string]interface{})
			kind := ports[fmt.Sprint(end["object_type"])]
			if obj, ok := end["object"].(map[string]interface{}); ok && kind != "" {
				if key, err := NetBoxKeys[kind](obj); err == nil && g.gone[Key{kind, key}] {
					return "at " + Display(key), ""
				}
			}
		}
	}
	return "", "no port at its ends was removed by a commit"
}

// req reads a string or number at path; it must be set.
func req(path ...string) keyFunc {
	return func(o map[string]interface{}) (string, error) {
		var v interface{} = o
		for _, p := range path {
			m, _ := v.(map[string]interface{})
			v = m[p]
		}
		switch x := v.(type) {
		case string:
			if x != "" {
				return x, nil
			}
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64), nil
		case int:
			return strconv.Itoa(x), nil
		}
		return "", fmt.Errorf("%s is not set or not readable", strings.Join(path, "."))
	}
}

// opt reads a reference that may be null (""); one the object does not
// carry at all is an error, not "none".
func opt(field, sub string) keyFunc {
	return func(o map[string]interface{}) (string, error) {
		if v, ok := o[field]; !ok || v != nil {
			return req(field, sub)(o)
		}
		return "", nil
	}
}

// join joins the values that are set with sep, as scoped does.
func join(sep string, parts ...keyFunc) keyFunc {
	return func(o map[string]interface{}) (string, error) {
		var set []string
		for _, p := range parts {
			v, err := p(o)
			if err != nil {
				return "", err
			}
			if v != "" {
				set = append(set, v)
			}
		}
		return strings.Join(set, sep), nil
	}
}

// siteScope is a VLAN group's site: "" for a global group.
func siteScope(o map[string]interface{}) (string, error) {
	if t, ok := o["scope_type"]; ok && t == nil {
		return "", nil
	} else if t != "dcim.site" {
		return "", fmt.Errorf("scoped to %v, which the YAML cannot declare", t)
	}
	return req("scope", "slug")(o)
}

// serviceKey is "device" or "VM", the parent's name and the service's name.
func serviceKey(o map[string]interface{}) (string, error) {
	kind, owner := "device", req("parent", "name")
	switch {
	case o["parent_object_type"] == "virtualization.virtualmachine":
		kind = "VM"
	case o["parent_object_type"] == "dcim.device":
	case o["device"] != nil:
		owner = req("device", "name")
	case o["virtual_machine"] != nil:
		kind, owner = "VM", req("virtual_machine", "name")
	default:
		return "", fmt.Errorf("the service's parent is not readable")
	}
	return join("\x00", func(map[string]interface{}) (string, error) { return kind, nil }, owner, req("name"))(o)
}
