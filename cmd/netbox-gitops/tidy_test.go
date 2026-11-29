// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/export"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
)

const oldExportHeader = `# Exported from NetBox by "netbox-gitops export".
#
# Every object here already exists in NetBox.

`

// oldExportRepo is a repository with hand-written files and, next to them,
// what an export wrote before the layout change — after psu --write and
// rackpower --write added their lines to it.
func oldExportRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"definitions/sites/sites.yaml":     "- { name: DC1, slug: dc1 }\n- { name: DC2, slug: dc2 }\n",
		"definitions/roles/roles.yaml":     "- { name: Server, slug: server, color: ffffff }\n- { name: Switch, slug: switch, color: ffffff }\n",
		"definitions/extras/tags.yaml":     "# Our tags.\n- name: \"Production\"\n  slug: \"production\"\n  color: \"00ff00\"   # green\n",
		"definitions/extras/imported.yaml": oldExportHeader + "- name: Blue\n  slug: blue\n  color: 0000ff\n",
		"definitions/racks/dc1.yaml":       "# Racks of DC1.\ndefaults:\n  site: \"dc1\"\n  u_height: 44\n\nitems:\n  - { name: \"a01\", slug: \"a01\" }\n",
		"definitions/racks/imported.yaml": oldExportHeader +
			"- name: A02\n  slug: a02\n  site: dc1\n  u_height: 44\n  # Power: a default written by `rackpower --write`.\n  power: { panel: \"dc1\", feeds: [\"A\", \"B\"], voltage: 230, watts: 15000 }\n" +
			"- name: B01\n  slug: b01\n  site: dc2\n  u_height: 42\n- name: B02\n  slug: b02\n  site: dc2\n  u_height: 42\n",
		"definitions/device_types/servers/box.yaml": "- model: Box\n  slug: box\n  manufacturer: Acme\n  u_height: 1\n",
		"definitions/device_types/imported/newbox.yaml": oldExportHeader +
			"model: New Box\nslug: newbox\nmanufacturer: Acme\nu_height: 2\ninterfaces:\n  - name: idrac\n    type: 1000base-t\n" +
			"# 2 PSU bays, a guess\nmodule_bays:\n  - { name: \"PSU-1\", position: \"1\" }\n  - { name: \"PSU-2\", position: \"2\" }\n",
		"definitions/device_types/imported/leaf.yaml": oldExportHeader + "model: Leaf\nslug: leaf\nmanufacturer: Acme\nu_height: 1\n",
		"definitions/module_types/module_types.yaml":  "- model: PSU 1400\n  slug: psu-1400\n  manufacturer: Acme\n  power_ports:\n    - { name: PSU, type: iec-60320-c14 }\n",
		"inventory/hardware/active/servers.yaml":      "defaults:\n  site: dc1\n  role: server\n  device_type: box\n  rack: a01\ndevices:\n  - name: old-1\n    position: 1\n",
		"inventory/hardware/active/imported-dc1.yaml": oldExportHeader +
			"- name: srv-1\n  site: dc1\n  device_type: newbox\n  role: server\n  rack: a02\n  position: 1\n  serial: S1   # checked\n" +
			"  # PSUs: a guess\n  modules:\n    - { name: \"PSU-1\", module_type: \"psu-1400\" }\n  # Power ports to the rack's feeds\n  power: { feeds: [\"A\", \"B\"] }\n" +
			"- name: srv-2\n  site: dc1\n  device_type: newbox\n  role: server\n  rack: a02\n  position: 3\n" +
			"  # PSUs: a guess\n  modules:\n    - { name: \"PSU-1\", module_type: \"psu-1400\" }\n  # Power ports to the rack's feeds\n  power: { feeds: [\"A\", \"B\"] }\n" +
			"- name: leaf-1\n  site: dc1\n  device_type: leaf\n  role: switch\n  rack: a02\n  position: 40\n  interfaces:\n    - name: eth1\n      type: 10gbase-x-sfpp\n      link:\n        peer_device: srv-1\n        peer_port: idrac\n",
		"inventory/hardware/active/imported-dc2.yaml": oldExportHeader + "- name: srv-9\n  site: dc2\n  device_type: newbox\n  role: server\n  rack: b01\n  position: 1\n",
	}
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		content, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(content)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func names(files map[string]string) string {
	var out []string
	for f := range files {
		out = append(out, f)
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

// The whole move: every export file is gone, its objects are where an export
// writes them now, the hand-written files only grew, and — which the check
// in tidyDataDir asserts before it returns — the repository declares what it did.
func TestTidySortsExportFilesIntoTheLayout(t *testing.T) {
	dir := oldExportRepo(t)
	before := tree(t, dir)
	var out bytes.Buffer
	if err := tidyDataDir(&out, dir, loader.DefaultIgnorePatterns, false, true); err != nil {
		t.Fatalf("tidyDataDir() error = %v\n%s", err, out.String())
	}
	after := tree(t, dir)

	want := []string{
		"definitions/device_types/leaf.yaml",
		"definitions/device_types/servers/box.yaml",
		"definitions/device_types/servers/newbox.yaml", // server types live in servers/
		"definitions/extras/tags.yaml",
		"definitions/module_types/module_types.yaml",
		"definitions/racks/dc1.yaml",
		"definitions/racks/dc2.yaml",
		"definitions/roles/roles.yaml",
		"definitions/sites/sites.yaml",
		"inventory/hardware/active/dc1-leaf.yaml",
		"inventory/hardware/active/dc1-newbox.yaml",
		"inventory/hardware/active/dc2-newbox.yaml",
		"inventory/hardware/active/servers.yaml",
	}
	if got := names(after); got != strings.Join(want, "\n") {
		t.Fatalf("files after tidy:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if _, err := os.Stat(filepath.Join(dir, "definitions/device_types/imported")); !os.IsNotExist(err) {
		t.Errorf("the emptied imported/ folder is still there")
	}
	for f, content := range after {
		if strings.Contains(content, "Exported from NetBox by") {
			t.Errorf("%s still carries the export's file header", f)
		}
	}

	// Hand-written files are only added to.
	for _, f := range []string{"definitions/extras/tags.yaml", "definitions/racks/dc1.yaml"} {
		if !strings.HasPrefix(after[f], strings.TrimRight(before[f], "\n")) {
			t.Errorf("%s was rewritten:\n%s", f, after[f])
		}
	}
	if untouched := "inventory/hardware/active/servers.yaml"; after[untouched] != before[untouched] {
		t.Errorf("%s changed", untouched)
	}
	// Under the rack file's defaults the shared fields are left out, and the
	// line rackpower wrote came along with its comment.
	for _, s := range []string{"  - name: A02\n    slug: a02\n    # Power: a default written by `rackpower --write`.\n    power: {panel: \"dc1\""} {
		if !strings.Contains(after["definitions/racks/dc1.yaml"], s) {
			t.Errorf("racks/dc1.yaml lacks %q:\n%s", s, after["definitions/racks/dc1.yaml"])
		}
	}
	// One file per site and model; what its devices share is said once,
	// comments included, and a comment on a line stays on its line.
	servers := after["inventory/hardware/active/dc1-newbox.yaml"]
	for _, s := range []string{
		"defaults:\n  site: dc1\n  device_type: newbox\n  role: server\n  rack: a02\n  # PSUs: a guess\n  modules:\n",
		"  # Power ports to the rack's feeds\n  power: {feeds: [\"A\", \"B\"]}\n\ndevices:\n  - name: srv-1\n    position: 1\n    serial: S1 # checked\n\n  - name: srv-2\n    position: 3\n",
	} {
		if !strings.Contains(servers, s) {
			t.Errorf("dc1-newbox.yaml lacks %q:\n%s", s, servers)
		}
	}
	if !strings.Contains(after["definitions/device_types/servers/newbox.yaml"], "- model: New Box\n  slug: newbox\n") ||
		!strings.Contains(after["definitions/device_types/servers/newbox.yaml"], "  # 2 PSU bays, a guess\n  module_bays:\n") {
		t.Errorf("the device type did not become a list of one with its PSU block:\n%s", after["definitions/device_types/servers/newbox.yaml"])
	}

	// Done means done: a second run finds nothing.
	out.Reset()
	if err := tidyDataDir(&out, dir, loader.DefaultIgnorePatterns, false, true); err != nil || !strings.Contains(out.String(), "Nothing to tidy") {
		t.Errorf("second run: %v\n%s", err, out.String())
	}
	if again := tree(t, dir); names(again) != names(after) {
		t.Errorf("a second run changed the files")
	}
}

// A file that cannot be moved whole stays, with the reason, and the rest is
// still sorted.
func TestTidyLeavesWhatItCannotMove(t *testing.T) {
	dir := oldExportRepo(t)
	arranged := filepath.Join(dir, "inventory/hardware/active/imported-dc2.yaml")
	content := oldExportHeader + "defaults:\n  site: dc2\ndevices:\n  - name: srv-9\n    device_type: newbox\n    role: server\n    rack: b01\n    position: 1\n"
	if err := os.WriteFile(arranged, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := tidyDataDir(&out, dir, loader.DefaultIgnorePatterns, false, true); err != nil {
		t.Fatalf("tidyDataDir() error = %v", err)
	}
	if got, _ := os.ReadFile(arranged); string(got) != content {
		t.Errorf("a file arranged by hand was touched")
	}
	if !strings.Contains(out.String(), "imported-dc2.yaml: it has a defaults block") {
		t.Errorf("the report does not say why the file stayed:\n%s", out.String())
	}
}

// The comparison sees a change in any field of any object.
func TestDatasetDiffSeesAChangedField(t *testing.T) {
	dir := oldExportRepo(t)
	a, err := loadForTidy(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := loadForTidy(dir, nil)
	if d := datasetDiff(a, b); len(d) != 0 {
		t.Fatalf("two loads of one directory differ: %v", d)
	}
	b.Devices[0].Interfaces = append(b.Devices[0].Interfaces, b.Devices[0].Interfaces...)
	b.Racks[0].UHeight++
	d := strings.Join(datasetDiff(a, b), "\n")
	if !strings.Contains(d, "Racks: before") || !strings.Contains(d, "Racks: after") {
		t.Errorf("a changed rack height went unnoticed:\n%s", d)
	}
	b2, _ := loadForTidy(dir, nil)
	b2.Devices = b2.Devices[1:]
	if d := datasetDiff(a, b2); len(d) != 1 {
		t.Errorf("a missing device: %v", d)
	}
}

// writeTree writes files (relative path -> content) under a new directory.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// A parked file is not where objects are sorted to: the sync does not read
// it, so they would stop being applied (and a --prune sync delete them).
func TestTidyNeverSortsIntoAParkedFile(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"definitions/extras/_draft.yaml":   "- name: Draft\n  slug: draft\n  color: ff0000\n",
		"definitions/extras/imported.yaml": oldExportHeader + "- name: Blue\n  slug: blue\n  color: 0000ff\n",
	})
	var out bytes.Buffer
	if err := tidyDataDir(&out, dir, loader.DefaultIgnorePatterns, false, true); err != nil {
		t.Fatalf("tidyDataDir() error = %v\n%s", err, out.String())
	}
	parked, _ := os.ReadFile(filepath.Join(dir, "definitions/extras/_draft.yaml"))
	if strings.Contains(string(parked), "blue") {
		t.Errorf("the tag was sorted into the parked file:\n%s", parked)
	}
	sorted, err := os.ReadFile(filepath.Join(dir, "definitions/extras/tags.yaml"))
	if err != nil || !strings.Contains(string(sorted), "slug: blue") {
		t.Errorf("tags.yaml = %q, %v; want the tag there", sorted, err)
	}
}

// An export file an ignore pattern parks is left alone: sorting it would
// make the sync apply objects it does not apply now.
func TestTidyLeavesIgnoredExportFiles(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"definitions/extras/imported.yaml": oldExportHeader + "- name: Blue\n  slug: blue\n  color: 0000ff\n",
	})
	var out bytes.Buffer
	if err := tidyDataDir(&out, dir, []string{"_*.yaml", "imported*.yaml"}, false, true); err != nil {
		t.Fatalf("tidyDataDir() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "definitions/extras/imported.yaml")); err != nil {
		t.Errorf("the ignored export file was moved: %v", err)
	}
	if !strings.Contains(out.String(), "ignore pattern") {
		t.Errorf("output does not say why the file was left:\n%s", out.String())
	}
}

// A file that is only named like an export file, without the export's
// header, may be written by hand and is left alone.
func TestTidyLeavesHandWrittenImportedFiles(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"definitions/extras/imported-from-cmdb.yaml": "# Ours.\n- name: Blue\n  slug: blue\n  color: 0000ff\n",
	})
	res, err := export.Tidy(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Sources) != 0 || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0], "header") {
		t.Errorf("Tidy() = sources %v, skipped %v; want the file skipped for its missing header", res.Sources, res.Skipped)
	}
}

// The check also compares what the sync applies: an object that moves from a
// parked file into one that is read is a difference, although the directory
// as a whole declares the same.
func TestTidyCheckComparesWhatTheSyncApplies(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"definitions/extras/_tags.yaml": "- name: Blue\n  slug: blue\n  color: 0000ff\n",
	})
	all, err := loadForTidy(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := loadForTidy(dir, loader.DefaultIgnorePatterns)
	if err != nil {
		t.Fatal(err)
	}
	if len(datasetDiff(all, applied)) == 0 {
		t.Error("a parked object counts as applied; the second comparison would see nothing")
	}
}
