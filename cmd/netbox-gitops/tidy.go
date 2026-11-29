// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/export"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

var tidyDryRun bool

// newTidyCommand builds the `tidy` subcommand.
func newTidyCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tidy",
		Short: "Sort the imported*.yaml files of an earlier export into the repository's layout",
		Long: `Sort the files an earlier export wrote into the repository's layout.

Before, an export wrote everything into files of its own: imported.yaml in
every definitions folder, imported-<site>.yaml for the inventory, and an
imported/ folder for device and module types. This command moves those
objects to where an export writes them now: shared definitions into the file
that already holds their kind, racks, VLANs and prefixes into their site's
file, device types next to the hand-written ones, and the inventory into one
file per site and device type, with what the devices share in "defaults".

Objects are moved as they are written, so comments and the lines other
commands added (psu --write, rackpower --write) stay. It reads and writes
YAML only: NetBox is not contacted.

Run it when you want to, then review the diff and open a merge request. The
move is done on a copy first: the copy is loaded before and after and every
object compared field by field, and the data directory is only written when
nothing differs. --dry-run stops after that check and prints what would move.

Only a file that carries the export's header is sorted; one that is merely
named imported*.yaml is left alone, and so is a file an ignore pattern parks
(--ignore-file, IGNORED_FILES): the sync does not apply it, and sorting it
into a file the sync reads would. Objects are never sorted into a parked file
either.`,
		RunE:         runTidy,
		SilenceUsage: true,
	}
	cmd.Flags().BoolVar(&tidyDryRun, "dry-run", false, "Check the move on a copy, print what would change, and leave the data directory alone")
	return cmd
}

func runTidy(cmd *cobra.Command, args []string) error {
	logger := utils.NewLogger(false)
	if err := loadConfigFile(configFile, cmd.Flags().Changed("config"), logger); err != nil {
		logger.Error("Failed to read the configuration file", err)
		return err
	}
	ignore, err := resolveIgnorePatterns()
	if err != nil {
		logger.Error("Invalid ignore pattern", err)
		return err
	}
	// First on a copy, where the result is checked; the data directory is
	// only written once that held.
	tmp, err := os.MkdirTemp("", "netbox-gitops-tidy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, top := range []string{"definitions", "inventory"} {
		if err := copyTree(filepath.Join(dataDir, top), filepath.Join(tmp, top)); err != nil {
			return err
		}
	}
	report := io.Writer(os.Stdout)
	if !tidyDryRun {
		report = io.Discard
	}
	if err := tidyDataDir(report, tmp, ignore, true, true); err != nil {
		logger.Error("Nothing was changed", err)
		return err
	}
	if tidyDryRun {
		return nil
	}
	if err := tidyDataDir(os.Stdout, dataDir, ignore, false, false); err != nil {
		logger.Error("Tidy stopped part-way; `git status` shows what was written", err)
		return err
	}
	return nil
}

// loadForTidy loads a data directory. Without ignore patterns that is the
// way an export does it: parked files included, since their objects are
// declared too. With them it is what the sync applies.
func loadForTidy(dir string, ignore []string) (loader.Dataset, error) {
	dl := loader.NewDataLoader(dir, utils.NewDiscardLogger())
	dl.SetIgnorePatterns(ignore)
	return dl.LoadDataset(loader.DatasetOptions{
		DeviceTypeLibrary: resolveDeviceTypeLibrary(),
		ModuleTypeLibrary: resolveModuleTypeLibrary(),
	})
}

