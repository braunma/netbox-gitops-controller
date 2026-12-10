// SPDX-License-Identifier: Apache-2.0

package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/changeset"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// unkeyed are the prune targets without a key function: nothing of theirs
// is ever deleted as removed by a commit. Every target has one now.
var unkeyed []string

// Every prune target has a key function or is listed as having none, and
// every key function is for a prune target: a new target cannot come in
// without deciding how a commit removes its objects.
func TestEveryPruneTargetHasAKeyOrIsListed(t *testing.T) {
	targets := map[string]bool{}
	for _, tg := range pruneTargets(allPhases()) {
		kind := tg.App + "/" + tg.Endpoint
		targets[kind] = true
		if _, keyed := changeset.NetBoxKeys[kind]; keyed == slices.Contains(unkeyed, kind) {
			t.Errorf("%s: give it a key function in changeset.NetBoxKeys, or list it in unkeyed (never deleted as removed)", kind)
		}
	}
	for kind := range changeset.NetBoxKeys {
		if !targets[kind] {
			t.Errorf("%s has a key function but is no prune target", kind)
		}
	}
}

// pruneFixture is the scope fixture with srv-02 removed by a commit after
// the one on record.
func pruneFixture(t *testing.T) (f *scopeFixture, first, second string) {
	f = newScopeFixture(t)
	first = f.git("rev-parse", "HEAD")
	f.write("inventory/hardware/active/servers.yaml",
		"- { name: \"srv-01\", site: \"berlin\", role: \"server\", device_type: \"server\" }\n")
	second = f.commit("remove srv-02")
	return f, first, second
}

// gone runs pruneGate on the fixture and returns whether srv-02 counts as
// removed, and whether the run may advance the base once the devices were
// pruned (as main decides it: no removed key held).
func (f *scopeFixture) gone(t *testing.T) (removed, advance bool) {
	t.Helper()
	sc, _, ds := f.decide()
	gate, advance := pruneGate(sc.repo, sc.paths, sc.state, &ds, utils.NewDiscardLogger())
	key, why := gate.Decide("dcim", "devices", nil)(client.Object{"name": "srv-02"})
	return key == "srv-02" && why == "", advance && len(gate.Held()) == 0
}

