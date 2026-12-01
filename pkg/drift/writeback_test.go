// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
)

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func reloader(load func() *loader.Dataset) WriteOptions {
	return WriteOptions{Reload: func() (*loader.Dataset, error) { return load(), nil }}
}

func choiceOf(v string) map[string]interface{} { return map[string]interface{}{"value": v} }

const devicesFile = "inventory/hardware/active/fra1.yaml"

// An interface renamed by hand and changed in another field is written
// under its new name only: the old name must not come back as an entry.
func TestARenamedInterfaceIsNotDeclaredAgainByItsOtherChanges(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.set("dcim/interfaces", 11, "name", "eth9")
	nb.set("dcim/interfaces", 11, "type", choiceOf("10gbase-t"))
	nb.change("alice", "update", "dcim.interface", 11,
		data{"name": "eth0", "device": 1.0, "type": "1000base-t"},
		data{"name": "eth9", "device": 1.0, "type": "10gbase-t"})
	rep := detect(t, nb, dir, load(), load())
	if len(rep.Findings) != 2 {
		t.Fatalf("got %d findings, want the rename and the type: %+v", len(rep.Findings), rep.Findings)
	}
	if err := Write(rep, reloader(load)); err != nil {
		t.Fatal(err)
	}
	for _, f := range rep.Findings {
		if !f.Written {
			t.Errorf("%s not written: %s", f.Field, f.NotWritten)
		}
	}
	after, _ := os.ReadFile(filepath.Join(dir, devicesFile))
	if strings.Contains(string(after), `name: "eth0"`) || strings.Contains(string(after), "name: eth0") {
		t.Errorf("eth0 was declared again:\n%s", after)
	}
	ds := load()
	for _, d := range ds.Devices {
		if d.Name != "srv-01" {
			continue
		}
		for _, i := range d.Interfaces {
			if i.Name == "eth9" && i.Type != "10gbase-t" {
				t.Errorf("eth9 type = %q, want 10gbase-t", i.Type)
			}
			if i.Name == "eth0" && (i.Type != "" || i.Description != "") {
				t.Errorf("eth0 is declared with fields again: %+v", i)
			}
		}
	}
}

// Writing one custom field on an object that takes its custom fields from
// the file's defaults keeps the defaults' other fields on it.
func TestACustomFieldFromTheDefaultsKeepsTheOthers(t *testing.T) {
	dir, nb, load := fixture(t)
	writeFiles(t, dir, map[string]string{devicesFile: strings.Replace(fixtureDevices,
		`  tags: ["prod"]`, "  tags: [\"prod\"]\n  custom_fields:\n    cost_center: \"A\"\n    warranty: \"2027\"", 1)})
	for _, id := range []int{1, 2} {
		nb.set("dcim/devices", id, "custom_fields", map[string]interface{}{"cost_center": "A", "warranty": "2027"})
	}
	nb.set("dcim/devices", 1, "custom_fields", map[string]interface{}{"cost_center": "A", "warranty": "2028"})
	nb.change("alice", "update", "dcim.device", 1,
		data{"name": "srv-01", "site": 1.0, "custom_fields": map[string]interface{}{"cost_center": "A", "warranty": "2027"}},
		data{"name": "srv-01", "site": 1.0, "custom_fields": map[string]interface{}{"cost_center": "A", "warranty": "2028"}})
	rep := detect(t, nb, dir, load(), load())
	only(t, rep, Changed, "custom_fields.warranty")
	if err := Write(rep, reloader(load)); err != nil {
		t.Fatal(err)
	}
	if !rep.Findings[0].Written {
		t.Fatalf("not written: %s", rep.Findings[0].NotWritten)
	}
	for _, d := range load().Devices {
		if d.Name == "srv-01" && (d.CustomFields["cost_center"] != "A" || d.CustomFields["warranty"] != "2028") {
			t.Errorf("srv-01 custom fields = %v, want cost_center A and warranty 2028", d.CustomFields)
		}
	}
}

