// SPDX-License-Identifier: Apache-2.0

package changeset

import (
	"cmp"
	"fmt"
	"net/netip"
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

const ipAddresses = "ipam/ip-addresses"

// Gate decides what a prune deletes (D13): what a commit removed (Gone of the
// last pruning run's commit) or deletions.yaml lists with its key.
type Gate struct {
	gone   map[Key]bool
	head   *loader.Dataset
	listed map[Key]*models.Deletion // by kind and ID
	met    map[*models.Deletion]bool
	anyVRF map[string]bool // addresses the base declares on an interface without a VRF
	// managed holds, per kind Decide was asked about, the IDs of its managed
	// objects: what Unmet tells an entry the prune never reached by.
	managed map[string]map[int]bool
	// held are the removed keys a managed object still has that this run
	// kept: their removal is not done, so the base must not move past it
	// (see Held).
	held map[Key]bool
	// mentioned are the removed keys an ignored file that does not load
	// names (see Mentioned): kept, and said so.
	mentioned map[Key]bool
	// listedKeys are the keys deletions.yaml lists, as Display writes them:
	// the parts of an owner listed there go with it.
	listedKeys map[Key]int // by key: the ID the entry names
	// NoBase says why no base is known ("" when one is): nothing then counts
	// as removed by a commit, so what the gate keeps says nothing about what
	// a commit removed (drift --write proposes none of it).
	NoBase string
}

// NewGate returns the gate for the removed keys and head's deletions; a key head
// or a parked dataset (files head ignores) still declares is not removed.
func NewGate(gone []Key, head *loader.Dataset, parked ...*loader.Dataset) *Gate {
	g := &Gate{map[Key]bool{}, head, map[Key]*models.Deletion{}, map[*models.Deletion]bool{}, map[string]bool{}, map[string]map[int]bool{}, map[Key]bool{}, map[Key]bool{}, map[Key]int{}, ""}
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
		g.listedKeys[Key{d.Kind, d.Key}] = d.ID
	}
	return g
}

// Mentioned takes from the removed keys each one whose every part is among
// words, the words of an ignored file that does not load: what it declares is
// not known, so a key it may declare is not removed. Such a key is held: the
// base stays until the file loads or no longer names it.
func (g *Gate) Mentioned(words map[string]bool) {
	for k := range g.gone {
		if keyMentioned(k.Kind, k.Key, words) {
			delete(g.gone, k)
			g.held[k] = true
			g.mentioned[k] = true
		}
	}
}

// keyMentioned reports whether an ignored file with these words may declare
// the key. An address counts when its host is named (the file of a device
// names no VRF and may write another mask), a cable when either end's device
// and port are (a patch panel's side is often only a `via`); any other key
// when every part is (partsMentioned).
func keyMentioned(kind, key string, words map[string]bool) bool {
	switch kind {
	case ipAddresses:
		for _, p := range strings.Split(strings.ToLower(key), "/") {
			if _, err := netip.ParseAddr(p); err == nil {
				return words[p]
			}
		}
	case "dcim/cables":
		for _, end := range strings.Split(key, " <-> ") {
			if partsMentioned(end, words) {
				return true
			}
		}
		return false
	}
	return partsMentioned(key, words)
}

// partsMentioned reports whether every part of a key (its site, owner, name,
// address ...) is one of words; a part with dashes also counts when each
// piece is (an IP range's two ends).
func partsMentioned(key string, words map[string]bool) bool {
	parts := strings.FieldsFunc(strings.ToLower(key), func(r rune) bool { return strings.ContainsRune("/\x00 []", r) })
	found := false
	for _, p := range parts {
		if p == "<->" || strings.HasPrefix(p, "dcim.") {
			continue
		}
		if !words[p] && !allWords(strings.Split(p, "-"), words) {
			return false
		}
		found = true
	}
	return found
}

func allWords(pieces []string, words map[string]bool) bool {
	for _, p := range pieces {
		if !words[p] {
			return false
		}
	}
	return len(pieces) > 1
}

