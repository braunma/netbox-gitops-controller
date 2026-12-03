// SPDX-License-Identifier: Apache-2.0

package client

import (
	"errors"
	"testing"
)

// ApplyWith asks Miss only when the lookup (after Select) found nothing, and
// never costs a request more than Apply when the lookup finds the object.
func TestApplyWithMissIsNotAskedOnAHit(t *testing.T) {
	ats := newApplyTestServer(t, []Object{{"id": 5, "name": "Core", "slug": "core", "tags": []interface{}{map[string]interface{}{"id": 1}}}})
	c := newApplyTestClient(ats.srv, 1)
	asked := false
	_, err := c.ApplyWith("dcim", "sites", map[string]interface{}{"slug": "core"},
		map[string]interface{}{"name": "Core", "slug": "core"},
		Fallback{Miss: func([]Object) (Object, error) { asked = true; return nil, nil }})
	if err != nil {
		t.Fatalf("ApplyWith() error = %v", err)
	}
	if asked {
		t.Error("Miss was asked although the lookup found the object")
	}
	if got := c.RequestCount(); got != 1 {
		t.Errorf("ApplyWith() made %d requests, want 1 (the lookup)", got)
	}
}

func TestApplyWithMissUpdatesTheObjectItReturns(t *testing.T) {
	ats := newApplyTestServer(t, nil)
	c := newApplyTestClient(ats.srv, 1)
	_, err := c.ApplyWith("dcim", "sites", map[string]interface{}{"slug": "core"},
		map[string]interface{}{"name": "Core", "slug": "core"},
		Fallback{Miss: func([]Object) (Object, error) {
			return Object{"id": 9, "name": "Core", "slug": "old", "tags": []interface{}{map[string]interface{}{"id": 1}}}, nil
		}})
	if err != nil {
		t.Fatalf("ApplyWith() error = %v", err)
	}
	if len(ats.mutations) != 1 || ats.mutations[0].method != "PATCH" || ats.mutations[0].path != "/api/dcim/sites/9/" {
		t.Fatalf("mutations = %+v, want one PATCH of object 9", ats.mutations)
	}
	if ats.mutations[0].body["slug"] != "core" {
		t.Errorf("PATCH body = %v, want the slug", ats.mutations[0].body)
	}
}

func TestApplyWithMissErrorWritesNothing(t *testing.T) {
	ats := newApplyTestServer(t, nil)
	c := newApplyTestClient(ats.srv, 1)
	_, err := c.ApplyWith("dcim", "sites", map[string]interface{}{"slug": "core"},
		map[string]interface{}{"name": "Core", "slug": "core"},
		Fallback{Miss: func([]Object) (Object, error) { return nil, errors.New("ambiguous") }})
	if err == nil || err.Error() != "ambiguous" {
		t.Fatalf("ApplyWith() error = %v, want Miss's error", err)
	}
	if len(ats.mutations) != 0 || len(c.Recorder().Records()) != 0 {
		t.Errorf("wrote %+v / recorded %+v, want nothing", ats.mutations, c.Recorder().Records())
	}
}

// Select narrows the lookup's result; Miss sees what the lookup returned.
func TestApplyWithSelectNarrowsAndMissSeesTheLookup(t *testing.T) {
	ats := newApplyTestServer(t, []Object{{"id": 3, "slug": "core", "scope_id": 1}, {"id": 4, "slug": "core", "scope_id": 2}})
	c := newApplyTestClient(ats.srv, 1)
	var seen int
	_, err := c.ApplyWith("ipam", "vlan-groups", map[string]interface{}{"slug": "core"},
		map[string]interface{}{"name": "Core", "slug": "core"},
		Fallback{
			Select: func([]Object) []Object { return nil },
			Miss:   func(found []Object) (Object, error) { seen = len(found); return nil, nil },
		})
	if err != nil {
		t.Fatalf("ApplyWith() error = %v", err)
	}
	if seen != 2 {
		t.Errorf("Miss saw %d objects, want the 2 the lookup returned", seen)
	}
	if len(ats.mutations) != 1 || ats.mutations[0].method != "POST" {
		t.Errorf("mutations = %+v, want one create", ats.mutations)
	}
}

// A lookup scoped by an object only planned in this run is new: no lookup,
// no Miss.
func TestApplyWithUnresolvedLookupSkipsMiss(t *testing.T) {
	ats := newApplyTestServer(t, nil)
	c := newApplyTestClient(ats.srv, 1)
	asked := false
	_, err := c.ApplyWith("ipam", "vlan-groups", map[string]interface{}{"slug": "core", "site_id": 0},
		map[string]interface{}{"name": "Core", "slug": "core"},
		Fallback{Miss: func([]Object) (Object, error) { asked = true; return nil, nil }})
	if err != nil {
		t.Fatalf("ApplyWith() error = %v", err)
	}
	if asked {
		t.Error("Miss was asked for a lookup scoped by a planned object")
	}
}
