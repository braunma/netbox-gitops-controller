// SPDX-License-Identifier: Apache-2.0

package client

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestObjectChangesDecodesAndOrdersEntries(t *testing.T) {
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		// Newest first, as NetBox returns them, with one entry repeated the
		// way a page boundary repeats it while the log grows.
		fmt.Fprint(w, `{"next": null, "results": [
		  {"id": 12, "time": "2026-12-01T08:02:00.5Z", "user": {"username": "alice"}, "user_name": "alice",
		   "action": {"value": "update", "label": "Updated"}, "changed_object_type": "dcim.device", "changed_object_id": 7,
		   "object_repr": "srv-01", "prechange_data": {"serial": "A"}, "postchange_data": {"serial": "B"}},
		  {"id": 11, "time": "2026-12-01T08:01:00Z", "user": null, "user_name": "gone",
		   "action": {"value": "delete"}, "changed_object_type": "ipam.ipaddress", "changed_object_id": 3,
		   "object_repr": "10.0.0.1/24", "prechange_data": {"address": "10.0.0.1/24"}, "postchange_data": null},
		  {"id": 12, "time": "2026-12-01T08:02:00.5Z", "user_name": "alice", "action": "update",
		   "changed_object_type": "dcim.device", "changed_object_id": 7}
		]}`)
	}))
	defer srv.Close()

	c := newTestClient(srv)
	got, err := c.ObjectChanges(map[string]interface{}{"user__n": []string{"bot", "bot2"}, "changed_object_id": []int{7, 3}})
	if err != nil {
		t.Fatalf("ObjectChanges: %v", err)
	}
	if gotPath != "/api/core/object-changes/" {
		t.Errorf("path = %s", gotPath)
	}
	for _, want := range []string{"user__n=bot", "user__n=bot2", "changed_object_id=7", "changed_object_id=3"} {
		if !strings.Contains(gotQuery, want) {
			t.Errorf("query %q lacks %s", gotQuery, want)
		}
	}
	if len(got) != 2 || got[0].ID != 11 || got[1].ID != 12 {
		t.Fatalf("want entries 11 and 12 in that order, got %+v", got)
	}
	// The name is kept for an account that no longer exists.
	if got[0].User != "gone" || got[0].Action != "delete" || got[0].Post != nil || got[0].ObjectType != "ipam.ipaddress" {
		t.Errorf("entry 11: %+v", got[0])
	}
	if got[1].User != "alice" || got[1].Pre["serial"] != "A" || got[1].Post["serial"] != "B" || got[1].ObjectID != 7 || got[1].Repr != "srv-01" {
		t.Errorf("entry 12: %+v", got[1])
	}
}

func TestObjectChangesBefore41UsesTheExtrasPath(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		fmt.Fprint(w, `{"next": null, "results": []}`)
	}))
	defer srv.Close()
	c := newTestClient(srv)
	c.SetVersionForTesting(NetBoxVersion{Major: 4, Minor: 0})
	if _, err := c.ObjectChanges(nil); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/extras/object-changes/" {
		t.Errorf("path = %s", gotPath)
	}
}

func TestObjectChangesRefusesAnEntryItCannotRead(t *testing.T) {
	for name, body := range map[string]string{
		"no time":        `{"results": [{"id": 1, "action": "update"}]}`,
		"unknown action": `{"results": [{"id": 1, "time": "2026-12-01T08:00:00Z", "action": "frobnicate"}]}`,
		"http error":     ``,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if body == "" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprint(w, body)
		}))
		c := newTestClient(srv)
		if got, err := c.ObjectChanges(nil); err == nil {
			t.Errorf("%s: want an error, got %+v", name, got)
		}
		srv.Close()
	}
}

func TestReadOnlyClientRefusesEveryWrite(t *testing.T) {
	writes := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes++
		}
		fmt.Fprint(w, `{"id": 1}`)
	}))
	defer srv.Close()

	c := newTestClient(srv)
	c.SetReadOnly()
	for _, method := range []string{"POST", "PATCH", "PUT", "DELETE"} {
		if _, err := c.Request(method, "/api/dcim/sites/1/", map[string]interface{}{"name": "x"}); err == nil {
			t.Errorf("%s was not refused", method)
		}
	}
	if _, err := c.Create("dcim", "sites", map[string]interface{}{"name": "x"}); err == nil {
		t.Errorf("Create was not refused")
	}
	if err := c.Delete("dcim", "sites", 1); err == nil {
		t.Errorf("Delete was not refused")
	}
	if _, err := c.Request("GET", "/api/dcim/sites/1/", nil); err != nil {
		t.Errorf("a read was refused: %v", err)
	}
	if writes != 0 {
		t.Errorf("%d write(s) reached the server", writes)
	}
}
