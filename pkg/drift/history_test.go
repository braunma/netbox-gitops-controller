// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"testing"
	"time"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
)

type data = map[string]interface{}

// log builds a change log from (user, action, pre, post) entries, a minute
// apart.
func log(entries ...client.ObjectChange) []client.ObjectChange {
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	for i := range entries {
		entries[i].ID = i + 1
		entries[i].Time = start.Add(time.Duration(i) * time.Minute)
	}
	return entries
}

func update(user string, pre, post data) client.ObjectChange {
	return client.ObjectChange{User: user, Action: "update", Pre: pre, Post: post}
}

func newDetector() *detector {
	return &detector{controllers: map[string]bool{"bot": true}, ignored: map[string]bool{"scanner": true}, rep: &Report{}}
}

func TestAPersonWhoWroteLastOwnsTheField(t *testing.T) {
	h := newDetector().read(log(
		update("bot", data{"status": "planned", "serial": ""}, data{"status": "active", "serial": ""}),
		update("alice", data{"status": "active", "serial": ""}, data{"status": "offline", "serial": "S1"}),
	))
	if len(h.fields) != 2 || h.fields["status"].cur != "offline" || h.fields["status"].orig != "active" {
		t.Fatalf("got %+v", h.fields)
	}
	if h.fields["serial"].user != "alice" {
		t.Errorf("the finding must name who changed it: %+v", h.fields["serial"])
	}
}

func TestAFieldTheControllerWroteSinceIsNotThePersons(t *testing.T) {
	// The merged-but-unapplied case in reverse: alice changed the serial,
	// then a sync wrote it. Whatever NetBox holds now is the YAML's word.
	h := newDetector().read(log(
		update("alice", data{"serial": "A", "status": "active"}, data{"serial": "B", "status": "planned"}),
		update("bot", data{"serial": "B", "status": "planned"}, data{"serial": "C", "status": "planned"}),
	))
	if _, owned := h.fields["serial"]; owned {
		t.Errorf("serial was written by the controller last: %+v", h.fields)
	}
	if _, owned := h.fields["status"]; !owned {
		t.Errorf("status is still the person's: %+v", h.fields)
	}
	if h.overwritten != 1 {
		t.Errorf("overwritten = %d, want 1", h.overwritten)
	}
}

func TestChangedAndChangedBackIsNoChange(t *testing.T) {
	h := newDetector().read(log(
		update("alice", data{"serial": "A"}, data{"serial": "B"}),
		update("bob", data{"serial": "B"}, data{"serial": "A"}),
	))
	if len(h.fields) != 0 || h.reverted != 1 {
		t.Errorf("fields %+v, reverted %d", h.fields, h.reverted)
	}
}

func TestTheStartingPointIsBeforeTheFirstOfSeveralChanges(t *testing.T) {
	h := newDetector().read(log(
		update("bot", data{"serial": ""}, data{"serial": "A"}),
		update("alice", data{"serial": "A"}, data{"serial": "B"}),
		update("bob", data{"serial": "B"}, data{"serial": "C"}),
	))
	got := h.fields["serial"]
	if got.orig != "A" || got.cur != "C" || got.user != "bob" {
		t.Errorf("got %+v, want from A to C by bob", got)
	}
}

func TestRepresentationIsNotAChange(t *testing.T) {
	// NetBox logs an entry for a save that changed nothing a sync would
	// see: tags in another order, an empty string where there was null.
	h := newDetector().read(log(
		update("alice",
			data{"tags": []interface{}{"a", "b"}, "description": nil, "last_updated": "t1", "custom_fields": data{"x": nil}},
			data{"tags": []interface{}{"b", "a"}, "description": "", "last_updated": "t2", "custom_fields": data{"x": ""}}),
	))
	if len(h.fields) != 0 {
		t.Errorf("got %+v, want nothing", h.fields)
	}
}

func TestCustomFieldsAreOwnedOneByOne(t *testing.T) {
	h := newDetector().read(log(
		update("alice", data{"custom_fields": data{"a": 1.0, "b": "x"}}, data{"custom_fields": data{"a": 2.0, "b": "x"}}),
	))
	if _, ok := h.fields["custom_fields.a"]; !ok || len(h.fields) != 1 {
		t.Errorf("got %+v, want custom_fields.a alone", h.fields)
	}
}

