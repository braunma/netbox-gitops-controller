// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// The driver (decide) once per step, on a kind of its own: things, kept as
// racks in the fake NetBox, keyed by name, with a serial and a slot as
// secondary identities and adopted by name.

type thing struct {
	name, renameFrom, serial, slot string
	skipped                        bool
}

var thingKind = matchKind{label: "thing", app: "dcim", endpoint: "racks",
	placement: func(obj client.Object) string { return "slot " + fmt.Sprint(obj["slot"]) }}

type driverFixture struct {
	f   *fakeNetBox
	c   *client.NetBoxClient
	log *bytes.Buffer
	// others are the things out of the run's scope; adoptBy, when set, is
	// the field the adopt lookup filters on in place of the name.
	others  []thing
	adoptBy func(thing) map[string]interface{}
}

func newDriverFixture(t *testing.T) *driverFixture {
	t.Helper()
	log := &bytes.Buffer{}
	previous := utils.DefaultOutput()
	utils.SetDefaultOutput(log)
	t.Cleanup(func() { utils.SetDefaultOutput(previous) })
	f, c := newFakeNetBox(t)
	return &driverFixture{f: f, c: c, log: log}
}

func (m *driverFixture) seed(name, serial, slot string, managed bool) int {
	obj := client.Object{"name": name, "serial": serial, "slot": slot}
	if managed {
		obj["tags"] = managedTags(m.c)
	}
	return utils.GetIDFromObject(m.f.seed("dcim", "racks", obj))
}

func field(name, value string) objectTest {
	return func(obj client.Object) (bool, error) { return obj[name] == value, nil }
}

func (m *driverFixture) decide(moves bool, report bool, things ...thing) (matchResult, error) {
	in := matchInput[thing]{
		record: m.c, kind: thingKind, declared: things, others: m.others, list: true, report: report,
		key:        func(d thing) string { return d.name },
		objectKey:  objectName,
		previous:   func(d thing) string { return d.renameFrom },
		name:       func(d thing) string { return d.name },
		renameFrom: func(d thing) string { return d.renameFrom },
		skipped:    func(d thing) bool { return d.skipped },
		identities: []identity[thing]{
			func(d thing) (string, objectTest) {
				if d.serial == "" {
					return "", nil
				}
				return "serial " + d.serial, field("serial", d.serial)
			},
			func(d thing) (string, objectTest) {
				if d.slot == "" {
					return "", nil
				}
				return "slot " + d.slot, field("slot", d.slot)
			},
		},
		adopt: func(d thing) []adoptLookup {
			if m.adoptBy != nil {
				return []adoptLookup{{filter: m.adoptBy(d), where: "by slot " + d.slot}}
			}
			return []adoptLookup{{filter: map[string]interface{}{"name": d.name}, where: "anywhere"}}
		},
		previousLookup: func(d thing) map[string]interface{} {
			if d.renameFrom == "" {
				return nil
			}
			return map[string]interface{}{"name": d.renameFrom}
		},
	}
	if moves {
		in.moved = func(d thing, old client.Object, id int) string { return thingKind.movedText(old, id, d.name) }
	}
	return in.decide()
}

func requireIDs(t *testing.T, res matchResult, err error, want ...int) {
	t.Helper()
	if err != nil {
		t.Fatalf("decide() error = %v", err)
	}
	if fmt.Sprint(res.ids) != fmt.Sprint(want) {
		t.Errorf("ids = %v, want %v", res.ids, want)
	}
}

func requireError(t *testing.T, err error, wants ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("decide() error = nil, want an error")
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
}

func TestDecideKeyAndPreviousKey(t *testing.T) {
	m := newDriverFixture(t)
	a, old := m.seed("a", "", "", true), m.seed("old-b", "", "", true)
	res, err := m.decide(false, false, thing{name: "a"}, thing{name: "b", renameFrom: "old-b"})
	requireIDs(t, res, err, a, old)
	if !strings.Contains(m.log.String(), "Renaming thing old-b → b") {
		t.Errorf("no rename line:\n%s", m.log.String())
	}
}