// FileWords are the words of a YAML file for Mentioned: its text split at
// white space, quotes, brackets, commas and slashes, with a trailing colon
// dropped, in lower case (a key is compared in lower case too). It reads a
// file that does not parse too.
func FileWords(text string) map[string]bool {
	words := map[string]bool{}
	for _, w := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(" \t\r\n\"'{}[],/#", r) }) {
		if w = strings.ToLower(strings.TrimSuffix(w, ":")); w != "" {
			words[w] = true
		}
	}
	return words
}

// Kept tells the gate of an object the prune kept before asking Decide
// (still referenced by an object reconciled this run): a removed key it has
// is held.
func (g *Gate) Kept(app, endpoint string, obj client.Object) {
	kind := app + "/" + endpoint
	if key, ok, err := NetBoxKey(kind, obj); ok && err == nil && g.gone[Key{kind, key}] {
		g.held[Key{kind, key}] = true
	}
}

// Held lists, as the log writes them, the removed keys whose removal this
// run did not finish: a managed object that has one was kept (another has
// the same key, it is still referenced, an ignored file that does not load
// may declare it), or its kind was not pruned at all. While there are any,
// the base must not advance, or they would no longer count as removed.
func (g *Gate) Held() []string {
	var out []string
	for k := range g.held {
		out = append(out, k.Kind+" "+Display(k.Key))
	}
	for k := range g.gone {
		if _, pruned := g.managed[k.Kind]; !pruned && NetBoxKeys[k.Kind] != nil && !g.held[k] {
			out = append(out, k.Kind+" "+Display(k.Key))
		}
	}
	slices.Sort(out)
	return out
}

// SetBase tells the gate which addresses the base declared on an interface
// without a VRF: the IP match pairs each with the one tagged address with its
// host in whatever VRF, while Gone has it without one.
func (g *Gate) SetBase(base *loader.Dataset) {
	add := func(ips []*models.IPConfig) {
		for _, ip := range ips {
			if ip.VRF == "" && ip.Address != "" {
				g.anyVRF[ip.Address] = true
			}
		}
	}
	for _, d := range base.Devices {
		for _, i := range d.Interfaces {
			add(i.Addresses())
		}
	}
	for _, vm := range base.VMs {
		for _, i := range vm.Interfaces {
			add(i.Addresses())
		}
	}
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
			why := g.unmetReason(d, declared)
			logger.Info("deletions.yaml: %s %s (ID %d) not deleted: %s", d.Kind, d.Key, d.ID, why)
		}
	}
}

func (g *Gate) unmetReason(d *models.Deletion, declared map[Key]bool) string {
	ids, pruned := g.managed[d.Kind]
	switch {
	case declared[Key{d.Kind, d.Key}]:
		return "declared again"
	case !pruned:
		return "its kind was not pruned this run (no prune target, or reconciliation was incomplete there; see the prune log)"
	case ids[d.ID]:
		return "managed, but not up for deletion this run (declared under another key, or still referenced by an object reconciled this run; see the prune log)"
	}
	return "no object of this kind tagged as managed has this ID (already gone, or not managed by netbox-gitops)"
}

