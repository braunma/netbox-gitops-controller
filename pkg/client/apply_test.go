// SPDX-License-Identifier: Apache-2.0

package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// applyTestServer is a minimal fake NetBox endpoint for exercising Apply.
// It serves a fixed filter result for GET and records every mutating
// request (method, path, decoded body) it receives.
type applyTestServer struct {
	srv           *httptest.Server
	filterResults []Object
	mutations     []recordedRequest
}

type recordedRequest struct {
	method string
	path   string
	body   map[string]interface{}
}

func newApplyTestServer(t *testing.T, filterResults []Object) *applyTestServer {
	t.Helper()
	ats := &applyTestServer{filterResults: filterResults}
	ats.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			json.NewEncoder(w).Encode(map[string]interface{}{
				"results": ats.filterResults,
				"next":    nil,
			})
			return
		}

		var body map[string]interface{}
		if r.Body != nil {
			json.NewDecoder(r.Body).Decode(&body)
		}
		ats.mutations = append(ats.mutations, recordedRequest{r.Method, r.URL.Path, body})

		switch r.Method {
		case "POST":
			created := map[string]interface{}{"id": 999}
			for k, v := range body {
				created[k] = v
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(created)
		case "PATCH", "PUT":
			json.NewEncoder(w).Encode(body)
		case "DELETE":
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(ats.srv.Close)
	return ats
}

// newApplyTestClient wires up a client against the fake server without
// going through NewClient (which would call the real tag-ensure API).
func newApplyTestClient(srv *httptest.Server, managedTagID int) *NetBoxClient {
	c := &NetBoxClient{
		baseURL:      srv.URL,
		token:        "test-token",
		httpClient:   srv.Client(),
		logger:       utils.NewLogger(false),
		managedTagID: managedTagID,
	}
	c.tagManager = NewTagManager(c)
	return c
}

// TestApplyCreatesWhenMissing verifies the create path: when the lookup
// matches nothing, Apply must POST the payload with the managed tag injected.
func TestApplyCreatesWhenMissing(t *testing.T) {
	ats := newApplyTestServer(t, nil)
	c := newApplyTestClient(ats.srv, 7)

	obj, err := c.Apply("dcim", "sites",
		map[string]interface{}{"slug": "berlin-dc"},
		map[string]interface{}{"name": "Berlin DC", "slug": "berlin-dc"})
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}

	if len(ats.mutations) != 1 {
		t.Fatalf("expected exactly 1 mutating request, got %d: %+v", len(ats.mutations), ats.mutations)
	}
	req := ats.mutations[0]
	if req.method != "POST" || req.path != "/api/dcim/sites/" {
		t.Errorf("expected POST /api/dcim/sites/, got %s %s", req.method, req.path)
	}
	if req.body["name"] != "Berlin DC" {
		t.Errorf("POST body name = %v, expected \"Berlin DC\"", req.body["name"])
	}
	if !reflect.DeepEqual(req.body["tags"], []interface{}{float64(7)}) {
		t.Errorf("POST body tags = %v, expected managed tag [7] to be injected", req.body["tags"])
	}
	if id := utils.GetIDFromObject(obj); id != 999 {
		t.Errorf("Apply() returned object with id %d, expected 999 (the created object)", id)
	}
}

