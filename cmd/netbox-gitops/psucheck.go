// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

var (
	// typeLibrary is the --library flag of `psu` and `scan`: a clone of the
	// community device type library that is looked things up in, never synced.
	typeLibrary string
	// psuWrite is the --write flag of `psu`.
	psuWrite bool
)

// libraryCloneEnv names the environment variable that stands in for --library.
const libraryCloneEnv = "LIBRARY_CLONE"

// resolveTypeLibrary returns the reference library clone: the --library flag,
// else LIBRARY_CLONE, else none.
func resolveTypeLibrary() string {
	return resolvePath(typeLibrary, libraryCloneEnv, "")
}

// newPSUCommand builds the `psu` subcommand.
func newPSUCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "psu",
		Short: "Say which PSU declarations the YAML lacks, and hand over the lines to add",
		Long: `Say which PSU declarations the YAML lacks, and hand over the lines to add.

It reads the YAML and nothing else: no NetBox, no BMC. For every device type
that devices use it checks, in the order the declarations build on each other:

  1. Device types. A type needs a bay per PSU (module_bays PSU-1, PSU-2, ...)
     or fixed power_ports. Where it has neither, the block to add is printed,
     taken from the community library's entry for the same model.
  2. PSU modules. A device on a type with PSU bays says which PSU sits in
     each. Where it does not, the modules: lines are printed with the module
     type the other devices of that type install. Where none does, the YAML
     cannot know the part; ` + "`netbox-gitops scan --dry-run`" + ` prints the lines from
     each iDRAC.
  3. Module types. A PSU module type that devices install and the repository
     does not declare is named with the library file it is in; --write copies
     that file into the module type library of the data directory.

--library names a clone of github.com/netbox-community/devicetype-library
(the directory holding device-types/ and module-types/). It is only looked
things up in: nothing from it reaches NetBox unless you paste or copy it into
the data directory. Without it the same checks run and say what is missing,
without the defaults.

Nothing is changed in the YAML you wrote: the blocks are printed for you to
paste. --write only adds library files that are not there yet.

Exit codes: 0 when the run completed, whatever it found.`,
		RunE:         runPSU,
		SilenceUsage: true,
	}
	cmd.Flags().StringVar(&typeLibrary, "library", "",
		"Clone of the community device type library to take defaults from (default: $"+libraryCloneEnv+")")
	cmd.Flags().BoolVar(&psuWrite, "write", false,
		"Copy the PSU module types devices install, and the repository lacks, from the library into the data directory")
	return cmd
}

func runPSU(cmd *cobra.Command, args []string) error {
	logger := utils.NewLogger(false)

	if err := loadConfigFile(configFile, cmd.Flags().Changed("config"), logger); err != nil {
		logger.Error("Failed to read the configuration file", err)
		return err
	}
	resolvedDir, err := resolveDataDir(dataDir, cmd.Flags().Changed("data-dir"), logger)
	if err != nil {
		logger.Error("Failed to resolve data directory", err)
		return err
	}
	dataDir = resolvedDir

	dataset, err := loadScanDataset(utils.NewDiscardLogger())
	if err != nil {
		return err
	}

	var lib *loader.ReferenceLibrary
	if root := resolveTypeLibrary(); root != "" {
		lib, err = loader.LoadReferenceLibrary(root, makersInUse(dataset))
		if err != nil {
			logger.Error("Failed to read the library", err)
			return err
		}
	}
	if psuWrite && lib == nil {
		err := fmt.Errorf("--write copies from the library: name its clone with --library or $%s", libraryCloneEnv)
		logger.Error("Nothing to copy from", err)
		return err
	}

	report := checkPSUs(dataset, lib)
	if psuWrite {
		if err := report.copyModuleTypes(resolveModuleTypeLibrary()); err != nil {
			logger.Error("Failed to copy a module type", err)
			return err
		}
	}
	report.render(utils.DefaultOutput(), resolveModuleTypeLibrary())
	return nil
}

// makersInUse accepts the library directories of the manufacturers whose
// device types the devices use.
func makersInUse(ds loader.Dataset) func(string) bool {
	used := map[string]bool{}
	for _, d := range ds.Devices {
		used[d.DeviceTypeSlug] = true
	}
	var makers []string
	for _, dt := range ds.DeviceTypes {
		if used[dt.Slug] {
			makers = append(makers, dt.Manufacturer)
		}
	}
	return func(dir string) bool {
		for _, m := range makers {
			if sameMaker(m, dir) {
				return true
			}
		}
		return false
	}
}