// A field that counts along with a ranged name is cut with it when one
// entry is taken out of the range, in either form of the list.
func TestTakingAPortOutOfARangeCutsTheFieldsThatCountAlong(t *testing.T) {
	const text = `devices:
  - name: "sw-01"
    interfaces:
      - name: "Eth1/{1-4}"
        description: "Uplink {1-4}"
        mode: "access"
  - name: "sw-02"
    interfaces:
      Eth1/{1-4}: "10.0.0.{1-4}/24"
`
	out, err := ensureEntry("f.yaml", text, target{item: 0, list: "interfaces", entry: "Eth1/2"})
	out = mustEdit(t, out, err)
	for _, want := range []string{
		`- name: "Eth1/1"`, `description: "Uplink 1"`,
		`- name: "Eth1/2"`, `description: "Uplink 2"`,
		`- name: "Eth1/{3-4}"`, `description: "Uplink {3-4}"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "{1-4}\"\n        mode") || strings.Count(out, "Uplink {1-4}") != 0 {
		t.Errorf("a part kept the whole range:\n%s", out)
	}

	out, err = ensureEntry("f.yaml", text, target{item: 1, list: "interfaces", entry: "Eth1/4"})
	out = mustEdit(t, out, err)
	for _, want := range []string{`Eth1/{1-3}: 10.0.0.{1-3}/24`, `Eth1/4: 10.0.0.4/24`} {
		if !strings.Contains(strings.ReplaceAll(out, `"`, ""), want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// VLANs with the same VID at one site in two groups are two objects. A
// change to one is matched to its own declaration, not to the other one's.
// The export cannot tell the two apart, so it is reported to be checked by
// hand rather than written into the wrong VLAN.
func TestTheSameVIDInTwoGroupsIsTwoVLANs(t *testing.T) {
	dir, nb, load := fixture(t)
	const vlans = "- name: \"va\"\n  vid: 100\n  site: \"fra1\"\n  group: \"ga\"\n  description: \"a\"\n" +
		"- name: \"vb\"\n  vid: 100\n  site: \"fra1\"\n  group: \"gb\"\n  description: \"b\"\n"
	writeFiles(t, dir, map[string]string{
		"definitions/vlan_groups/groups.yaml": "- name: \"GA\"\n  slug: \"ga\"\n  site: \"fra1\"\n- name: \"GB\"\n  slug: \"gb\"\n  site: \"fra1\"\n",
		"definitions/vlans/grouped.yaml":      vlans,
	})
	site := ref(1, "fra1", "Frankfurt")
	nb.objects["ipam/vlan-groups"] = []client.Object{
		{"id": 1.0, "name": "GA", "slug": "ga", "scope_type": "dcim.site", "scope_id": 1.0, "tags": tagRefs("gitops")},
		{"id": 2.0, "name": "GB", "slug": "gb", "scope_type": "dcim.site", "scope_id": 1.0, "tags": tagRefs("gitops")},
	}
	nb.objects["ipam/vlans"] = append(nb.objects["ipam/vlans"],
		client.Object{"id": 51.0, "name": "va", "vid": 100.0, "site": site, "group": ref(1, "ga", "GA"), "status": choiceOf("active"), "description": "a2", "tags": tagRefs("gitops")},
		client.Object{"id": 52.0, "name": "vb", "vid": 100.0, "site": site, "group": ref(2, "gb", "GB"), "status": choiceOf("active"), "description": "b", "tags": tagRefs("gitops")},
	)
	nb.change("alice", "update", "ipam.vlan", 51,
		data{"name": "va", "vid": 100.0, "site": 1.0, "group": 1.0, "description": "a"},
		data{"name": "va", "vid": 100.0, "site": 1.0, "group": 1.0, "description": "a2"})

	rep := detect(t, nb, dir, load(), load())
	if len(rep.Findings) != 1 {
		t.Fatalf("got %d findings, want one: %+v", len(rep.Findings), rep.Findings)
	}
	if f := rep.Findings[0]; f.Object != "fra1/ga/100" || f.Line != 1 {
		t.Fatalf("got %s line %d, want the VLAN in group ga (line 1): %+v", f.Object, f.Line, f)
	}
	if err := Write(rep, reloader(load)); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "definitions/vlans/grouped.yaml")); string(after) != vlans {
		t.Errorf("the VLANs were changed:\n%s", after)
	}
}

// A change of only the mode leaves the YAML's tagged VLANs alone, with a
// VLAN it added that is not applied yet.
func TestAModeChangeKeepsTheYAMLsTaggedVLANs(t *testing.T) {
	dir, nb, load := fixture(t)
	writeFiles(t, dir, map[string]string{devicesFile: strings.Replace(fixtureDevices,
		`        description: "uplink"`, "        description: \"uplink\"\n        mode: \"tagged\"\n        tagged_vlans: [\"mgmt\", \"data\"]", 1)})
	nb.set("dcim/interfaces", 11, "mode", choiceOf("tagged"))
	nb.set("dcim/interfaces", 11, "tagged_vlans", []interface{}{map[string]interface{}{"id": 1.0, "name": "mgmt", "vid": 10.0}})
	nb.change("alice", "update", "dcim.interface", 11,
		data{"name": "eth0", "device": 1.0, "mode": "access"},
		data{"name": "eth0", "device": 1.0, "mode": "tagged"})
	rep := detect(t, nb, dir, load(), nil)
	for _, f := range rep.Findings {
		if f.Field == "tagged_vlans" {
			t.Errorf("the tagged VLANs nobody changed were reported: %+v", f)
		}
	}
}