// TestApplyUpdatesOnlyChangedFields verifies the update path: when the
// existing object differs, Apply must PATCH only the changed fields.
func TestApplyUpdatesOnlyChangedFields(t *testing.T) {
	existing := Object{
		"id":          float64(42),
		"name":        "Berlin DC",
		"slug":        "berlin-dc",
		"description": "old description",
		"tags":        []interface{}{map[string]interface{}{"id": float64(7)}},
	}
	ats := newApplyTestServer(t, []Object{existing})
	c := newApplyTestClient(ats.srv, 7)

	obj, err := c.Apply("dcim", "sites",
		map[string]interface{}{"slug": "berlin-dc"},
		map[string]interface{}{"name": "Berlin DC", "slug": "berlin-dc", "description": "new description"})
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}

	if len(ats.mutations) != 1 {
		t.Fatalf("expected exactly 1 mutating request, got %d: %+v", len(ats.mutations), ats.mutations)
	}
	req := ats.mutations[0]
	if req.method != "PATCH" || req.path != "/api/dcim/sites/42/" {
		t.Errorf("expected PATCH /api/dcim/sites/42/, got %s %s", req.method, req.path)
	}
	want := map[string]interface{}{"description": "new description"}
	if !reflect.DeepEqual(req.body, want) {
		t.Errorf("PATCH body = %v, expected only the changed field %v", req.body, want)
	}
	if id := utils.GetIDFromObject(obj); id != 42 {
		t.Errorf("Apply() returned object with id %d, expected 42 (the existing object)", id)
	}
}

// TestApplyNoOpWhenInSync is the idempotency guarantee: re-applying a
// payload that matches the existing object must issue no mutating request.
func TestApplyNoOpWhenInSync(t *testing.T) {
	existing := Object{
		"id":          float64(42),
		"name":        "Berlin DC",
		"slug":        "berlin-dc",
		"description": "a description",
		"tags":        []interface{}{map[string]interface{}{"id": float64(7)}},
	}
	ats := newApplyTestServer(t, []Object{existing})
	c := newApplyTestClient(ats.srv, 7)

	obj, err := c.Apply("dcim", "sites",
		map[string]interface{}{"slug": "berlin-dc"},
		map[string]interface{}{"name": "Berlin DC", "slug": "berlin-dc", "description": "a description"})
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}

	if len(ats.mutations) != 0 {
		t.Errorf("idempotency violated: in-sync Apply() issued %d mutating request(s): %+v",
			len(ats.mutations), ats.mutations)
	}
	if id := utils.GetIDFromObject(obj); id != 42 {
		t.Errorf("Apply() returned object with id %d, expected 42", id)
	}
}

// TestApplyNestedObjectComparison verifies that nested objects in the
// existing state (e.g. site: {id: 3, ...}) are compared by ID against the
// flat ID in the desired payload, so unchanged references do not PATCH.
func TestApplyNestedObjectComparison(t *testing.T) {
	existing := Object{
		"id":   float64(42),
		"name": "R01",
		"site": map[string]interface{}{"id": float64(3), "slug": "berlin-dc"},
		"tags": []interface{}{map[string]interface{}{"id": float64(7)}},
	}
	ats := newApplyTestServer(t, []Object{existing})
	c := newApplyTestClient(ats.srv, 7)

	if _, err := c.Apply("dcim", "racks",
		map[string]interface{}{"name": "R01"},
		map[string]interface{}{"name": "R01", "site": 3}); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if len(ats.mutations) != 0 {
		t.Errorf("unchanged nested reference triggered %d mutating request(s): %+v",
			len(ats.mutations), ats.mutations)
	}

	// Changing the referenced ID must trigger an update.
	if _, err := c.Apply("dcim", "racks",
		map[string]interface{}{"name": "R01"},
		map[string]interface{}{"name": "R01", "site": 4}); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if len(ats.mutations) != 1 || ats.mutations[0].method != "PATCH" {
		t.Fatalf("expected 1 PATCH for changed reference, got %+v", ats.mutations)
	}
	if !reflect.DeepEqual(ats.mutations[0].body, map[string]interface{}{"site": float64(4)}) {
		t.Errorf("PATCH body = %v, expected {site: 4}", ats.mutations[0].body)
	}
}