// sameMaker reports whether two manufacturer names are the same vendor, under
// the names it goes by: "Dell" and "Dell EMC" are.
func sameMaker(a, b string) bool {
	sa, sb := utils.Slugify(a), utils.Slugify(b)
	if sa == "" || sb == "" {
		return false
	}
	return sa == sb || strings.HasPrefix(sa, sb+"-") || strings.HasPrefix(sb, sa+"-")
}

// libraryPSUBay is a PSU bay as the library spells it: "PSU-1", "PSU1",
// "PSU 1".
var libraryPSUBay = regexp.MustCompile(`(?i)^PSU[-_ ]?(\d+)$`)

// PSU declaration of a device type.
const (
	psuByBays    = "bays"    // module bays PSU-<n>; each device installs modules
	psuByPorts   = "ports"   // fixed power ports on the type
	psuByBoth    = "both"    // both, which doubles every port
	psuByNothing = "missing" // neither
)

// psuTypeCheck is what `psu` found for one device type.
type psuTypeCheck struct {
	dt      *models.DeviceType
	devices []*models.DeviceConfig
	state   string
	bays    map[int]string

	// lib is the library's entry for the same hardware, nil when there is
	// none; exact is false when it was matched on part of the model name.
	lib   *loader.LibraryDeviceType
	exact bool
	// proposal is the block to add to a type that declares nothing, in the
	// native format; proposalWhat says what it is.
	proposal     []string
	proposalWhat string

	// installed counts the PSU module types the type's devices install.
	installed map[string]int
	// gaps lists the devices with PSU bays nothing is installed in.
	gaps []psuGap
	// suggestion is the module type to install per empty bay, "" when the
	// YAML gives no hint.
	suggestion map[string]string
}

// psuGap is one device and its empty PSU bays.
type psuGap struct {
	device string
	bays   []string
}

// psuCopy is a PSU module type devices install and the repository lacks.
type psuCopy struct {
	ref     string
	devices int
	lib     *loader.LibraryModuleType
	// copied and exists are set by copyModuleTypes.
	copied, exists bool
}

// psuReport is the whole of what `psu` found.
type psuReport struct {
	lib   *loader.ReferenceLibrary
	types []*psuTypeCheck
	// skipped counts the device types in use that are not powered on their
	// own: patch panels, child devices.
	skipped int
	copies  []*psuCopy
	// repoPSUs are the PSU module types the repository declares.
	repoPSUs []*models.ModuleType
}