func TestPruneBase(t *testing.T) {
	t.Run("removed by a commit since the record", func(t *testing.T) {
		f, first, _ := pruneFixture(t)
		f.recorded(first)
		if removed, advance := f.gone(t); !removed || !advance {
			t.Errorf("removed %v advance %v, want both", removed, advance)
		}
	})
	t.Run("a change-based run between two pruning runs", func(t *testing.T) {
		f, first, second := pruneFixture(t)
		d := "commit=" + second + " settings=" + f.settings() + " pruned=" + first + " at=2026-11-28T12:00:00Z"
		f.description = &d
		if removed, _ := f.gone(t); !removed {
			t.Error("the removal a change-based run already synced is not deleted by the next pruning run")
		}
	})
	t.Run("an interrupted run keeps the base", func(t *testing.T) {
		f, first, _ := pruneFixture(t)
		d := "sync in progress or interrupted; the next sync is a full one pruned=" + first
		f.description = &d
		if removed, _ := f.gone(t); !removed {
			t.Error("the base of an interrupted run is lost")
		}
	})
	t.Run("no record", func(t *testing.T) {
		f, _, _ := pruneFixture(t)
		if removed, advance := f.gone(t); removed || !advance {
			t.Errorf("removed %v advance %v, want nothing removed and the base set", removed, advance)
		}
	})
	t.Run("a shallow clone", func(t *testing.T) {
		f, _, _ := pruneFixture(t)
		f.recorded(strings.Repeat("ab", 20))
		sc, _, _ := f.decide()
		_, _, why, retry := pruneBase(sc.repo, sc.paths, sc.state)
		if !strings.Contains(why, "GIT_DEPTH: 0") || !retry {
			t.Errorf("why %q retry %v", why, retry)
		}
		if removed, advance := f.gone(t); removed || advance {
			t.Errorf("removed %v advance %v, want neither", removed, advance)
		}
	})
	t.Run("a side branch does not move the base", func(t *testing.T) {
		f, first, second := pruneFixture(t)
		d := "commit=" + second + " settings=" + f.settings() + " pruned=" + second + " at=2026-11-28T12:00:00Z"
		f.description = &d
		f.git("checkout", "-q", "-b", "side", first)
		f.write("inventory/hardware/active/servers.yaml", "[]\n")
		f.commit("side: remove both")
		if removed, advance := f.gone(t); removed || advance {
			t.Errorf("removed %v advance %v, want neither", removed, advance)
		}
		dryRun = true
		sc, _, _ := f.decide()
		if _, _, why, _ := pruneBase(sc.repo, sc.paths, sc.state); why != "" {
			t.Errorf("a dry run on the branch plans from where it left: %s", why)
		}
	})
	t.Run("uncommitted data", func(t *testing.T) {
		f, first, _ := pruneFixture(t)
		f.recorded(first)
		f.write("inventory/hardware/active/more.yaml", "[]\n")
		if removed, advance := f.gone(t); removed || advance {
			t.Errorf("removed %v advance %v, want neither", removed, advance)
		}
	})
	t.Run("YAML at the base that does not load", func(t *testing.T) {
		f := newScopeFixture(t)
		f.write("inventory/hardware/active/servers.yaml", "- { name: \"srv-01\", nonsense: [\n")
		broken := f.commit("broken")
		f.devices("")
		f.commit("fixed")
		f.recorded(broken)
		// The base stays: moving it would drop what was removed since.
		if removed, advance := f.gone(t); removed || advance {
			t.Errorf("removed %v advance %v, want neither", removed, advance)
		}
		sc, _, _ := f.decide()
		if _, _, why, retry := pruneBase(sc.repo, sc.paths, sc.state); !retry || !strings.Contains(why, "pruned=") || !strings.Contains(why, "deletions.yaml") {
			t.Errorf("why %q retry %v, want the base kept and how to recover", why, retry)
		}
	})
	t.Run("deletions.yaml counts only committed", func(t *testing.T) {
		f, first, _ := pruneFixture(t)
		f.recorded(first)
		f.write("deletions.yaml", "- { kind: dcim/devices, key: srv-09, id: 9 }\n")
		listed := func() string {
			sc, _, ds := f.decide()
			gate, _ := pruneGate(sc.repo, sc.paths, sc.state, &ds, utils.NewDiscardLogger())
			o := client.Object{"id": float64(9), "name": "srv-09"}
			_, why := gate.Decide("dcim", "devices", []client.Object{o})(o)
			return why
		}
		if why := listed(); why == "" {
			t.Error("an uncommitted deletions.yaml deletes")
		}
		if removed, advance := f.gone(t); removed || advance {
			t.Errorf("removed %v advance %v, want neither", removed, advance)
		}
		f.commit("list srv-09")
		if why := listed(); why != "" {
			t.Errorf("a committed entry is kept: %s", why)
		}
	})
	t.Run("no git", func(t *testing.T) {
		if _, _, why, _ := pruneBase(nil, nil, client.SyncState{}); !strings.Contains(why, "git") {
			t.Errorf("why %q", why)
		}
	})
}

// 15e A8: a file renamed to an ignored name since the base parks its
// objects; they are not removed by a commit, and the prune keeps them. A
// parked file that does not load removes nothing either.
func TestPruneKeepsParkedObjects(t *testing.T) {
	f := newScopeFixture(t)
	first := f.git("rev-parse", "HEAD")
	f.write("inventory/hardware/active/servers.yaml",
		"- { name: \"srv-01\", site: \"berlin\", role: \"server\", device_type: \"server\" }\n")
	f.write("inventory/hardware/active/_parked.yaml",
		"- { name: \"srv-02\", site: \"berlin\", role: \"server\", device_type: \"server\" }\n")
	f.commit("park srv-02")
	f.recorded(first)
	if removed, advance := f.gone(t); removed || !advance {
		t.Errorf("removed %v advance %v, want srv-02 kept and the base set", removed, advance)
	}
	f.write("inventory/hardware/active/_parked.yaml", "- { name: \"srv-02\", nonsense: [\n")
	f.commit("break the parked file")
	if removed, advance := f.gone(t); removed || advance {
		t.Errorf("removed %v advance %v, want srv-02 kept and the base kept", removed, advance)
	}
	// What a commit removed while the parked file did not load still goes
	// once it loads again: the base did not move past it.
	f.write("inventory/hardware/active/_parked.yaml", "[]\n")
	f.commit("unpark: srv-02 removed for good")
	if removed, advance := f.gone(t); !removed || !advance {
		t.Errorf("removed %v advance %v, want srv-02 removed once the parked file loads", removed, advance)
	}
}

// 15e B4: a base lost to rewritten history says how to recover: which field
// of which state to reset, or from where to run --full --prune.
func TestPruneBaseLostSaysHowToRecover(t *testing.T) {
	f, first, second := pruneFixture(t)
	d := "commit=" + second + " settings=" + f.settings() + " pruned=" + second + " at=2026-11-28T12:00:00Z"
	f.description = &d
	f.git("checkout", "-q", "-b", "rewritten", first)
	f.write("inventory/hardware/active/servers.yaml", "[]\n")
	f.commit("rewritten")
	sc, _, _ := f.decide()
	_, _, why, _ := pruneBase(sc.repo, sc.paths, sc.state)
	for _, want := range []string{"pruned=", "gitops-state", "--full --prune", short(second)} {
		if !strings.Contains(why, want) {
			t.Errorf("why %q does not say %q", why, want)
		}
	}
}

