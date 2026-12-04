// SPDX-License-Identifier: Apache-2.0

package changeset

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// Key is a prune target kind ("dcim/devices") and a key (D6; a part's: owner NUL name).
type Key struct{ Kind, Key string }

// Display is a key as the log writes it.
func Display(key string) string { return strings.ReplaceAll(key, "\x00", "/") }

type keyFunc func(o map[string]interface{}) (string, error)

// NetBoxKeys gives the key of a NetBox object as the API returns it, as Gone
// has it. A kind without one (power, module types; cables go by their ends)
// is never removed by a commit; an error means the key is not certain.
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

// NetBoxKey returns an object's key; ok is false for a kind without one.
func NetBoxKey(kind string, o map[string]interface{}) (key string, ok bool, err error) {
	if f := NetBoxKeys[kind]; f != nil {
		key, err = f(o)
		return key, true, err
	}
	return "", false, nil
}

// Gate decides what a prune deletes (D13): what a commit removed (Gone of the
// last pruning run's commit) or deletions.yaml lists with its key.
type Gate struct {
	gone   map[Key]bool
	head   *loader.Dataset
	listed map[Key]*models.Deletion // by kind and ID
	met    map[*models.Deletion]bool
}

// NewGate returns the gate for the removed keys and head's deletions.
func NewGate(gone []Key, head *loader.Dataset) *Gate {
	g := &Gate{map[Key]bool{}, head, map[Key]*models.Deletion{}, map[*models.Deletion]bool{}}
	for _, k := range gone {
		g.gone[k] = true
	}
	for _, d := range head.Deletions {
		g.listed[Key{d.Kind, strconv.Itoa(d.ID)}] = d
	}
	return g
}

// Declared is every key ds declares, as the log and deletions.yaml write it.
func Declared(ds *loader.Dataset) map[Key]bool {
	out := map[Key]bool{}
	for _, k := range Compare(ds, &loader.Dataset{}, nil).Gone {
		out[Key{k.Kind, Display(k.Key)}] = true
	}
	return out
}

// Unmet logs each deletions.yaml entry no prune reached, and why.
func (g *Gate) Unmet(logger *utils.Logger) {
	declared := Declared(g.head)
	for _, d := range g.head.Deletions {
		if !g.met[d] {
			why := map[bool]string{false: "already gone", true: "declared again"}[declared[Key{d.Kind, d.Key}]]
			logger.Info("deletions.yaml: %s %s (ID %d) not deleted: %s", d.Kind, d.Key, d.ID, why)
		}
	}
}

// Decide is a client.PruneDecision; a key two managed objects share decides nothing.
func (g *Gate) Decide(app, endpoint string, managed []client.Object) func(client.Object) (string, string) {
	kind, count := app+"/"+endpoint, map[string]int{}
	for _, o := range managed {
		if key, ok, err := NetBoxKey(kind, o); ok && err == nil {
			count[key]++
		}
	}
	return func(o client.Object) (string, string) {
		key, ok, err := NetBoxKey(kind, o)
		d := g.listed[Key{kind, strconv.Itoa(utils.GetIDFromObject(o))}]
		g.met[d] = d != nil
		switch {
		case kind == "dcim/cables":
			return g.cable(o)
		case d != nil && ok && err == nil && count[key] == 1:
			if d.Key != Display(key) {
				return Display(key), "deletions.yaml lists it as " + d.Key + ": key differs"
			}
			return Display(key), ""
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

// cable decides a cable, which has no key: it goes with a port at its ends a
// commit removed (alone or with its device); between ports that stay, it stays.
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

// opt reads a reference that may be null (""); a missing one is an error.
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