// tidyDataDir moves the export files of dir into the layout. With check it
// then loads dir again and fails unless it declares, field for field, what
// it did before — both everything in it and, with ignore patterns, the part
// of it the sync applies: an object must not move between a parked file and
// one that is read.
func tidyDataDir(w io.Writer, dir string, ignore []string, dryRun, check bool) error {
	before, err := loadForTidy(dir, nil)
	if err != nil {
		return fmt.Errorf("the data directory does not load, so there is nothing to compare the result with: %w", err)
	}
	var applied loader.Dataset
	if check && len(ignore) > 0 {
		if applied, err = loadForTidy(dir, ignore); err != nil {
			return fmt.Errorf("the data directory does not load the way the sync reads it, so there is nothing to compare the result with: %w", err)
		}
	}
	res, err := export.Tidy(dir, &before, ignore)
	if err != nil {
		return err
	}
	for _, s := range res.Skipped {
		fmt.Fprintf(w, "  ⚠ %s\n", s)
	}
	if len(res.Sources) == 0 {
		fmt.Fprintln(w, "Nothing to tidy: no imported*.yaml file or imported/ folder to sort.")
		return nil
	}

	// The sources go first, so a name one of them has is free.
	for _, src := range res.Sources {
		if err := os.Remove(filepath.Join(dir, src)); err != nil {
			return err
		}
		// The imported/ folder, once it is empty.
		if d := filepath.Dir(src); filepath.Base(d) == "imported" {
			if entries, err := os.ReadDir(filepath.Join(dir, d)); err == nil && len(entries) == 0 {
				_ = os.Remove(filepath.Join(dir, d))
			}
		}
	}
	plan, err := planExport(dir, dir, &export.Result{Files: res.Files}, false, false)
	if err != nil {
		return err
	}
	for _, p := range plan {
		target := filepath.Join(dir, p.path)
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return err
		}
		// 0o644 for a new file, like the hand-written ones; an existing one keeps its mode.
		if err := os.WriteFile(target, p.data, 0o644); err != nil { // #nosec G306 -- repository data, not a secret
			return err
		}
	}

	if check {
		compare := func(was loader.Dataset, patterns []string, what string) error {
			after, err := loadForTidy(dir, patterns)
			if err != nil {
				return fmt.Errorf("the sorted files would not load: %w", err)
			}
			if diffs := datasetDiff(was, after); len(diffs) > 0 {
				shown := diffs
				if len(shown) > 20 {
					shown = shown[:20]
				}
				return fmt.Errorf("the sorted files would %s something else than before (%d difference(s)):\n  %s",
					what, len(diffs), strings.Join(shown, "\n  "))
			}
			return nil
		}
		if err := compare(before, nil, "declare"); err != nil {
			return err
		}
		if len(ignore) > 0 {
			if err := compare(applied, ignore, "make the sync apply"); err != nil {
				return err
			}
		}
	}

	verb := "Sorted"
	if dryRun {
		verb = "Would sort"
	}
	objects := 0
	for _, f := range res.Files {
		objects += f.Objects
	}
	fmt.Fprintf(w, "%s %d object(s) from %d export file(s) into %d file(s):\n", verb, objects, len(res.Sources), len(plan))
	for i, f := range res.Files {
		fmt.Fprintf(w, "  %s (%d %s)%s\n", plan[i].path, f.Objects, f.Kind, plan[i].note)
	}
	fmt.Fprintf(w, "\nRemoved (their objects are in the files above):\n")
	for _, src := range res.Sources {
		fmt.Fprintf(w, "  %s\n", src)
	}
	fmt.Fprintf(w, "\n✓ Checked on a copy first: the data directory declares the same %d object(s) as before, field for field.\n", datasetSize(before))
	if dryRun {
		fmt.Fprintln(w, "Dry run: the data directory was not touched.")
	} else {
		fmt.Fprintln(w, "Next: review with `git status` and `git diff`, and open the merge request.\nIts plan should be empty: no object changed, only the files they are in.")
	}
	return nil
}

// datasetDiff compares everything two loads declare, kind by kind, whatever
// the order and the files the objects are in. It returns one line per object
// that is in one and not, or not the same, in the other.
func datasetDiff(a, b loader.Dataset) []string {
	var diffs []string
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	for i := 0; i < va.NumField(); i++ {
		field := va.Type().Field(i)
		if field.Name == "Origins" || va.Field(i).Kind() != reflect.Slice {
			continue
		}
		left, right := objectKeys(va.Field(i)), objectKeys(vb.Field(i))
		for key, n := range left {
			if right[key] != n {
				diffs = append(diffs, fmt.Sprintf("%s: before: %s", field.Name, clip(key)))
			}
		}
		for key, n := range right {
			if left[key] != n {
				diffs = append(diffs, fmt.Sprintf("%s: after:  %s", field.Name, clip(key)))
			}
		}
	}
	sort.Strings(diffs)
	return diffs
}

// objectKeys counts the objects of a slice by everything they hold: an
// object rendered as YAML, which is what every field of a model is read
// from, so no field escapes the comparison.
func objectKeys(slice reflect.Value) map[string]int {
	keys := make(map[string]int, slice.Len())
	for i := 0; i < slice.Len(); i++ {
		item := slice.Index(i).Interface()
		y, err := yaml.Marshal(item)
		if err != nil {
			y = []byte(fmt.Sprintf("%+v", item))
		}
		keys[string(y)]++
	}
	return keys
}

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

func datasetSize(ds loader.Dataset) int {
	n := 0
	v := reflect.ValueOf(ds)
	for i := 0; i < v.NumField(); i++ {
		if f := v.Field(i); f.Kind() == reflect.Slice && f.Type().Elem().Kind() == reflect.Ptr {
			n += f.Len()
		}
	}
	return n
}

// copyTree copies a directory; a source that does not exist is nothing to copy.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && p == src {
				return fs.SkipAll
			}
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		content, err := os.ReadFile(p) // #nosec G304 -- a file of the data directory
		if err != nil {
			return err
		}
		return os.WriteFile(target, content, 0o600)
	})
}
