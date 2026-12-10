// SPDX-License-Identifier: Apache-2.0

package client

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// removedByCommit is the PruneDecision of a run in which a commit removed
// every undeclared object: what Prune did with each of them before D13.
func removedByCommit(app, endpoint string, managed []Object) func(Object) (string, string) {
	return func(Object) (string, string) { return "", "" }
}

// pruneD13 runs one prune at dcim/devices and dcim/cables (with the shell
// sweep) and returns the deletes and the kept IDs, from the server for a real
// run and from the plan for a dry run.
func pruneD13(t *testing.T, dryRun bool, decide PruneDecision) (deletes []string, kept []int) {
	t.Helper()
	p, c := newPruneTestServer(t, dryRun)
	c.decide = decide
	ends := []interface{}{map[string]interface{}{"object_id": float64(1)}}
	p.store["dcim/devices"] = []Object{
		managedObj(1, map[string]interface{}{"name": "declared"}),
		managedObj(2, map[string]interface{}{"name": "removed"}),
		managedObj(3, map[string]interface{}{"name": "never-declared"}),
		{"id": float64(4), "name": "by-hand"},
	}
	p.store["dcim/cables"] = []Object{
		managedObj(5, map[string]interface{}{"a_terminations": []interface{}{}, "b_terminations": []interface{}{}}),
		managedObj(6, map[string]interface{}{"a_terminations": ends, "b_terminations": ends}),
	}
	c.MarkSeen("dcim", "devices", 1)
	if err := c.Prune([]PruneTarget{{App: "dcim", Endpoint: "devices"}, {App: "dcim", Endpoint: "cables",
		Also: map[string]interface{}{"unterminated": "true"}, AlsoReason: "has no terminations"}}); err != nil {
		t.Fatal(err)
	}
	for _, ch := range c.Recorder().Records() {
		switch {
		case ch.Action == ActionKeep:
			kept = append(kept, ch.ID)
		case ch.Action == ActionDelete && dryRun:
			deletes = append(deletes, "/api/"+ch.App+"/"+ch.Endpoint+"/"+strconv.Itoa(ch.ID)+"/")
		}
	}
	if !dryRun {
		deletes = p.deletes
	} else if len(p.deletes) != 0 {
		t.Errorf("dry run deleted %v", p.deletes)
	}
	return deletes, kept
}

// Without a decision nothing undeclared is deleted: it is kept and recorded
// as such. The shell sweep is not D13's to decide and still runs, also for a
// managed shell.
func TestPruneDeletesNothingNoCommitRemoved(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		deletes, kept := pruneD13(t, dryRun, nil)
		if want := []string{"/api/dcim/cables/5/"}; !reflect.DeepEqual(deletes, want) {
			t.Errorf("dry run %v: deletes = %v, want only the shell %v", dryRun, deletes, want)
		}
		if want := []int{2, 3, 6}; !reflect.DeepEqual(kept, want) {
			t.Errorf("dry run %v: kept = %v, want %v", dryRun, kept, want)
		}
	}
}

// The decision is asked per object, with every managed object of the kind,
// and deletes exactly what it lets go; a dry run plans the same.
func TestPruneDeletesWhatTheDecisionLetsGo(t *testing.T) {
	decide := func(app, endpoint string, managed []Object) func(Object) (string, string) {
		if endpoint == "devices" && len(managed) != 3 {
			t.Errorf("decision given %d managed devices, want 3", len(managed))
		}
		return func(o Object) (string, string) {
			if o["name"] == "removed" {
				return "removed", ""
			}
			return "", "not removed by a commit"
		}
	}
	real, realKept := pruneD13(t, false, decide)
	plan, planKept := pruneD13(t, true, decide)
	if want := []string{"/api/dcim/devices/2/", "/api/dcim/cables/5/"}; !reflect.DeepEqual(real, want) {
		t.Errorf("deletes = %v, want %v", real, want)
	}
	if !reflect.DeepEqual(real, plan) || !reflect.DeepEqual(realKept, planKept) || !reflect.DeepEqual(realKept, []int{3, 6}) {
		t.Errorf("real run deletes %v keeps %v; dry run plans %v keeps %v", real, realKept, plan, planKept)
	}
}

