// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// drift --write proposes what the planned prune keeps (D13), and no more:
// what the plan deletes and an undeclared object without the managed tag
// (a hand-made tag, say) stay out of the export's view; what the plan keeps
// or syncs, and what is managed but not planned, stay in it.
func TestPlannedOnlyShowsWhatIsKept(t *testing.T) {
	managed := []interface{}{map[string]interface{}{"slug": "gitops"}}
	objs := []client.Object{
		{"id": 1, "name": "kept", "tags": managed},
		{"id": 2, "name": "deleted", "tags": managed},
		{"id": 3, "name": "declared"},
		{"id": 4, "name": "hand-made"},
		{"id": 5, "name": "managed, not planned", "tags": managed},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"count": len(objs), "next": nil, "results": objs})
	}))
	defer srv.Close()
	c, err := client.NewClient(srv.URL, "test-token", true)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{"dcim/devices#1": true, "dcim/devices#2": false, "dcim/devices#3": true}
	got, err := plannedOnly{c, ids}.List("/api/dcim/devices/", nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, o := range got {
		names = append(names, o["name"].(string)+"#"+string(rune('0'+utils.GetIDFromObject(o))))
	}
	if want := []string{"kept#1", "declared#3", "managed, not planned#5"}; !reflect.DeepEqual(names, want) {
		t.Errorf("shown %q, want %q", names, want)
	}
	if err := proposeKept(c, nil, []client.ChangeRecord{{Action: client.ActionUpdate}}, nil); err != nil {
		t.Errorf("nothing kept: %v", err)
	}
}