// TestApplyChoiceFieldNoOp verifies that NetBox choice/enum fields, which the
// API returns as {"value": ..., "label": ...} objects (with no "id"), are
// compared against the flat string we send. Before the fix these resolved to
// id 0, never matched the desired string, and were re-PATCHed on every run —
// the root cause of "everything updates on a second run with no changes".
func TestApplyChoiceFieldNoOp(t *testing.T) {
	existing := Object{
		"id":     float64(42),
		"name":   "Berlin DC",
		"slug":   "berlin-dc",
		"status": map[string]interface{}{"value": "active", "label": "Active"},
		"tags":   []interface{}{map[string]interface{}{"id": float64(7)}},
	}
	ats := newApplyTestServer(t, []Object{existing})
	c := newApplyTestClient(ats.srv, 7)

	if _, err := c.Apply("dcim", "sites",
		map[string]interface{}{"slug": "berlin-dc"},
		map[string]interface{}{"name": "Berlin DC", "slug": "berlin-dc", "status": "active"}); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if len(ats.mutations) != 0 {
		t.Errorf("unchanged choice field triggered %d mutating request(s): %+v",
			len(ats.mutations), ats.mutations)
	}

	// A genuinely changed choice value must still PATCH.
	if _, err := c.Apply("dcim", "sites",
		map[string]interface{}{"slug": "berlin-dc"},
		map[string]interface{}{"name": "Berlin DC", "slug": "berlin-dc", "status": "planned"}); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if len(ats.mutations) != 1 || ats.mutations[0].method != "PATCH" {
		t.Fatalf("expected 1 PATCH for changed choice value, got %+v", ats.mutations)
	}
	if !reflect.DeepEqual(ats.mutations[0].body, map[string]interface{}{"status": "planned"}) {
		t.Errorf("PATCH body = %v, expected {status: planned}", ats.mutations[0].body)
	}
}

// TestApplyUntaggableEndpointNoOp guards the dominant "everything updates on
// every run" regression: component templates and the tag objects themselves are
// not taggable, so NetBox never returns a `tags` field for them. Injecting the
// managed tag would make `tags` look perpetually changed and re-PATCH the object
// on every run (an invisible diff, since `tags` is hidden in the output). For
// endpoints in constants.UntaggableEndpoints, Apply must not inject the tag and
// an otherwise-matching object must be a no-op.
func TestApplyUntaggableEndpointNoOp(t *testing.T) {
	for _, endpoint := range []string{
		"rear-port-templates", "front-port-templates", "interface-templates",
		"module-bay-templates", "device-bay-templates", "tags",
	} {
		t.Run(endpoint, func(t *testing.T) {
			existing := Object{"id": float64(13), "name": "1"} // no "tags" field
			ats := newApplyTestServer(t, []Object{existing})
			c := newApplyTestClient(ats.srv, 7)

			if _, err := c.Apply("dcim", endpoint,
				map[string]interface{}{"name": "1"},
				map[string]interface{}{"name": "1"}); err != nil {
				t.Fatalf("Apply() error = %v", err)
			}
			if len(ats.mutations) != 0 {
				t.Errorf("untaggable endpoint %q triggered %d phantom mutating request(s): %+v",
					endpoint, len(ats.mutations), ats.mutations)
			}
		})
	}
}

// TestApplyCustomFieldsSubsetNoOp verifies that custom_fields (a dictionary of
// scalar values, not a related-object reference) is compared as a subset of the
// full field set NetBox returns. Previously the existing map was reduced to the
// scalar 0, never matched the desired map, and re-PATCHed on every run.
func TestApplyCustomFieldsSubsetNoOp(t *testing.T) {
	existing := Object{
		"id":   float64(40),
		"name": "rocky9-testvm",
		// NetBox returns every defined custom field, including ones we don't
		// manage and JSON numbers as float64.
		"custom_fields": map[string]interface{}{
			"vmid":           float64(123),
			"vm_template_id": float64(456),
			"unmanaged":      nil,
		},
		"tags": []interface{}{map[string]interface{}{"id": float64(7)}},
	}
	ats := newApplyTestServer(t, []Object{existing})
	c := newApplyTestClient(ats.srv, 7)

	// Desired declares only the managed subset, with ints (as built by the VM
	// reconciler). It matches, so no PATCH.
	if _, err := c.Apply("virtualization", "virtual-machines",
		map[string]interface{}{"name": "rocky9-testvm"},
		map[string]interface{}{"name": "rocky9-testvm",
			"custom_fields": map[string]interface{}{"vmid": 123, "vm_template_id": 456}}); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if len(ats.mutations) != 0 {
		t.Errorf("matching custom_fields triggered %d phantom mutating request(s): %+v",
			len(ats.mutations), ats.mutations)
	}

	// A genuinely changed custom field value must still PATCH.
	if _, err := c.Apply("virtualization", "virtual-machines",
		map[string]interface{}{"name": "rocky9-testvm"},
		map[string]interface{}{"name": "rocky9-testvm",
			"custom_fields": map[string]interface{}{"vmid": 123, "vm_template_id": 999}}); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if len(ats.mutations) != 1 || ats.mutations[0].method != "PATCH" {
		t.Fatalf("expected 1 PATCH for changed custom field, got %+v", ats.mutations)
	}
}

