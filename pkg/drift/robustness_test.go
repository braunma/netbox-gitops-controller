// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
)

// rejectingUserFilter is a NetBox that answers a user__n filter the way
// NetBox does when it names an account that no longer exists.
type rejectingUserFilter struct {
	*fakeNetBox
	err error
}

func (r rejectingUserFilter) ObjectChanges(filters map[string]interface{}) ([]client.ObjectChange, error) {
	if _, ok := filters["user__n"]; ok {
		if r.err != nil {
			return nil, r.err
		}
		return nil, fmt.Errorf("reading the change log: %w", &client.APIError{Status: 400, Body: `{"user": ["Select a valid choice."]}`})
	}
	return r.fakeNetBox.ObjectChanges(filters)
}

func aliceChangesTheSerial(nb *fakeNetBox) {
	nb.set("dcim/devices", 2, "serial", "S2-NEW")
	nb.change("alice", "update", "dcim.device", 2,
		data{"serial": "S2", "name": "srv-02", "site": 1.0}, data{"serial": "S2-NEW", "name": "srv-02", "site": 1.0})
}

// A controller account that was deleted makes NetBox reject the user
// filter; the detection reads without it and still sees the person.
func TestARejectedUserFilterIsReadAgainWithoutIt(t *testing.T) {
	dir, nb, load := fixture(t)
	aliceChangesTheSerial(nb)
	rep, err := Detect(rejectingUserFilter{fakeNetBox: nb}, Options{Plan: noPlan, Head: load(), Base: load(), DataDir: dir})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if f := only(t, rep, Changed, "serial"); f.User != "alice" {
		t.Errorf("got %+v", f)
	}
}

// Only the sync's own writes to the state tag make an account the
// controller. A person who recoloured the tag is still a person, and the
// tag itself, never declared, is not reported.
func TestEditingTheStateTagByHandDoesNotMakeAController(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.change("alice", "update", "extras.tag", 9,
		data{"slug": "gitops-state", "color": "9e9e9e"}, data{"slug": "gitops-state", "color": "ff0000"})
	// Nor does typing something into its description: only a note in the
	// sync's own form is the sync's.
	nb.change("alice", "update", "extras.tag", 9,
		data{"slug": "gitops-state", "description": syncNote}, data{"slug": "gitops-state", "description": "do not delete"})
	aliceChangesTheSerial(nb)
	rep := detect(t, nb, dir, load(), load())
	if len(rep.Controllers) != 1 || rep.Controllers[0] != "bot" {
		t.Errorf("controllers = %v, want only bot", rep.Controllers)
	}
	if f := only(t, rep, Changed, "serial"); f.User != "alice" {
		t.Errorf("got %+v", f)
	}
}

// The change log names an address's interface by an object-type ID; with
// no object types read, a detection must fail instead of guessing.
func TestNoObjectTypesIsAnError(t *testing.T) {
	dir, nb, load := fixture(t)
	aliceChangesTheSerial(nb)
	nb.fail = "core/object-types"
	if rep, err := Detect(nb, Options{Plan: noPlan, Head: load(), Base: load(), DataDir: dir}); err == nil {
		t.Errorf("a failed object-types read must be an error, got %+v", rep)
	}
}

// The same CIDR in two VRFs is two prefixes. A change to one is compared
// with, and written into, that one's declaration.
func TestTheSamePrefixInTwoVRFsIsTwoObjects(t *testing.T) {
	dir, nb, load := fixture(t)
	files := map[string]string{
		"definitions/vrfs/vrfs.yaml": "- name: \"A\"\n- name: \"B\"\n",
		"definitions/prefixes/prefixes.yaml": "- prefix: \"10.9.0.0/24\"\n  vrf: \"A\"\n  description: \"in a\"\n" +
			"- prefix: \"10.9.0.0/24\"\n  vrf: \"B\"\n  description: \"in b\"\n",
	}
	for rel, content := range files {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	choice := func(v string) map[string]interface{} { return map[string]interface{}{"value": v} }
	nb.objects["ipam/vrfs"] = []client.Object{
		{"id": 1.0, "name": "A", "tags": tagRefs("gitops")}, {"id": 2.0, "name": "B", "tags": tagRefs("gitops")},
	}
	nb.objects["ipam/prefixes"] = []client.Object{
		{"id": 51.0, "prefix": "10.9.0.0/24", "vrf": ref(1, "", "A"), "status": choice("active"), "description": "in a (edited)", "tags": tagRefs("gitops")},
		{"id": 52.0, "prefix": "10.9.0.0/24", "vrf": ref(2, "", "B"), "status": choice("active"), "description": "in b", "tags": tagRefs("gitops")},
	}
	nb.change("alice", "update", "ipam.prefix", 51,
		data{"prefix": "10.9.0.0/24", "vrf": 1.0, "description": "in a"},
		data{"prefix": "10.9.0.0/24", "vrf": 1.0, "description": "in a (edited)"})

	rep := detect(t, nb, dir, load(), load())
	f := only(t, rep, Changed, "description")
	if f.Object != "A/10.9.0.0/24" || f.Old != "in a" {
		t.Fatalf("got %+v, want the prefix in VRF A", f)
	}
	if err := Write(rep, WriteOptions{Reload: func() (*loader.Dataset, error) { return load(), nil }}); err != nil {
		t.Fatal(err)
	}
	if !rep.Findings[0].Written {
		t.Fatalf("not written: %s", rep.Findings[0].NotWritten)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "definitions/prefixes/prefixes.yaml"))
	if !strings.Contains(string(after), "in a (edited)") || !strings.Contains(string(after), `description: "in b"`) {
		t.Errorf("written into the wrong prefix:\n%s", after)
	}
}

