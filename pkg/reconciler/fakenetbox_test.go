// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// fakeNetBox is an in-memory NetBox API for reconciler tests. It supports
// filtered list, get-by-ID, create, partial update, and delete on any
// /api/{app}/{endpoint}/ path, and records every mutating request so tests
// can assert exactly what a reconciler did.
//
// Like real NetBox, creating or deleting a cable sets or clears the
// "cable" reference on the terminated ports — the cable reconciler's
// idempotency depends on that side effect.
type fakeNetBox struct {
	mu        sync.Mutex
	nextID    int
	store     map[string][]client.Object // keyed by "app/endpoint"
	mutations []recordedRequest
	// lists counts the GET list requests per path, for tests that pin how
	// many lookups a reconciler needs.
	lists map[string]int
	// queries holds the query of each GET list request per path, for tests
	// that tell a listing from a lookup.
	queries map[string][]string
	// gets counts the GET-by-ID requests per "app/endpoint", for tests that
	// pin that a run reads no object one by one.
	gets map[string]int
	srv  *httptest.Server
}

type recordedRequest struct {
	method string
	path   string
	body   map[string]interface{}
}

// newFakeNetBox starts a fake server and connects a real NetBoxClient to
// it. NewClient ensures the managed tag against the fake, so the mutation
// log is cleared afterwards: tests only see their own reconciler traffic.
func newFakeNetBox(t *testing.T) (*fakeNetBox, *client.NetBoxClient) {
	t.Helper()
	f := &fakeNetBox{store: make(map[string][]client.Object)}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)

	c, err := client.NewClient(f.srv.URL, "test-token", false)
	if err != nil {
		t.Fatalf("NewClient() against fake NetBox: %v", err)
	}
	// D13: the tests that prune are about what else keeps an object; every
	// undeclared one counts as removed by a commit, as every one did before.
	c.SetPruneDecision(removedByCommit)
	f.resetMutations()
	return f, c
}

