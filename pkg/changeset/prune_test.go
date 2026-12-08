// SPDX-License-Identifier: Apache-2.0

package changeset

import (
	"bytes"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

type obj = map[string]interface{}

func named(field, v string) obj { return obj{field: v} }

// keyPairs holds, per kind with a key function, an object as NetBox returns
// it and variants that each differ in one part of the key.
var keyPairs = map[string]struct {
	base     obj
	variants []obj
}{
	"dcim/sites":                      {obj{"slug": "a"}, []obj{{"slug": "b"}}},
	"dcim/device-roles":               {obj{"slug": "a"}, []obj{{"slug": "b"}}},
	"dcim/platforms":                  {obj{"slug": "a"}, []obj{{"slug": "b"}}},
	"tenancy/tenants":                 {obj{"slug": "a"}, []obj{{"slug": "b"}}},
	"tenancy/tenant-groups":           {obj{"slug": "a"}, []obj{{"slug": "b"}}},
	"ipam/rirs":                       {obj{"slug": "a"}, []obj{{"slug": "b"}}},
	"dcim/device-types":               {obj{"slug": "a"}, []obj{{"slug": "b"}}},
	"virtualization/cluster-types":    {obj{"slug": "a"}, []obj{{"slug": "b"}}},
	"virtualization/cluster-groups":   {obj{"slug": "a"}, []obj{{"slug": "b"}}},
	"virtualization/clusters":         {obj{"name": "a"}, []obj{{"name": "b"}}},
	"ipam/vrfs":                       {obj{"name": "a"}, []obj{{"name": "b"}}},
	"ipam/route-targets":              {obj{"name": "65000:1"}, []obj{{"name": "65000:2"}}},
	"dcim/devices":                    {obj{"name": "a"}, []obj{{"name": "b"}}},
	"virtualization/virtual-machines": {obj{"name": "a"}, []obj{{"name": "b"}}},
	"ipam/aggregates":                 {obj{"prefix": "10.0.0.0/8"}, []obj{{"prefix": "11.0.0.0/8"}}},
	"ipam/asns":                       {obj{"asn": float64(65000)}, []obj{{"asn": float64(65001)}}},
	"dcim/racks": {obj{"site": named("slug", "s"), "name": "r"},
		[]obj{{"site": named("slug", "t"), "name": "r"}, {"site": named("slug", "s"), "name": "q"}}},
	"ipam/prefixes": {obj{"vrf": nil, "prefix": "10.0.0.0/24"},
		[]obj{{"vrf": named("name", "v"), "prefix": "10.0.0.0/24"}, {"vrf": nil, "prefix": "10.0.1.0/24"}}},
	"ipam/ip-addresses": {obj{"vrf": nil, "address": "10.0.0.1/24"},
		[]obj{{"vrf": named("name", "v"), "address": "10.0.0.1/24"}, {"vrf": nil, "address": "10.0.0.2/24"}}},
	"ipam/ip-ranges": {obj{"vrf": nil, "start_address": "10.0.0.1/24", "end_address": "10.0.0.9/24"},
		[]obj{{"vrf": named("name", "v"), "start_address": "10.0.0.1/24", "end_address": "10.0.0.9/24"},
			{"vrf": nil, "start_address": "10.0.0.2/24", "end_address": "10.0.0.9/24"},
			{"vrf": nil, "start_address": "10.0.0.1/24", "end_address": "10.0.0.8/24"}}},
	"ipam/vlans": {obj{"site": named("slug", "s"), "group": named("slug", "g"), "vid": float64(10)},
		[]obj{{"site": nil, "group": named("slug", "g"), "vid": float64(10)},
			{"site": named("slug", "s"), "group": nil, "vid": float64(10)},
			{"site": named("slug", "s"), "group": named("slug", "g"), "vid": float64(11)}}},
	"ipam/vlan-groups": {obj{"scope_type": "dcim.site", "scope": named("slug", "s"), "slug": "g"},
		[]obj{{"scope_type": nil, "slug": "g"}, {"scope_type": "dcim.site", "scope": named("slug", "s"), "slug": "h"}}},
	"dcim/interfaces": {obj{"device": named("name", "d"), "name": "eth0"},
		[]obj{{"device": named("name", "e"), "name": "eth0"}, {"device": named("name", "d"), "name": "eth1"}}},
	"dcim/front-ports": {obj{"device": named("name", "d"), "name": "1"},
		[]obj{{"device": named("name", "e"), "name": "1"}, {"device": named("name", "d"), "name": "2"}}},
	"dcim/rear-ports": {obj{"device": named("name", "d"), "name": "1"},
		[]obj{{"device": named("name", "e"), "name": "1"}, {"device": named("name", "d"), "name": "2"}}},
	"dcim/modules": {obj{"device": named("name", "d"), "module_bay": named("name", "b")},
		[]obj{{"device": named("name", "e"), "module_bay": named("name", "b")}, {"device": named("name", "d"), "module_bay": named("name", "c")}}},
	"virtualization/interfaces": {obj{"virtual_machine": named("name", "v"), "name": "eth0"},
		[]obj{{"virtual_machine": named("name", "w"), "name": "eth0"}, {"virtual_machine": named("name", "v"), "name": "eth1"}}},
	"dcim/mac-addresses": {
		obj{"assigned_object": obj{"virtual_machine": named("name", "v"), "name": "eth0"}, "mac_address": "02:00:00:00:00:01"},
		[]obj{{"assigned_object": obj{"virtual_machine": named("name", "w"), "name": "eth0"}, "mac_address": "02:00:00:00:00:01"},
			{"assigned_object": obj{"virtual_machine": named("name", "v"), "name": "eth1"}, "mac_address": "02:00:00:00:00:01"},
			{"assigned_object": obj{"virtual_machine": named("name", "v"), "name": "eth0"}, "mac_address": "02:00:00:00:00:02"}}},
	"ipam/services": {obj{"parent_object_type": "dcim.device", "parent": named("name", "d"), "name": "ssh"},
		[]obj{{"parent_object_type": "virtualization.virtualmachine", "parent": named("name", "d"), "name": "ssh"},
			{"parent_object_type": "dcim.device", "parent": named("name", "e"), "name": "ssh"},
			{"parent_object_type": "dcim.device", "parent": named("name", "d"), "name": "http"}}},
	"dcim/power-panels": {obj{"site": named("slug", "s"), "name": "p"},
		[]obj{{"site": named("slug", "t"), "name": "p"}, {"site": named("slug", "s"), "name": "q"}}},
	"dcim/power-feeds": {obj{"rack": named("name", "r"), "name": "r-A"},
		[]obj{{"rack": named("name", "q"), "name": "r-A"}, {"rack": named("name", "r"), "name": "r-B"}}},
	"dcim/module-types": {obj{"manufacturer": named("slug", "acme"), "model": "m"},
		[]obj{{"manufacturer": named("slug", "other"), "model": "m"}, {"manufacturer": named("slug", "acme"), "model": "n"}}},
	"dcim/cables": {cableObj(end("dcim.interface", "d", "eth0"), end("dcim.interface", "e", "eth0")),
		[]obj{cableObj(end("dcim.frontport", "d", "eth0"), end("dcim.interface", "e", "eth0")),
			cableObj(end("dcim.interface", "f", "eth0"), end("dcim.interface", "e", "eth0")),
			cableObj(end("dcim.interface", "d", "eth1"), end("dcim.interface", "e", "eth0")),
			cableObj(end("dcim.interface", "d", "eth0"), end("dcim.rearport", "e", "eth0"))}},
}

// end is a cable end as NetBox returns it.
func end(typ, device, port string) obj {
	return obj{"object_type": typ, "object": obj{"device": named("name", device), "name": port}}
}

// cableObj is a cable with one end on each side.
func cableObj(a, b obj) obj {
	return obj{"a_terminations": []interface{}{a}, "b_terminations": []interface{}{b}}
}

// A cable's key is the pair of its ends in either order.
func TestCableKeyIsUnordered(t *testing.T) {
	a, b := end("dcim.interface", "d", "eth0"), end("dcim.frontport", "pp", "1")
	k1, _, err1 := NetBoxKey("dcim/cables", cableObj(a, b))
	k2, _, err2 := NetBoxKey("dcim/cables", cableObj(b, a))
	if err1 != nil || err2 != nil || k1 != k2 || k1 != "dcim.frontport pp[1] <-> dcim.interface d[eth0]" {
		t.Errorf("keys %q, %q (%v, %v)", k1, k2, err1, err2)
	}
}

// Two objects that differ in one part of the key get different keys; the
// table covers every key function.
func TestNetBoxKeysTellObjectsApart(t *testing.T) {
	for kind := range NetBoxKeys {
		pair, ok := keyPairs[kind]
		if !ok {
			t.Errorf("%s: add it to keyPairs", kind)
			continue
		}
		key, _, err := NetBoxKey(kind, pair.base)
		if err != nil || key == "" {
			t.Errorf("%s: key %q, %v", kind, key, err)
		}
		for _, v := range pair.variants {
			if other, _, err := NetBoxKey(kind, v); err != nil || other == key {
				t.Errorf("%s: %v and %v share the key %q (%v)", kind, pair.base, v, key, err)
			}
		}
	}
}

// A key that cannot be read for certain is an error, never an empty part: a
// reference missing from the object, one not nested, an unknown scope.
func TestUnreadableKeysAreErrors(t *testing.T) {
	for kind, o := range map[string]obj{
		"ipam/prefixes":    {"prefix": "10.0.0.0/24"},
		"dcim/interfaces":  {"device": float64(3), "name": "eth0"},
		"ipam/vlan-groups": {"scope_type": "dcim.region", "scope": named("slug", "eu"), "slug": "g"},
		"ipam/services":    {"name": "ssh"},
		"dcim/devices":     {"name": ""},
		"dcim/power-feeds": {"name": "a"},
		"dcim/cables":      cableObj(end("dcim.powerport", "d", "PSU1"), end("dcim.powerfeed", "", "r-A")),
	} {
		if key, _, err := NetBoxKey(kind, o); err == nil {
			t.Errorf("%s %v: key %q, want an error", kind, o, key)
		}
	}
	two := cableObj(end("dcim.interface", "d", "eth0"), end("dcim.interface", "e", "eth0"))
	two["a_terminations"] = append(two["a_terminations"].([]interface{}), end("dcim.interface", "d", "eth1"))
	if key, _, err := NetBoxKey("dcim/cables", two); err == nil {
		t.Errorf("a cable with two ends on a side: key %q, want an error", key)
	}
	if _, ok, _ := NetBoxKey("dcim/console-ports", obj{"name": "a"}); ok {
		t.Error("console ports have a key")
	}
}

func decide(gone []Key, kind string, managed ...client.Object) []string {
	app, ep, _ := strings.Cut(kind, "/")
	d := NewGate(gone, &loader.Dataset{}).Decide(app, ep, managed)
	var out []string
	for _, o := range managed {
		key, why := d(o)
		out = append(out, key+": "+why)
	}
	return out
}

// The gate deletes what a commit removed and keeps, with the reason, what
// no commit removed, a key two managed objects share, a key it cannot read
// and a kind without keys.
func TestGateDecides(t *testing.T) {
	removed := cableObj(end("dcim.interface", "x", "eth9"), end("dcim.interface", "d", "eth0"))
	cableGone, _, _ := NetBoxKey("dcim/cables", removed)
	gone := []Key{{"dcim/devices", "a"}, {"dcim/devices", "dup"}, {"dcim/interfaces", "d\x00eth0"}, {"dcim/cables", cableGone}}
	got := decide(gone, "dcim/devices", client.Object{"name": "a"}, client.Object{"name": "b"},
		client.Object{"name": "dup"}, client.Object{"name": "dup"}, client.Object{"name": 7.5e-1})
	want := []string{"a: ", "b: not removed by a commit; see drift",
		"dup: another managed object has the same key", "dup: another managed object has the same key",
		"0.75: not removed by a commit; see drift"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("devices: %q, want %q", got, want)
	}
	if got := decide(gone, "dcim/interfaces", client.Object{"device": float64(1), "name": "eth0"}); !strings.Contains(got[0], "cannot be read") {
		t.Errorf("unreadable: %q", got)
	}
	if got := decide(gone, "dcim/console-ports", client.Object{"name": "f"}); !strings.Contains(got[0], "no key") {
		t.Errorf("console port: %q", got)
	}
	// A cable goes when a commit removed it (its link, a port or a device at
	// an end); between ends that stay, and a power cable, it stays.
	got = decide(gone, "dcim/cables", client.Object(removed),
		client.Object(cableObj(end("dcim.interface", "x", "eth9"), end("dcim.interface", "d", "eth1"))),
		client.Object(cableObj(end("dcim.powerport", "d", "PSU1"), end("dcim.poweroutlet", "pdu", "1"))))
	want = []string{"dcim.interface d[eth0] <-> dcim.interface x[eth9]: ",
		"dcim.interface d[eth1] <-> dcim.interface x[eth9]: not removed by a commit; see drift",
		": its key cannot be read (an end of type dcim.powerport is no data port)"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("cables: %q, want %q", got, want)
	}
}

// Power panels and feeds and cables are gone when no rack or link declares
// them any more: a panel two racks share stays with one of them, a cable is
// the same cable when an end was renamed, and the type of a patch panel's
// port follows the roles as the sync picks it.
func TestGoneElsewhere(t *testing.T) {
	power := func(feeds ...string) *models.RackPower {
		return &models.RackPower{Panel: "P1", Feeds: feeds, Voltage: 230, Watts: 3000}
	}
	ds := func() *loader.Dataset {
		d := dataset()
		d.Racks = []*models.Rack{{Name: "A01", SiteSlug: "berlin", Power: power("A", "B")}, {Name: "A02", SiteSlug: "berlin", Power: power("A")}}
		d.Devices = append(d.Devices, &models.DeviceConfig{Name: "pp-01", RoleSlug: models.PatchPanelRole,
			RearPorts: []models.RearPortConfig{{Name: "1", Link: &models.LinkConfig{PeerDevice: "pp-02", PeerPort: "1"}}}},
			&models.DeviceConfig{Name: "pp-02", RoleSlug: models.PatchPanelRole},
			&models.DeviceConfig{Name: "leaf", Interfaces: []models.InterfaceConfig{{Name: "e1", Link: &models.LinkConfig{PeerDevice: "pp-02", PeerPort: "2"}}}})
		return d
	}
	gone := func(base, head *loader.Dataset) []string {
		var out []string
		for _, k := range Compare(base, head, nil).Gone {
			if k.Kind != "dcim/devices" && k.Kind != "dcim/interfaces" && k.Kind != "dcim/rear-ports" {
				out = append(out, k.Kind+" "+Display(k.Key))
			}
		}
		sort.Strings(out)
		return out
	}
	head := ds()
	head.Racks[0].Power = nil
	head.Racks[1].Power.Feeds = nil
	device(head, "pp-01").RearPorts = nil
	device(head, "leaf").Interfaces = nil
	want := []string{
		"dcim/cables dcim.frontport pp-02[2] <-> dcim.interface leaf[e1]",
		"dcim/cables dcim.rearport pp-01[1] <-> dcim.rearport pp-02[1]",
		"dcim/power-feeds A01/A01-A", "dcim/power-feeds A01/A01-B", "dcim/power-feeds A02/A02-A",
	}
	if got := gone(ds(), head); !reflect.DeepEqual(got, want) {
		t.Errorf("gone =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	head.Racks[1].Power = nil
	if got := gone(ds(), head); !slices.Contains(got, "dcim/power-panels berlin/P1") {
		t.Errorf("the panel no rack declares is not gone: %q", got)
	}
	renamed := ds()
	renamed.Devices[len(renamed.Devices)-2].Name, renamed.Devices[len(renamed.Devices)-2].RenameFrom = "pp-02b", "pp-02"
	for _, d := range renamed.Devices {
		for _, l := range links(d) {
			if l.PeerDevice == "pp-02" {
				l.PeerDevice = "pp-02b"
			}
		}
	}
	if got := gone(ds(), renamed); len(got) != 0 {
		t.Errorf("a rename removes %q", got)
	}
}

// Gone is Removed by kind and key: a removed device or VM brings every part,
// a part removed from a device that stays comes alone (a link with it); tags
// and moves do not count.
func TestGoneListsRemovedKeys(t *testing.T) {
	base, head := dataset(), dataset()
	head.Devices = head.Devices[:2] // sw-01, srv-01
	head.VMs = nil
	head.Tags = nil
	srv := device(head, "srv-01")
	srv.Interfaces = srv.Interfaces[:1]
	base.VMs[0].Interfaces[0].MACAddress = "02:00:00:00:00:01"
	base.VMs[0].Services = []models.ServiceConfig{{Name: "ssh"}}
	var got []string
	for _, k := range Compare(base, head, nil).Gone {
		got = append(got, k.Kind+" "+Display(k.Key))
	}
	sort.Strings(got)
	want := []string{
		"dcim/cables dcim.interface srv-01[eth1] <-> dcim.interface sw-01[Eth1]",
		"dcim/devices blade-01", "dcim/devices chassis-01", "dcim/devices srv-02",
		"dcim/interfaces srv-01/eth1",
		"dcim/mac-addresses web-01/eth0/02:00:00:00:00:01",
		"ipam/services VM/web-01/ssh",
		"virtualization/interfaces web-01/eth0",
		"virtualization/virtual-machines solo-01", "virtualization/virtual-machines web-01",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("gone =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	moved := dataset()
	device(moved, "srv-01").SiteSlug = "munich"
	if g := Compare(dataset(), moved, nil).Gone; len(g) != 0 {
		t.Errorf("a move is gone: %v", g)
	}
}

// deletions.yaml: a listed object goes while its key matches, stays when the
// key differs; Unmet names each entry no prune reached, and why.
func TestGateDeletesWhatDeletionsYAMLLists(t *testing.T) {
	head := dataset()
	head.Deletions = []*models.Deletion{
		{Kind: "dcim/devices", Key: "old", ID: 1}, {Kind: "dcim/devices", Key: "wrong", ID: 2},
		{Kind: "dcim/devices", Key: "gone", ID: 3}, {Kind: "dcim/devices", Key: "sw-01", ID: 4},
		{Kind: "dcim/devices", Key: "dup", ID: 6}, {Kind: "dcim/devices", Key: "used", ID: 8},
		{Kind: "ipam/vlans", Key: "10", ID: 9},
	}
	managed := []client.Object{{"id": float64(1), "name": "old"}, {"id": float64(2), "name": "other"},
		{"id": float64(5), "name": "loose"}, {"id": float64(6), "name": "dup"}, {"id": float64(7), "name": "dup"}}
	// used (ID 8) is managed but never decided: the prune kept it before
	// asking (reconciled this run, or still referenced).
	gate := NewGate(nil, head)
	d := gate.Decide("dcim", "devices", append(managed, client.Object{"id": float64(8), "name": "used"}))
	var got []string
	for _, o := range managed {
		key, why := d(o)
		got = append(got, key+": "+why)
	}
	want := []string{"old: ", "other: deletions.yaml lists it as wrong: key differs",
		"loose: not removed by a commit; see drift",
		"dup: another managed object has the same key", "dup: another managed object has the same key"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decided %q, want %q", got, want)
	}
	var logged bytes.Buffer
	previous := utils.DefaultOutput()
	utils.SetDefaultOutput(&logged)
	defer utils.SetDefaultOutput(previous)
	gate.Unmet(utils.NewLogger(false))
	out := logged.String()
	for _, want := range []string{
		"dcim/devices gone (ID 3) not deleted: no object of this kind tagged as managed has this ID",
		"dcim/devices sw-01 (ID 4) not deleted: declared again",
		"dcim/devices used (ID 8) not deleted: managed, but not up for deletion this run",
		"ipam/vlans 10 (ID 9) not deleted: its kind was not pruned this run",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Unmet logged %q, want %q", out, want)
		}
	}
	if strings.Contains(out, "(ID 1)") || strings.Contains(out, "(ID 2)") || strings.Contains(out, "(ID 6)") {
		t.Errorf("Unmet logged a reached entry: %q", out)
	}
}

// 15e A7: an address moved from one device to another in one commit is
// removed from the first and declared on the second; a key head still
// declares is never "removed by a commit".
func TestGateKeepsAKeyHeadStillDeclares(t *testing.T) {
	on := func(name string, ips ...models.IPConfig) *models.DeviceConfig {
		return &models.DeviceConfig{Name: name, Interfaces: []models.InterfaceConfig{{Name: "eth0", IPs: ips}}}
	}
	ip := models.IPConfig{Address: "10.0.0.1/24"}
	base := &loader.Dataset{Devices: []*models.DeviceConfig{on("a", ip), on("b")}}
	head := &loader.Dataset{Devices: []*models.DeviceConfig{on("a"), on("b", ip)}}
	gone := Compare(base, head, nil).Gone
	addr := client.Object{"vrf": nil, "address": "10.0.0.1/24"}
	if _, why := NewGate(gone, head).Decide("ipam", "ip-addresses", []client.Object{addr})(addr); why == "" {
		t.Errorf("the address head declares on b is deleted (gone %v)", gone)
	}
}

// An address declared on an interface without a VRF is matched to the one
// tagged address with its host in whatever VRF; removed by a commit, that
// address goes, though its NetBox key names the VRF and Gone does not.
func TestGateRemovesAVRFLessInterfaceAddressInAnyVRF(t *testing.T) {
	on := func(ips ...models.IPConfig) *loader.Dataset {
		return &loader.Dataset{Devices: []*models.DeviceConfig{{Name: "sw-01", Interfaces: []models.InterfaceConfig{{Name: "eth0", IPs: ips}}}}}
	}
	base, head := on(models.IPConfig{Address: "10.0.0.1/24"}), on()
	inLab := client.Object{"id": float64(1), "vrf": obj{"name": "Lab"}, "address": "10.0.0.1/24"}
	decide := func(base *loader.Dataset, managed ...client.Object) string {
		gate := NewGate(Compare(base, head, nil).Gone, head)
		gate.SetBase(base)
		_, why := gate.Decide("ipam", "ip-addresses", managed)(inLab)
		return why
	}
	if why := decide(base, inLab); why != "" {
		t.Errorf("the address removed from sw-01 eth0, in VRF Lab, is kept: %s", why)
	}
	// Another managed address with the host: which one it was is not known.
	global := client.Object{"id": float64(2), "vrf": nil, "address": "10.0.0.1/24"}
	if why := decide(base, inLab, global); why == "" {
		t.Error("an address in VRF Lab is deleted while another managed address has its host")
	}
	// A standalone address without a VRF is the global table's only.
	standalone := &loader.Dataset{IPAddresses: []*models.IPAddress{{Address: "10.0.0.1/24"}}}
	if why := decide(standalone, inLab); why == "" {
		t.Error("removing a global standalone address deletes the one in VRF Lab")
	}
}

// A removed key whose removal the prune did not finish is held, so the base
// stays before the commit that removed it: another managed object has the
// key, the object is still referenced, an ignored file that does not load
// names it, or its kind was not pruned at all.
func TestGateHoldsRemovedKeysItKept(t *testing.T) {
	sw1 := func(id int, site string) client.Object {
		return client.Object{"id": float64(id), "name": "sw1", "site": map[string]interface{}{"slug": site}}
	}
	t.Run("same key twice", func(t *testing.T) {
		g := NewGate([]Key{{"dcim/devices", "sw1"}}, &loader.Dataset{})
		a, b := sw1(1, "a"), sw1(2, "b")
		if _, why := g.Decide("dcim", "devices", []client.Object{a, b})(a); why == "" {
			t.Fatal("deleted although another managed object has the key")
		}
		if held := g.Held(); len(held) != 1 || held[0] != "dcim/devices sw1" {
			t.Errorf("Held() = %v, want sw1", held)
		}
	})
	t.Run("still referenced", func(t *testing.T) {
		g := NewGate([]Key{{"dcim/devices", "sw1"}}, &loader.Dataset{})
		g.Decide("dcim", "devices", nil)
		g.Kept("dcim", "devices", sw1(1, "a"))
		if held := g.Held(); len(held) != 1 {
			t.Errorf("Held() = %v, want sw1", held)
		}
	})
	t.Run("kind not pruned", func(t *testing.T) {
		g := NewGate([]Key{{"ipam/vlans", "a/100"}}, &loader.Dataset{})
		g.Decide("dcim", "devices", nil)
		if held := g.Held(); len(held) != 1 || held[0] != "ipam/vlans a/100" {
			t.Errorf("Held() = %v, want the VLAN", held)
		}
	})
	t.Run("deleted", func(t *testing.T) {
		g := NewGate([]Key{{"dcim/devices", "sw1"}}, &loader.Dataset{})
		a := sw1(1, "a")
		if _, why := g.Decide("dcim", "devices", []client.Object{a})(a); why != "" {
			t.Fatalf("kept: %s", why)
		}
		if held := g.Held(); len(held) != 0 {
			t.Errorf("Held() = %v, want none", held)
		}
	})
	t.Run("named by a broken ignored file", func(t *testing.T) {
		g := NewGate([]Key{{"dcim/devices", "sw1"}, {"dcim/interfaces", "sw2\x00eth0"}, {"dcim/devices", "sw3"}}, &loader.Dataset{})
		g.Mentioned(FileWords("- { name: \"SW1\", interfaces: { eth0: {} }\n- name: sw2\n  nonsense: [\n"))
		a, c := sw1(1, "a"), client.Object{"id": float64(3), "name": "sw3"}
		if _, why := g.Decide("dcim", "devices", []client.Object{a, c})(a); why == "" {
			t.Error("sw1, which the file names, is deleted")
		}
		if _, why := g.Decide("dcim", "devices", []client.Object{a, c})(c); why != "" {
			t.Errorf("sw3, which the file does not name, is kept: %s", why)
		}
		g.Decide("dcim", "interfaces", nil)
		if held := g.Held(); len(held) != 2 {
			t.Errorf("Held() = %v, want sw1 and sw2/eth0", held)
		}
	})
}

// A part the YAML never declared (a port the device type gave the device) of
// a device or VM a commit removed goes with its owner: it is neither deleted
// on its own nor reported as kept. One of an owner that stays is kept.
func TestGateLeavesPartsOfARemovedOwnerToTheOwner(t *testing.T) {
	gone := []Key{{"dcim/devices", "old"}, {"virtualization/virtual-machines", "vm-old"}}
	iface := func(dev, name string) client.Object {
		return client.Object{"device": map[string]interface{}{"name": dev}, "name": name}
	}
	got := decide(gone, "dcim/interfaces", iface("old", "eth0"), iface("stays", "eth0"))
	want := []string{"old/eth0: " + client.PruneWithOwner, "stays/eth0: not removed by a commit; see drift"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("interfaces: %q, want %q", got, want)
	}
	got = decide(gone, "ipam/services", client.Object{"parent_object_type": "virtualization.virtualmachine",
		"parent": map[string]interface{}{"name": "vm-old"}, "name": "ssh"})
	if want := []string{"VM/vm-old/ssh: " + client.PruneWithOwner}; !reflect.DeepEqual(got, want) {
		t.Errorf("service: %q, want %q", got, want)
	}
}

// A power cable has no key. One with an end on a device a commit removed goes
// with it (NetBox would leave it with one end); one between devices that stay
// is kept. deletions.yaml deletes a cable whose key cannot be read by its ID.
func TestGateDecidesKeylessCables(t *testing.T) {
	power := func(dev string) client.Object {
		return client.Object(cableObj(end("dcim.powerport", dev, "PSU1"), end("dcim.poweroutlet", "pdu", "1")))
	}
	gone := []Key{{"dcim/devices", "old"}}
	got := decide(gone, "dcim/cables", power("old"), power("stays"))
	if !strings.HasSuffix(got[0], ": ") || strings.HasSuffix(got[1], ": ") {
		t.Errorf("power cables: %q, want the removed device's deleted and the other kept", got)
	}

	half := client.Object{"id": float64(9), "a_terminations": []interface{}{}, "b_terminations": []interface{}{end("dcim.poweroutlet", "pdu", "2")}}
	head := &loader.Dataset{Deletions: []*models.Deletion{{Kind: "dcim/cables", Key: "#9", ID: 9}}}
	if _, why := NewGate(nil, head).Decide("dcim", "cables", []client.Object{half})(half); why != "" {
		t.Errorf("a cable with one end listed in deletions.yaml by its ID is kept: %q", why)
	}
}

// The parts of a device deleted through deletions.yaml go with it: they are
// neither deleted on their own nor reported as kept.
func TestGateLeavesPartsOfAListedOwnerToTheOwner(t *testing.T) {
	head := &loader.Dataset{Deletions: []*models.Deletion{{Kind: "virtualization/virtual-machines", Key: "vm-old", ID: 4}}}
	iface := client.Object{"virtual_machine": map[string]interface{}{"id": float64(4), "name": "vm-old"}, "name": "eth0"}
	if _, why := NewGate(nil, head).Decide("virtualization", "interfaces", []client.Object{iface})(iface); why != client.PruneWithOwner {
		t.Errorf("interface of a listed VM: %q, want %q", why, client.PruneWithOwner)
	}
}

// An ignored file that does not load holds an address when it names the host
// (a device file names no VRF), and a cable when it names one end; such a
// key is kept with that reason, not as "not removed by a commit".
func TestMentionedHoldsAddressesByHostAndCablesByOneEnd(t *testing.T) {
	cable, _, _ := NetBoxKey("dcim/cables", cableObj(end("dcim.interface", "srv", "idrac"), end("dcim.frontport", "pp", "7")))
	gone := []Key{{ipAddresses, "Mgmt/10.0.0.5/24"}, {"dcim/cables", cable}, {ipAddresses, "10.0.0.6/24"}}
	g := NewGate(gone, &loader.Dataset{})
	g.Mentioned(FileWords("- name: srv\n  interfaces:\n    idrac: { ip: 10.0.0.5/26, link: { via: [pp] } }\n"))
	addr := client.Object{"vrf": map[string]interface{}{"name": "Mgmt"}, "address": "10.0.0.5/24"}
	if _, why := g.Decide("ipam", "ip-addresses", []client.Object{addr})(addr); !strings.Contains(why, "ignored file") {
		t.Errorf("address named by host: %q, want it held with the ignored-file reason", why)
	}
	other := client.Object{"vrf": nil, "address": "10.0.0.6/24"}
	if _, why := g.Decide("ipam", "ip-addresses", []client.Object{other})(other); why != "" {
		t.Errorf("an address the file does not name: %q, want it deleted", why)
	}
	if !slices.Contains(g.Held(), "dcim/cables "+Display(cable)) {
		t.Errorf("held %v, want the cable with one end named", g.Held())
	}
}

// An address assigned to a VM that deletions.yaml lists by its key and ID goes
// with it. With a wrong ID the VM stays, and so its parts are reported kept.
func TestGateListedOwnerMatchesByID(t *testing.T) {
	addr := client.Object{"vrf": nil, "address": "10.9.9.9/24", "assigned_object": map[string]interface{}{
		"virtual_machine": map[string]interface{}{"id": float64(4), "name": "vm-old"}, "name": "eth0"}}
	iface := client.Object{"virtual_machine": map[string]interface{}{"id": float64(4), "name": "vm-old"}, "name": "eth0"}
	for id, want := range map[int]bool{4: true, 5: false} {
		head := &loader.Dataset{Deletions: []*models.Deletion{{Kind: "virtualization/virtual-machines", Key: "vm-old", ID: id}}}
		g := NewGate(nil, head)
		_, whyAddr := g.Decide("ipam", "ip-addresses", []client.Object{addr})(addr)
		_, whyIface := g.Decide("virtualization", "interfaces", []client.Object{iface})(iface)
		if got := whyAddr == client.PruneWithOwner && whyIface == client.PruneWithOwner; got != want {
			t.Errorf("entry ID %d: address %q, interface %q; going with the owner = %v, want %v", id, whyAddr, whyIface, got, want)
		}
	}
}
