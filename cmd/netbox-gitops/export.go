// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/export"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

var (
	exportOut    string
	exportSites  []string
	exportForce  bool
	exportDryRun bool
	exportDetail bool
	exportAll    bool
)

// newExportCommand builds the `export` subcommand.
func newExportCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Write what NetBox already holds as YAML, so it can be brought under GitOps",
		Long: `Write what NetBox already holds as YAML, so it can be brought under GitOps.

Every object the repository does not declare yet — whether it was created by
hand, by another tool, or by this controller and since dropped from the YAML —
is written into definitions/ and inventory/ under the identity it already has.
Merging the files makes the next sync adopt those objects: it finds each one,
stamps the gitops tag on it, and manages it from then on. For an object
exported unchanged, the sync changes nothing else; run --dry-run to see that.

The files follow the layout of a hand-written repository. A shared definition
(a tag, a role, a tenant) is added to the file that already holds that kind;
racks, VLANs and prefixes go into their site's file (racks/<site>.yaml); a
device type gets a file of its own; and the inventory is written as one file
per site and device type (<site>-<device-type>.yaml), with what its devices
share in "defaults". A file that exists is only ever added to, at the end of
its list. Where that cannot be done safely — a list in flow style, defaults
an exported object does not share — the objects are written next to it
(<name>-2.yaml) and the report says why. --force overwrites instead, and only
together with --out, because every file in the data directory counts as
declared and replacing one would undeclare its objects. Nothing is written to
NetBox: the export only reads.

Everything NetBox holds that the YAML cannot express is reported at the end.
Read those lines before merging.

With --all the objects the repository already declares are written too: a
reference of everything NetBox holds, to compare your YAML against — for
example to find the tenants of objects adopted before the YAML could carry
one. It has to go somewhere else (--out), and it is not for merging: every
object in it that the repository declares would be declared twice.`,
		RunE:         runExport,
		SilenceUsage: true,
	}
	cmd.Flags().StringVar(&exportOut, "out", "", "Directory to write into (default: the data directory)")
	cmd.Flags().StringSliceVar(&exportSites, "site", nil, "Only export objects at these site slugs (comma-separated or repeated); shared definitions are always exported")
	cmd.Flags().BoolVar(&exportForce, "force", false, "Overwrite files that already exist (only with --out pointing outside the data directory)")
	cmd.Flags().BoolVar(&exportDryRun, "dry-run", false, "List the files that would be written, and write nothing")
	cmd.Flags().BoolVar(&exportAll, "all", false, "Also write what the repository already declares: a reference export to compare against, not to merge (requires --out outside the data directory)")
	cmd.Flags().BoolVar(&exportDetail, "detailed-exitcode", false, "Exit with code 2 when there was something to export; 0 means the repository already declares everything")
	return cmd
}

func runExport(cmd *cobra.Command, args []string) error {
	logger := utils.NewLogger(false)

	if err := loadConfigFile(configFile, cmd.Flags().Changed("config"), logger); err != nil {
		logger.Error("Failed to read the configuration file", err)
		return err
	}

	if err := checkReferenceOut(exportAll, exportOut, dataDir); err != nil {
		logger.Error("Nothing was exported", err)
		return err
	}

	netboxURL := os.Getenv("NETBOX_URL")
	netboxToken := os.Getenv("NETBOX_TOKEN")
	if netboxURL == "" || netboxToken == "" {
		logger.Error(fmt.Sprintf(
			"NETBOX_URL and NETBOX_TOKEN must be set — export them, or put them in %s (copy .env.example)",
			configFile), nil)
		return fmt.Errorf("missing required configuration: NETBOX_URL and NETBOX_TOKEN")
	}

	ignore, err := resolveIgnorePatterns()
	if err != nil {
		logger.Error("Invalid ignore pattern", err)
		return err
	}

	// What the repository already declares is not exported again. Unlike the
	// sync, an export does not fall back to example/: it would write there.
	// Parked files count as declared, too: exporting their objects again
	// would declare them twice the moment the file is unparked.
	dl := loader.NewDataLoader(dataDir, logger)
	dl.SetIgnorePatterns(nil)
	declared, err := dl.LoadDataset(loader.DatasetOptions{
		DeviceTypeLibrary: resolveDeviceTypeLibrary(),
		ModuleTypeLibrary: resolveModuleTypeLibrary(),
	})
	if err != nil {
		return reportLoadProblems(logger, err, "nothing was exported: the export needs to know what the repository already declares")
	}

	// Dry-run mode, so that this path cannot write to NetBox.
	c, err := client.NewClient(netboxURL, netboxToken, true)
	if err != nil {
		logger.Error("Failed to initialize NetBox client", err)
		return err
	}
	if err := c.CheckVersion(); err != nil {
		logger.Error("Unsupported NetBox version", err)
		return err
	}

	res, err := export.Export(c, export.Options{
		Declared: &declared,
		DataDir:  dataDir,
		// Whatever the run was told to ignore: a parked file is declared,
		// but it is not where exported objects go.
		IgnorePatterns: ignore,
		All:            exportAll,
		Sites:          exportSites,
		Progress:       logger.Info,
	})
	if err != nil {
		logger.Error("Export failed", err)
		return err
	}

	out := exportOut
	if out == "" {
		out = dataDir
	}
	// Every file in the data directory was loaded as declared, so its objects
	// are not in this export: overwriting it would drop them from the YAML,
	// and the next sync with --prune would delete them from NetBox.
	if exportForce && sameDir(out, dataDir) {
		err := fmt.Errorf("--force would replace files the repository already declares; use it only with --out pointing elsewhere")
		logger.Error("Nothing was written", err)
		return err
	}
	if err := writeExport(os.Stdout, out, dataDir, res, exportForce, exportDryRun, exportAll); err != nil {
		logger.Error("Nothing was written", err)
		return err
	}
	if exportDetail && len(res.Files) > 0 {
		exitCode = 2
	}
	return nil
}

