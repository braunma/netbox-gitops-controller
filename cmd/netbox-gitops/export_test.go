// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/export"
)

func sampleExport() *export.Result {
	return &export.Result{
		Files: []export.File{
			{Path: "definitions/sites/sites.yaml", Kind: "site", Objects: 1, Data: []byte("- name: A\n  slug: a\n")},
			{Path: "inventory/hardware/active/a-box.yaml", Kind: "device", Objects: 1, Data: []byte("- name: d\n")},
		},
		Exported: map[string]int{"site": 1, "device": 1},
		Warnings: []string{"something was left out"},
	}
}

func TestWriteExportWritesEveryFile(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	if err := writeExport(&out, dir, dir, sampleExport(), false, false, false); err != nil {
		t.Fatalf("writeExport() error = %v", err)
	}
	for _, f := range sampleExport().Files {
		got, err := os.ReadFile(filepath.Join(dir, f.Path))
		if err != nil || string(got) != string(f.Data) {
			t.Errorf("%s = %q, %v; want %q", f.Path, got, err, f.Data)
		}
	}
	if !strings.Contains(out.String(), "something was left out") {
		t.Errorf("warnings not printed:\n%s", out.String())
	}
}

// An existing file is never replaced. One the export cannot add to (here: not
// a list) is kept, and the export is written next to it, so nothing that is
// declared gets undeclared.
func TestWriteExportKeepsExistingFiles(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "inventory/hardware/active/a-box.yaml")
	if err := os.MkdirAll(filepath.Dir(existing), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existing, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}

	var dry bytes.Buffer
	if err := writeExport(&dry, dir, dir, sampleExport(), false, true, false); err != nil {
		t.Fatalf("writeExport(dry-run) error = %v", err)
	}
	if !strings.Contains(dry.String(), "a-box-2.yaml") {
		t.Errorf("dry run does not name the file it would write:\n%s", dry.String())
	}

	if err := writeExport(&bytes.Buffer{}, dir, dir, sampleExport(), false, false, false); err != nil {
		t.Fatalf("writeExport() error = %v", err)
	}
	if got, _ := os.ReadFile(existing); string(got) != "mine" {
		t.Errorf("existing file was changed to %q", got)
	}
	next := filepath.Join(dir, "inventory/hardware/active/a-box-2.yaml")
	if got, err := os.ReadFile(next); err != nil || string(got) != "- name: d\n" {
		t.Errorf("%s = %q, %v; want the export next to the existing file", next, got, err)
	}

	if err := writeExport(&bytes.Buffer{}, dir, dir, sampleExport(), true, false, false); err != nil {
		t.Fatalf("writeExport(force) error = %v", err)
	}
	if got, _ := os.ReadFile(existing); string(got) == "mine" {
		t.Errorf("--force did not overwrite")
	}
}

// Two files under one path would lose the first without a word.
func TestWriteExportRefusesDuplicatePaths(t *testing.T) {
	dir := t.TempDir()
	res := sampleExport()
	res.Files = append(res.Files, res.Files[0])
	if err := writeExport(&bytes.Buffer{}, dir, dir, res, false, false, false); err == nil {
		t.Fatal("writeExport() accepted two files with one path")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("wrote %d entries despite the refusal", len(entries))
	}
}

