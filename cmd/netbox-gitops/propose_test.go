// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// netBoxWith serves objs at every list endpoint named in it, and nothing
// anywhere else.
func netBoxWith(t *testing.T, objs map[string][]client.Object) *client.NetBoxClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list := objs[strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/"), "/")]
		if list == nil {
			list = []client.Object{}
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"count": len(list), "next": nil, "results": list})
	}))
	t.Cleanup(srv.Close)
	c, err := client.NewClient(srv.URL, "test-token", true)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var managedTag = []interface{}{map[string]interface{}{"slug": "gitops"}}

// drift --write proposes what the planned prune keeps (D13), and no more:
// what the plan deletes and an undeclared object without the managed tag
// (a hand-made tag, say) stay out of the export's view; what the plan keeps
// or syncs, and what is managed but not planned, stay in it.
func TestPlannedOnlyShowsWhatIsKept(t *testing.T) {
	c := netBoxWith(t, map[string][]client.Object{"dcim/devices": {
		{"id": 1, "name": "kept", "tags": managedTag},
		{"id": 2, "name": "deleted", "tags": managedTag},
		{"id": 3, "name": "declared"},
		{"id": 4, "name": "hand-made"},
		{"id": 5, "name": "managed, not planned", "tags": managedTag},
	}})
	ids := map[string]bool{"dcim/devices#1": true, "dcim/devices#2": false, "dcim/devices#3": true}
	got, err := plannedOnly{c, ids}.List("/api/dcim/devices/", nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, o := range got {
		names = append(names, o["name"].(string)+"#"+strconv.Itoa(utils.GetIDFromObject(o)))
	}
	if want := []string{"kept#1", "declared#3", "managed, not planned#5"}; !reflect.DeepEqual(names, want) {
		t.Errorf("shown %q, want %q", names, want)
	}
}

// What drift --write adds for the kept objects stays only when the
// repository still loads and the plan after it is no larger; otherwise every
// file is as it was before, a new one gone and an existing one restored.
func TestProposeKeptIsCheckedLikeTheFindings(t *testing.T) {
	oldDir, oldWrite := dataDir, driftWrite
	t.Cleanup(func() { dataDir, driftWrite = oldDir, oldWrite })
	driftWrite = true
	c := netBoxWith(t, map[string][]client.Object{"dcim/sites": {{"id": 1, "name": "Kept", "slug": "kept", "tags": managedTag}}})
	planned := []client.ChangeRecord{{Action: client.ActionKeep, App: "dcim", Endpoint: "sites", Object: "slug=kept", ID: 1}}
	files := func() []string {
		var out []string
		_ = filepath.WalkDir(dataDir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				content, _ := os.ReadFile(p) // #nosec G304 -- the test's own directory
				out = append(out, strings.TrimPrefix(p, dataDir)+": "+string(content))
			}
			return err
		})
		return out
	}
	load := func() (*loader.Dataset, error) { return &loader.Dataset{}, nil }
	for name, tc := range map[string]struct {
		load   func() (*loader.Dataset, error)
		replan []client.ChangeRecord
		stays  bool
	}{
		"the plan got smaller": {load, nil, true},
		"the plan got larger":  {load, []client.ChangeRecord{{Action: client.ActionCreate, App: "dcim", Endpoint: "racks", Object: "name=x"}}, false},
		"it no longer loads":   {func() (*loader.Dataset, error) { return nil, errors.New("broken") }, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			dataDir = t.TempDir()
			if err := os.MkdirAll(filepath.Join(dataDir, "definitions", "sites"), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dataDir, "definitions", "sites", "sites.yaml"), []byte("- { name: Other, slug: other }\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := files()
			replan := func(*loader.Dataset) ([]client.ChangeRecord, error) { return tc.replan, nil }
			if err := proposeKept(c, nil, &loader.Dataset{}, planned, nil, tc.load, replan, utils.NewDiscardLogger()); err != nil {
				t.Fatal(err)
			}
			after := files()
			if written := strings.Contains(strings.Join(after, "\n"), "slug: kept"); written != tc.stays {
				t.Errorf("the kept site written: %v, want %v\n%s", written, tc.stays, strings.Join(after, "\n"))
			}
			if !tc.stays && !reflect.DeepEqual(after, before) {
				t.Errorf("files after %q, want %q", after, before)
			}
		})
	}
	if err := proposeKept(c, nil, nil, []client.ChangeRecord{{Action: client.ActionUpdate}}, nil, nil, nil, nil); err != nil {
		t.Errorf("nothing kept: %v", err)
	}
}