// An identity finds an unclaimed managed object; a kind whose identities
// mean a move logs a move, any other a key edited in NetBox.
func TestDecideIdentityTakesTheUnclaimedObject(t *testing.T) {
	for _, moves := range []bool{false, true} {
		m := newDriverFixture(t)
		id := m.seed("a-gui", "S-1", "", true)
		res, err := m.decide(moves, false, thing{name: "a", serial: "S-1"})
		requireIDs(t, res, err, id)
		want := fmt.Sprintf("Thing a (ID: %d) is called a-gui in NetBox (found by its serial S-1): renamed in NetBox, reverted", id)
		if moves {
			want = fmt.Sprintf("Moving thing a-gui (ID: %d) from slot  to a", id)
		}
		if !strings.Contains(m.log.String(), want) {
			t.Errorf("log does not contain %q:\n%s", want, m.log.String())
		}
	}
}

// The identities are tried in order; the first that finds objects decides.
func TestDecideIdentitiesInOrder(t *testing.T) {
	m := newDriverFixture(t)
	bySlot := m.seed("x", "", "U10", true)
	res, err := m.decide(false, false, thing{name: "a", serial: "S-NONE", slot: "U10"})
	requireIDs(t, res, err, bySlot)
}

func TestDecideTwoCandidatesStopTheRun(t *testing.T) {
	m := newDriverFixture(t)
	x, y := m.seed("x", "S-1", "", true), m.seed("y", "S-1", "", true)
	_, err := m.decide(false, false, thing{name: "a", serial: "S-1"})
	requireError(t, err, fmt.Sprintf("x (ID %d", x), fmt.Sprintf("y (ID %d", y), "not clear which", "nothing was changed in the thing phase")
}

func TestDecideOneObjectTwoDeclarationsStopTheRun(t *testing.T) {
	m := newDriverFixture(t)
	m.seed("x", "S-1", "", true)
	_, err := m.decide(false, false, thing{name: "a", serial: "S-1"}, thing{name: "b", serial: "S-1"})
	requireError(t, err, "things a (by serial S-1) and b (by serial S-1) both identify")
}

// An object one of a skipped declaration's identities finds may be its
// own: no other declaration takes it.
func TestDecideSkippedDeclarationKeepsItsObject(t *testing.T) {
	m := newDriverFixture(t)
	m.seed("x", "S-1", "", true)
	res, err := m.decide(false, false, thing{name: "s", serial: "S-1", skipped: true}, thing{name: "a", serial: "S-1"})
	requireIDs(t, res, err, 0, 0)
	if !strings.Contains(m.log.String(), "may be the one of a thing skipped") {
		t.Errorf("no warning:\n%s", m.log.String())
	}
}

func TestDecideAdoptsTheOneUntaggedObject(t *testing.T) {
	m := newDriverFixture(t)
	id := m.seed("a", "", "", false)
	res, err := m.decide(false, false, thing{name: "a"})
	requireIDs(t, res, err, id)
	if !res.adopted[0] || len(res.read) != 1 {
		t.Errorf("adopted = %v, read = %v", res.adopted, res.read)
	}

	m = newDriverFixture(t)
	m.seed("a", "", "", false)
	m.seed("a", "", "", false)
	_, err = m.decide(false, false, thing{name: "a"})
	requireError(t, err, "2 things of that name exist anywhere and none is tagged")
}

func TestDecideDuplicateKeysAndUntaggedRenameFromStopTheRun(t *testing.T) {
	m := newDriverFixture(t)
	m.seed("a", "", "", true)
	m.seed("a", "", "", true)
	_, err := m.decide(false, false, thing{name: "a"})
	requireError(t, err, "1 thing name(s) are held by more than one thing")

	m = newDriverFixture(t)
	m.seed("old", "", "", false)
	_, err = m.decide(false, false, thing{name: "new", renameFrom: "old"})
	requireError(t, err, "rename_from old matches an object that is not managed by this tool")
}