// checkPSUs compares what the YAML declares about PSUs with what it needs,
// and with the library where there is one.
func checkPSUs(ds loader.Dataset, lib *loader.ReferenceLibrary) *psuReport {
	report := &psuReport{lib: lib}
	catalog := newPSUCatalog(ds.ModuleTypes)
	for _, mt := range ds.ModuleTypes {
		if len(mt.PowerPorts) > 0 {
			report.repoPSUs = append(report.repoPSUs, mt)
		}
	}
	sort.Slice(report.repoPSUs, func(i, j int) bool { return report.repoPSUs[i].Model < report.repoPSUs[j].Model })

	byType := map[string][]*models.DeviceConfig{}
	for _, d := range ds.Devices {
		byType[d.DeviceTypeSlug] = append(byType[d.DeviceTypeSlug], d)
	}
	types := append([]*models.DeviceType(nil), ds.DeviceTypes...)
	sort.Slice(types, func(i, j int) bool { return types[i].Slug < types[j].Slug })

	missing := map[string]*psuCopy{}
	for _, dt := range types {
		devices := byType[dt.Slug]
		if len(devices) == 0 {
			continue
		}
		tc := &psuTypeCheck{dt: dt, devices: devices, bays: psuBays(dt), installed: map[string]int{}}
		switch {
		case len(tc.bays) > 0 && len(dt.PowerPorts) > 0:
			tc.state = psuByBoth
		case len(tc.bays) > 0:
			tc.state = psuByBays
		case len(dt.PowerPorts) > 0:
			tc.state = psuByPorts
		default:
			tc.state = psuByNothing
		}
		if lib != nil {
			tc.lib, tc.exact = findLibraryType(lib, dt)
		}
		if tc.state == psuByNothing {
			tc.propose()
			// A type with no interfaces, or one that sits in a parent's bay,
			// has no PSU of its own; unless the library says otherwise.
			if tc.proposal == nil && (len(dt.Interfaces) == 0 || dt.SubdeviceRole == "child") {
				report.skipped++
				continue
			}
		}
		tc.checkModules(catalog, missing)
		report.types = append(report.types, tc)
	}

	refs := make([]string, 0, len(missing))
	for ref := range missing {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	for _, ref := range refs {
		c := missing[ref]
		if lib != nil {
			c.lib = findLibraryModule(lib, ref)
		}
		report.copies = append(report.copies, c)
	}
	return report
}

// propose builds the block a type without any PSU declaration should get,
// from the library's entry. The library's PSU bays are renamed to PSU-<n>
// with the slot number as position: that is the name the scan matches a bay
// by, and the position a library PSU's port name "PSU-{module}" is built from.
func (tc *psuTypeCheck) propose() {
	if tc.lib == nil {
		return
	}
	var slots []int
	for _, b := range tc.lib.ModuleBays {
		if m := libraryPSUBay.FindStringSubmatch(b.Name); m != nil {
			n, _ := strconv.Atoi(m[1])
			slots = append(slots, n)
		}
	}
	if len(slots) > 0 {
		sort.Ints(slots)
		tc.proposalWhat = plural(len(slots), "PSU bay")
		tc.proposal = append(tc.proposal, "module_bays:")
		for _, n := range slots {
			tc.proposal = append(tc.proposal, fmt.Sprintf(`  - { name: "PSU-%d", position: "%d" }`, n, n))
		}
		return
	}
	if len(tc.lib.PowerPorts) > 0 {
		tc.proposalWhat = plural(len(tc.lib.PowerPorts), "fixed power port")
		tc.proposal = append(tc.proposal, "power_ports:")
		for _, p := range tc.lib.PowerPorts {
			line := fmt.Sprintf(`  - { name: %q`, p.Name)
			if p.Type != "" {
				line += fmt.Sprintf(`, type: %q`, p.Type)
			}
			if p.MaximumDraw > 0 {
				line += fmt.Sprintf(`, maximum_draw: %d`, p.MaximumDraw)
			}
			if p.AllocatedDraw > 0 {
				line += fmt.Sprintf(`, allocated_draw: %d`, p.AllocatedDraw)
			}
			tc.proposal = append(tc.proposal, line+" }")
		}
	}
}

// checkModules looks at the PSU modules the type's devices install: which
// bays are empty, what the others hold, and which module types are not
// declared.
func (tc *psuTypeCheck) checkModules(catalog *psuCatalog, missing map[string]*psuCopy) {
	if len(tc.bays) == 0 {
		return
	}
	bayNames := make([]string, 0, len(tc.bays))
	slots := make([]int, 0, len(tc.bays))
	for slot := range tc.bays {
		slots = append(slots, slot)
	}
	sort.Ints(slots)
	for _, slot := range slots {
		bayNames = append(bayNames, tc.bays[slot])
	}

	perBay := map[string]map[string]int{}
	for _, d := range tc.devices {
		installed := map[string]string{}
		for _, m := range d.Modules {
			installed[m.Name] = m.ModuleTypeSlug
		}
		gap := psuGap{device: d.Name}
		for _, bay := range bayNames {
			ref, ok := installed[bay]
			if !ok {
				gap.bays = append(gap.bays, bay)
				continue
			}
			name := ref
			if mt := catalog.byRef[ref]; mt != nil {
				name = mt.Model
			} else {
				c := missing[ref]
				if c == nil {
					c = &psuCopy{ref: ref}
					missing[ref] = c
				}
				c.devices++
			}
			tc.installed[name]++
			if perBay[bay] == nil {
				perBay[bay] = map[string]int{}
			}
			perBay[bay][name]++
		}
		if len(gap.bays) > 0 {
			tc.gaps = append(tc.gaps, gap)
		}
	}
	sort.Slice(tc.gaps, func(i, j int) bool { return tc.gaps[i].device < tc.gaps[j].device })

	// What most devices of the type install in a bay is the suggestion for
	// that bay; a bay none fills takes what the type installs most.
	overall := mostCommon(tc.installed)
	tc.suggestion = map[string]string{}
	for _, bay := range bayNames {
		if best := mostCommon(perBay[bay]); best != "" {
			tc.suggestion[bay] = best
		} else {
			tc.suggestion[bay] = overall
		}
	}
}

// mostCommon returns the key with the highest count, the first by name among
// equals, "" for an empty map.
func mostCommon(counts map[string]int) string {
	best, bestN := "", 0
	for k, n := range counts {
		if n > bestN || (n == bestN && k < best) {
			best, bestN = k, n
		}
	}
	return best
}

// findLibraryType returns the library's entry for the hardware a device type
// describes. A hand-written type has its own slug, so the model is what the
// two have in common: equal ignoring case and punctuation, or the library's
// slug being the manufacturer plus this slug. Failing both, a library model
// that ends in this one ("PowerSwitch S5248F-ON" for "S5248F-ON") is taken
// when it is the only one, and exact is false so the caller says it guessed.
func findLibraryType(lib *loader.ReferenceLibrary, dt *models.DeviceType) (match *loader.LibraryDeviceType, exact bool) {
	model := squash(dt.Model)
	var tails []*loader.LibraryDeviceType
	for i := range lib.DeviceTypes {
		cand := &lib.DeviceTypes[i]
		if !sameMaker(cand.Manufacturer, dt.Manufacturer) {
			continue
		}
		candModel := squash(cand.Model)
		if candModel == model || cand.Slug == dt.Slug || cand.Slug == utils.Slugify(cand.Manufacturer)+"-"+dt.Slug {
			return cand, true
		}
		if len(model) >= 4 && strings.HasSuffix(candModel, model) {
			tails = append(tails, cand)
		}
	}
	if len(tails) == 1 {
		return tails[0], false
	}
	return nil, false
}

// findLibraryModule returns the library module type a device's module_type
// names: by model, by slug, or by Dell part number.
func findLibraryModule(lib *loader.ReferenceLibrary, ref string) *loader.LibraryModuleType {
	var byPart *loader.LibraryModuleType
	core := dellPartCore(ref)
	for i := range lib.ModuleTypes {
		cand := &lib.ModuleTypes[i]
		if strings.EqualFold(cand.Model, ref) || cand.Slug == utils.Slugify(ref) {
			return cand
		}
		if core != "" && byPart == nil && isDell(cand.Manufacturer) &&
			(dellPartCore(cand.Model) == core || dellPartCore(cand.PartNumber) == core) {
			byPart = cand
		}
	}
	return byPart
}

// squash reduces a model name to its letters and digits, lower-cased.
func squash(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// copyTarget is where a library module type file goes in the data directory:
// <module type library>/<Manufacturer>/<file>, the layout of the library.
func copyTarget(moduleLibrary string, mt *loader.LibraryModuleType) string {
	return filepath.Join(moduleLibrary, filepath.Base(filepath.Dir(mt.Path)), filepath.Base(mt.Path))
}

// copyModuleTypes copies the missing module types the library has into the
// data directory's module type library. A file that is already there is left
// alone.
func (r *psuReport) copyModuleTypes(moduleLibrary string) error {
	for _, c := range r.copies {
		if c.lib == nil {
			continue
		}
		target := copyTarget(moduleLibrary, c.lib)
		if _, err := os.Stat(target); err == nil {
			c.exists = true
			continue
		}
		content, err := os.ReadFile(c.lib.Path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, content, 0o644); err != nil {
			return err
		}
		c.copied = true
	}
	return nil
}

// relLib shortens a library path to the part below the clone.
func (r *psuReport) relLib(path string) string {
	if r.lib == nil {
		return path
	}
	if rel, err := filepath.Rel(r.lib.Root, path); err == nil {
		return rel
	}
	return path
}

// render prints the report: what is fine in one line each, what is missing
// with the lines to paste.
func (r *psuReport) render(w io.Writer, moduleLibrary string) {
	if len(r.types) == 0 {
		fmt.Fprintln(w, "No device type in use needs a PSU declaration.")
		return
	}
	todo := 0

	fmt.Fprintln(w, "1. Device types: a bay per PSU, or fixed power ports")
	for _, tc := range r.types {
		head := fmt.Sprintf("%s (%s)", tc.dt.Slug, plural(len(tc.devices), "device"))
		switch tc.state {
		case psuByBays:
			fmt.Fprintf(w, "  ✓ %s: %s\n", head, plural(len(tc.bays), "PSU bay"))
		case psuByPorts:
			fmt.Fprintf(w, "  ✓ %s: %s on the type\n", head, plural(len(tc.dt.PowerPorts), "fixed power port"))
			for _, p := range tc.dt.PowerPorts {
				if p.MaximumDraw == 0 {
					todo++
					fmt.Fprintf(w, "    ⚠ power port %s has no maximum_draw%s\n", p.Name, r.libraryDraw(tc, p.Name))
				}
			}
		case psuByBoth:
			todo++
			fmt.Fprintf(w, "  ⚠ %s: %s and %s. Each PSU would have its port twice; keep one of the two.\n",
				head, plural(len(tc.bays), "PSU bay"), plural(len(tc.dt.PowerPorts), "fixed power port"))
		case psuByNothing:
			todo++
			fmt.Fprintf(w, "  ✗ %s: no PSU bays and no power ports\n", head)
			switch {
			case tc.proposal != nil:
				guess := ""
				if !tc.exact {
					guess = " — matched on the end of the model name, check that it is the same hardware"
				}
				fmt.Fprintf(w, "    The library's %s %s (%s) has %s%s. Add to the device type:\n",
					tc.lib.Manufacturer, tc.lib.Model, r.relLib(tc.lib.Path), tc.proposalWhat, guess)
				for _, line := range tc.proposal {
					fmt.Fprintf(w, "        %s\n", line)
				}
				if tc.proposal[0] == "module_bays:" && len(tc.dt.ModuleBays) > 0 {
					fmt.Fprintln(w, "    The type has module_bays already: add the entries to that list.")
				}
			case tc.lib != nil:
				fmt.Fprintf(w, "    The library's %s %s (%s) declares no PSUs either.\n", tc.lib.Manufacturer, tc.lib.Model, r.relLib(tc.lib.Path))
				fmt.Fprintln(w, `    Write them by hand: module_bays: [{ name: "PSU-1", position: "1" }, ...], one per PSU.`)
			case r.lib != nil:
				fmt.Fprintf(w, "    The library has no %s %s.\n", tc.dt.Manufacturer, tc.dt.Model)
				fmt.Fprintln(w, `    Write them by hand: module_bays: [{ name: "PSU-1", position: "1" }, ...], one per PSU.`)
			default:
				fmt.Fprintln(w, `    Write them by hand: module_bays: [{ name: "PSU-1", position: "1" }, ...], one per PSU;`)
				fmt.Fprintln(w, "    or run this with --library to take them from the community library.")
			}
		}
	}

	fmt.Fprintln(w, "\n2. PSU modules: which PSU sits in each bay of each device")
	withBays := false
	for _, tc := range r.types {
		if len(tc.bays) == 0 {
			continue
		}
		withBays = true
		if len(tc.gaps) == 0 {
			fmt.Fprintf(w, "  ✓ %s: all of %s install their PSUs (%s)\n", tc.dt.Slug, plural(len(tc.devices), "device"), tally(tc.installed))
			continue
		}
		todo++
		names := make([]string, 0, len(tc.gaps))
		bays := map[string]bool{}
		for _, g := range tc.gaps {
			names = append(names, g.device)
			for _, b := range g.bays {
				bays[b] = true
			}
		}
		fmt.Fprintf(w, "  ✗ %s: %d of %s with an empty PSU bay: %s\n", tc.dt.Slug, len(tc.gaps), plural(len(tc.devices), "device"), shortList(names, 8))

		known := mostCommon(tc.installed) != ""
		if known {
			fmt.Fprintf(w, "    Installed on this type so far: %s. The same for these, in their modules:\n", tally(tc.installed))
		} else {
			fmt.Fprintln(w, "    None of this type installs a PSU yet, so the YAML cannot say which part it is.")
			fmt.Fprintln(w, "    `netbox-gitops scan --dry-run` prints these lines with the part each iDRAC reports;")
			fmt.Fprintln(w, "    without reach to the iDRACs, fill in the module type yourself:")
		}
		slots := make([]int, 0, len(tc.bays))
		for slot := range tc.bays {
			slots = append(slots, slot)
		}
		sort.Ints(slots)
		fmt.Fprintln(w, "        modules:")
		for _, slot := range slots {
			bay := tc.bays[slot]
			if !bays[bay] {
				continue
			}
			mt := tc.suggestion[bay]
			if mt == "" {
				mt = "TODO"
			}
			fmt.Fprintf(w, "          - { name: %q, module_type: %q }\n", bay, mt)
		}
		if !known && len(r.repoPSUs) > 0 {
			fmt.Fprintf(w, "    PSU module types in this repository: %s\n", psuList(r.repoPSUs))
		}
		fmt.Fprintln(w, "    In the file's defaults: when the whole batch has the same PSUs. A device with a")
		fmt.Fprintln(w, "    modules: list of its own does not take the one in defaults, and needs the lines itself.")
	}
	if !withBays {
		fmt.Fprintln(w, "  No device type has PSU bays yet; see 1.")
	}

	fmt.Fprintln(w, "\n3. Module types: the PSUs the devices install")
	if len(r.copies) == 0 {
		fmt.Fprintln(w, "  ✓ every PSU module type a device installs is declared")
	}
	for _, c := range r.copies {
		head := fmt.Sprintf("%s (installed %s)", c.ref, times(c.devices))
		switch {
		case c.copied:
			fmt.Fprintf(w, "  ✓ %s: copied %s to %s\n", head, r.relLib(c.lib.Path), copyTarget(moduleLibrary, c.lib))
		case c.exists:
			todo++
			fmt.Fprintf(w, "  ⚠ %s: %s is there already but does not declare it; check the file\n", head, copyTarget(moduleLibrary, c.lib))
		case c.lib != nil:
			todo++
			fmt.Fprintf(w, "  ✗ %s: not declared. The library has it as %s%s.\n", head, r.relLib(c.lib.Path), psuRating(c.lib.ModuleType))
			fmt.Fprintf(w, "    --write copies it to %s\n", copyTarget(moduleLibrary, c.lib))
		case r.lib != nil:
			todo++
			fmt.Fprintf(w, "  ✗ %s: not declared, and the library has no module type of that name.\n", head)
			fmt.Fprintln(w, "    Declare it in definitions/module_types/ with a power port 'PSU-{module}' and its maximum_draw.")
		default:
			todo++
			fmt.Fprintf(w, "  ✗ %s: not declared. Run this with --library to look for it in the community library.\n", head)
		}
	}

	fmt.Fprintln(w)
	if r.skipped > 0 {
		fmt.Fprintf(w, "%s without interfaces or in a parent's bay not looked at.\n", plural(r.skipped, "device type"))
	}
	if r.lib != nil && len(r.lib.Unreadable) > 0 {
		fmt.Fprintf(w, "%s of the library could not be read and were left out: %s\n",
			plural(len(r.lib.Unreadable), "file"), shortList(relAll(r, r.lib.Unreadable), 5))
	}
	if todo == 0 {
		fmt.Fprintln(w, "Nothing to add: every device type in use declares its PSUs, and every device installs them.")
	} else {
		fmt.Fprintf(w, "%s to look at. Once the PSUs are in, `netbox-gitops scan` sets the draw on their ports.\n", plural(todo, "point"))
	}
}

// libraryDraw names the draw the library's entry gives a power port, as a
// hint appended to a line; "" when it gives none.
func (r *psuReport) libraryDraw(tc *psuTypeCheck, port string) string {
	if tc.lib == nil {
		return ""
	}
	for _, p := range tc.lib.PowerPorts {
		if strings.EqualFold(p.Name, port) && p.MaximumDraw > 0 {
			return fmt.Sprintf("; the library's %s gives it %d W", tc.lib.Model, p.MaximumDraw)
		}
	}
	return ""
}

func relAll(r *psuReport, paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = r.relLib(p)
	}
	return out
}

// plural renders "1 device", "3 devices".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

// tally renders module type counts: "7DWXY ×20, 0CMPGMA03 ×2", most first.
func tally(counts map[string]int) string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s ×%d", k, counts[k]))
	}
	return strings.Join(parts, ", ")
}

// shortList joins names, cutting a long list after max.
func shortList(names []string, max int) string {
	if len(names) <= max {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:max], ", "), len(names)-max)
}

// psuRating renders a PSU module type's rating: " (1400 W, iec-60320-c14)".
func psuRating(mt *models.ModuleType) string {
	if len(mt.PowerPorts) == 0 {
		return ""
	}
	p := mt.PowerPorts[0]
	var parts []string
	if p.MaximumDraw > 0 {
		parts = append(parts, fmt.Sprintf("%d W", p.MaximumDraw))
	}
	if p.Type != "" {
		parts = append(parts, p.Type)
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// psuList renders the repository's PSU module types with their rating.
func psuList(types []*models.ModuleType) string {
	parts := make([]string, 0, len(types))
	for _, mt := range types {
		parts = append(parts, mt.Model+psuRating(mt))
	}
	return shortList(parts, 8)
}