// checkReferenceOut refuses an --all export that would land in the data
// directory: it repeats what the repository declares, so written there it
// would declare those objects twice and the next load would fail or, worse,
// let the exported copy override a hand-written one.
func checkReferenceOut(all bool, out, data string) error {
	if !all {
		return nil
	}
	if out == "" {
		return fmt.Errorf("--all needs --out: a reference export repeats what the repository declares and must not be written into the data directory")
	}
	absOut, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	absData, err := filepath.Abs(data)
	if err != nil {
		return err
	}
	for _, sub := range []string{"", "definitions", "inventory"} {
		base := filepath.Join(absData, sub)
		if absOut == base || (sub != "" && strings.HasPrefix(absOut, base+string(filepath.Separator))) {
			return fmt.Errorf("--out %s is inside the data directory; write a reference export (--all) somewhere else", out)
		}
	}
	return nil
}

// sameDir reports whether two paths name the same directory.
func sameDir(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	return errA == nil && errB == nil && absA == absB
}

// freePath returns rel, or — when a file by that name exists under one of
// dirs or is already taken by this export — the first of rel-2, rel-3, ...
// that is free.
func freePath(dirs []string, rel string, taken map[string]bool) string {
	ext := filepath.Ext(rel)
	stem := strings.TrimSuffix(rel, ext)
	candidate := rel
	for n := 2; ; n++ {
		free := !taken[candidate]
		for _, dir := range dirs {
			if _, err := os.Stat(filepath.Join(dir, candidate)); !os.IsNotExist(err) {
				free = false
			}
		}
		if free {
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d%s", stem, n, ext)
	}
}

// plannedFile is what writing one file of an export comes to.
type plannedFile struct {
	path string
	data []byte
	note string
}

// planExport decides, for every file of an export, where under dir it goes.
// A path that is free gets the file. A file that is there already gets the
// objects added to its list (export.File.MergeInto), so that an export
// extends the repository's own files; where that cannot be done safely — or
// for a reference export, which is not for merging — the export is written
// next to it under the next free name. With force a file under dir is
// overwritten.
//
// base is the data directory the export was made against. When dir is
// another directory (--out), a file the data directory holds under the same
// path is the one added to, and the whole of it is written under dir: a file
// under dir never has the name of a repository file and less than its
// objects, so copying it over that file loses nothing.
func planExport(dir, base string, res *export.Result, force, reference bool) ([]plannedFile, error) {
	// Two files of one export under one path would silently lose the first.
	// The paths of the export are taken from the start, so a file that has to
	// step aside (<name>-2.yaml) never lands on another file of the export.
	taken := make(map[string]bool, len(res.Files))
	for _, f := range res.Files {
		if taken[f.Path] {
			return nil, fmt.Errorf("the export holds two files named %s; nothing was written", f.Path)
		}
		taken[f.Path] = true
	}
	dirs := []string{dir}
	elsewhere := !reference && base != "" && !sameDir(dir, base)
	if elsewhere {
		dirs = append(dirs, base)
	}
	plan := make([]plannedFile, len(res.Files))
	for i, f := range res.Files {
		plan[i] = plannedFile{path: f.Path, data: f.Data}
		existing, err := os.ReadFile(filepath.Join(dir, f.Path)) // #nosec G304 -- a path of the export under the output directory
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		inDir := err == nil
		// The repository's file of that name, where the export goes elsewhere
		// and has not been written there before (or is written anew).
		fromBase := false
		if elsewhere && (!inDir || force) {
			repo, err := os.ReadFile(filepath.Join(base, f.Path)) // #nosec G304 -- a path of the export under the data directory
			switch {
			case err == nil:
				existing, fromBase = repo, true
			case !os.IsNotExist(err):
				return nil, err
			}
		}
		switch {
		case fromBase:
			merged, why := f.MergeInto(existing)
			if why == nil {
				plan[i].data = merged
				plan[i].note = fmt.Sprintf(" — the whole of %s, with the objects added", filepath.Join(base, f.Path))
				break
			}
			plan[i].path = freePath(dirs, f.Path, taken)
			plan[i].note = fmt.Sprintf(" — not added to %s: %s", filepath.Base(f.Path), why)
		case force || !inDir:
		case reference:
			plan[i].path = freePath(dirs, f.Path, taken)
			plan[i].note = fmt.Sprintf(" — %s exists and is kept", filepath.Base(f.Path))
		default:
			merged, why := f.MergeInto(existing)
			if why == nil {
				plan[i].data = merged
				plan[i].note = " — added to the existing file"
				break
			}
			plan[i].path = freePath(dirs, f.Path, taken)
			plan[i].note = fmt.Sprintf(" — not added to %s: %s", filepath.Base(f.Path), why)
		}
		taken[plan[i].path] = true
	}
	return plan, nil
}

// writeExport writes the files of an export under dir and prints what it
// did; see planExport for where each one goes and what base is. reference marks an --all
// export, which is summarized as something to compare against instead of
// something to merge.
func writeExport(w io.Writer, dir, base string, res *export.Result, force, dryRun, reference bool) error {
	plan, err := planExport(dir, base, res, force, reference)
	if err != nil {
		return err
	}

	verb := "Wrote"
	if dryRun {
		verb = "Would write"
	}
	if len(res.Files) == 0 {
		fmt.Fprintln(w, "Nothing to export: the repository already declares everything this NetBox holds.")
	} else {
		fmt.Fprintf(w, "%s %d file(s) under %s:\n", verb, len(res.Files), dir)
	}
	for i, f := range res.Files {
		p := filepath.Join(dir, plan[i].path)
		if !dryRun {
			if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
				return err
			}
			// 0o600 is for a new file; one that exists keeps its mode.
			if err := os.WriteFile(p, plan[i].data, 0o600); err != nil {
				return err
			}
		}
		fmt.Fprintf(w, "  %s (%d %s)%s\n", plan[i].path, f.Objects, f.Kind, plan[i].note)
	}

	fmt.Fprintln(w)
	if reference {
		fmt.Fprintln(w, "Objects exported (everything NetBox holds, declared in the repository or not):")
	} else {
		fmt.Fprintln(w, "Objects exported (already declared in the repository):")
	}
	for _, kind := range export.Kinds {
		n, d := res.Exported[kind], res.AlreadyDeclared[kind]
		if n == 0 && d == 0 {
			continue
		}
		if reference {
			fmt.Fprintf(w, "  %-16s %5d\n", kind, n)
		} else {
			fmt.Fprintf(w, "  %-16s %5d  (%d)\n", kind, n, d)
		}
	}

	if len(res.Warnings) > 0 {
		warnings := append([]string(nil), res.Warnings...)
		sort.Strings(warnings)
		fmt.Fprintf(w, "\n%d thing(s) NetBox holds that the YAML does not carry — read before merging:\n", len(warnings))
		for _, warning := range warnings {
			fmt.Fprintf(w, "  - %s\n", warning)
		}
	}

	if reference {
		if len(res.Files) > 0 {
			fmt.Fprintln(w, "\nThis is a reference export. Compare it with your YAML and copy over what is")
			fmt.Fprintln(w, "missing there (a `tenant:`, a description). Do not merge these files: they")
			fmt.Fprintln(w, "repeat objects the repository already declares.")
		}
		return nil
	}
	if len(res.Files) > 0 {
		fmt.Fprintln(w, "\nNext: review the files, run `make check` and `./netbox-gitops --dry-run`,")
		fmt.Fprintln(w, "and expect the plan to add the gitops tag and little else. Then open the merge request.")
	}
	return nil
}