// Decide is a client.PruneDecision; a key two managed objects share decides nothing.
func (g *Gate) Decide(app, endpoint string, managed []client.Object) func(client.Object) (string, string) {
	kind, count, addresses := app+"/"+endpoint, map[string]int{}, map[string]int{}
	ids := map[int]bool{}
	g.managed[kind] = ids
	for _, o := range managed {
		if key, ok, err := NetBoxKey(kind, o); ok && err == nil {
			count[key]++
		}
		if a, err := req("address")(o); kind == ipAddresses && err == nil {
			addresses[a]++
		}
		ids[utils.GetIDFromObject(o)] = true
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
		case d != nil && ok && err != nil:
			// An object whose key cannot be read (a cable left with one
			// end) is listed by its ID alone: the entry names it exactly.
			return "", ""
		case !ok:
			return "", "no key to compare for this kind, so no commit can be said to have removed it"
		case err != nil && kind == "dcim/cables" && g.endOnRemovedDevice(o):
			// A cable (a power cable has no key) with an end on a device a
			// commit removed goes: NetBox would leave it with one end.
			return "", ""
		case err != nil:
			return "", "its key cannot be read (" + err.Error() + ")"
		case count[key] > 1:
			if g.gone[Key{kind, key}] {
				g.held[Key{kind, key}] = true
			}
			return Display(key), "another managed object has the same key"
		case g.gone[Key{kind, key}]:
			return Display(key), ""
		case kind == ipAddresses:
			// An address the base declared on an interface without a VRF is
			// the one tagged address with its host, in whatever VRF (the IP
			// match), and Gone has it without one. It is this object when no
			// other managed address has its address.
			if a, err := req("address")(o); err == nil && addresses[a] == 1 && g.anyVRF[a] && g.gone[Key{kind, a}] {
				return Display(key), ""
			}
		}
		if owner, id, ok := ownerOf(kind, key, o); ok && (g.gone[owner] || (id != 0 && g.listedKeys[owner] == id)) {
			return Display(key), client.PruneWithOwner
		}
		if g.mentioned[Key{kind, key}] {
			return Display(key), "removed by a commit, but an ignored file that does not load may declare it"
		}
		return Display(key), "not removed by a commit; see drift"
	}
}

// endOnRemovedDevice reports whether an end of a cable is on a device a
// commit removed.
func (g *Gate) endOnRemovedDevice(cable map[string]interface{}) bool {
	for _, side := range []string{"a_terminations", "b_terminations"} {
		list, _ := cable[side].([]interface{})
		for _, item := range list {
			end, _ := item.(map[string]interface{})
			if name, err := req("object", "device", "name")(end); err == nil && g.gone[Key{"dcim/devices", name}] {
				return true
			}
		}
	}
	return false
}

// ownerOf is the device or VM a part belongs to (an address: the one it is
// assigned to), with the owner's NetBox ID (0 when the object does not say);
// ok is false for an object that is no part of one.
func ownerOf(kind, key string, o map[string]interface{}) (owner Key, id int, ok bool) {
	assigned, _ := o["assigned_object"].(map[string]interface{})
	if kind == ipAddresses {
		for _, f := range []struct{ field, ep string }{{"device", "dcim/devices"}, {"virtual_machine", "virtualization/virtual-machines"}} {
			if name, err := req(f.field, "name")(assigned); err == nil {
				return Key{f.ep, name}, utils.GetIDFromObject(assigned[f.field]), true
			}
		}
		return Key{}, 0, false
	}
	if owner, ok = partOwner(kind, key); !ok {
		return owner, 0, false
	}
	for _, ref := range []interface{}{o["device"], o["virtual_machine"], o["parent"], assigned["virtual_machine"]} {
		if id = utils.GetIDFromObject(ref); id != 0 {
			break
		}
	}
	return owner, id, true
}

// partOwner is the device or VM a part's key names as its owner; ok is false
// for a kind that is no part.
func partOwner(kind, key string) (Key, bool) {
	parts := strings.Split(key, "\x00")
	switch kind {
	case "dcim/interfaces", "dcim/front-ports", "dcim/rear-ports", "dcim/modules":
		return Key{"dcim/devices", parts[0]}, len(parts) > 1
	case "virtualization/interfaces", "dcim/mac-addresses":
		return Key{"virtualization/virtual-machines", parts[0]}, len(parts) > 1
	case "ipam/services":
		if len(parts) == 3 && parts[0] == "VM" {
			return Key{"virtualization/virtual-machines", parts[1]}, true
		}
		return Key{"dcim/devices", parts[min(1, len(parts)-1)]}, len(parts) == 3
	}
	return Key{}, false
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
