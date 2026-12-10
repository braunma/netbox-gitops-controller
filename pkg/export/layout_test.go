// SPDX-License-Identifier: Apache-2.0

package export

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// handMade is a small instance: two servers and a switch at one site, in two
// racks, with a tag.
func handMade() fakeLister {
	s := site(1, "dc1")
	server := client.Object{"id": 3.0, "slug": "server", "name": "Server", "color": "ffffff"}
	sw := client.Object{"id": 4.0, "slug": "switch", "name": "Switch", "color": "ffffff"}
	box := client.Object{"id": 5.0, "slug": "box", "model": "Box", "manufacturer": map[string]interface{}{"name": "Acme"}}
	leaf := client.Object{"id": 6.0, "slug": "leaf", "model": "Leaf", "manufacturer": map[string]interface{}{"name": "Acme"}}
	rack := func(id int, name string) client.Object {
		return client.Object{"id": float64(id), "name": name, "site": s, "u_height": 42.0, "width": 19.0}
	}
	r1, r2 := rack(7, "R1"), rack(8, "R2")
	dev := func(id int, name string, role, dt, r client.Object) client.Object {
		return client.Object{"id": float64(id), "name": name, "site": s, "role": role, "device_type": dt, "rack": r}
	}
	return fakeLister{
		"extras/tags":       {{"id": 2.0, "name": "Blue", "slug": "blue", "color": "0000ff"}},
		"dcim/sites":        {s},
		"dcim/racks":        {r1, r2},
		"dcim/device-roles": {server, sw},
		"dcim/device-types": {box, leaf},
		"dcim/devices": {
			dev(10, "srv-1", server, box, r1), dev(11, "srv-2", server, box, r2), dev(12, "leaf-1", sw, leaf, r1),
		},
	}
}

func fileAt(t *testing.T, res *Result, p string) File {
	t.Helper()
	var paths []string
	for _, f := range res.Files {
		if f.Path == p {
			return f
		}
		paths = append(paths, f.Path)
	}
	t.Fatalf("no file %s in the export; it has %v", p, paths)
	return File{}
}

