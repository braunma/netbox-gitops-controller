// SPDX-License-Identifier: Apache-2.0

package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// storeServer is a fake NetBox for one kind of object that filters by
// device_id (any of several), name, address, site_id and id the way NetBox
// does, pages its listings, and counts the requests it serves.
type storeServer struct {
	mu       sync.Mutex
	srv      *httptest.Server
	objects  []Object
	nextID   int
	pageSize int
	lists    []string // query strings of the GET list requests
	writes   []string // "METHOD path"
	failGET  bool
	failPage int // fail the listing page of this number (from 1)
}

func newStoreServer(t *testing.T, objects ...Object) (*storeServer, *NetBoxClient) {
	t.Helper()
	cs := &storeServer{objects: objects, nextID: 100}
	cs.srv = httptest.NewServer(http.HandlerFunc(cs.handle))
	t.Cleanup(cs.srv.Close)
	c := newTestClient(cs.srv)
	c.managedTagID = 1
	c.tagManager = NewTagManager(c)
	return cs, c
}

func ref(obj Object, field string) string {
	switch v := obj[field].(type) {
	case float64:
		return strconv.Itoa(int(v))
	case int:
		return strconv.Itoa(v)
	case map[string]interface{}:
		return strconv.Itoa(int(v["id"].(float64)))
	}
	return "null"
}