func TestWriteExportDryRunWritesNothing(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	if err := writeExport(&out, dir, dir, sampleExport(), false, true, false); err != nil {
		t.Fatalf("writeExport(dry-run) error = %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("dry run wrote %d entries", len(entries))
	}
	if !strings.Contains(out.String(), "Would write 2 file(s)") {
		t.Errorf("dry run output:\n%s", out.String())
	}
}

// A reference export repeats what the repository declares, so it may go
// anywhere except where the loader would read it back.
func TestReferenceExportMustLeaveTheDataDirectory(t *testing.T) {
	data := t.TempDir()
	cases := []struct {
		all     bool
		out     string
		refused bool
	}{
		{false, "", false},
		{true, "", true},
		{true, data, true},
		{true, filepath.Join(data, "definitions"), true},
		{true, filepath.Join(data, "inventory", "hardware"), true},
		{true, filepath.Join(data, "export-reference"), false},
		{true, t.TempDir(), false},
	}
	for _, tc := range cases {
		err := checkReferenceOut(tc.all, tc.out, data)
		if (err != nil) != tc.refused {
			t.Errorf("checkReferenceOut(all=%v, out=%q) error = %v, want refused=%v", tc.all, tc.out, err, tc.refused)
		}
	}
}

func TestReferenceExportIsNotPresentedAsSomethingToMerge(t *testing.T) {
	var out bytes.Buffer
	if err := writeExport(&out, t.TempDir(), t.TempDir(), sampleExport(), false, false, true); err != nil {
		t.Fatalf("writeExport(reference) error = %v", err)
	}
	if !strings.Contains(out.String(), "Do not merge these files") || strings.Contains(out.String(), "open the merge request") {
		t.Errorf("a reference export must say it is not for merging:\n%s", out.String())
	}
}

// An export adds to the repository's own files: a tag NetBox holds lands in
// the tags file that is there, below what it declares, and a second run of
// the same export — the objects now declared — has nothing left to add.
func TestWriteExportAddsToExistingFiles(t *testing.T) {
	dir := t.TempDir()
	tags := filepath.Join(dir, "definitions/extras/tags.yaml")
	mine := "# Our tags.\n- name: \"Production\"\n  slug: \"production\"\n"
	if err := os.MkdirAll(filepath.Dir(tags), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tags, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := export.Export(tagLister{}, export.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := writeExport(&out, dir, dir, res, false, false, false); err != nil {
		t.Fatalf("writeExport() error = %v", err)
	}
	got, _ := os.ReadFile(tags)
	if !strings.HasPrefix(string(got), mine) || !strings.Contains(string(got), "slug: blue") {
		t.Errorf("tags.yaml was not added to:\n%s", got)
	}
	if !strings.Contains(out.String(), "definitions/extras/tags.yaml (1 tag) — added to the existing file") {
		t.Errorf("the report does not say the file was added to:\n%s", out.String())
	}
	if entries, _ := os.ReadDir(filepath.Dir(tags)); len(entries) != 1 {
		t.Errorf("wrote %d files next to tags.yaml, want none", len(entries)-1)
	}
}

type tagLister struct{}

func (tagLister) List(path string, _ map[string]interface{}) ([]client.Object, error) {
	if path == "/api/extras/tags/" {
		return []client.Object{{"id": 1.0, "name": "Blue", "slug": "blue", "color": "0000ff"}}, nil
	}
	return nil, nil
}

// A file that steps aside (<name>-2.yaml) must not land on another file of
// the same export, which would overwrite it.
func TestPlanExportKeepsSteppedAsideFilesApart(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "d"), 0o750); err != nil {
		t.Fatal(err)
	}
	// One object, not a list: nothing can be added to it.
	if err := os.WriteFile(filepath.Join(dir, "d/x.yaml"), []byte("name: solo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := &export.Result{Files: []export.File{
		{Path: "d/x.yaml", Kind: "rack", Objects: 1, Data: []byte("- name: one\n")},
		{Path: "d/x-2.yaml", Kind: "rack", Objects: 1, Data: []byte("- name: two\n")},
	}}
	plan, err := planExport(dir, dir, res, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if plan[0].path == plan[1].path {
		t.Fatalf("both files are planned for %s", plan[0].path)
	}
	if plan[1].path != "d/x-2.yaml" || plan[0].path != "d/x-3.yaml" {
		t.Errorf("paths = %s, %s; want d/x-3.yaml, d/x-2.yaml", plan[0].path, plan[1].path)
	}
}

// With --out elsewhere, a file of the export never gets the name of a
// repository file while holding less than it: copied over, it would
// undeclare what that file holds.
func TestPlanExportElsewhereNeverShadowsARepositoryFile(t *testing.T) {
	base, out := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "d"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "d/x.yaml"), []byte("- name: ours\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A file without entries cannot be merged, so it has to step aside.
	res := &export.Result{Files: []export.File{{Path: "d/x.yaml", Kind: "rack", Objects: 1, Data: []byte("- name: one\n")}}}
	for _, force := range []bool{false, true} {
		plan, err := planExport(out, base, res, force, false)
		if err != nil {
			t.Fatal(err)
		}
		if plan[0].path != "d/x-2.yaml" {
			t.Errorf("force=%v: path = %s, want d/x-2.yaml next to the repository's d/x.yaml", force, plan[0].path)
		}
	}
}