// The files are named and shaped like hand-written ones: nothing is called
// "imported", the inventory is one file per site and device type with the
// shared fields in defaults, and a device type is a list of one.
func TestExportFollowsTheRepositoryLayout(t *testing.T) {
	res, err := Export(handMade(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Files {
		if strings.Contains(f.Path, "imported") {
			t.Errorf("%s: an export no longer writes files of its own name", f.Path)
		}
	}
	fileAt(t, res, "definitions/extras/tags.yaml")
	fileAt(t, res, "inventory/hardware/active/dc1-leaf.yaml")

	servers := string(fileAt(t, res, "inventory/hardware/active/dc1-box.yaml").Data)
	for _, want := range []string{"defaults:\n  site: dc1\n  device_type: box\n  role: server\n", "\ndevices:\n  - name: srv-1\n    rack: r1\n\n  - name: srv-2\n"} {
		if !strings.Contains(servers, want) {
			t.Errorf("servers file lacks %q:\n%s", want, servers)
		}
	}
	racks := string(fileAt(t, res, "definitions/racks/dc1.yaml").Data)
	if !strings.Contains(racks, "defaults:\n  site: dc1\n  u_height: 42\n") || !strings.Contains(racks, "\nitems:\n  - name: R1\n") {
		t.Errorf("racks file does not state the site once:\n%s", racks)
	}
	dt := fileAt(t, res, "definitions/device_types/box.yaml")
	var doc yaml.Node
	if err := yaml.Unmarshal(dt.Data, &doc); err != nil || doc.Content[0].Kind != yaml.SequenceNode {
		t.Errorf("a device type file must be a list (psu --write looks for one):\n%s", dt.Data)
	}
}

// What the export writes loads, and says what NetBox holds: the defaults
// give every device back the fields that were taken out of it.
func TestExportedLayoutLoads(t *testing.T) {
	res, err := Export(handMade(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, f := range res.Files {
		p := filepath.Join(dir, f.Path)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.Data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := loader.NewDataLoader(dir, utils.NewDiscardLogger()).LoadDataset(loader.DatasetOptions{})
	if err != nil {
		t.Fatalf("the export does not load: %v", err)
	}
	if len(ds.Devices) != 3 || len(ds.Racks) != 2 || len(ds.DeviceTypes) != 2 {
		t.Fatalf("loaded %d devices, %d racks, %d device types", len(ds.Devices), len(ds.Racks), len(ds.DeviceTypes))
	}
	for _, d := range ds.Devices {
		if d.SiteSlug != "dc1" || d.DeviceTypeSlug == "" || d.RoleSlug == "" || d.RackSlug == "" {
			t.Errorf("device %s lost a field to the defaults: %+v", d.Name, d)
		}
	}
	for _, r := range ds.Racks {
		if r.SiteSlug != "dc1" || r.UHeight != 42 {
			t.Errorf("rack %s lost a field to the defaults: %+v", r.Name, r)
		}
	}
}

// A kind the repository keeps in one file is exported into that file, and a
// site's racks into the file that holds that site's racks, whatever its name.
func TestExportGoesToTheFileThatHoldsTheKind(t *testing.T) {
	dir := t.TempDir()
	tag := &models.Tag{Name: "Mine", Slug: "mine"}
	rack := &models.Rack{Name: "R0", Slug: "r0", SiteSlug: "dc1"}
	declared := &loader.Dataset{
		Tags:  []*models.Tag{tag},
		Racks: []*models.Rack{rack},
		Origins: map[any]loader.Origin{
			any(tag):  {File: filepath.Join(dir, "definitions/extras/labels.yaml")},
			any(rack): {File: filepath.Join(dir, "definitions/racks/hall-1.yaml")},
		},
	}
	res, err := Export(handMade(), Options{Declared: declared, DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	fileAt(t, res, "definitions/extras/labels.yaml")
	fileAt(t, res, "definitions/racks/hall-1.yaml")
}

func merge(t *testing.T, kind, existing string, objects interface{}) (string, error) {
	t.Helper()
	e := &exporter{files: map[string]*pendingFile{}, res: &Result{Exported: map[string]int{}}}
	e.addFile("f.yaml", kind, objects)
	e.finish()
	out, err := e.res.Files[0].MergeInto([]byte(existing))
	return string(out), err
}

func TestMergeIntoAppendsToAList(t *testing.T) {
	existing := `# yaml-language-server: $schema=../../schema/tag.json
- name: "Production"
  slug: "production"
  color: "00ff00"     # Green

#- name: "Old"
- name: "Ceph"
  slug: "ceph"
`
	got, err := merge(t, kindTag, existing, []*models.Tag{{Name: "Blue", Slug: "blue", Color: "0000ff"}, {Name: "Red", Slug: "red", Color: "ff0000"}})
	if err != nil {
		t.Fatal(err)
	}
	want := existing + "\n" + mergeNote + "\n- name: Blue\n  slug: blue\n  color: 0000ff\n\n- name: Red\n  slug: red\n  color: ff0000\n"
	if got != want {
		t.Errorf("merged =\n%s\nwant\n%s", got, want)
	}
}

// Under defaults: a field with the default's value is left out, a different
// one stays and overrides, and the list need not be the file's last key.
func TestMergeIntoAGroupedFile(t *testing.T) {
	existing := `items:
  - { name: "rack-a01", slug: "rack-a01" }
  - { name: "rack-a02", slug: "rack-a02" }

# What every rack here shares.
defaults:
  site_slug: "dc1"
  u_height: 44
`
	got, err := merge(t, kindRack, existing, []*models.Rack{
		{Name: "R1", Slug: "r1", SiteSlug: "dc1", UHeight: 44},
		{Name: "R2", Slug: "r2", SiteSlug: "dc1", UHeight: 42},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(existing, "\n\n# What", "\n\n  "+mergeNote+"\n  - name: R1\n    slug: r1\n\n  - name: R2\n    slug: r2\n    u_height: 42\n\n# What", 1)
	if got != want {
		t.Errorf("merged =\n%s\nwant\n%s", got, want)
	}
}

func TestMergeIntoRefusesWhatWouldChangeAnObject(t *testing.T) {
	rack := []*models.Rack{{Name: "R1", Slug: "r1", SiteSlug: "dc1", UHeight: 42}}
	cases := map[string]string{
		"a default the object lacks":  "defaults:\n  site: dc1\n  tenant: acme\nitems:\n  - name: a\n",
		"a default that is merged in": "defaults:\n  site: dc1\n  tags: [x]\nitems:\n  - name: a\n",
		"a list in flow style":        "[{name: a, site: dc1}]\n",
		"a file of one object":        "name: a\nsite: dc1\n",
		"a file that is not YAML":     "items: [\n",
	}
	for name, existing := range cases {
		if got, err := merge(t, kindRack, existing, rack); err == nil {
			t.Errorf("%s: merged anyway:\n%s", name, got)
		}
	}
}

func TestMergeIntoAFileOfCommentsStartsTheList(t *testing.T) {
	got, err := merge(t, kindTag, "# Tags of this instance.\n", []*models.Tag{{Name: "Blue", Slug: "blue", Color: "0000ff"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "# Tags of this instance.\n" + mergeNote + "\n- name: Blue\n  slug: blue\n  color: 0000ff\n"; got != want {
		t.Errorf("merged =\n%s\nwant\n%s", got, want)
	}
}

// The blank line between two objects goes above the comment that heads the
// second, not between that comment and its object.
func TestEncodeKeepsAHeadCommentWithItsObject(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("- name: a\n# about b\n- name: b\n"), &doc); err != nil {
		t.Fatal(err)
	}
	got, err := encode(doc.Content[0])
	if err != nil {
		t.Fatal(err)
	}
	if want := "- name: a\n\n# about b\n- name: b\n"; string(got) != want {
		t.Errorf("encode() = %q, want %q", got, want)
	}
}

// A parked file is not the home of a kind: the sync does not read it.
func TestHomeIgnoresParkedFiles(t *testing.T) {
	if !matchesAny([]string{"_*.yaml"}, "definitions/extras/_draft.yaml") {
		t.Error("a parked file is not recognized")
	}
	if matchesAny([]string{"_*.yaml"}, "definitions/extras/tags.yaml") {
		t.Error("a file that is read counts as parked")
	}
}

// Options.Note goes above each exported entry, as drift --write proposes
// what a prune keeps (D13).
func TestExportNotesEachEntry(t *testing.T) {
	res, err := Export(handMade(), Options{Note: "undeclared in NetBox"})
	if err != nil {
		t.Fatal(err)
	}
	servers := string(fileAt(t, res, "inventory/hardware/active/dc1-box.yaml").Data)
	if strings.Count(servers, "# undeclared in NetBox\n") != 2 {
		t.Errorf("want the note above each device:\n%s", servers)
	}
}
