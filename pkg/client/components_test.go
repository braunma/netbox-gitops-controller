// SPDX-License-Identifier: Apache-2.0

package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// componentServer is a fake interfaces endpoint that filters by device_id and
// name the way NetBox does, and counts the requests it serves.
type componentServer struct {
	mu      sync.Mutex
	srv     *httptest.Server
	objects []Object
	nextID  int
	lists   []string // query strings of the GET list requests
	writes  []string // "METHOD path"
	failGET bool
}

func newComponentServer(t *testing.T, objects ...Object) (*componentServer, *NetBoxClient) {
	t.Helper()
	cs := &componentServer{objects: objects, nextID: 100}
	cs.srv = httptest.NewServer(http.HandlerFunc(cs.handle))
	t.Cleanup(cs.srv.Close)
	c := newTestClient(cs.srv)
	c.managedTagID = 1
	c.tagManager = NewTagManager(c)
	return cs, c
}

func (cs *componentServer) handle(w http.ResponseWriter, r *http.Request) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")

	if r.Method == "GET" {
		cs.lists = append(cs.lists, r.URL.RawQuery)
		if cs.failGET {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"detail":"nope"}`))
			return
		}
		q := r.URL.Query()
		results := []Object{}
		for _, obj := range cs.objects {
			if d := q.Get("device_id"); d != "" && strconv.Itoa(int(obj["device"].(float64))) != d {
				continue
			}
			if n := q.Get("name"); n != "" && obj["name"] != n {
				continue
			}
			if a := q.Get("address"); a != "" && obj["address"] != a {
				continue
			}
			if sid := q.Get("site_id"); sid != "" {
				// A stored object nests its site; one created through
				// this fake keeps the bare ID it was posted with.
				id, _ := obj["site"].(float64)
				if site, ok := obj["site"].(map[string]interface{}); ok {
					id, _ = site["id"].(float64)
				}
				if strconv.Itoa(int(id)) != sid {
					continue
				}
			}
			results = append(results, obj)
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"results": results, "next": nil})
		return
	}

	cs.writes = append(cs.writes, r.Method+" "+r.URL.Path)
	var body map[string]interface{}
	json.NewDecoder(r.Body).Decode(&body)
	switch r.Method {
	case "POST":
		cs.nextID++
		obj := Object{"id": float64(cs.nextID)}
		for k, v := range body {
			obj[k] = v
		}
		cs.objects = append(cs.objects, obj)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(obj)
	case "PATCH":
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		id, _ := strconv.Atoi(parts[len(parts)-1])
		for _, obj := range cs.objects {
			if int(obj["id"].(float64)) == id {
				for k, v := range body {
					obj[k] = v
				}
				json.NewEncoder(w).Encode(obj)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case "DELETE":
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		id, _ := strconv.Atoi(parts[len(parts)-1])
		kept := cs.objects[:0:0]
		for _, obj := range cs.objects {
			if int(obj["id"].(float64)) != id {
				kept = append(kept, obj)
			}
		}
		cs.objects = kept
		w.WriteHeader(http.StatusNoContent)
	}
}

func (cs *componentServer) counts() (lists, writes int) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return len(cs.lists), len(cs.writes)
}

func (cs *componentServer) add(obj Object) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.objects = append(cs.objects, obj)
}

func iface(id, device int, name, descr string) Object {
	return Object{
		"id": float64(id), "device": float64(device), "name": name, "description": descr,
		"tags": []interface{}{map[string]interface{}{"id": float64(1), "slug": "gitops"}},
	}
}

func ifacePayload(device int, name, descr string) map[string]interface{} {
	return map[string]interface{}{"device": device, "name": name, "description": descr}
}

func ifaceLookup(device int, name string) map[string]interface{} {
	return map[string]interface{}{"device_id": device, "name": name}
}

// The point of the snapshot: one list request answers every component lookup
// of the parent, and an in-sync component costs nothing more.
func TestPreloadAnswersApplyLookups(t *testing.T) {
	cs, c := newComponentServer(t,
		iface(1, 7, "eth0", "a"), iface(2, 7, "eth1", "b"), iface(3, 8, "eth0", "other device"))

	c.PreloadComponents("dcim", "interfaces", "device_id", 7)
	for _, name := range []string{"eth0", "eth1"} {
		descr := map[string]string{"eth0": "a", "eth1": "b"}[name]
		if _, err := c.Apply("dcim", "interfaces", ifaceLookup(7, name), ifacePayload(7, name, descr)); err != nil {
			t.Fatalf("Apply(%s) error = %v", name, err)
		}
	}
	lists, writes := cs.counts()
	if lists != 1 || writes != 0 {
		t.Fatalf("expected 1 list and no writes, got %d list(s) and %d write(s)", lists, writes)
	}
}

// A name missing from the snapshot must never be read as "does not exist":
// something may have created it since. The lookup goes to NetBox, which finds
// it, so nothing is created twice.
func TestPreloadMissFallsBackToNetBox(t *testing.T) {
	cs, c := newComponentServer(t, iface(1, 7, "eth0", "a"))
	c.PreloadComponents("dcim", "interfaces", "device_id", 7)
	cs.add(iface(2, 7, "eth1", "b")) // appears after the snapshot

	if _, err := c.Apply("dcim", "interfaces", ifaceLookup(7, "eth1"), ifacePayload(7, "eth1", "b")); err != nil {
		t.Fatalf("Apply error = %v", err)
	}
	lists, writes := cs.counts()
	if lists != 2 {
		t.Errorf("expected the miss to be looked up live (2 lists), got %d", lists)
	}
	if writes != 0 {
		t.Errorf("expected no write for an object that exists, got %v", cs.writes)
	}
}

// Once the run has changed an object, the snapshot no longer knows what it
// holds; the next lookup of it must be live, so a second Apply diffs against
// the real value and not the one from before the first.
func TestPreloadForgetsObjectsTheRunChanges(t *testing.T) {
	cs, c := newComponentServer(t, iface(1, 7, "eth0", "old"))
	c.PreloadComponents("dcim", "interfaces", "device_id", 7)

	if _, err := c.Apply("dcim", "interfaces", ifaceLookup(7, "eth0"), ifacePayload(7, "eth0", "new")); err != nil {
		t.Fatalf("first Apply error = %v", err)
	}
	// Against the stale snapshot this would PATCH description back to "new"
	// again; against NetBox it is in sync.
	if _, err := c.Apply("dcim", "interfaces", ifaceLookup(7, "eth0"), ifacePayload(7, "eth0", "new")); err != nil {
		t.Fatalf("second Apply error = %v", err)
	}
	lists, writes := cs.counts()
	if writes != 1 {
		t.Errorf("expected exactly one PATCH, got %v", cs.writes)
	}
	if lists != 2 {
		t.Errorf("expected the second lookup to be live (2 lists), got %d", lists)
	}
}

// The snapshot answers only the exact {parent, name} shape and the exact name;
// anything else is NetBox's to decide.
func TestPreloadOnlyAnswersExactLookups(t *testing.T) {
	cs, c := newComponentServer(t, iface(1, 7, "eth0", "a"))
	c.PreloadComponents("dcim", "interfaces", "device_id", 7)

	cases := []map[string]interface{}{
		{"device_id": 7, "name": "ETH0"},              // different case
		{"device_id": 7, "name": "eth0", "type": "x"}, // more keys
		{"device_id": 8, "name": "eth0"},              // other parent
		{"name": "eth0"},                              // no parent
	}
	for _, lookup := range cases {
		if _, err := c.FindComponent("dcim", "interfaces", lookup); err != nil {
			t.Fatalf("FindComponent(%v) error = %v", lookup, err)
		}
	}
	if lists, _ := cs.counts(); lists != 1+len(cases) {
		t.Errorf("expected every non-exact lookup to go live (%d lists), got %d", 1+len(cases), lists)
	}

	objs, err := c.FindComponent("dcim", "interfaces", ifaceLookup(7, "eth0"))
	if err != nil || len(objs) != 1 {
		t.Fatalf("FindComponent(exact) = %v, %v", objs, err)
	}
	if lists, _ := cs.counts(); lists != 1+len(cases) {
		t.Errorf("expected the exact lookup to come from the snapshot")
	}
}

// A failed preload is not an error: the lookups simply go to NetBox.
func TestPreloadFailureFallsBack(t *testing.T) {
	cs, c := newComponentServer(t, iface(1, 7, "eth0", "a"))
	cs.failGET = true
	c.PreloadComponents("dcim", "interfaces", "device_id", 7)
	if _, ok := c.PreloadedComponents("dcim", "interfaces", "device_id", 7); ok {
		t.Fatal("a failed preload must not leave a snapshot behind")
	}
	cs.failGET = false
	if _, err := c.Apply("dcim", "interfaces", ifaceLookup(7, "eth0"), ifacePayload(7, "eth0", "a")); err != nil {
		t.Fatalf("Apply error = %v", err)
	}
	if _, writes := cs.counts(); writes != 0 {
		t.Errorf("expected no writes, got %v", cs.writes)
	}
}

// After release, and for a parent that is only planned (id 0), nothing is
// answered from a snapshot.
func TestPreloadReleaseAndPlannedParent(t *testing.T) {
	cs, c := newComponentServer(t, iface(1, 7, "eth0", "a"))
	c.PreloadComponents("dcim", "interfaces", "device_id", 0)
	if lists, _ := cs.counts(); lists != 0 {
		t.Fatalf("a planned parent must not be listed, got %d list(s)", lists)
	}

	c.PreloadComponents("dcim", "interfaces", "device_id", 7)
	c.ReleaseComponents("dcim", "interfaces", "device_id", 7)
	if _, err := c.FindComponent("dcim", "interfaces", ifaceLookup(7, "eth0")); err != nil {
		t.Fatal(err)
	}
	if lists, _ := cs.counts(); lists != 2 {
		t.Errorf("expected a live lookup after release (2 lists), got %d", lists)
	}
}

func TestForgetPathIgnoresNonDetailPaths(t *testing.T) {
	var ci componentIndex
	ci.put("dcim", "interfaces", "device_id", "7", "name", []Object{iface(1, 7, "eth0", "a")})
	for _, p := range []string{"/api/dcim/interfaces/", "/api/dcim/interfaces/x/", "/other/dcim/interfaces/1/"} {
		ci.forgetPath(p)
	}
	if _, ok := ci.lookup("dcim", "interfaces", ifaceLookup(7, "eth0")); !ok {
		t.Fatal("a non-detail path must not forget anything")
	}
	ci.forgetPath("/api/dcim/interfaces/1/")
	if _, ok := ci.lookup("dcim", "interfaces", ifaceLookup(7, "eth0")); ok {
		t.Fatal("a write to the object's detail path must forget it")
	}
	if all, _ := ci.all("dcim", "interfaces", "device_id", 7); len(all) != 1 {
		t.Fatal("forgetting must not alter the snapshot as taken")
	}
}

// An address filter without a mask matches on the host part in NetBox,
// whatever the mask, so the snapshot must leave it to NetBox. Two objects with
// one address are ambiguous and are left to NetBox as well.
func TestAddressSnapshotOnlyAnswersExactAddresses(t *testing.T) {
	var ci componentIndex
	addr := func(id int, address string) Object { return Object{"id": float64(id), "address": address} }
	ci.put("ipam", "ip-addresses", "vrf_id", "null", "address", []Object{
		addr(1, "10.0.0.1/24"), addr(2, "10.0.0.2/24"), addr(3, "10.0.0.2/24"),
	})
	lookup := func(address string, vrf interface{}) bool {
		_, ok := ci.lookup("ipam", "ip-addresses", map[string]interface{}{"address": address, "vrf_id": vrf})
		return ok
	}
	if !lookup("10.0.0.1/24", "null") {
		t.Error("an exact address in the loaded table must be answered")
	}
	for name, answered := range map[string]bool{
		"no mask":         lookup("10.0.0.1", "null"),
		"other mask":      lookup("10.0.0.1/32", "null"),
		"two objects":     lookup("10.0.0.2/24", "null"),
		"not in snapshot": lookup("10.0.0.9/24", "null"),
		"other table":     lookup("10.0.0.1/24", 5),
	} {
		if answered {
			t.Errorf("%s: must be left to NetBox", name)
		}
	}
}

// A VRF that is only planned in a --dry-run has ID 0: there is nothing to
// list, and NetBox rejects vrf_id=0.
func TestPreloadAddressesSkipsAPlannedVRF(t *testing.T) {
	cs, c := newComponentServer(t)
	c.PreloadAddresses(0)()
	if lists, _ := cs.counts(); lists != 0 {
		t.Errorf("a planned VRF was listed (%d requests)", lists)
	}
}

func dev(id, site int, name string) Object {
	return Object{
		"id": float64(id), "name": name,
		"site": map[string]interface{}{"id": float64(site)},
		"tags": []interface{}{map[string]interface{}{"id": float64(1), "slug": "gitops"}},
	}
}

func findDevice(t *testing.T, c *NetBoxClient, filters map[string]interface{}) []Object {
	t.Helper()
	objs, err := c.FindComponent("dcim", "devices", filters)
	if err != nil {
		t.Fatalf("FindComponent(%v) error = %v", filters, err)
	}
	return objs
}

// One listing answers the device lookups of a run: by name alone, every
// device of that name, and by name and site, the one at that site.
func TestDeviceSnapshotAnswersByNameAndBySite(t *testing.T) {
	cs, c := newComponentServer(t,
		dev(1, 1, "sw1"), dev(2, 1, "sw2"), dev(3, 1, "dup"), dev(4, 2, "dup"))
	defer c.PreloadDevices()()

	if got := findDevice(t, c, map[string]interface{}{"name": "sw1"}); len(got) != 1 || got[0]["id"] != float64(1) {
		t.Errorf("name lookup = %v, want device 1", got)
	}
	if got := findDevice(t, c, map[string]interface{}{"name": "dup"}); len(got) != 2 {
		t.Errorf("name lookup of a name held twice = %v, want both devices", got)
	}
	if got := findDevice(t, c, map[string]interface{}{"name": "dup", "site_id": 2}); len(got) != 1 || got[0]["id"] != float64(4) {
		t.Errorf("name and site lookup = %v, want device 4", got)
	}
	if lists, _ := cs.counts(); lists != 1 {
		t.Fatalf("expected the one listing to answer all three lookups, got %d list(s)", lists)
	}
}

// What the snapshot cannot answer exactly is NetBox's to answer: a name it
// does not hold (never "does not exist"), a name that is not at the site
// asked for, and any other filter.
func TestDeviceSnapshotLeavesTheRestToNetBox(t *testing.T) {
	cs, c := newComponentServer(t, dev(1, 1, "sw1"))
	defer c.PreloadDevices()()

	for i, filters := range []map[string]interface{}{
		{"name": "unknown"},
		{"name": "sw1", "site_id": 2},
		{"serial": "ABC"},
		{"name": "sw1", "tenant_id": 3},
	} {
		findDevice(t, c, filters)
		if lists, _ := cs.counts(); lists != i+2 {
			t.Errorf("lookup %v: expected a live request (%d lists), got %d", filters, i+2, lists)
		}
	}
}

// A name stops being answered once the run writes to a device of that name
// or creates one: the listing may be out of date or incomplete for it.
func TestDeviceSnapshotStopsAnsweringForNamesTheRunTouched(t *testing.T) {
	cs, c := newComponentServer(t, dev(1, 1, "sw1"), dev(2, 1, "sw2"), dev(3, 1, "sw3"))
	release := c.PreloadDevices()

	if err := c.Update("dcim", "devices", 1, map[string]interface{}{"comments": "x"}); err != nil {
		t.Fatalf("Update error = %v", err)
	}
	if _, err := c.Create("dcim", "devices", map[string]interface{}{"name": "sw2", "site": 2}); err != nil {
		t.Fatalf("Create error = %v", err)
	}
	findDevice(t, c, map[string]interface{}{"name": "sw1"})
	findDevice(t, c, map[string]interface{}{"name": "sw2"})
	if lists, _ := cs.counts(); lists != 3 {
		t.Errorf("expected both touched names to be looked up live (3 lists), got %d", lists)
	}
	findDevice(t, c, map[string]interface{}{"name": "sw3"})
	if lists, _ := cs.counts(); lists != 3 {
		t.Errorf("expected the untouched name to be answered from the listing, got %d lists", lists)
	}

	release()
	findDevice(t, c, map[string]interface{}{"name": "sw3"})
	if lists, _ := cs.counts(); lists != 4 {
		t.Errorf("expected a live lookup after release (4 lists), got %d", lists)
	}
}

// A rename gives a device a name the listing may hold for another device at
// another site. NetBox answers that name with both from then on, so the
// listing, which knows only the one, must stop answering for it; otherwise a
// cable or a child aimed at the renamed device lands on its namesake.
func TestDeviceSnapshotStopsAnsweringForANameADeviceIsRenamedTo(t *testing.T) {
	cs, c := newComponentServer(t, dev(1, 1, "new"), dev(2, 2, "old"))
	defer c.PreloadDevices()()

	if err := c.Update("dcim", "devices", 2, map[string]interface{}{"name": "new"}); err != nil {
		t.Fatalf("Update error = %v", err)
	}
	got := findDevice(t, c, map[string]interface{}{"name": "new"})
	if len(got) != 2 {
		t.Errorf("lookup of the name after the rename = %d device(s), want the 2 NetBox holds", len(got))
	}
	if got := findDevice(t, c, map[string]interface{}{"name": "new", "site_id": 2}); len(got) != 1 || got[0]["id"] != float64(2) {
		t.Errorf("name and site lookup after the rename = %v, want the renamed device 2", got)
	}
	if lists, _ := cs.counts(); lists != 3 {
		t.Errorf("expected both lookups to be live after the rename (3 lists), got %d", lists)
	}
}

// A deleted device must not be found in the listing afterwards, and a write
// that fails leaves it unknown what NetBox holds: both are looked up live.
func TestDeviceSnapshotStopsAnsweringAfterADeleteOrAFailedWrite(t *testing.T) {
	cs, c := newComponentServer(t, dev(1, 1, "gone"), dev(2, 1, "broken"), dev(3, 1, "kept"))
	defer c.PreloadDevices()()

	if err := c.Delete("dcim", "devices", 1); err != nil {
		t.Fatalf("Delete error = %v", err)
	}
	if got := findDevice(t, c, map[string]interface{}{"name": "gone"}); len(got) != 0 {
		t.Errorf("lookup of a deleted device = %v, want nothing", got)
	}
	// Device 99 does not exist: the PATCH fails with 404.
	if err := c.Update("dcim", "devices", 99, map[string]interface{}{"name": "broken"}); err == nil {
		t.Fatalf("expected the update of a missing device to fail")
	}
	findDevice(t, c, map[string]interface{}{"name": "broken"})
	if lists, _ := cs.counts(); lists != 3 {
		t.Errorf("expected the deleted and the failed name to be looked up live (3 lists), got %d", lists)
	}
	findDevice(t, c, map[string]interface{}{"name": "kept"})
	if lists, _ := cs.counts(); lists != 3 {
		t.Errorf("expected the untouched device to be answered from the listing, got %d lists", lists)
	}
}

// Apply looks a device up by name and site. From the listing it must reach
// the same verdicts as from NetBox: in sync costs nothing, a difference is
// one PATCH, and a second Apply after that PATCH diffs against NetBox.
func TestApplyUsesTheDeviceSnapshot(t *testing.T) {
	a, b := dev(1, 1, "sw1"), dev(2, 1, "sw2")
	a["comments"], b["comments"] = "same", "old"
	cs, c := newComponentServer(t, a, b, dev(3, 2, "sw1"))
	defer c.PreloadDevices()()

	apply := func(name, comments string) {
		t.Helper()
		lookup := map[string]interface{}{"name": name, "site_id": 1}
		payload := map[string]interface{}{"name": name, "site": 1, "comments": comments}
		if _, err := c.Apply("dcim", "devices", lookup, payload); err != nil {
			t.Fatalf("Apply(%s) error = %v", name, err)
		}
	}
	apply("sw1", "same")
	if lists, writes := cs.counts(); lists != 1 || writes != 0 {
		t.Fatalf("in sync: expected no request beyond the listing, got %d list(s), %v", lists, cs.writes)
	}
	apply("sw2", "new")
	if lists, writes := cs.counts(); lists != 1 || writes != 1 {
		t.Fatalf("changed: expected one PATCH and no lookup, got %d list(s), %v", lists, cs.writes)
	}
	apply("sw2", "new")
	if lists, writes := cs.counts(); lists != 2 || writes != 1 {
		t.Fatalf("after the PATCH: expected a live lookup and no second write, got %d list(s), %v", lists, cs.writes)
	}
	// A device the listing does not hold is created once, not twice.
	apply("sw9", "x")
	apply("sw9", "x")
	if _, writes := cs.counts(); writes != 2 {
		t.Fatalf("new device: expected exactly one POST, got %v", cs.writes)
	}
}

// Two objects with the same address in one routing table (anycast, or a VRF
// that does not enforce uniqueness): once the run has written to one, the
// snapshot must not answer with the other alone.
func TestAddressSnapshotStopsAnsweringForAnAddressTheRunTouched(t *testing.T) {
	addr := func(id int, address string) Object {
		return Object{"id": float64(id), "address": address, "vrf": map[string]interface{}{"id": float64(5)}}
	}
	cs, c := newComponentServer(t, addr(1, "10.0.0.1/24"), addr(2, "10.0.0.2/24"))
	defer c.PreloadAddresses(5)()
	lookup := func(a string) map[string]interface{} { return map[string]interface{}{"address": a, "vrf_id": 5} }

	// A second object takes an address the snapshot holds once.
	if _, err := c.Create("ipam", "ip-addresses", map[string]interface{}{"address": "10.0.0.1/24", "vrf": 5}); err != nil {
		t.Fatalf("Create error = %v", err)
	}
	got, err := c.FindComponent("ipam", "ip-addresses", lookup("10.0.0.1/24"))
	if err != nil || len(got) != 2 {
		t.Errorf("lookup after a second object took the address = %d object(s) (err %v), want the 2 NetBox holds", len(got), err)
	}
	// An object is re-addressed onto one the snapshot holds once.
	if err := c.Update("ipam", "ip-addresses", 1, map[string]interface{}{"address": "10.0.0.2/24"}); err != nil {
		t.Fatalf("Update error = %v", err)
	}
	got, err = c.FindComponent("ipam", "ip-addresses", lookup("10.0.0.2/24"))
	if err != nil || len(got) != 2 {
		t.Errorf("lookup after an object moved onto the address = %d object(s) (err %v), want the 2 NetBox holds", len(got), err)
	}
	if lists, _ := cs.counts(); lists != 3 {
		t.Errorf("expected both lookups to be live (3 lists), got %d", lists)
	}
}

// A device matched by ID is answered from the listing until the run writes
// to it; after that NetBox answers.
func TestDeviceSnapshotAnswersByIDUntilWritten(t *testing.T) {
	cs, c := newComponentServer(t, dev(1, 1, "sw1"), dev(2, 1, "sw2"))
	defer c.PreloadDevices()()

	if got := findDevice(t, c, map[string]interface{}{"id": 2}); len(got) != 1 || got[0]["id"] != float64(2) {
		t.Errorf("id lookup = %v, want device 2", got)
	}
	if lists, _ := cs.counts(); lists != 1 {
		t.Fatalf("expected the listing to answer the id lookup, got %d list(s)", lists)
	}
	if err := c.Update("dcim", "devices", 2, map[string]interface{}{"comments": "x"}); err != nil {
		t.Fatalf("Update error = %v", err)
	}
	findDevice(t, c, map[string]interface{}{"id": 2})
	findDevice(t, c, map[string]interface{}{"id": 9})
	findDevice(t, c, map[string]interface{}{"id": 1, "site_id": 1})
	if lists, _ := cs.counts(); lists != 4 {
		t.Errorf("expected a written, an unknown and a filtered id lookup to be live (4 lists), got %d", lists)
	}
}