// A finding whose edit leaves the file as it was is not in the file, so it
// must not count as recorded.
func TestAFindingLeftOutOfTheFileIsNotReportedAsWritten(t *testing.T) {
	dir, nb, load := fixture(t)
	aliceChangesTheSerial(nb)
	rep := detect(t, nb, dir, load(), load())
	only(t, rep, Changed, "serial")
	// The file already says what the edit would write: nothing changes.
	path := filepath.Join(dir, "inventory/hardware/active/fra1.yaml")
	if err := os.WriteFile(path, []byte(strings.Replace(fixtureDevices, `serial: "S2"`, `serial: "S2-NEW"`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(rep, WriteOptions{Reload: func() (*loader.Dataset, error) { return load(), nil }}); err != nil {
		t.Fatal(err)
	}
	if f := rep.Findings[0]; f.Written || f.NotWritten == "" {
		t.Errorf("got Written=%v NotWritten=%q, want it reported as not written", f.Written, f.NotWritten)
	}
}

// An edit to one device must not lose another device of the file, even
// though an object of the same type was touched.
func TestAnEditThatLosesAnotherObjectIsPutBack(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.set("dcim/devices", 1, "serial", "S1")
	nb.change("alice", "update", "dcim.device", 1,
		data{"serial": "", "name": "srv-01", "site": 1.0}, data{"serial": "S1", "name": "srv-01", "site": 1.0})
	rep := detect(t, nb, dir, load(), load())
	if f := only(t, rep, Changed, "serial"); f.Object != "fra1/srv-01" {
		t.Fatalf("got %+v", f)
	}

	// The first load is the repository before the edit; every load after
	// it loses srv-02, as a broken edit of its lines would.
	loads := 0
	reload := func() (*loader.Dataset, error) {
		ds := load()
		if loads++; loads > 1 {
			kept := ds.Devices[:0]
			for _, d := range ds.Devices {
				if d.Name != "srv-02" {
					kept = append(kept, d)
				}
			}
			ds.Devices = kept
		}
		return ds, nil
	}
	if err := Write(rep, WriteOptions{Reload: reload}); err != nil {
		t.Fatal(err)
	}
	f := rep.Findings[0]
	if f.Written || !strings.Contains(f.NotWritten, "dropped") {
		t.Errorf("got Written=%v NotWritten=%q, want it refused for dropping srv-02", f.Written, f.NotWritten)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "inventory/hardware/active/fra1.yaml")); string(after) != fixtureDevices {
		t.Errorf("the file was not put back:\n%s", after)
	}
}

// Values a sync replaced are not "held by the YAML"; the headline says so.
func TestTheHeadlineMentionsValuesLostToASync(t *testing.T) {
	rep := &Report{Entries: 2, Controllers: []string{"bot"}, Lost: []string{"device fra1/srv-02: serial S2-UI"}}
	h := rep.headline()
	if strings.Contains(h, "holds all of it") || !strings.Contains(h, "1 value") {
		t.Errorf("headline = %q", h)
	}
}

// Only NetBox's own "bad request" is answered with the larger read; another
// failure whose text happens to hold the number is a failure.
func TestAnotherErrorIsNotReadAgainWithoutTheFilter(t *testing.T) {
	dir, nb, load := fixture(t)
	aliceChangesTheSerial(nb)
	for _, err := range []error{
		errors.New("Get http://netbox/api/core/object-changes/?limit=400: timeout"),
		&client.APIError{Status: 502, Body: "upstream sent 400 bytes"},
	} {
		if _, got := Detect(rejectingUserFilter{nb, err}, Options{Plan: noPlan, Head: load(), Base: load(), DataDir: dir}); got == nil {
			t.Errorf("%v: want the error, got a report", err)
		}
	}
}