func (cs *storeServer) handle(w http.ResponseWriter, r *http.Request) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Method == "GET" {
		cs.lists = append(cs.lists, r.URL.RawQuery)
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		if page == 0 {
			page = 1
		}
		if cs.failGET || page == cs.failPage {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"detail":"nope"}`))
			return
		}
		any := func(field, have string) bool {
			values, ok := q[field]
			if !ok {
				return true
			}
			for _, v := range values {
				if v == have {
					return true
				}
			}
			return false
		}
		results := []Object{}
		for _, obj := range cs.objects {
			name, _ := obj["name"].(string)
			address, _ := obj["address"].(string)
			host, _, _ := hostOf(address)
			if any("device_id", ref(obj, "device")) && any("name", name) && (any("address", address) || any("address", host)) &&
				any("site_id", ref(obj, "site")) && any("id", ref(obj, "id")) {
				results = append(results, obj)
			}
		}
		var next interface{}
		if cs.pageSize > 0 {
			start := (page - 1) * cs.pageSize
			end := min(start+cs.pageSize, len(results))
			if end < len(results) {
				next = fmt.Sprintf("%s%s?%s&page=%d", cs.srv.URL, r.URL.Path, r.URL.RawQuery, page+1)
			}
			results = results[min(start, len(results)):end]
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"results": results, "next": next})
		return
	}
	cs.writes = append(cs.writes, r.Method+" "+r.URL.Path)
	var body map[string]interface{}
	json.NewDecoder(r.Body).Decode(&body)
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	id, _ := strconv.Atoi(parts[len(parts)-1])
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

func (cs *storeServer) counts() (lists, writes int) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return len(cs.lists), len(cs.writes)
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

func find(t *testing.T, c *NetBoxClient, endpoint string, filters map[string]interface{}) []Object {
	t.Helper()
	app := "dcim"
	if endpoint == "ip-addresses" {
		app = "ipam"
	}
	objs, err := c.Filter(app, endpoint, filters)
	if err != nil {
		t.Fatalf("Filter(%v) error = %v", filters, err)
	}
	return objs
}

// requireLists fails unless the server has served want list requests.
func (cs *storeServer) requireLists(t *testing.T, want int, why string) {
	t.Helper()
	if lists, _ := cs.counts(); lists != want {
		t.Errorf("%s: %d list request(s), want %d: %v", why, lists, want, cs.lists)
	}
}

// One chunked listing answers every lookup of the parents it covers, a
// present component and an absent one alike; an in-sync component costs
// nothing more, and a new one is created without a lookup.
func TestStoreAnswersFromACompleteScope(t *testing.T) {
	cs, c := newStoreServer(t, iface(1, 7, "eth0", "a"), iface(2, 7, "eth1", "b"), iface(3, 8, "eth0", "c"))
	c.Load("dcim", "interfaces", "device_id", 7, 8)
	cs.requireLists(t, 1, "one chunk")
	for _, l := range []struct {
		device int
		name   string
		want   int
	}{{7, "eth0", 1}, {7, "eth1", 1}, {8, "eth0", 1}, {8, "eth1", 0}} {
		if got := find(t, c, "interfaces", ifaceLookup(l.device, l.name)); len(got) != l.want {
			t.Errorf("lookup %d/%s = %v, want %d object(s)", l.device, l.name, got, l.want)
		}
	}
	if got := find(t, c, "interfaces", map[string]interface{}{"device_id": []int{7, 8}}); len(got) != 3 {
		t.Errorf("lookup of both parents = %d objects, want 3", len(got))
	}
	// Loading what is stored lists nothing again.
	c.Load("dcim", "interfaces", "device_id", 7)
	cs.requireLists(t, 1, "a stored parent is not listed again")
	if _, err := c.Apply("dcim", "interfaces", ifaceLookup(7, "eth0"), ifacePayload(7, "eth0", "a")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Apply("dcim", "interfaces", ifaceLookup(8, "eth9"), ifacePayload(8, "eth9", "new")); err != nil {
		t.Fatal(err)
	}
	cs.requireLists(t, 1, "lookups answered from the scope")
	if _, writes := cs.counts(); writes != 1 {
		t.Errorf("writes = %v, want the one create", cs.writes)
	}
}

// What the scope does not decide goes to NetBox: another parent, no parent,
// a filter on a field the store does not compare, another spelling.
func TestStoreLeavesAnIncompleteScopeToNetBox(t *testing.T) {
	cs, c := newStoreServer(t, iface(1, 7, "eth0", "a"))
	c.Load("dcim", "interfaces", "device_id", 7)
	for _, filters := range []map[string]interface{}{
		{"device_id": 8, "name": "eth0"},
		{"device_id": []int{7, 8}},
		{"name": "eth0"},
		{"device_id": 7, "name": "eth0", "type": "x"},
		{"device_id": 7, "q": "eth"},
	} {
		find(t, c, "interfaces", filters)
	}
	cs.requireLists(t, 6, "every undecided lookup is live")
	if got := find(t, c, "interfaces", ifaceLookup(7, "ETH0")); len(got) != 0 {
		t.Errorf("another case = %v, want none: NetBox compares names exactly", got)
	}
	cs.requireLists(t, 6, "an exact name is decided")
	// A planned parent (id 0) is never listed.
	c.Load("dcim", "interfaces", "device_id", 0)
	cs.requireLists(t, 6, "planned parent")
}

// A scope is stored only when every page arrived: a listing of two pages is
// stored whole, one whose second page failed is not stored at all.
func TestStoreKeepsOnlyListingsWithEveryPage(t *testing.T) {
	cs, c := newStoreServer(t, iface(1, 7, "eth0", "a"), iface(2, 7, "eth1", "b"), iface(3, 7, "eth2", "c"))
	c.pageSize = 2
	cs.pageSize = 2
	c.Load("dcim", "interfaces", "device_id", 7)
	cs.requireLists(t, 2, "two pages")
	if got := find(t, c, "interfaces", ifaceLookup(7, "eth2")); len(got) != 1 {
		t.Errorf("object of the second page = %v, want it", got)
	}
	if got, ok := c.Listed("dcim", "interfaces", "device_id", 7); !ok || len(got) != 3 {
		t.Errorf("Listed = %d objects, %v; want 3", len(got), ok)
	}
	cs.requireLists(t, 2, "answered from both pages")

	cs, c = newStoreServer(t, iface(1, 7, "eth0", "a"), iface(2, 7, "eth1", "b"), iface(3, 7, "eth2", "c"))
	c.pageSize = 2
	cs.pageSize = 2
	cs.failPage = 2
	c.Load("dcim", "interfaces", "device_id", 7)
	if _, ok := c.Listed("dcim", "interfaces", "device_id", 7); ok {
		t.Fatal("a listing whose second page failed was stored")
	}
	cs.failPage = 0
	if got := find(t, c, "interfaces", ifaceLookup(7, "eth2")); len(got) != 1 {
		t.Errorf("lookup after the failed listing = %v, want NetBox's answer", got)
	}
	cs.requireLists(t, 3, "the lookup after a failed listing is live")
}

// A failed listing is not an error: lookups go to NetBox.
func TestStoreFailedListingFallsBack(t *testing.T) {
	cs, c := newStoreServer(t, iface(1, 7, "eth0", "a"))
	cs.failGET = true
	c.Load("dcim", "interfaces", "device_id", 7)
	cs.failGET = false
	if _, err := c.Apply("dcim", "interfaces", ifaceLookup(7, "eth0"), ifacePayload(7, "eth0", "a")); err != nil {
		t.Fatal(err)
	}
	if _, writes := cs.counts(); writes != 0 {
		t.Errorf("writes = %v, want none", cs.writes)
	}
}

// Writes keep the store true: an updated object is read from NetBox again; a
// created or renamed name, and the name of a deleted object, are NetBox's to
// answer; a listing an object may have entered answers only by name.
func TestStoreWritesInvalidate(t *testing.T) {
	cs, c := newStoreServer(t, iface(1, 7, "eth0", "old"), iface(2, 7, "eth1", "b"), iface(3, 7, "eth2", "c"),
		iface(4, 8, "eth0", "d"))
	c.Load("dcim", "interfaces", "device_id", 7, 8)

	// Update: the second Apply diffs against NetBox, not the listing.
	for i := 0; i < 2; i++ {
		if _, err := c.Apply("dcim", "interfaces", ifaceLookup(7, "eth0"), ifacePayload(7, "eth0", "new")); err != nil {
			t.Fatal(err)
		}
	}
	if _, writes := cs.counts(); writes != 1 {
		t.Errorf("writes = %v, want one PATCH", cs.writes)
	}
	cs.requireLists(t, 2, "the updated object is looked up live")
	if got := find(t, c, "interfaces", map[string]interface{}{"id": 1}); len(got) != 1 || got[0]["description"] != "new" {
		t.Errorf("id lookup after the update = %v, want NetBox's object", got)
	}
	cs.requireLists(t, 2, "the updated object, as read again, answers by ID")

	// Create: the new name is live, the scope no longer answers a listing.
	if _, err := c.Create("dcim", "interfaces", ifacePayload(7, "eth9", "x")); err != nil {
		t.Fatal(err)
	}
	if got := find(t, c, "interfaces", ifaceLookup(7, "eth9")); len(got) != 1 {
		t.Errorf("created name = %v, want NetBox's object", got)
	}
	if got := find(t, c, "interfaces", map[string]interface{}{"device_id": 7}); len(got) != 4 {
		t.Errorf("listing after a create = %d objects, want the 4 NetBox holds", len(got))
	}
	cs.requireLists(t, 4, "a created name and a grown listing are live")
	find(t, c, "interfaces", ifaceLookup(7, "eth1"))
	cs.requireLists(t, 4, "an untouched name is still answered")

	// Rename: both names are NetBox's from then on.
	if err := c.Update("dcim", "interfaces", 2, map[string]interface{}{"name": "eth5"}); err != nil {
		t.Fatal(err)
	}
	find(t, c, "interfaces", ifaceLookup(7, "eth1"))
	find(t, c, "interfaces", ifaceLookup(7, "eth5"))
	cs.requireLists(t, 6, "old and new name of a renamed object are live")

	// Move between parents: the object leaves 7 and enters 8 under its name.
	if err := c.Update("dcim", "interfaces", 3, map[string]interface{}{"device": 8}); err != nil {
		t.Fatal(err)
	}
	if got := find(t, c, "interfaces", ifaceLookup(8, "eth2")); len(got) != 1 {
		t.Errorf("moved object at its new parent = %v, want it", got)
	}
	if got := find(t, c, "interfaces", map[string]interface{}{"device_id": 8}); len(got) != 2 {
		t.Errorf("new parent after the move = %d objects, want 2", len(got))
	}
	cs.requireLists(t, 8, "a moved object's name and its new parent's listing are live")

	// Delete: the name is NetBox's, and NetBox has none.
	if err := c.Delete("dcim", "interfaces", 4); err != nil {
		t.Fatal(err)
	}
	if got := find(t, c, "interfaces", ifaceLookup(8, "eth0")); len(got) != 0 {
		t.Errorf("deleted object = %v, want none", got)
	}
	cs.requireLists(t, 9, "a deleted name is live")
}

// A write that fails still drops what it touched: NetBox may hold either.
func TestStoreFailedWriteInvalidates(t *testing.T) {
	cs, c := newStoreServer(t, dev(1, 1, "sw1"), dev(2, 1, "sw2"))
	c.Load("dcim", "devices", "")
	if err := c.Update("dcim", "devices", 99, map[string]interface{}{"name": "sw2"}); err == nil {
		t.Fatal("expected the update of a missing device to fail")
	}
	find(t, c, "devices", map[string]interface{}{"name": "sw2"})
	find(t, c, "devices", map[string]interface{}{"name": "sw1"})
	cs.requireLists(t, 2, "only the name the failed write carried is live")
}

// Installing a module adds components to its device behind the client's
// back; deleting a parent removes its children. Both drop what they change.
func TestStoreSideEffectsInvalidate(t *testing.T) {
	cs, c := newStoreServer(t, iface(1, 7, "eth0", "a"), iface(2, 8, "eth0", "b"))
	c.Load("dcim", "interfaces", "device_id", 7, 8)
	if _, err := c.Create("dcim", "modules", map[string]interface{}{"device": 7, "module_bay": 3, "module_type": 4}); err != nil {
		t.Fatal(err)
	}
	find(t, c, "interfaces", ifaceLookup(7, "eth1"))
	cs.requireLists(t, 2, "the device the module went into is live")
	find(t, c, "interfaces", ifaceLookup(8, "eth1"))
	cs.requireLists(t, 2, "another device is still answered")

	if err := c.Delete("dcim", "devices", 8); err != nil {
		t.Fatal(err)
	}
	find(t, c, "interfaces", ifaceLookup(8, "eth0"))
	cs.requireLists(t, 3, "the interfaces of a deleted device are live")
}

// Two objects in the store are two objects: Apply raises its ambiguity error
// without asking NetBox.
func TestStoreAmbiguityStaysAnError(t *testing.T) {
	cs, c := newStoreServer(t, dev(1, 1, "dup"), dev(2, 2, "dup"))
	c.Load("dcim", "devices", "")
	_, err := c.Apply("dcim", "devices", map[string]interface{}{"name": "dup"}, map[string]interface{}{"name": "dup"})
	if err == nil || !strings.Contains(err.Error(), "2 objects match the lookup") {
		t.Fatalf("Apply error = %v, want the ambiguity error", err)
	}
	if got := find(t, c, "devices", map[string]interface{}{"name": "dup", "site_id": 2}); len(got) != 1 {
		t.Errorf("name and site = %v, want one", got)
	}
	cs.requireLists(t, 1, "answered from the listing")
	if _, writes := cs.counts(); writes != 0 {
		t.Errorf("writes = %v, want none", cs.writes)
	}
}

// An address filter with a mask compares the whole address, one without the
// host; both in any spelling of it.
func TestStoreDecidesAddresses(t *testing.T) {
	addr := func(id int, address string) Object {
		return Object{"id": float64(id), "address": address, "vrf": map[string]interface{}{"id": float64(5)}}
	}
	cs, c := newStoreServer(t, addr(1, "10.0.0.1/24"), addr(2, "2001:db8::1/64"))
	c.Load("ipam", "ip-addresses", "vrf_id", 5)
	for _, l := range []struct {
		address string
		want    int
	}{{"10.0.0.1/24", 1}, {"10.0.0.1", 1}, {"10.0.0.1/32", 0}, {"2001:0db8::0001/64", 1}, {"10.0.0.9", 0}} {
		got := find(t, c, "ip-addresses", map[string]interface{}{"address": l.address, "vrf_id": 5})
		if len(got) != l.want {
			t.Errorf("address %s = %v, want %d", l.address, got, l.want)
		}
	}
	if got := find(t, c, "ip-addresses", map[string]interface{}{"id": 2}); len(got) != 1 {
		t.Errorf("id lookup = %v", got)
	}
	cs.requireLists(t, 1, "addresses decided by the store")
	find(t, c, "ip-addresses", map[string]interface{}{"address": "not-an-address", "vrf_id": 5})
	cs.requireLists(t, 2, "an address the store cannot parse is live")
	// A VRF only planned in a --dry-run has ID 0: nothing to list.
	c.Load("ipam", "ip-addresses", "vrf_id", 0)
	cs.requireLists(t, 2, "planned VRF")
}

// Objects a live lookup returned answer lookups by their ID until the run
// writes to them.
func TestStoreAnswersByIDWhatALookupRead(t *testing.T) {
	cs, c := newStoreServer(t, dev(1, 1, "sw1"), dev(2, 1, "sw2"))
	find(t, c, "devices", map[string]interface{}{"name": "sw2"})
	if got := find(t, c, "devices", map[string]interface{}{"id": 2}); len(got) != 1 {
		t.Errorf("id lookup = %v", got)
	}
	cs.requireLists(t, 1, "id answered from what the lookup read")
	find(t, c, "devices", map[string]interface{}{"id": 1})
	cs.requireLists(t, 2, "an object no lookup read is live")
	if err := c.Update("dcim", "devices", 2, map[string]interface{}{"comments": "x"}); err != nil {
		t.Fatal(err)
	}
	find(t, c, "devices", map[string]interface{}{"id": 2})
	cs.requireLists(t, 3, "a written object is live")
}

func dev(id, site int, name string) Object {
	return Object{
		"id": float64(id), "name": name,
		"site": map[string]interface{}{"id": float64(site)},
		"tags": []interface{}{map[string]interface{}{"id": float64(1), "slug": "gitops"}},
	}
}

// Concurrent reads, loads and writes are safe (run with -race).
func TestStoreConcurrentReadsAndWrites(t *testing.T) {
	_, c := newStoreServer(t, iface(1, 7, "eth0", "a"), iface(2, 8, "eth0", "b"))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c.Load("dcim", "interfaces", "device_id", 7+i%2)
			c.Filter("dcim", "interfaces", ifaceLookup(7, "eth0"))
			// The store's side of a write; the client's recorder is not
			// written from several goroutines.
			c.reads().wrote("PATCH", fmt.Sprintf("/api/dcim/interfaces/%d/", 1+i%2), map[string]interface{}{"name": fmt.Sprint(i)})
			c.reads().wrote("POST", "/api/dcim/modules/", map[string]interface{}{"device": 7})
			c.Listed("dcim", "interfaces", "device_id", 8)
			c.Cache().Register("sites", i, "s")
			c.Cache().GetGlobalID("sites", "s")
		}(i)
	}
	wg.Wait()
}

// A kind LoadGlobal listed whole answers lookups by name and ID from that
// listing; a name it does not hold is looked up in NetBox, which may have
// gained the object since the run started.
func TestStoreAnswersGlobalKindsFromTheirListing(t *testing.T) {
	cs, c := newStoreServer(t, Object{"id": float64(3), "name": "Leaf", "slug": "leaf"})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatal(err)
	}
	listed, _ := cs.counts()
	if got := find(t, c, "device-roles", map[string]interface{}{"name": "Leaf"}); len(got) != 1 {
		t.Errorf("name lookup = %v", got)
	}
	if got := find(t, c, "device-roles", map[string]interface{}{"id": 3}); len(got) != 1 {
		t.Errorf("id lookup = %v", got)
	}
	cs.requireLists(t, listed, "answered from the listing")
	find(t, c, "device-roles", map[string]interface{}{"name": "Spine"})
	cs.requireLists(t, listed+1, "a miss is looked up")
}

// Load lists in chunks of ListChunk values, skips IDs of planned objects (0)
// and of no object (-1), lists a stored value only once and one written to
// since again.
func TestStoreLoadListsInChunks(t *testing.T) {
	var objs []Object
	ids := []int{0, -1}
	for d := 1; d <= 2*ListChunk+1; d++ {
		objs = append(objs, iface(d, d, "eth0", "a"))
		ids = append(ids, d)
	}
	cs, c := newStoreServer(t, objs...)
	c.Load("dcim", "interfaces", "device_id", ids)
	cs.requireLists(t, 3, "three chunks for 101 devices")
	for _, q := range cs.lists {
		if strings.Contains(q, "device_id=0&") || strings.Contains(q, "device_id=-1") {
			t.Errorf("listed a planned or absent parent: %s", q)
		}
	}
	c.Load("dcim", "interfaces", "device_id", ids)
	cs.requireLists(t, 3, "stored parents are not listed again")
	if err := c.Update("dcim", "interfaces", 5, map[string]interface{}{"description": "b"}); err != nil {
		t.Fatal(err)
	}
	c.Load("dcim", "interfaces", "device_id", ids)
	cs.requireLists(t, 4, "the parent of the written interface is listed again, alone")
	if got := cs.lists[3]; !strings.Contains(got, "device_id=5") || strings.Count(got, "device_id=") != 1 {
		t.Errorf("relisting = %s, want device 5 alone", got)
	}
}

func ipAddr(id int, address string, vrf int) Object {
	obj := Object{"id": float64(id), "address": address, "vrf": nil}
	if vrf != 0 {
		obj["vrf"] = map[string]interface{}{"id": float64(vrf)}
	}
	return obj
}

// A chunk of hosts is a complete scope for the lookup of a host in every
// VRF: two addresses of one host in different VRFs are both in it, and a
// listed host without an address is absent.
func TestStoreAnswersAddressesByHost(t *testing.T) {
	cs, c := newStoreServer(t, ipAddr(1, "10.0.0.1/24", 0), ipAddr(2, "10.0.0.1/24", 5), ipAddr(3, "10.0.0.2/32", 0))
	c.Load("ipam", "ip-addresses", "address", []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"})
	cs.requireLists(t, 1, "one host chunk")
	for host, want := range map[string]int{"10.0.0.1": 2, "10.0.0.2": 1, "10.0.0.3": 0} {
		if got := find(t, c, "ip-addresses", map[string]interface{}{"address": host}); len(got) != want {
			t.Errorf("host %s = %v, want %d address(es)", host, got, want)
		}
	}
	cs.requireLists(t, 1, "hosts answered from the chunk")
	find(t, c, "ip-addresses", map[string]interface{}{"address": "10.0.0.4"})
	cs.requireLists(t, 2, "a host not listed is looked up")
}

// A host chunk whose listing failed, or lost a page, stores nothing: its
// hosts are looked up one by one.
func TestStoreFailedHostChunkFallsBack(t *testing.T) {
	cs, c := newStoreServer(t, ipAddr(1, "10.0.0.1/24", 0), ipAddr(2, "10.0.0.2/24", 0))
	cs.pageSize, cs.failPage = 1, 2
	c.Load("ipam", "ip-addresses", "address", []string{"10.0.0.1", "10.0.0.2"})
	cs.requireLists(t, 2, "first page, failed second page")
	cs.failPage = 0
	if got := find(t, c, "ip-addresses", map[string]interface{}{"address": "10.0.0.2"}); len(got) != 1 {
		t.Errorf("host after a cut listing = %v, want its address", got)
	}
	cs.requireLists(t, 3, "a host of a cut chunk is looked up")
	cs.failGET = true
	c.Load("ipam", "ip-addresses", "address", []string{"10.0.0.5", "10.0.0.6"})
	cs.failGET = false
	find(t, c, "ip-addresses", map[string]interface{}{"address": "10.0.0.5"})
	cs.requireLists(t, 5, "a host of a failed chunk is looked up")
}

// An address given another host leaves its old host and enters the new one,
// an address given another VRF is read again: both go to NetBox, the
// untouched host stays answered.
func TestStoreAddressWritesKeepHostScopesTrue(t *testing.T) {
	cs, c := newStoreServer(t, ipAddr(1, "10.0.0.1/24", 0), ipAddr(2, "10.0.0.2/24", 0))
	c.Load("ipam", "ip-addresses", "address", []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"})
	if err := c.Update("ipam", "ip-addresses", 1, map[string]interface{}{"address": "10.0.0.3/24"}); err != nil {
		t.Fatal(err)
	}
	listed, _ := cs.counts()
	for host, want := range map[string]int{"10.0.0.1": 0, "10.0.0.3": 1, "10.0.0.2": 1} {
		if got := find(t, c, "ip-addresses", map[string]interface{}{"address": host}); len(got) != want {
			t.Errorf("host %s after the move = %v, want %d address(es)", host, got, want)
		}
	}
	cs.requireLists(t, listed+2, "the old and the new host are looked up, the other one is not")
	if err := c.Update("ipam", "ip-addresses", 2, map[string]interface{}{"vrf": 5}); err != nil {
		t.Fatal(err)
	}
	got := find(t, c, "ip-addresses", map[string]interface{}{"address": "10.0.0.2"})
	if len(got) != 1 || ref(got[0], "vrf") != "5" {
		t.Errorf("host after the VRF change = %v, want it in VRF 5", got)
	}
	cs.requireLists(t, listed+3, "an address in another VRF is read again")
}

// 15e A9: a write that changes a field a lookup filters on (a device's site,
// an address's VRF, an interface's tags) leaves that lookup to NetBox: the
// store never answers "none" from the object as it was before the write.
func TestStoreWriteOfAFilteredFieldIsLive(t *testing.T) {
	cs, c := newStoreServer(t, dev(1, 1, "sw1"))
	c.Load("dcim", "devices", "")
	if err := c.Update("dcim", "devices", 1, map[string]interface{}{"site": 2}); err != nil {
		t.Fatal(err)
	}
	if got := find(t, c, "devices", map[string]interface{}{"name": "sw1", "site_id": 2}); len(got) != 1 {
		t.Errorf("device at its new site = %v, want it", got)
	}

	cs, c = newStoreServer(t, ipAddr(1, "10.0.0.1/24", 0))
	c.Load("ipam", "ip-addresses", "address", []string{"10.0.0.1"})
	if err := c.Update("ipam", "ip-addresses", 1, map[string]interface{}{"vrf": 5}); err != nil {
		t.Fatal(err)
	}
	if got := find(t, c, "ip-addresses", map[string]interface{}{"address": "10.0.0.1", "vrf_id": 5}); len(got) != 1 {
		t.Errorf("address in its new VRF = %v, want it", got)
	}

	untagged := iface(1, 7, "eth0", "a")
	untagged["tags"] = []interface{}{}
	cs, c = newStoreServer(t, untagged)
	c.Load("dcim", "interfaces", "device_id", 7)
	if err := c.Update("dcim", "interfaces", 1, map[string]interface{}{"tags": []interface{}{map[string]interface{}{"slug": "gitops"}}}); err != nil {
		t.Fatal(err)
	}
	if got := find(t, c, "interfaces", map[string]interface{}{"device_id": 7, "name": "eth0", "tag": "gitops"}); len(got) != 1 {
		t.Errorf("interface with its new tag = %v, want it", got)
	}
	cs.requireLists(t, 2, "the tagged interface is looked up")
}

// 15e A9: a listing a write has touched is not served as listed, so a failed
// listing after the write never hands out the pre-write snapshot.
func TestStoreListedIsOnlyWhatIsCovered(t *testing.T) {
	cs, c := newStoreServer(t, iface(1, 7, "eth0", "old"))
	c.Load("dcim", "interfaces", "device_id", 7)
	if _, ok := c.Listed("dcim", "interfaces", "device_id", 7); !ok {
		t.Fatal("the listing is not stored")
	}
	if err := c.Update("dcim", "interfaces", 1, map[string]interface{}{"description": "new"}); err != nil {
		t.Fatal(err)
	}
	cs.failGET = true
	c.Load("dcim", "interfaces", "device_id", 7)
	if objs, ok := c.Listed("dcim", "interfaces", "device_id", 7); ok {
		t.Errorf("Listed after a write and a failed listing = %v, want not stored", objs)
	}
}

// 15e A9: moving a module to another device moves its components with it:
// the component listings of the old and the new device are both dropped.
func TestStoreModuleMoveDropsBothDevices(t *testing.T) {
	cs, c := newStoreServer(t, iface(1, 7, "eth0", "a"), iface(2, 8, "eth0", "b"))
	c.Load("dcim", "interfaces", "device_id", 7, 8)
	c.reads().keep("dcim", "modules", []Object{{"id": float64(50), "device": float64(7), "module_bay": float64(3)}})
	_ = c.Update("dcim", "modules", 50, map[string]interface{}{"device": 8})
	find(t, c, "interfaces", ifaceLookup(8, "eth1"))
	find(t, c, "interfaces", ifaceLookup(7, "eth1"))
	cs.requireLists(t, 3, "both devices' interfaces are live after the module moved")
}

// NetBox answers several tag values with the objects that carry all of them;
// the store leaves such a lookup to NetBox.
func TestStoreDoesNotDecideSeveralTags(t *testing.T) {
	obj := Object{"id": 1, "tags": []interface{}{map[string]interface{}{"slug": "gitops"}}}
	if pass, known := decide("dcim/devices", obj, "tag", []string{"gitops"}); !pass || !known {
		t.Errorf("one tag: pass %v known %v", pass, known)
	}
	for _, field := range []string{"tag", "tag__n"} {
		if _, known := decide("dcim/devices", obj, field, []string{"gitops", "core"}); known {
			t.Errorf("%s with two values was decided by the store", field)
		}
	}
}