// TestApplyErrorWhenObjectHasNoID verifies Apply fails loudly instead of
// PATCHing object ID 0 when the matched object has no usable ID.
func TestApplyErrorWhenObjectHasNoID(t *testing.T) {
	ats := newApplyTestServer(t, []Object{{"name": "Berlin DC", "slug": "berlin-dc"}})
	c := newApplyTestClient(ats.srv, 7)

	_, err := c.Apply("dcim", "sites",
		map[string]interface{}{"slug": "berlin-dc"},
		map[string]interface{}{"name": "Berlin DC", "description": "changed"})
	if err == nil {
		t.Fatal("Apply() expected error for object without ID, got nil")
	}
	if !strings.Contains(err.Error(), "object has no ID") {
		t.Errorf("Apply() error = %q, expected it to mention \"object has no ID\"", err)
	}
	if len(ats.mutations) != 0 {
		t.Errorf("Apply() issued %d mutating request(s) despite missing ID: %+v",
			len(ats.mutations), ats.mutations)
	}
}

// TestApplyFilterErrorAborts verifies that a failed lookup aborts Apply
// before any create/update is attempted.
func TestApplyFilterErrorAborts(t *testing.T) {
	mutations := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			mutations++
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"detail": "invalid filter"}`)
	}))
	defer srv.Close()

	c := newApplyTestClient(srv, 7)
	_, err := c.Apply("dcim", "sites",
		map[string]interface{}{"slug": "berlin-dc"},
		map[string]interface{}{"name": "Berlin DC"})
	if err == nil {
		t.Fatal("Apply() expected error when filter fails, got nil")
	}
	if !strings.Contains(err.Error(), "failed to filter objects") {
		t.Errorf("Apply() error = %q, expected it to mention \"failed to filter objects\"", err)
	}
	if mutations != 0 {
		t.Errorf("Apply() issued %d mutating request(s) after a failed filter", mutations)
	}
}

// TestApplyClearsHalfAssignment covers an IP address NetBox holds with an
// assigned_object_type but a null assigned_object_id. NetBox rejects every
// change to such an object ("assigned_object_id: This field cannot be null."),
// so the update must clear the dangling type along with its own changes.
func TestApplyClearsHalfAssignment(t *testing.T) {
	existing := Object{
		"id":                   float64(1822),
		"address":              "172.22.21.0/23",
		"assigned_object_type": "dcim.interface",
		"assigned_object_id":   nil,
		"tags":                 []interface{}{},
	}
	ats := newApplyTestServer(t, []Object{existing})
	c := newApplyTestClient(ats.srv, 7)

	if _, err := c.Apply("ipam", "ip-addresses",
		map[string]interface{}{"address": "172.22.21.0/23"},
		map[string]interface{}{"address": "172.22.21.0/23"}); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if len(ats.mutations) != 1 {
		t.Fatalf("expected 1 PATCH, got %+v", ats.mutations)
	}
	body := ats.mutations[0].body
	if v, ok := body["assigned_object_type"]; !ok || v != nil {
		t.Errorf("PATCH body = %v, expected assigned_object_type: null", body)
	}
	if _, ok := body["assigned_object_id"]; ok {
		t.Errorf("PATCH body = %v, expected no assigned_object_id", body)
	}
}

// TestApplyKeepsCompleteAssignment makes sure an address on an interface is
// left on it: both halves set means nothing to clear.
func TestApplyKeepsCompleteAssignment(t *testing.T) {
	existing := Object{
		"id":                   float64(5),
		"address":              "10.0.0.1/24",
		"assigned_object_type": "dcim.interface",
		"assigned_object_id":   float64(12),
		"tags":                 []interface{}{},
	}
	ats := newApplyTestServer(t, []Object{existing})
	c := newApplyTestClient(ats.srv, 7)

	if _, err := c.Apply("ipam", "ip-addresses",
		map[string]interface{}{"address": "10.0.0.1/24"},
		map[string]interface{}{"address": "10.0.0.1/24"}); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if len(ats.mutations) != 1 {
		t.Fatalf("expected 1 PATCH, got %+v", ats.mutations)
	}
	if _, ok := ats.mutations[0].body["assigned_object_type"]; ok {
		t.Errorf("PATCH body = %v, expected the assignment untouched", ats.mutations[0].body)
	}
}

// TestApplyFitsModeToVLANs covers interfaces NetBox holds with VLANs their
// mode does not allow. NetBox rejects any change to them, so the update raises
// the mode to one that keeps the VLANs; a declared mode is left alone.
func TestApplyFitsModeToVLANs(t *testing.T) {
	vlan := map[string]interface{}{"id": float64(480)}
	cases := []struct {
		name     string
		existing Object
		payload  map[string]interface{}
		want     interface{} // expected "mode" in the PATCH; nil = absent
	}{
		{"tagged VLANs, no mode", Object{"mode": nil, "tagged_vlans": []interface{}{vlan}}, nil, "tagged"},
		{"tagged VLANs, access", Object{"mode": map[string]interface{}{"value": "access"}, "tagged_vlans": []interface{}{vlan}}, nil, "tagged"},
		{"tagged VLANs, tagged-all", Object{"mode": map[string]interface{}{"value": "tagged-all"}, "tagged_vlans": []interface{}{vlan}}, nil, "tagged"},
		{"untagged VLAN, no mode", Object{"mode": nil, "untagged_vlan": vlan, "tagged_vlans": []interface{}{}}, nil, "access"},
		{"tagged and fitting", Object{"mode": map[string]interface{}{"value": "tagged"}, "tagged_vlans": []interface{}{vlan}}, nil, nil},
		{"untagged, access", Object{"mode": map[string]interface{}{"value": "access"}, "untagged_vlan": vlan, "tagged_vlans": []interface{}{}}, nil, nil},
		{"no VLANs", Object{"mode": nil, "tagged_vlans": []interface{}{}}, nil, nil},
		{"mode declared", Object{"mode": nil, "tagged_vlans": []interface{}{vlan}}, map[string]interface{}{"mode": "access"}, "access"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			existing := Object{"id": float64(8989), "name": "ens2f0", "tags": []interface{}{}}
			for k, v := range tc.existing {
				existing[k] = v
			}
			payload := map[string]interface{}{"name": "ens2f0"}
			for k, v := range tc.payload {
				payload[k] = v
			}
			ats := newApplyTestServer(t, []Object{existing})
			c := newApplyTestClient(ats.srv, 7)
			if _, err := c.Apply("dcim", "interfaces", map[string]interface{}{"name": "ens2f0"}, payload); err != nil {
				t.Fatalf("Apply() error = %v", err)
			}
			if len(ats.mutations) != 1 {
				t.Fatalf("expected 1 PATCH, got %+v", ats.mutations)
			}
			got, ok := ats.mutations[0].body["mode"]
			if tc.want == nil {
				if ok {
					t.Errorf("PATCH body = %v, expected no mode", ats.mutations[0].body)
				}
				return
			}
			if got != tc.want {
				t.Errorf("PATCH mode = %v, expected %v", got, tc.want)
			}
		})
	}
}