func TestDecideReportsUndeclared(t *testing.T) {
	m := newDriverFixture(t)
	m.seed("a", "", "", true)
	gone := m.seed("gone", "", "", true)
	if _, err := m.decide(false, true, thing{name: "a"}); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("gone (ID %d, slot )", gone); !strings.Contains(m.log.String(), want) ||
		!strings.Contains(m.log.String(), "1 thing(s) tagged gitops in NetBox are not declared") {
		t.Errorf("log does not report %q:\n%s", want, m.log.String())
	}
}

// A run limited in scope: the object of a declaration it leaves out is not
// another declaration's, whether it is under the left-out one's name, its
// rename_from, or found by its identity. It is not undeclared either.
func TestDecideLeavesTheObjectsOfDeclarationsOutOfScope(t *testing.T) {
	t.Run("under its name", func(t *testing.T) {
		// sw-a moved from U10 to U12 in the YAML, not synced yet; sw-b is
		// declared at U10 and is the only device in scope.
		m := newDriverFixture(t)
		m.seed("sw-a", "", "U10", true)
		m.others = []thing{{name: "sw-a", slot: "U12"}}
		res, err := m.decide(false, false, thing{name: "sw-b", slot: "U10"})
		requireIDs(t, res, err, 0)
		if len(res.undeclared) != 0 {
			t.Errorf("undeclared = %v, want none", res.undeclared)
		}
	})
	t.Run("under its rename_from", func(t *testing.T) {
		m := newDriverFixture(t)
		m.seed("old", "", "U10", true)
		m.others = []thing{{name: "new", renameFrom: "old"}}
		res, err := m.decide(false, false, thing{name: "b", slot: "U10"}, thing{name: "c", renameFrom: "old"})
		requireIDs(t, res, err, 0, 0)
	})
	t.Run("found by its identity", func(t *testing.T) {
		m := newDriverFixture(t)
		m.seed("a-gui", "S-1", "U10", true)
		m.others = []thing{{name: "a", serial: "S-1"}}
		res, err := m.decide(false, false, thing{name: "b", slot: "U10"})
		requireIDs(t, res, err, 0)
		if !strings.Contains(m.log.String(), "not in this run's scope") {
			t.Errorf("no warning:\n%s", m.log.String())
		}
	})
	t.Run("not adopted", func(t *testing.T) {
		m := newDriverFixture(t)
		m.seed("sw-a", "", "U10", true)
		m.others = []thing{{name: "sw-a"}}
		m.adoptBy = func(d thing) map[string]interface{} { return map[string]interface{}{"slot": d.slot} }
		res, err := m.decide(false, false, thing{name: "sw-b", slot: "U10"})
		requireIDs(t, res, err, 0)
	})
}

// Two declarations whose adopt lookups find the same untagged object stop
// the run: each would overwrite the other's attributes on every sync.
func TestDecideOneUntaggedObjectAdoptedTwiceStopsTheRun(t *testing.T) {
	m := newDriverFixture(t)
	m.seed("x", "", "U1", false)
	m.adoptBy = func(d thing) map[string]interface{} { return map[string]interface{}{"slot": d.slot} }
	_, err := m.decide(false, false, thing{name: "a", slot: "U1"}, thing{name: "b", slot: "U1"})
	requireError(t, err, "things a (by adoption by slot U1) and b (by adoption by slot U1) both find the thing x", "nothing was changed in the thing phase")
}

// A managed object a rename_from claimed is not adopted by another
// declaration whose lookup finds it.
func TestDecideDoesNotAdoptAnObjectARenameClaimed(t *testing.T) {
	m := newDriverFixture(t)
	old := m.seed("old", "", "U1", true)
	m.adoptBy = func(d thing) map[string]interface{} { return map[string]interface{}{"slot": d.slot} }
	res, err := m.decide(false, false, thing{name: "a", renameFrom: "old"}, thing{name: "b", slot: "U1"})
	requireIDs(t, res, err, old, 0)
}