// A run that pruned records its commit as pruned=; a run that did not keeps
// the earlier one.
func TestRecordWritesThePruneBase(t *testing.T) {
	logger := utils.NewDiscardLogger()
	for _, pruned := range []bool{false, true} {
		f, first, second := pruneFixture(t)
		f.recorded(first)
		sc, c, _ := f.decide()
		sc.begin(c, logger)
		sc.pruned = pruned
		sc.record(c, logger)
		want := first
		if pruned {
			want = second
		}
		if !strings.Contains(*f.description, " pruned="+want+" ") {
			t.Errorf("pruned %v: tag %q, want pruned=%s", pruned, *f.description, want)
		}
	}
}

// An ignored file that does not load (work in progress) spoils neither
// commit-based deletion nor the base, nor the other ignored files: srv-02,
// removed by a commit and named nowhere, goes; what the broken file names
// would be kept.
func TestPruneBrokenIgnoredFileDoesNotStopDeletion(t *testing.T) {
	f, first, _ := pruneFixture(t)
	f.write("inventory/hardware/active/_wip-servers.yaml", "- { name: \"srv-01\", site: [\n")
	f.write("inventory/hardware/active/_parked.yaml",
		"- { name: \"srv-03\", site: \"berlin\", role: \"server\", device_type: \"server\" }\n")
	f.commit("a work-in-progress file and a parked one")
	f.recorded(first)
	if removed, advance := f.gone(t); !removed || !advance {
		t.Errorf("removed %v advance %v, want srv-02 removed and the base set", removed, advance)
	}
}

// The gate says when no base is known, and why: drift --write then proposes
// none of what the prune keeps, which may be what a commit removed.
func TestPruneGateSaysWhenNoBaseIsKnown(t *testing.T) {
	f, first, _ := pruneFixture(t)
	f.recorded(first)
	sc, _, ds := f.decide()
	if gate, _ := pruneGate(sc.repo, sc.paths, sc.state, &ds, utils.NewDiscardLogger()); gate.NoBase != "" {
		t.Errorf("with a base: NoBase = %q", gate.NoBase)
	}
	f.write("inventory/hardware/active/more.yaml", "- { name: \"srv-09\", site: \"berlin\", role: \"server\", device_type: \"server\" }\n")
	sc, _, ds = f.decide()
	if gate, _ := pruneGate(sc.repo, sc.paths, sc.state, &ds, utils.NewDiscardLogger()); !strings.Contains(gate.NoBase, "uncommitted") {
		t.Errorf("with uncommitted changes: NoBase = %q", gate.NoBase)
	}
}

// What a commit after the prune base added and a later one removed counts as
// removed: the change-based sync announced it, the prune deletes it.
func TestPruneCountsWhatCommitsSinceTheBaseAddedAndRemoved(t *testing.T) {
	f, first, _ := pruneFixture(t)
	f.recorded(first)
	f.write("inventory/hardware/active/more.yaml", "- { name: \"srv-09\", site: \"berlin\", role: \"server\", device_type: \"server\" }\n")
	f.commit("add srv-09")
	f.write("inventory/hardware/active/more.yaml", "[]\n")
	f.commit("remove srv-09")
	sc, _, ds := f.decide()
	gate, advance := pruneGate(sc.repo, sc.paths, sc.state, &ds, utils.NewDiscardLogger())
	if key, why := gate.Decide("dcim", "devices", nil)(client.Object{"name": "srv-09"}); key != "srv-09" || why != "" || !advance {
		t.Errorf("srv-09: key %q why %q advance %v, want it deleted and the base moved", key, why, advance)
	}
}

// A commit since the base whose YAML does not load does not hold the base:
// it would hold it for ever. What only it declared is kept, never deleted.
func TestPruneUnloadableCommitDoesNotHoldTheBase(t *testing.T) {
	f, first, _ := pruneFixture(t)
	f.recorded(first)
	f.write("inventory/hardware/active/broken.yaml", "- { name: \"srv-01\", site: [\n")
	f.commit("a broken file")
	f.write("inventory/hardware/active/broken.yaml", "[]\n")
	f.commit("fixed")
	if removed, advance := f.gone(t); !removed || !advance {
		t.Errorf("removed %v advance %v, want srv-02 removed and the base moved", removed, advance)
	}
}
