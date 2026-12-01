// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// fakeNetBox serves list endpoints from a map and a change log from a
// slice, which is all a detection reads.
type fakeNetBox struct {
	objects map[string][]client.Object
	log     []client.ObjectChange
	fail    string
}

func (f *fakeNetBox) List(path string, filters map[string]interface{}) ([]client.Object, error) {
	ep := strings.TrimSuffix(strings.TrimPrefix(path, "/api/"), "/")
	if f.fail != "" && ep == f.fail {
		return nil, os.ErrDeadlineExceeded
	}
	out := f.objects[ep]
	if slug, ok := filters["slug"]; ok {
		var match []client.Object
		for _, o := range out {
			if o["slug"] == slug {
				match = append(match, o)
			}
		}
		return match, nil
	}
	return out, nil
}

func (f *fakeNetBox) ObjectChanges(filters map[string]interface{}) ([]client.ObjectChange, error) {
	var out []client.ObjectChange
	for _, e := range f.log {
		if typ, ok := filters["changed_object_type"]; ok && e.ObjectType != typ {
			continue
		}
		switch ids := filters["changed_object_id"].(type) {
		case int:
			if e.ObjectID != ids {
				continue
			}
		case []int:
			found := false
			for _, id := range ids {
				found = found || id == e.ObjectID
			}
			if !found {
				continue
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func ref(id int, slug, name string) map[string]interface{} {
	return map[string]interface{}{"id": float64(id), "slug": slug, "name": name}
}

func tagRefs(slugs ...string) []interface{} {
	var out []interface{}
	for _, s := range slugs {
		out = append(out, map[string]interface{}{"slug": s, "name": tagName[s]})
	}
	return out
}

var tagName = map[string]string{"gitops": "GitOps Managed", "prod": "Production", "lab": "Lab", "gpu": "GPU"}

const fixtureDevices = `# Server in Frankfurt
defaults:
  site: "fra1"
  role: "server"
  device_type: "r650"
  status: "planned"   # noch nicht live
  tags: ["prod"]

devices:
  - name: "srv-01"
    tags: ["lab"]
    interfaces:
      - name: "eth0"
        description: "uplink"
        ip: "10.0.0.5/24"

  - name: "srv-02"
    serial: "S2"
`

// syncNote is a description of the state tag as the sync writes it.
const syncNote = "commit=0123456789abcdef0123456789abcdef01234567 settings=s1 at=2026-12-01T08:00:00Z (written by netbox-gitops; do not edit)"

// fixture writes a small repository and returns a NetBox that matches it,
// as it is after the controller ("bot") synced it.
func fixture(t *testing.T) (string, *fakeNetBox, func() *loader.Dataset) {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"definitions/sites/sites.yaml":        "- name: \"Frankfurt\"\n  slug: \"fra1\"\n- name: \"Berlin\"\n  slug: \"ber1\"\n",
		"definitions/roles/roles.yaml":        "- name: \"Server\"\n  slug: \"server\"\n  color: \"00ff00\"\n",
		"definitions/extras/tags.yaml":        "- { name: \"Production\", slug: \"prod\", color: \"ff0000\" }\n- { name: \"Lab\", slug: \"lab\", color: \"00ff00\" }\n- { name: \"GPU\", slug: \"gpu\", color: \"0000ff\" }\n",
		"definitions/vlans/vlans.yaml":        "- name: \"mgmt\"\n  vid: 10\n  site: \"fra1\"\n  description: \"management\"\n- name: \"data\"\n  vid: 20\n  site: \"fra1\"\n",
		"definitions/device_types/r650.yaml":  "manufacturer: \"Dell\"\nmodel: \"R650\"\nslug: \"r650\"\nu_height: 1\ninterfaces:\n  - name: \"eth0\"\n    type: \"1000base-t\"\n  - name: \"eth1\"\n    type: \"1000base-t\"\n",
		"inventory/hardware/active/fra1.yaml": fixtureDevices,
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
	load := func() *loader.Dataset {
		dl := loader.NewDataLoader(dir, utils.NewDiscardLogger())
		ds, err := dl.LoadDataset(loader.DatasetOptions{})
		if err != nil {
			t.Fatalf("the fixture does not load: %v", err)
		}
		return &ds
	}

	site := ref(1, "fra1", "Frankfurt")
	choice := func(v string) map[string]interface{} { return map[string]interface{}{"value": v} }
	device := func(id int, name, serial string, tags []interface{}) client.Object {
		return client.Object{
			"id": float64(id), "name": name, "site": site, "role": ref(1, "server", "Server"),
			"device_type": ref(1, "r650", "R650"), "status": choice("planned"), "serial": serial,
			"asset_tag": nil, "tags": tags,
		}
	}
	iface := func(id, dev int, name, description string) client.Object {
		return client.Object{
			"id": float64(id), "name": name, "device": map[string]interface{}{"id": float64(dev)},
			"type": choice("1000base-t"), "description": description, "enabled": true, "tags": tagRefs("gitops"),
			"tagged_vlans": []interface{}{},
		}
	}
	nb := &fakeNetBox{objects: map[string][]client.Object{
		"extras/tags": {
			{"id": 1.0, "slug": "gitops", "name": "GitOps Managed"}, {"id": 2.0, "slug": "prod", "name": "Production"},
			{"id": 3.0, "slug": "lab", "name": "Lab"}, {"id": 4.0, "slug": "gpu", "name": "GPU"},
			{"id": 9.0, "slug": "gitops-state", "name": "GitOps Sync State"},
		},
		"dcim/sites": {
			{"id": 1.0, "slug": "fra1", "name": "Frankfurt", "status": choice("active"), "tags": tagRefs("gitops")},
			{"id": 2.0, "slug": "ber1", "name": "Berlin", "status": choice("active"), "tags": tagRefs("gitops")},
		},
		"dcim/device-roles": {{"id": 1.0, "slug": "server", "name": "Server", "color": "00ff00"}},
		"dcim/device-types": {{"id": 1.0, "slug": "r650", "model": "R650", "manufacturer": ref(1, "dell", "Dell")}},
		"dcim/interface-templates": {
			{"id": 1.0, "name": "eth0", "device_type": map[string]interface{}{"id": 1.0}, "type": choice("1000base-t")},
			{"id": 2.0, "name": "eth1", "device_type": map[string]interface{}{"id": 1.0}, "type": choice("1000base-t")},
		},
		"ipam/vlans": {
			{"id": 1.0, "name": "mgmt", "vid": 10.0, "site": site, "status": choice("active"), "description": "management", "tags": tagRefs("gitops")},
			{"id": 2.0, "name": "data", "vid": 20.0, "site": site, "status": choice("active"), "description": "", "tags": tagRefs("gitops")},
		},
		"dcim/devices": {
			device(1, "srv-01", "", tagRefs("gitops", "prod", "lab")),
			device(2, "srv-02", "S2", tagRefs("gitops", "prod")),
		},
		"dcim/interfaces": {
			iface(11, 1, "eth0", "uplink"), iface(12, 1, "eth1", ""),
			iface(21, 2, "eth0", ""), iface(22, 2, "eth1", ""),
		},
		"ipam/ip-addresses": {{
			"id": 100.0, "address": "10.0.0.5/24", "status": choice("active"), "dns_name": "", "description": "",
			"assigned_object_type": "dcim.interface", "assigned_object_id": 11.0, "tags": tagRefs("gitops"),
		}},
		"core/object-types": {{"id": 7.0, "app_label": "dcim", "model": "interface"}},
	}}
	nb.change("bot", "update", "extras.tag", 9, data{"description": ""}, data{"description": syncNote})
	return dir, nb, load
}

// change appends an entry to the fake's change log, a minute after the last.
func (f *fakeNetBox) change(user, action, typ string, id int, pre, post data) {
	f.log = append(f.log, client.ObjectChange{
		ID: len(f.log) + 1, Time: time.Date(2026, 12, 1, 8, len(f.log), 0, 0, time.UTC),
		User: user, Action: action, ObjectType: typ, ObjectID: id, Pre: pre, Post: post,
		Repr: typ,
	})
}

// set changes a field of an object the fake holds.
func (f *fakeNetBox) set(endpoint string, id int, field string, value interface{}) {
	for _, o := range f.objects[endpoint] {
		if utils.GetIDFromObject(o["id"]) == id {
			o[field] = value
		}
	}
}

// noPlan is the plan of a sync that looked at nothing: the detector then
// finds declarations by the identity an object had before it was changed.
func noPlan() ([]client.ChangeRecord, error) { return nil, nil }

func detect(t *testing.T, nb *fakeNetBox, dir string, head, base *loader.Dataset) *Report {
	t.Helper()
	rep, err := Detect(nb, Options{Plan: noPlan, Head: head, Base: base, DataDir: dir, Now: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	return rep
}

func only(t *testing.T, rep *Report, class Class, field string) Finding {
	t.Helper()
	if len(rep.Findings) != 1 {
		t.Fatalf("got %d findings, want one: %+v", len(rep.Findings), rep.Findings)
	}
	f := rep.Findings[0]
	if f.Class != class || f.Field != field {
		t.Fatalf("got %s %q, want %s %q: %+v", f.Class, f.Field, class, field, f)
	}
	return f
}

func TestNothingByPeopleIsNoDriftAndNeedsNoFullRead(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.fail = "dcim/devices" // must not be read at all
	rep := detect(t, nb, dir, load(), nil)
	if rep.Drift() || len(rep.Controllers) != 1 || rep.Controllers[0] != "bot" {
		t.Errorf("got %+v", rep)
	}
}

func TestWithoutASyncOnRecordItRefuses(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.log = nil
	if _, err := Detect(nb, Options{Plan: noPlan, Head: load(), DataDir: dir}); err != ErrNoController {
		t.Errorf("got %v, want ErrNoController", err)
	}
}

func TestAFailedReadReportsNothing(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.change("alice", "update", "dcim.device", 2, data{"serial": "S2"}, data{"serial": "S2b"})
	nb.fail = "dcim/interfaces"
	if rep, err := Detect(nb, Options{Plan: noPlan, Head: load(), DataDir: dir}); err == nil {
		t.Errorf("a failed read must be an error, got %+v", rep)
	}
}

func TestAFieldEditIsWrittenWhereItIsDeclared(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.set("dcim/devices", 2, "serial", "S2-NEW")
	nb.change("alice", "update", "dcim.device", 2, data{"serial": "S2", "name": "srv-02", "site": 1.0}, data{"serial": "S2-NEW", "name": "srv-02", "site": 1.0})
	rep := detect(t, nb, dir, load(), load())
	f := only(t, rep, Changed, "serial")
	if f.Object != "fra1/srv-02" || f.User != "alice" || f.Old != "S2" || f.New != "S2-NEW" {
		t.Errorf("got %+v", f)
	}
	if err := Write(rep, WriteOptions{Reload: func() (*loader.Dataset, error) { return load(), nil }}); err != nil {
		t.Fatal(err)
	}
	if !rep.Findings[0].Written {
		t.Fatalf("not written: %s", rep.Findings[0].NotWritten)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "inventory/hardware/active/fra1.yaml"))
	gone, added := diffLines(fixtureDevices, string(after))
	if len(gone) != 1 || len(added) != 1 || added[0] != `    serial: "S2-NEW"` {
		t.Errorf("diff: -%v +%v", gone, added)
	}
	// Recorded: the next detection finds nothing.
	if again := detect(t, nb, dir, load(), load()); again.Drift() || again.Recorded != 1 {
		t.Errorf("after the write: %+v", again)
	}
}

func TestAPendingYAMLChangeIsNotDriftAndABothSidesChangeIsAConflict(t *testing.T) {
	dir, nb, load := fixture(t)
	base := load()
	// The YAML moves srv-02's serial on; nobody has applied it.
	path := filepath.Join(dir, "inventory/hardware/active/fra1.yaml")
	if err := os.WriteFile(path, []byte(strings.Replace(fixtureDevices, `serial: "S2"`, `serial: "S2-YAML"`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep := detect(t, nb, dir, load(), base); rep.Drift() {
		t.Fatalf("a pending YAML change was reported: %+v", rep.Findings)
	}
	// Now a person changes the same field in NetBox.
	nb.set("dcim/devices", 2, "serial", "S2-UI")
	nb.change("alice", "update", "dcim.device", 2, data{"serial": "S2", "name": "srv-02", "site": 1.0}, data{"serial": "S2-UI", "name": "srv-02", "site": 1.0})
	rep := detect(t, nb, dir, load(), base)
	only(t, rep, Conflict, "serial")
	if err := Write(rep, WriteOptions{Reload: func() (*loader.Dataset, error) { return load(), nil }}); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(path); !strings.Contains(string(after), "S2-YAML") || strings.Contains(string(after), "S2-UI") {
		t.Errorf("a conflict was written:\n%s", after)
	}
	// Once the sync has applied the YAML, the controller wrote last.
	nb.set("dcim/devices", 2, "serial", "S2-YAML")
	nb.change("bot", "update", "dcim.device", 2, data{"serial": "S2-UI"}, data{"serial": "S2-YAML"})
	if rep := detect(t, nb, dir, load(), load()); rep.Drift() || rep.Overwritten != 1 {
		t.Errorf("after the sync: %+v", rep)
	}
}

func TestTagsAreAddedToTheEntrysOwnList(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.set("dcim/devices", 1, "tags", tagRefs("gitops", "prod", "lab", "gpu"))
	nb.change("alice", "update", "dcim.device", 1,
		data{"name": "srv-01", "site": 1.0, "tags": []interface{}{"GitOps Managed", "Production", "Lab"}},
		data{"name": "srv-01", "site": 1.0, "tags": []interface{}{"GitOps Managed", "Production", "Lab", "GPU"}})
	rep := detect(t, nb, dir, load(), load())
	only(t, rep, Changed, "tags")
	if err := Write(rep, WriteOptions{Reload: func() (*loader.Dataset, error) { return load(), nil }}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "inventory/hardware/active/fra1.yaml"))
	if !strings.Contains(string(after), `tags: ["lab", "gpu"]`) || !strings.Contains(string(after), `  tags: ["prod"]`) {
		t.Errorf("the default's tag was copied or the defaults changed:\n%s", after)
	}
}

func TestTheGitopsTagRemovedByHandIsReportedOnItsOwn(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.set("dcim/devices", 2, "tags", tagRefs("prod"))
	nb.change("alice", "update", "dcim.device", 2,
		data{"name": "srv-02", "site": 1.0, "tags": []interface{}{"GitOps Managed", "Production"}},
		data{"name": "srv-02", "site": 1.0, "tags": []interface{}{"Production"}})
	only(t, detect(t, nb, dir, load(), load()), Untagged, "tags")
}

func TestADeletedDeclaredDeviceNeedsADecision(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.objects["dcim/devices"] = nb.objects["dcim/devices"][:1]
	nb.objects["dcim/interfaces"] = nb.objects["dcim/interfaces"][:2]
	nb.change("alice", "delete", "dcim.interface", 21, data{"name": "eth0", "device": 2.0}, nil)
	nb.change("alice", "delete", "dcim.device", 2, data{"name": "srv-02", "site": 1.0}, nil)
	rep := detect(t, nb, dir, load(), load())
	f := only(t, rep, Deleted, "")
	if f.Object != "fra1/srv-02" || f.edit != nil {
		t.Errorf("got %+v", f)
	}
}

func TestARenamedThenDeletedObjectIsFoundUnderItsDeclaredName(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.objects["dcim/devices"] = nb.objects["dcim/devices"][:1]
	nb.objects["dcim/interfaces"] = nb.objects["dcim/interfaces"][:2]
	nb.change("alice", "update", "dcim.device", 2, data{"name": "srv-02", "site": 1.0}, data{"name": "srv-02-old", "site": 1.0})
	nb.change("alice", "delete", "dcim.device", 2, data{"name": "srv-02-old", "site": 1.0}, nil)
	rep := detect(t, nb, dir, load(), load())
	f := only(t, rep, Deleted, "")
	if f.Object != "fra1/srv-02" || !f.AtStake() {
		t.Errorf("got %+v", f)
	}

	// The same for a part: an interface renamed, then deleted.
	dir, nb, load = fixture(t)
	nb.objects["dcim/interfaces"] = nb.objects["dcim/interfaces"][1:]
	nb.change("alice", "update", "dcim.interface", 11, data{"name": "eth0", "device": 1.0}, data{"name": "old-eth0", "device": 1.0})
	nb.change("alice", "delete", "dcim.interface", 11, data{"name": "old-eth0", "device": 1.0}, nil)
	rep = detect(t, nb, dir, load(), load())
	f = only(t, rep, Deleted, "")
	if f.Object != "fra1/srv-01" || f.Entry != "interface eth0" {
		t.Errorf("got %+v", f)
	}
}

func TestARenameIsOneChangeOfTheName(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.set("dcim/devices", 2, "name", "srv-02b")
	nb.change("alice", "update", "dcim.device", 2, data{"name": "srv-02", "site": 1.0}, data{"name": "srv-02b", "site": 1.0})
	rep := detect(t, nb, dir, load(), load())
	f := only(t, rep, Changed, "name")
	if f.Object != "fra1/srv-02" || f.New != "srv-02b" {
		t.Errorf("got %+v", f)
	}
	if err := Write(rep, WriteOptions{Reload: func() (*loader.Dataset, error) { return load(), nil }}); err != nil {
		t.Fatal(err)
	}
	if !rep.Findings[0].Written {
		t.Errorf("not written: %s", rep.Findings[0].NotWritten)
	}
}

func TestAnUndeclaredObjectIsOfferedNotWritten(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.objects["dcim/sites"] = append(nb.objects["dcim/sites"], client.Object{"id": 3.0, "slug": "muc1", "name": "Munich", "tags": []interface{}{}})
	nb.change("alice", "create", "dcim.site", 3, nil, data{"slug": "muc1", "name": "Munich"})
	f := only(t, detect(t, nb, dir, load(), load()), Unmanaged, "")
	if f.Object != "muc1" || f.edit != nil {
		t.Errorf("got %+v", f)
	}
}

func TestAnInterfaceFieldOnATemplatePortGetsAnEntry(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.set("dcim/interfaces", 22, "description", "by hand")
	nb.change("alice", "update", "dcim.interface", 22, data{"name": "eth1", "device": 2.0, "description": ""}, data{"name": "eth1", "device": 2.0, "description": "by hand"})
	rep := detect(t, nb, dir, load(), load())
	f := only(t, rep, Changed, "description")
	if f.Entry != "interface eth1" {
		t.Errorf("got %+v", f)
	}
	if err := Write(rep, WriteOptions{Reload: func() (*loader.Dataset, error) { return load(), nil }}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "inventory/hardware/active/fra1.yaml"))
	if !rep.Findings[0].Written || !strings.Contains(string(after), "    interfaces:\n      - name: \"eth1\"\n        description: \"by hand\"\n") {
		t.Errorf("written=%v (%s):\n%s", rep.Findings[0].Written, rep.Findings[0].NotWritten, after)
	}
}

func TestAnAddressMovedToAnotherInterface(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.set("ipam/ip-addresses", 100, "assigned_object_id", 21.0)
	nb.change("alice", "update", "ipam.ipaddress", 100,
		data{"address": "10.0.0.5/24", "assigned_object_type": 7.0, "assigned_object_id": 11.0},
		data{"address": "10.0.0.5/24", "assigned_object_type": 7.0, "assigned_object_id": 21.0})
	rep := detect(t, nb, dir, load(), load())
	if len(rep.Findings) != 2 {
		t.Fatalf("want the old and the new interface, got %+v", rep.Findings)
	}
	if err := Write(rep, WriteOptions{Reload: func() (*loader.Dataset, error) { return load(), nil }}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "inventory/hardware/active/fra1.yaml"))
	text := string(after)
	if strings.Count(text, "10.0.0.5/24") != 1 || !strings.Contains(strings.SplitN(text, "srv-02", 2)[1], "10.0.0.5/24") {
		for _, f := range rep.Findings {
			t.Logf("%s %s: written=%v %s", f.Object, f.Entry, f.Written, f.NotWritten)
		}
		t.Errorf("the address must be gone from srv-01 and written on srv-02:\n%s", text)
	}
}

func TestReportsRender(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.set("dcim/devices", 2, "serial", "S2-NEW")
	nb.change("alice", "update", "dcim.device", 2, data{"serial": "S2", "name": "srv-02", "site": 1.0, "comments": ""}, data{"serial": "S2-NEW", "name": "srv-02", "site": 1.0, "comments": "x"})
	rep := detect(t, nb, dir, load(), nil)
	text, md, js := rep.Text(false), rep.Markdown(false), rep.JSON()
	for _, want := range []string{"Drift: 1 change", "device fra1/srv-02", `serial: "S2" → "S2-NEW"`, "alice", "comments", "not known here"} {
		if !strings.Contains(text, want) {
			t.Errorf("text report lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(md, "### To record in the YAML (1)") || !strings.Contains(md, "**device fra1/srv-02**") {
		t.Errorf("markdown:\n%s", md)
	}
	if !js.Drift || len(js.Findings) != 1 || js.Findings[0].NetBox != "S2-NEW" || len(js.NotCarried) != 1 {
		t.Errorf("json: %+v", js)
	}
}