// An undeclared object a pruning sync would delete holds the sync up; one
// the sync leaves alone does not. Which it is, the plan says.
func TestAnUndeclaredObjectTheSyncWouldPruneIsAtStake(t *testing.T) {
	dir, nb, load := fixture(t)
	site := ref(1, "fra1", "Frankfurt")
	nb.objects["dcim/devices"] = append(nb.objects["dcim/devices"], client.Object{
		"id": 3.0, "name": "srv-03", "site": site, "role": ref(1, "server", "Server"),
		"device_type": ref(1, "r650", "R650"), "status": choiceOf("active"), "tags": tagRefs("gitops", "prod"),
	})
	nb.change("alice", "create", "dcim.device", 3, nil, data{"name": "srv-03", "site": 1.0})
	prune := []client.ChangeRecord{{Action: client.ActionDelete, App: "dcim", Endpoint: "devices", ID: 3}}
	rep := detectWithPlan(t, nb, dir, load(), load(), prune)
	if f := only(t, rep, Unmanaged, ""); !f.AtStake() || !rep.AtStake() {
		t.Errorf("a device the sync would prune must be at stake: %+v", f)
	}
	rep = detectWithPlan(t, nb, dir, load(), load(), nil)
	if f := only(t, rep, Unmanaged, ""); f.AtStake() || rep.AtStake() {
		t.Errorf("a device the sync leaves alone must not be at stake: %+v", f)
	}
}

// The merge request lists what a sync replaced, as its headline promises.
func TestTheMarkdownReportListsLostValues(t *testing.T) {
	rep := &Report{Entries: 1, Controllers: []string{"bot"},
		Lost: []string{"device fra1/srv-02: serial S2-UI"}, NotCarried: []string{"device fra1/srv-01: comments"}}
	md := rep.Markdown(false)
	for _, want := range []string{"listed below", "serial S2-UI", "comments"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
}

// One finding that breaks the file costs only itself: the others of the
// file are written.
func TestOneBadFindingDoesNotCostTheOthersOfItsFile(t *testing.T) {
	dir, nb, load := fixture(t)
	nb.set("dcim/devices", 1, "serial", "S1-BAD")
	nb.change("alice", "update", "dcim.device", 1,
		data{"serial": "", "name": "srv-01", "site": 1.0}, data{"serial": "S1-BAD", "name": "srv-01", "site": 1.0})
	aliceChangesTheSerial(nb)
	rep := detect(t, nb, dir, load(), load())
	if len(rep.Findings) != 2 {
		t.Fatalf("got %d findings, want two: %+v", len(rep.Findings), rep.Findings)
	}
	// The repository does not load while S1-BAD is in it.
	reload := func() (*loader.Dataset, error) {
		content, _ := os.ReadFile(filepath.Join(dir, devicesFile))
		if strings.Contains(string(content), "S1-BAD") {
			return nil, errors.New("serial S1-BAD is not valid")
		}
		return load(), nil
	}
	if err := Write(rep, WriteOptions{Reload: reload}); err != nil {
		t.Fatal(err)
	}
	for _, f := range rep.Findings {
		switch f.Object {
		case "fra1/srv-01":
			if f.Written || !strings.Contains(f.NotWritten, "no longer loads") {
				t.Errorf("srv-01: Written=%v NotWritten=%q", f.Written, f.NotWritten)
			}
		case "fra1/srv-02":
			if !f.Written {
				t.Errorf("srv-02 not written: %s", f.NotWritten)
			}
		}
	}
	if after, _ := os.ReadFile(filepath.Join(dir, devicesFile)); !strings.Contains(string(after), "S2-NEW") || strings.Contains(string(after), "S1-BAD") {
		t.Errorf("file:\n%s", after)
	}
}

func TestAFindingThatIsNotWrittenFollowsItsEntryDownTheFile(t *testing.T) {
	dir, nb, load := fixture(t)
	base := load()
	path := filepath.Join(dir, "inventory/hardware/active/fra1.yaml")
	if err := os.WriteFile(path, []byte(strings.Replace(fixtureDevices, `serial: "S2"`, `serial: "S2-YAML"`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	// A conflict on srv-02, and above it an edit of srv-01 that adds lines.
	nb.set("dcim/devices", 2, "serial", "S2-UI")
	nb.change("alice", "update", "dcim.device", 2, data{"serial": "S2", "name": "srv-02", "site": 1.0}, data{"serial": "S2-UI", "name": "srv-02", "site": 1.0})
	nb.set("dcim/interfaces", 12, "description", "spare")
	nb.change("alice", "update", "dcim.interface", 12, data{"description": "", "name": "eth1", "device": 1.0}, data{"description": "spare", "name": "eth1", "device": 1.0})
	rep := detect(t, nb, dir, load(), base)
	if err := Write(rep, WriteOptions{Reload: func() (*loader.Dataset, error) { return load(), nil }}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	lines := strings.Split(string(after), "\n")
	wrote := false
	for _, f := range rep.Findings {
		wrote = wrote || f.Written
		if f.Class != Conflict {
			continue
		}
		if f.Line < 1 || f.Line > len(lines) || !strings.Contains(lines[f.Line-1], `"srv-02"`) {
			t.Errorf("the conflict points at line %d, which is not srv-02:\n%s", f.Line, after)
		}
	}
	if !wrote || len(lines) <= len(strings.Split(fixtureDevices, "\n")) {
		t.Fatalf("the edit above must have added lines: %+v\n%s", rep.Findings, after)
	}
}