// The state with a prune base fits NetBox's 200 characters for SHA-1 and
// SHA-256 commits, and reads back; the closing note goes where it does not
// fit. An interrupted run keeps the base.
func TestSyncStateWithPruneBaseFits(t *testing.T) {
	at := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for hashLen, wantLen := range map[int]int{40: 181, 64: 189} {
		s := SyncState{Commit: strings.Repeat("a", hashLen), Pruned: strings.Repeat("b", hashLen), Settings: "0123456789ab", At: at}
		d := s.encode()
		if len(d) != wantLen {
			t.Errorf("SHA length %d: %d characters, want %d: %q", hashLen, len(d), wantLen, d)
		}
		if got := decodeSyncState(d); got != s {
			t.Errorf("decoded %+v, want %+v", got, s)
		}
	}
	if got := decodeSyncState(stateInProgress + " pruned=" + strings.Repeat("c", 40)); got.Commit != "" || got.Pruned != strings.Repeat("c", 40) {
		t.Errorf("in progress: %+v", got)
	}
	if !IsSyncStateNote(stateInProgress + " pruned=" + strings.Repeat("c", 40)) {
		t.Error("the in-progress note with a base is not the sync's own")
	}
}

// 15e B1: a kept undeclared managed object is in the plan (--output json:
// action keep with its key, ID and reason), counted in the summary, and a
// change for --detailed-exitcode, as on main where it was deleted.
func TestKeptObjectsArePlanned(t *testing.T) {
	p, c := newPruneTestServer(t, true)
	c.decide = func(string, string, []Object) func(Object) (string, string) {
		return func(Object) (string, string) { return "never-declared", "not removed by a commit; see drift" }
	}
	p.store["dcim/devices"] = []Object{managedObj(3, map[string]interface{}{"name": "never-declared"})}
	if err := c.Prune([]PruneTarget{{App: "dcim", Endpoint: "devices"}}); err != nil {
		t.Fatal(err)
	}
	summary := c.Recorder().Summary()
	if summary.Keep != 1 || !summary.HasChanges() {
		t.Errorf("summary = %+v, want 1 kept and HasChanges", summary)
	}
	plan := c.Recorder().Plan()
	if len(plan) != 1 || plan[0].Action != ActionKeep {
		t.Fatalf("plan = %+v, want the kept device", plan)
	}
	out, err := json.Marshal(plan[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"action":"keep"`, `"key":"never-declared"`, `"id":3`, `"reason":"not removed by a commit; see drift"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("plan record %s lacks %s", out, want)
		}
	}
}

// A part that goes with its removed owner is left to the owner's delete: no
// delete of its own, and no kept record.
func TestPruneLeavesWhatGoesWithItsOwner(t *testing.T) {
	deletes, kept := pruneD13(t, false, func(_, _ string, _ []Object) func(Object) (string, string) {
		return func(o Object) (string, string) { name, _ := o["name"].(string); return name, PruneWithOwner }
	})
	if len(kept) != 0 || !reflect.DeepEqual(deletes, []string{"/api/dcim/cables/5/"}) {
		t.Errorf("deletes %v kept %v, want only the cable shell deleted and nothing kept", deletes, kept)
	}
}

// An object the run already deleted (in a dry run: plans to delete), a power
// cable the cabling took off, is not decided again: not counted as kept, not
// deleted twice.
func TestPruneSkipsWhatTheRunDeleted(t *testing.T) {
	p, c := newPruneTestServer(t, true)
	c.decide = func(_, _ string, _ []Object) func(Object) (string, string) {
		return func(Object) (string, string) { return "", "kept" }
	}
	p.store["dcim/cables"] = []Object{managedObj(7, map[string]interface{}{"a_terminations": []interface{}{}, "b_terminations": []interface{}{}})}
	c.Recorder().Record(ChangeRecord{Action: ActionDelete, App: "dcim", Endpoint: "cables", ID: 7})
	if err := c.Prune([]PruneTarget{{App: "dcim", Endpoint: "cables", Also: map[string]interface{}{"unterminated": "true"}, AlsoReason: "shell"}}); err != nil {
		t.Fatal(err)
	}
	if s := c.Recorder().Summary(); s.Delete != 1 || s.Keep != 0 {
		t.Errorf("summary %+v, want the one planned delete and nothing kept", s)
	}
}