// 15e B2: drift --write proposes the kept objects whenever the planned prune
// keeps any, also when nobody edited NetBox in the change-log window and the
// detector therefore planned nothing; without --write nothing is planned.
func TestProposeKeptWithoutEdits(t *testing.T) {
	oldDir, oldWrite := dataDir, driftWrite
	t.Cleanup(func() { dataDir, driftWrite = oldDir, oldWrite })
	dataDir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "definitions", "sites"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "definitions", "sites", "sites.yaml"), []byte("- { name: Other, slug: other }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := netBoxWith(t, map[string][]client.Object{"dcim/sites": {{"id": 1, "name": "Kept", "slug": "kept", "tags": managedTag}}})
	plans := 0
	plan := func() ([]client.ChangeRecord, error) {
		plans++
		return []client.ChangeRecord{{Action: client.ActionKeep, App: "dcim", Endpoint: "sites", Object: "slug=kept", ID: 1}}, nil
	}
	driftWrite = false
	if planned, err := keptPlan(false, nil, plan); err != nil || planned != nil || plans != 0 {
		t.Fatalf("without --write: planned %v, %d plans, err %v; want none", planned, plans, err)
	}
	driftWrite = true
	planned, err := keptPlan(false, nil, plan)
	if err != nil {
		t.Fatal(err)
	}
	load := func() (*loader.Dataset, error) { return &loader.Dataset{}, nil }
	replan := func(*loader.Dataset) ([]client.ChangeRecord, error) { return nil, nil }
	if err := proposeKept(c, nil, &loader.Dataset{}, planned, nil, load, replan, utils.NewDiscardLogger()); err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(filepath.Join(dataDir, "definitions", "sites", "sites.yaml")) // #nosec G304 -- the test's own directory
	if !strings.Contains(string(written), "slug: kept") {
		t.Errorf("the kept site is not proposed without an edit in the window:\n%s", written)
	}
}

// The proof of a proposal ignores the updates that only add the gitops tag
// (ID 1): declaring a kept device takes it, and what NetBox made for it,
// under management. Any other tag change still counts.
func TestWithoutManagedTagUpdates(t *testing.T) {
	tags := func(ids ...int) []interface{} {
		var out []interface{}
		for _, id := range ids {
			out = append(out, map[string]interface{}{"id": float64(id)})
		}
		return out
	}
	got := withoutManagedTagUpdates([]client.ChangeRecord{
		{Action: client.ActionUpdate, Endpoint: "console-ports", Fields: map[string]interface{}{"tags": []int{1}}, Before: map[string]interface{}{"tags": tags()}},
		{Action: client.ActionUpdate, Endpoint: "interfaces", Fields: map[string]interface{}{"tags": []int{1, 5}}, Before: map[string]interface{}{"tags": tags(5)}},
		{Action: client.ActionUpdate, Endpoint: "devices", Fields: map[string]interface{}{"tags": []int{1, 7}}, Before: map[string]interface{}{"tags": tags(1)}},
		{Action: client.ActionUpdate, Endpoint: "sites", Fields: map[string]interface{}{"tags": []int{1}, "name": "x"}, Before: map[string]interface{}{"tags": tags()}},
	}, 1)
	if len(got) != 2 || got[0].Endpoint != "devices" || got[1].Endpoint != "sites" {
		t.Errorf("got %+v, want the two updates that only add the gitops tag dropped", got)
	}
}

// The drift client is a dry-run client: the gitops tag's ID is read from
// NetBox, or the proof of a proposal would never recognise the tag it adds.
func TestManagedTagIDOfTheDriftClient(t *testing.T) {
	c := netBoxWith(t, map[string][]client.Object{"extras/tags": {{"id": 3, "slug": "gitops", "name": "GitOps"}}})
	if got := managedTagID(c); got != 3 {
		t.Errorf("managed tag ID %d, want 3 read from NetBox", got)
	}
}