func TestOtherAutomationIsNotAPerson(t *testing.T) {
	h := newDetector().read(log(
		update("scanner", data{"serial": "A"}, data{"serial": "B"}),
	))
	if len(h.fields) != 0 {
		t.Errorf("got %+v, want nothing", h.fields)
	}
}

func TestADeleteByAPersonIsRememberedAndEndsTheStory(t *testing.T) {
	h := newDetector().read(log(
		update("alice", data{"serial": "A"}, data{"serial": "B"}),
		client.ObjectChange{User: "alice", Action: "delete", Pre: data{"serial": "B"}},
	))
	if h.deleted == nil || h.created != nil || h.reverted != 0 {
		t.Errorf("deleted %v, created %v, reverted %d", h.deleted, h.created, h.reverted)
	}
	// What was changed before the delete is kept for the identity alone.
	if _, orig := h.snapshot(); orig["serial"] != "A" {
		t.Errorf("the object as the YAML last matched it: %+v", orig)
	}
	h = newDetector().read(log(
		client.ObjectChange{User: "bot", Action: "delete", Pre: data{"serial": "B"}},
	))
	if h.deleted != nil {
		t.Errorf("a delete by the controller (a prune) is not a person's")
	}
}

func TestSnapshotGivesTheIdentityBeforeTheRename(t *testing.T) {
	h := newDetector().read(log(
		update("alice", data{"name": "old", "site": 1.0}, data{"name": "new", "site": 1.0}),
	))
	cur, orig := h.snapshot()
	if cur["name"] != "new" || orig["name"] != "old" || orig["site"] != 1.0 {
		t.Errorf("cur %v, orig %v", cur, orig)
	}
}

func TestSame(t *testing.T) {
	for _, c := range []struct {
		key  string
		a, b interface{}
		want bool
	}{
		{"description", nil, "", true},
		{"description", "x ", "x", true},
		{"tags", []interface{}{"a", "b"}, []interface{}{"b", "a"}, true},
		{"tags", nil, []interface{}{}, true},
		{"mtu", 9000, 9000.0, true},
		{"status", nil, "active", true},
		{"status", "", "planned", false},
		{"enabled", nil, true, true},
		{"enabled", nil, false, false},
		{"face", "", "front", true},
		{"description", "a", "b", false},
		{"custom_fields", data{"a": nil}, nil, true},
	} {
		if got := same(c.key, c.a, c.b); got != c.want {
			t.Errorf("same(%s, %v, %v) = %v, want %v", c.key, c.a, c.b, got, c.want)
		}
	}
}

func TestPatchKeepsWhatTheYAMLAdded(t *testing.T) {
	// The YAML has gained "new" since the last sync (merged, not applied);
	// a person added "gpu" and removed "lab" in NetBox. Writing NetBox's
	// list would drop "new".
	got := patch([]string{"prod", "lab", "new"}, []string{"gpu"}, []string{"lab"})
	if len(got) != 3 || got[0] != "prod" || got[1] != "new" || got[2] != "gpu" {
		t.Errorf("got %v", got)
	}
}

func TestADeleteLoggedWithAnEmptyMappingStillShowsWhatWasDeleted(t *testing.T) {
	// NetBox 4.6 logs a delete's postchange_data as {} where 4.2 has null.
	h := newDetector().read(log(
		client.ObjectChange{User: "alice", Action: "delete", Pre: data{"name": "eth0", "device": 7.0}, Post: data{}},
	))
	cur, orig := h.snapshot()
	if h.deleted == nil || cur["name"] != "eth0" || orig["device"] != 7.0 {
		t.Fatalf("deleted=%v cur=%v orig=%v", h.deleted, cur, orig)
	}
}

func TestTheStartingPointDoesNotMoveBehindASync(t *testing.T) {
	// alice created the address on interface 1, a sync adopted it (so the
	// YAML matched there), then she moved it: she started from interface 1,
	// not from "no address".
	h := newDetector().read(log(
		client.ObjectChange{User: "alice", Action: "create", Post: data{"assigned_object_id": 1.0, "tags": []interface{}{}}},
		update("bot", data{"assigned_object_id": 1.0, "tags": []interface{}{}}, data{"assigned_object_id": 1.0, "tags": []interface{}{"GitOps Managed"}}),
		update("alice", data{"assigned_object_id": 1.0}, data{"assigned_object_id": 2.0}),
	))
	if o := h.fields["assigned_object_id"]; o.orig != 1.0 || o.cur != 2.0 {
		t.Fatalf("got %+v", o)
	}
}
