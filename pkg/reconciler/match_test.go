// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"reflect"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
)

type matchDecl struct{ name, previous string }

func runMatch(t *testing.T, declared []matchDecl, managed []client.Object, fallback func(matchDecl) (int, error)) matchResult {
	t.Helper()
	res, err := matchObjects(matchInput[matchDecl]{
		declared:  declared,
		managed:   managed,
		key:       func(d matchDecl) string { return d.name },
		objectKey: func(o client.Object) string { s, _ := o["name"].(string); return s },
		previous:  func(d matchDecl) string { return d.previous },
		fallback:  fallback,
	})
	if err != nil {
		t.Fatalf("matchObjects() error = %v", err)
	}
	return res
}

func TestMatchObjects(t *testing.T) {
	managed := []client.Object{
		{"id": 1, "name": "a"},
		{"id": 2, "name": "old-b"},
		{"id": 3, "name": "c"},
		{"id": 4, "name": "unused"},
	}
	res := runMatch(t, []matchDecl{
		{name: "a"},
		{name: "b", previous: "old-b"},
		// The old name is declared itself and keeps its device.
		{name: "c2", previous: "c"},
		{name: "c"},
		{name: "new"},
	}, managed, func(d matchDecl) (int, error) {
		if d.name == "new" {
			return 9, nil
		}
		return 0, nil
	})
	if want := []int{1, 2, 0, 3, 9}; !reflect.DeepEqual(res.ids, want) {
		t.Errorf("ids = %v, want %v", res.ids, want)
	}
	if want := []bool{false, true, false, false, false}; !reflect.DeepEqual(res.renamed, want) {
		t.Errorf("renamed = %v, want %v", res.renamed, want)
	}
	if want := []bool{false, false, false, false, true}; !reflect.DeepEqual(res.adopted, want) {
		t.Errorf("adopted = %v, want %v", res.adopted, want)
	}
	if len(res.undeclared) != 1 || res.undeclared[0]["id"] != 4 {
		t.Errorf("undeclared = %v, want object 4", res.undeclared)
	}
}

func TestMatchObjectsReportsEveryDuplicateWithoutFallback(t *testing.T) {
	managed := []client.Object{
		{"id": 1, "name": "a"}, {"id": 2, "name": "a"},
		{"id": 3, "name": "old"}, {"id": 4, "name": "old"},
		// Not consulted by this run: not reported.
		{"id": 5, "name": "x"}, {"id": 6, "name": "x"},
	}
	res := runMatch(t, []matchDecl{{name: "a"}, {name: "b", previous: "old"}, {name: "new"}}, managed,
		func(matchDecl) (int, error) {
			t.Fatal("fallback asked although the match failed")
			return 0, nil
		})
	if len(res.duplicates) != 2 || res.duplicates[0].key != "a" || res.duplicates[1].key != "old" {
		t.Errorf("duplicates = %+v, want a and old", res.duplicates)
	}
}

// fallbackUnclaimed gets the managed objects no key claimed, the same list
// for every call, and a managed object it returns counts as matched.
func TestMatchObjectsFallbackUnclaimed(t *testing.T) {
	managed := []client.Object{{"id": 1, "name": "a"}, {"id": 2, "name": "old"}, {"id": 3, "name": "gone"}}
	var seen [][]int
	res, err := matchObjects(matchInput[matchDecl]{
		declared:  []matchDecl{{name: "a"}, {name: "new"}, {name: "other"}},
		managed:   managed,
		key:       func(d matchDecl) string { return d.name },
		objectKey: func(o client.Object) string { s, _ := o["name"].(string); return s },
		fallbackUnclaimed: func(d matchDecl, unclaimed []client.Object) (int, error) {
			var ids []int
			for _, o := range unclaimed {
				ids = append(ids, o["id"].(int))
			}
			seen = append(seen, ids)
			if d.name == "new" {
				return 2, nil
			}
			return 0, nil
		},
	})
	if err != nil {
		t.Fatalf("matchObjects() error = %v", err)
	}
	if want := [][]int{{2, 3}, {2, 3}}; !reflect.DeepEqual(seen, want) {
		t.Errorf("unclaimed = %v, want %v", seen, want)
	}
	if want := []int{1, 2, 0}; !reflect.DeepEqual(res.ids, want) {
		t.Errorf("ids = %v, want %v", res.ids, want)
	}
	if len(res.undeclared) != 1 || res.undeclared[0]["id"] != 3 {
		t.Errorf("undeclared = %v, want object 3", res.undeclared)
	}
}
