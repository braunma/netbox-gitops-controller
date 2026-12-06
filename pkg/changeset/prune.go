// SPDX-License-Identifier: Apache-2.0

package changeset

import (
	"cmp"
	"fmt"
	"slices"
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
// has it. A kind without one is never removed by a commit; an error means the
// key is not certain, and the object stays.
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
	"ipam/services":     serviceKey,
	"dcim/power-panels": join("/", req("site", "slug"), req("name")),
	"dcim/power-feeds":  join("\x00", req("rack", "name"), req("name")),
	"dcim/module-types": join("\x00", req("manufacturer", "slug"), req("model")),
	"dcim/cables":       cableKey,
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

// NewGate returns the gate for the removed keys and head's deletions. A key
// head still declares (moved to another owner in one commit), or one of
// the parked datasets (files head ignores) declares, is not removed.
func NewGate(gone []Key, head *loader.Dataset, parked ...*loader.Dataset) *Gate {
	g := &Gate{map[Key]bool{}, head, map[Key]*models.Deletion{}, map[*models.Deletion]bool{}}
	for _, k := range gone {
		g.gone[k] = true
	}
	for _, ds := range append(parked, head) {
		if ds == nil {
			continue
		}
		for _, k := range Compare(ds, &loader.Dataset{}, nil).Gone {
			delete(g.gone, k)
		}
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

// cableEnd is one end of a data cable as a key has it: its type, device and port.
func cableEnd(typ, device, port string) string { return typ + " " + device + "[" + port + "]" }

// cablePair is the key of a cable: its two ends, in either order.
func cablePair(a, b string) string { return min(a, b) + " <-> " + max(a, b) }

// cableKey is the key of a data cable: one interface, front or rear port at
// each end. A power cable, or one with more ends on a side, has none.
func cableKey(o map[string]interface{}) (string, error) {
	var ends []string
	for _, side := range []string{"a_terminations", "b_terminations"} {
		list, _ := o[side].([]interface{})
		if len(list) != 1 {
			return "", fmt.Errorf("%s holds %d ends, not one", side, len(list))
		}
		end, _ := list[0].(map[string]interface{})
		if !slices.Contains(portTypes, fmt.Sprint(end["object_type"])) {
			return "", fmt.Errorf("an end of type %v is no data port", end["object_type"])
		}
		e, err := join(" ", req("object_type"), req("object", "device", "name"))(end)
		port, err2 := req("object", "name")(end)
		if err = cmp.Or(err, err2); err != nil {
			return "", err
		}
		ends = append(ends, e+"["+port+"]")
	}
	return cablePair(ends[0], ends[1]), nil
}

var portTypes = []string{"dcim.interface", "dcim.frontport", "dcim.rearport"}

// goneElsewhere adds to Gone what base declares outside the kinds and the
// parts and head no longer does: the power panels and feeds of its racks
// (also to Removed), and its cables. head claims a cable also under the
// names its ends had before a rename_from.
func (r *Result) goneElsewhere(base, head *loader.Dataset) {
	was, now := declaredElsewhere(base, &renames{}, forwardOf(head)), declaredElsewhere(head, earlierNames(head), forward{})
	for k, label := range was {
		if _, ok := now[k]; !ok {
			r.Gone = append(r.Gone, k)
			if label != "" {
				r.Removed = append(r.Removed, label)
			}
		}
	}
}

// declaredElsewhere returns the keys of goneElsewhere's objects ds declares,
// each with what Removed calls it ("" for a cable).
func declaredElsewhere(ds *loader.Dataset, earlier *renames, f forward) map[Key]string {
	out := map[Key]string{}
	for _, rack := range ds.Racks {
		if p := rack.Power; p != nil {
			out[Key{"dcim/power-panels", scoped(f.site(rack.SiteSlug), p.Panel)}] = "power panel " + scoped(rack.SiteSlug, p.Panel)
			for _, feed := range p.Feeds {
				name := models.FeedName(rack.Name, feed)
				out[Key{"dcim/power-feeds", rack.Name + "\x00" + name}] = "power feed " + name
			}
		}
	}
	roles := map[string]string{}
	for _, d := range ds.Devices {
		roles[d.Name] = d.RoleSlug
	}
	// ends spells an end of each type, also under the names it had before.
	ends := func(types []string, dev, port string) (out []string) {
		for _, t := range types {
			for _, d := range []string{dev, earlier.devices[dev]} {
				for _, p := range []string{port, earlier.interfaces[dev][port]} {
					if d != "" && p != "" {
						out = append(out, cableEnd(t, d, p))
					}
				}
			}
		}
		return out
	}
	for _, d := range ds.Devices {
		for port, l := range links(d) {
			typ := "dcim.interface"
			if side, name, _ := strings.Cut(port, " "); side == "front" || side == "rear" {
				typ, port = "dcim."+side+"port", name
			}
			// The type of the peer's port as the sync picks it (findPort);
			// every type where the peer's role is not declared.
			peerRole, known := roles[l.PeerDevice]
			peerTypes := []string{"dcim.interface"}
			switch {
			case !known:
				peerTypes = portTypes
			case d.RoleSlug == models.PatchPanelRole && peerRole == models.PatchPanelRole:
				peerTypes = []string{"dcim.rearport"}
			case peerRole == models.PatchPanelRole:
				peerTypes = []string{"dcim.frontport"}
			}
			for _, a := range ends([]string{typ}, d.Name, port) {
				for _, b := range ends(peerTypes, l.PeerDevice, l.PeerPort) {
					out[Key{"dcim/cables", cablePair(a, b)}] = ""
				}
			}
		}
	}
	return out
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
