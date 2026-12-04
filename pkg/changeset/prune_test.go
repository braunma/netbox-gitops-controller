// SPDX-License-Identifier: Apache-2.0

package changeset

import (
	"bytes"
	"reflect"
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
	} {
		if key, _, err := NetBoxKey(kind, o); err == nil {
			t.Errorf("%s %v: key %q, want an error", kind, o, key)
		}
	}
	if _, ok, _ := NetBoxKey("dcim/power-feeds", obj{"name": "a"}); ok {
		t.Error("power feeds have a key")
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
	gone := []Key{{"dcim/devices", "a"}, {"dcim/devices", "dup"}, {"dcim/interfaces", "d\x00eth0"}, {"dcim/power-feeds", "f"}}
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
	if got := decide(gone, "dcim/power-feeds", client.Object{"name": "f"}); !strings.Contains(got[0], "no key") {
		t.Errorf("power feed: %q", got)
	}
	end := func(dev, name string) []interface{} {
		return []interface{}{obj{"object_type": "dcim.interface", "object": obj{"device": named("name", dev), "name": name}}}
	}
	got = decide(gone, "dcim/cables",
		client.Object{"a_terminations": end("x", "eth9"), "b_terminations": end("d", "eth0")},
		client.Object{"a_terminations": end("x", "eth9"), "b_terminations": end("d", "eth1")},
		client.Object{"a_terminations": []interface{}{obj{"object_type": "dcim.interface", "object_id": float64(4)}}})
	want = []string{"at d/eth0: ", ": no port at its ends was removed by a commit", ": no port at its ends was removed by a commit"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("cables: %q, want %q", got, want)
	}
}

// Gone is Removed by kind and key: a removed device or VM brings every part,
// a part removed from a device that stays comes alone; tags, cables and
// moves do not count.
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
		{Kind: "dcim/devices", Key: "dup", ID: 6},
	}
	managed := []client.Object{{"id": float64(1), "name": "old"}, {"id": float64(2), "name": "other"},
		{"id": float64(5), "name": "loose"}, {"id": float64(6), "name": "dup"}, {"id": float64(7), "name": "dup"}}
	gate := NewGate(nil, head)
	d := gate.Decide("dcim", "devices", managed)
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
	for _, want := range []string{"dcim/devices gone (ID 3) not deleted: already gone", "dcim/devices sw-01 (ID 4) not deleted: declared again"} {
		if !strings.Contains(out, want) {
			t.Errorf("Unmet logged %q, want %q", out, want)
		}
	}
	if strings.Contains(out, "(ID 1)") || strings.Contains(out, "(ID 2)") || strings.Contains(out, "(ID 6)") {
		t.Errorf("Unmet logged a reached entry: %q", out)
	}
}