func (f *fakeNetBox) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 3 || len(parts) > 4 || parts[0] != "api" {
		http.Error(w, `{"detail": "bad path"}`, http.StatusNotFound)
		return
	}
	key := parts[1] + "/" + parts[2]

	id := 0
	hasID := false
	if len(parts) == 4 {
		var err error
		if id, err = strconv.Atoi(parts[3]); err != nil {
			http.Error(w, `{"detail": "bad id"}`, http.StatusNotFound)
			return
		}
		hasID = true
	}

	var body map[string]interface{}
	if r.Body != nil {
		json.NewDecoder(r.Body).Decode(&body)
	}
	if r.Method == "OPTIONS" {
		// A read: an endpoint describing itself. The fake says nothing,
		// like an instance asked with a token that may not add objects.
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{}"))
		return
	}
	if r.Method != "GET" {
		f.mutations = append(f.mutations, recordedRequest{r.Method, r.URL.Path, body})
		notePayload(key, body)
	} else if hasID {
		if f.gets == nil {
			f.gets = make(map[string]int)
		}
		f.gets[key]++
	} else {
		if f.lists == nil {
			f.lists = make(map[string]int)
		}
		f.lists[r.URL.Path]++
		if f.queries == nil {
			f.queries = make(map[string][]string)
		}
		f.queries[r.URL.Path] = append(f.queries[r.URL.Path], r.URL.RawQuery)
	}

	w.Header().Set("Content-Type", "application/json")

	switch {
	case r.Method == "GET" && hasID:
		if obj := f.findLocked(key, id); obj != nil {
			json.NewEncoder(w).Encode(obj)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"detail": "Not found."}`)

	case r.Method == "GET" && key == "dcim/mac-addresses" && strings.Contains(r.URL.Query().Get("assigned_object_type"), "."):
		// Some NetBox releases filter a MAC address's assigned_object_type
		// by content type ID and reject the "app.model" label.
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"assigned_object_type":["Select a valid choice. That choice is not one of the available choices."]}`)

	case r.Method == "GET":
		query := r.URL.Query()
		tagSlug := query.Get("tag")
		notTagSlug := query.Get("tag__n")
		results := []client.Object{}
		var cableFilters url.Values
		if key == "dcim/cables" {
			query, cableFilters = splitCableFilters(query)
		}
		for _, obj := range f.store[key] {
			if !matchesFilters(obj, query) {
				continue
			}
			if cableFilters != nil && !f.cableMatchesLocked(obj, cableFilters) {
				continue
			}
			if tagSlug != "" && !f.objectHasTagSlugLocked(obj, tagSlug) {
				continue
			}
			if notTagSlug != "" && f.objectHasTagSlugLocked(obj, notTagSlug) {
				continue
			}
			results = append(results, obj)
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"results": results, "next": nil})

	case r.Method == "POST":
		f.nextID++
		obj := client.Object{"id": f.nextID}
		for k, v := range body {
			obj[k] = v
		}
		f.store[key] = append(f.store[key], obj)
		if key == "dcim/cables" {
			f.setCableRefLocked(obj, map[string]interface{}{"id": f.nextID})
		}
		if key == "dcim/cables" {
			f.refreshPowerPeersLocked()
		}
		// NetBox derives an IP address's family from the address; the
		// primary IP logic reads it to pick primary_ip4 or primary_ip6.
		if key == "ipam/ip-addresses" {
			family := 4
			if address, _ := obj["address"].(string); strings.Contains(address, ":") {
				family = 6
			}
			obj["family"] = map[string]interface{}{"value": family}
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(obj)

	case r.Method == "PATCH" || r.Method == "PUT":
		obj := f.findLocked(key, id)
		if obj == nil {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"detail": "Not found."}`)
			return
		}
		for k, v := range body {
			// NetBox merges a partial custom_fields mapping into what the
			// object already holds rather than replacing it, which is what
			// makes it safe to send only the fields the YAML declares. The
			// fake has to do the same or a test would "prove" a guarantee the
			// real server provides and the fake does not.
			if k == "custom_fields" {
				obj[k] = mergeCustomFields(obj[k], v)
				continue
			}
			obj[k] = v
		}
		if key == "dcim/cables" {
			f.refreshPowerPeersLocked()
		}
		json.NewEncoder(w).Encode(obj)

	case r.Method == "DELETE":
		if key == "dcim/cables" {
			if cable := f.findLocked(key, id); cable != nil {
				f.setCableRefLocked(cable, nil)
			}
		}
		objs := f.store[key]
		for i, obj := range objs {
			if utils.GetIDFromObject(obj) == id {
				f.store[key] = append(objs[:i], objs[i+1:]...)
				break
			}
		}
		if key == "dcim/cables" {
			f.refreshPowerPeersLocked()
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		http.Error(w, `{"detail": "method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// matchesFilters applies NetBox-style query filters to an object:
// "id" matches the object ID, "{field}_id" matches the ID of a (possibly
// nested) reference field, "{field}_id=null" matches a missing reference,
// and anything else is a direct field comparison. Pagination and rendering
// params are ignored.
func matchesFilters(obj client.Object, query url.Values) bool {
	for k, vals := range query {
		if k == "limit" || k == "page" || k == "offset" || k == "tag" || k == "tag__n" || k == "exclude" {
			// "tag" is a slug filter resolved against the tag store by the
			// caller (objectHasTagSlugLocked), not a plain field comparison.
			// "exclude" only drops fields from the rendering (NetBox's
			// exclude=config_context), it selects nothing.
			continue
		}
		want := vals[0]

		if k == "id" {
			// A repeated filter (id=1&id=2) matches any of its values.
			if !slices.Contains(vals, strconv.Itoa(utils.GetIDFromObject(obj))) {
				return false
			}
			continue
		}

		// NetBox matches an address filter without a mask against the host
		// part of an address, whatever its mask; a repeated filter
		// (address=a&address=b) matches any of its hosts.
		if k == "address" && !strings.Contains(want, "/") {
			got, _ := obj["address"].(string)
			if !slices.ContainsFunc(vals, func(v string) bool { return rangeAddr(got) == rangeAddr(v) }) {
				return false
			}
			continue
		}

		if val, ok := obj[k]; ok {
			got := fmt.Sprintf("%v", val)
			// Numbers come back from JSON as float64; a large one would
			// otherwise print as 4.2e+09 and never match its filter.
			if f, isFloat := val.(float64); isFloat {
				got = strconv.FormatFloat(f, 'f', -1, 64)
			}
			if got != want {
				return false
			}
			continue
		}

		// NetBox's interface_id and vminterface_id filters on an object
		// assigned to an interface (a MAC or IP address) match its
		// assignment, not a field of that name.
		if assignedType, ok := map[string]string{"interface_id": "dcim.interface", "vminterface_id": "virtualization.vminterface"}[k]; ok && obj["assigned_object_type"] != nil {
			if obj["assigned_object_type"] != assignedType || !slices.Contains(vals, fmt.Sprintf("%v", obj["assigned_object_id"])) {
				return false
			}
			continue
		}

		if base, isRef := strings.CutSuffix(k, "_id"); isRef {
			ref := obj[base]
			if want == "null" {
				if ref != nil {
					return false
				}
				continue
			}
			// A repeated filter (device_id=1&device_id=2) matches any of its
			// values, as in NetBox.
			if ref == nil || !slices.Contains(vals, strconv.Itoa(utils.GetIDFromObject(ref))) {
				return false
			}
			continue
		}

		return false
	}
	return true
}

// terminationStoreKeys maps cable termination object types to the store
// key of the corresponding port endpoint.
var terminationStoreKeys = map[string]string{
	"dcim.interface": "dcim/interfaces",
	"dcim.frontport": "dcim/front-ports",
	"dcim.rearport":  "dcim/rear-ports",
	// Power cables: refreshPowerPeersLocked derives their link peers.
	"dcim.poweroutlet": "dcim/power-outlets",
}

// cableTerminationFilters are NetBox's cable filters that select by a
// termination: by the device of any end, or by one typed port.
var cableTerminationFilters = map[string]string{
	"device_id":    "",
	"interface_id": "dcim.interface",
	"frontport_id": "dcim.frontport",
	"rearport_id":  "dcim.rearport",
}

// splitCableFilters takes the termination filters out of a cable query.
func splitCableFilters(query url.Values) (rest, terms url.Values) {
	rest, terms = url.Values{}, url.Values{}
	for k, v := range query {
		if _, ok := cableTerminationFilters[k]; ok {
			terms[k] = v
		} else {
			rest[k] = v
		}
	}
	return rest, terms
}

// cableMatchesLocked applies the termination filters to a cable as NetBox
// does: device_id matches a cable with an end on any of the devices (the
// device nested in the termination, or the stored port's device), a port
// filter one with that typed port on either end.
func (f *fakeNetBox) cableMatchesLocked(cable client.Object, filters url.Values) bool {
	for k, vals := range filters {
		portType := cableTerminationFilters[k]
		found := false
		for _, side := range []string{"a_terminations", "b_terminations"} {
			terms, _ := cable[side].([]interface{})
			for _, term := range terms {
				tm, _ := term.(map[string]interface{})
				objType, _ := tm["object_type"].(string)
				objID := utils.GetIDFromObject(tm["object_id"])
				if portType != "" {
					found = found || (objType == portType && slices.Contains(vals, strconv.Itoa(objID)))
					continue
				}
				deviceID := 0
				if obj, ok := tm["object"].(map[string]interface{}); ok {
					deviceID = utils.GetIDFromObject(obj["device"])
				}
				if deviceID == 0 {
					if port := f.findLocked(terminationStoreKeys[objType], objID); port != nil {
						deviceID = utils.GetIDFromObject(port["device"])
					}
				}
				found = found || (deviceID > 0 && slices.Contains(vals, strconv.Itoa(deviceID)))
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// setCableRefLocked sets (or clears, when ref is nil) the "cable" field
// on every port terminated by the given cable.
func (f *fakeNetBox) setCableRefLocked(cable client.Object, ref interface{}) {
	for _, side := range []string{"a_terminations", "b_terminations"} {
		terms, ok := cable[side].([]interface{})
		if !ok {
			continue
		}
		for _, term := range terms {
			tm, ok := term.(map[string]interface{})
			if !ok {
				continue
			}
			objType, _ := tm["object_type"].(string)
			storeKey, ok := terminationStoreKeys[objType]
			if !ok {
				continue
			}
			if port := f.findLocked(storeKey, utils.GetIDFromObject(tm["object_id"])); port != nil {
				port["cable"] = ref
			}
		}
	}
}

// refreshPowerPeersLocked recomputes what NetBox derives from the cables of
// power feeds: the `cable` of each feed and, on every power port at the other
// end, `cable`, `link_peers_type` and `link_peers`. A port cabled to anything
// else (seeded by a test) is left as it is.
func (f *fakeNetBox) refreshPowerPeersLocked() {
	for _, port := range f.store["dcim/power-ports"] {
		if t, _ := port["link_peers_type"].(string); t == "dcim.powerfeed" || t == "dcim.poweroutlet" {
			port["cable"], port["link_peers_type"], port["link_peers"] = nil, nil, []interface{}{}
		}
	}
	for _, outlet := range f.store["dcim/power-outlets"] {
		outlet["cable"] = nil
	}
	for _, feed := range f.store["dcim/power-feeds"] {
		feed["cable"] = nil
	}
	ids := func(cable client.Object, side, objectType string) []int {
		var out []int
		terms, _ := cable[side].([]interface{})
		for _, term := range terms {
			tm, _ := term.(map[string]interface{})
			if t, _ := tm["object_type"].(string); t == objectType {
				out = append(out, utils.GetIDFromObject(tm["object_id"]))
			}
		}
		return out
	}
	for _, cable := range f.store["dcim/cables"] {
		ref := map[string]interface{}{"id": float64(utils.GetIDFromObject(cable))}
		for _, sides := range [][2]string{{"a_terminations", "b_terminations"}, {"b_terminations", "a_terminations"}} {
			// An outlet to a power port: NetBox nests the outlet's device in
			// the port's link peer.
			for _, outletID := range ids(cable, sides[0], "dcim.poweroutlet") {
				outlet := f.findLocked("dcim/power-outlets", outletID)
				if outlet == nil {
					continue
				}
				outlet["cable"] = ref
				for _, portID := range ids(cable, sides[1], "dcim.powerport") {
					if port := f.findLocked("dcim/power-ports", portID); port != nil {
						port["cable"] = ref
						port["link_peers_type"] = "dcim.poweroutlet"
						port["link_peers"] = []interface{}{map[string]interface{}{
							"id": float64(outletID), "name": outlet["name"], "device": outlet["device"]}}
					}
				}
			}
			for _, feedID := range ids(cable, sides[0], "dcim.powerfeed") {
				feed := f.findLocked("dcim/power-feeds", feedID)
				if feed == nil {
					continue
				}
				feed["cable"] = ref
				for _, portID := range ids(cable, sides[1], "dcim.powerport") {
					if port := f.findLocked("dcim/power-ports", portID); port != nil {
						port["cable"] = ref
						port["link_peers_type"] = "dcim.powerfeed"
						port["link_peers"] = []interface{}{map[string]interface{}{"id": float64(feedID), "name": feed["name"]}}
					}
				}
			}
		}
	}
}

// objectHasTagSlugLocked emulates NetBox's ?tag=<slug> filter: it resolves
// the slug to a tag ID via the tag store, then reports whether the object's
// "tags" reference that ID. Objects are created with integer tag IDs and
// seeded with nested tag objects, both of which GetIDFromObject handles.
func (f *fakeNetBox) objectHasTagSlugLocked(obj client.Object, slug string) bool {
	tagID := 0
	for _, t := range f.store["extras/tags"] {
		if s, _ := t["slug"].(string); s == slug {
			tagID = utils.GetIDFromObject(t)
			break
		}
	}
	if tagID == 0 {
		return false
	}

	tags, ok := obj["tags"].([]interface{})
	if !ok {
		return false
	}
	for _, t := range tags {
		if utils.GetIDFromObject(t) == tagID {
			return true
		}
	}
	return false
}

func (f *fakeNetBox) findLocked(key string, id int) client.Object {
	for _, obj := range f.store[key] {
		if utils.GetIDFromObject(obj) == id {
			return obj
		}
	}
	return nil
}

// seed inserts an object directly into the store, assigning an ID if none
// is set, and returns it.
func (f *fakeNetBox) seed(app, endpoint string, obj client.Object) client.Object {
	f.mu.Lock()
	defer f.mu.Unlock()

	if id := utils.GetIDFromObject(obj["id"]); id == 0 {
		f.nextID++
		obj["id"] = f.nextID
	} else if id > f.nextID {
		f.nextID = id
	}
	key := app + "/" + endpoint
	f.store[key] = append(f.store[key], obj)
	return obj
}

// objects returns a copy of the stored object list for an endpoint.
func (f *fakeNetBox) objects(app, endpoint string) []client.Object {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]client.Object{}, f.store[app+"/"+endpoint]...)
}

// mutationLog returns a copy of all mutating requests received so far.
func (f *fakeNetBox) mutationLog() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedRequest{}, f.mutations...)
}

func (f *fakeNetBox) resetMutations() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mutations = nil
	f.lists = nil
	f.queries = nil
	f.gets = nil
}

// getCount returns how many GET-by-ID requests hit an endpoint since the
// last resetMutations.
func (f *fakeNetBox) getCount(app, endpoint string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets[app+"/"+endpoint]
}

// listCount returns how many GET list requests hit a path since the last
// resetMutations.
func (f *fakeNetBox) listCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lists[path]
}

// listQueries returns the query of every GET list request that hit a path
// since the last resetMutations, in order.
func (f *fakeNetBox) listQueries(path string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.queries[path]...)
}

// requireMutationCount fails the test unless exactly n mutating requests
// were recorded, and returns them.
func (f *fakeNetBox) requireMutationCount(t *testing.T, n int) []recordedRequest {
	t.Helper()
	muts := f.mutationLog()
	if len(muts) != n {
		t.Fatalf("expected %d mutating request(s), got %d: %+v", n, len(muts), muts)
	}
	return muts
}

// mergeCustomFields returns the existing custom field mapping with the patched
// entries applied, mirroring NetBox's partial-update semantics.
func mergeCustomFields(existing, patch interface{}) interface{} {
	patched, ok := patch.(map[string]interface{})
	if !ok {
		return patch
	}
	current, ok := existing.(map[string]interface{})
	if !ok {
		return patch
	}
	merged := make(map[string]interface{}, len(current)+len(patched))
	for key, value := range current {
		merged[key] = value
	}
	for key, value := range patched {
		merged[key] = value
	}
	return merged
}
