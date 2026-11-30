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

It reads the YAML and nothing else: no NetBox, no BMC. Passive hardware (the
devices under inventory/hardware/passive) has no PSU and is left out. For
every device type that the other devices use it checks, in the order the declarations build on each other:

  1. Device types. A type needs a bay per PSU (module_bays PSU-1, PSU-2, ...)
     or fixed power_ports. Where it has neither, the block to add is printed,
     taken from the community library's entry for the same model. A model
     the library has nothing on gets a guess, marked as one: two PSU bays.
  2. PSU modules. A device on a type with PSU bays says which PSU sits in
     each. Where it does not, the modules: lines are printed with the module
     type the other devices of that type install. Where none does, the YAML
     cannot know the part; ` + "`netbox-gitops scan --dry-run`" + ` prints the lines from
     each iDRAC.
  3. Module types. A PSU module type that devices install and the repository
     does not declare is named with the library file it is in.

--library names a clone of github.com/netbox-community/devicetype-library
(the directory holding device-types/ and module-types/). It is only looked
things up in: nothing from it reaches NetBox unless you paste or copy it into
the data directory. Without it the same checks run and say what is missing,
without the defaults.

Without --write nothing is changed: the blocks are printed for you to paste.
With --write all three steps are written: the device type blocks into the
files under definitions/device_types, the modules: lines into the inventory
files (into the file's defaults when every device of the file lacks the same
lines, else into each device), and the module types copied in. Lines are
inserted; nothing that is there is rewritten.

Where the library or the YAML does not say, --write guesses and says so, in
its output and in a comment above the lines: two PSU bays for a model the
library has nothing on, and for the modules the PSU the type's other devices
install, a PSU whose description names the model, or the usual PSU of the
server line. A guessed PSU is a starting point: scan reports the part each
machine really has. Review what was written with git diff.

Exit codes: 0 when the run completed, whatever it found.`,
		RunE:         runPSU,
		SilenceUsage: true,
	}
	cmd.Flags().StringVar(&typeLibrary, "library", "",
		"Clone of the community device type library to take defaults from (default: $"+libraryCloneEnv+")")
	cmd.Flags().BoolVar(&psuWrite, "write", false,
		"Write what is missing into the YAML: PSU bays or power ports on device types, PSU modules on devices (guessed where nothing says which, and marked so), and the module types those install")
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
		err := fmt.Errorf("--write takes what it adds from the library: name its clone with --library or $%s", libraryCloneEnv)
		logger.Error("Nothing to write from", err)
		return err
	}

	report := checkPSUs(dataset, lib)
	out := utils.DefaultOutput()
	if psuWrite {
		// Each step builds on the one before, so the YAML is read again
		// after every step that wrote: the bays just added are checked for
		// their modules, the modules just added for their module types.
		var written []string
		recheck := func(changed bool) error {
			if !changed {
				return nil
			}
			dataset, err = loadScanDataset(utils.NewDiscardLogger())
			if err != nil {
				return err
			}
			report = checkPSUs(dataset, lib)
			return nil
		}

		typeEdits, err := report.writeDeviceTypes(dataDir)
		if err != nil {
			logger.Error("Failed to write a device type", err)
			return err
		}
		lines, changed := typeEditLines(typeEdits)
		written = append(written, lines...)
		if err := recheck(changed); err != nil {
			return err
		}

		moduleEdits, err := report.writeModules(dataset)
		if err != nil {
			logger.Error("Failed to write an inventory file", err)
			return err
		}
		lines, changed = moduleEditLines(moduleEdits)
		written = append(written, lines...)
		if err := recheck(changed); err != nil {
			return err
		}

		if err := report.copyModuleTypes(dataDir, resolveModuleTypeLibrary()); err != nil {
			logger.Error("Failed to copy a module type", err)
			return err
		}
		lines, changed = report.copyLines(resolveModuleTypeLibrary())
		written = append(written, lines...)
		if err := recheck(changed); err != nil {
			return err
		}
		printWritten(out, written)
	}
	report.render(out, resolveModuleTypeLibrary())
	return nil
}

// typeEditLines renders what --write did to the device type files, and
// whether any file changed.
func typeEditLines(edits []psuTypeEdit) (lines []string, changed bool) {
	for _, e := range edits {
		if e.skipped != "" {
			lines = append(lines, fmt.Sprintf("  ⚠ %s: not written: %s", e.slug, e.skipped))
			continue
		}
		changed = true
		line := fmt.Sprintf("  ✓ %s: added %s to %s (from %s)", e.slug, e.what, e.path, e.source)
		if e.assumed {
			line = fmt.Sprintf("  ✓ %s: added %s to %s — a guess, the library has nothing on this model's PSUs; correct the number if it is wrong", e.slug, e.what, e.path)
		} else if e.guessed {
			line += " — matched on part of the model name or an older product name, check that it is the same hardware"
		}
		lines = append(lines, line)
	}
	return lines, changed
}

// moduleEditLines renders what --write did to the inventory files, and
// whether any file changed.
func moduleEditLines(edits []psuModuleEdit) (lines []string, changed bool) {
	for _, e := range edits {
		who := shortList(e.devices, 6)
		switch {
		case e.skipped != "":
			lines = append(lines, fmt.Sprintf("  ⚠ %s (%s): PSU modules not written: %s", e.path, who, e.skipped))
		case e.inDefaults:
			changed = true
			lines = append(lines, fmt.Sprintf("  ✓ %s: PSU modules in defaults, for all of its %s: %s", e.path, plural(len(e.devices), "device"), e.what))
		default:
			changed = true
			lines = append(lines, fmt.Sprintf("  ✓ %s: PSU modules for %s: %s", e.path, who, e.what))
		}
	}
	return lines, changed
}

// copyLines renders the module types --write copied, and whether any was.
func (r *psuReport) copyLines(moduleLibrary string) (lines []string, changed bool) {
	for _, c := range r.copies {
		switch {
		case c.copied && c.lib == nil:
			changed = true
			lines = append(lines, fmt.Sprintf("  ✓ %s: declared in %s%s — a guess, the library has no module type for it; check the rating and the inlet",
				c.ref, guessedModuleTypes, psuRating(c.known)))
		case c.copied:
			changed = true
			lines = append(lines, fmt.Sprintf("  ✓ %s: copied %s to %s", c.ref, r.relLib(c.lib.Path), copyTarget(moduleLibrary, c.lib)))
		}
	}
	return lines, changed
}

// printWritten lists what --write did, and what it could not do and why.
func printWritten(w io.Writer, lines []string) {
	if len(lines) == 0 {
		fmt.Fprintln(w, "Written: nothing; there was nothing --write could add.")
		fmt.Fprintln(w)
		return
	}
	fmt.Fprintln(w, "Written (review with `git diff`):")
	for _, line := range lines {
		fmt.Fprintln(w, line)
	}
	fmt.Fprintln(w)
}

// makersInUse accepts the library directories of the manufacturers whose
// device types the devices use.
func makersInUse(ds loader.Dataset) func(string) bool {
	used := map[string]bool{}
	for _, d := range ds.Devices {
		if !isPassive(ds, d) {
			used[d.DeviceTypeSlug] = true
		}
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
	// assumed is true when the proposal is a guess: the library has nothing
	// on this model's PSUs, so the usual number of bays is proposed.
	assumed bool
	// slots are the PSU bays the proposal declares, by number; nil when it
	// declares power ports.
	slots []int
	// fixed is true when the proposal was PSU bays and became a fixed power
	// port per PSU instead: no PSU module can be named for the model, and a
	// bay with nothing to install gives the device no power port.
	fixed bool

	// installed counts the PSU module types the type's devices install.
	installed map[string]int
	// gaps lists the devices with PSU bays nothing is installed in.
	gaps []psuGap
	// suggestion is the module type to install per empty bay: what the
	// type's other devices install there, else the guess, else "".
	suggestion map[string]string
	// guess is the module type proposed where no device of the type installs
	// a PSU, "" when there is nothing to go on; guessWhy says what it rests on.
	guess, guessWhy string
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
	// known is the PSU to declare when the library has none: one of
	// knownPSUs.
	known *models.ModuleType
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
	// passive counts the devices declared under inventory/hardware/passive,
	// which are never looked at.
	passive int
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
		// Passive hardware (patch panels, cable managers) is passive because
		// it draws no power: it has no PSU to declare, whatever its type
		// looks like.
		if isPassive(ds, d) {
			report.passive++
			continue
		}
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
			// A type that sits in a parent's bay, or one with no interfaces,
			// has no PSU of its own; unless the library says otherwise. A
			// parent chassis (a storage system, a blade enclosure) has the
			// PSUs of the nodes in it, interfaces or not.
			if tc.proposal == nil && (dt.SubdeviceRole == "child" || (len(dt.Interfaces) == 0 && dt.SubdeviceRole != "parent")) {
				report.skipped++
				continue
			}
			if tc.proposal == nil && lib != nil {
				tc.proposeAssumed()
			}
		}
		tc.guess, tc.guessWhy = guessPSUModule(dt, report.repoPSUs, lib)
		// Bays nothing can be installed in. A model the library has bays for
		// (but no PSU for), or a chassis, gets ports instead; a model the
		// library has nothing on keeps its guessed bays, which a scan can
		// later name the PSUs for.
		if tc.state == psuByNothing && tc.slots != nil && tc.guess == "" && (!tc.assumed || dt.SubdeviceRole == "parent") {
			tc.proposeFixedPorts()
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
		if c.lib == nil {
			c.known = knownPSU(ref)
		}
		report.copies = append(report.copies, c)
	}
	return report
}

// passiveInventory is where the passive devices are declared.
const passiveInventory = "/inventory/hardware/passive/"

// isPassive reports whether a device is declared as passive hardware: in a
// file under inventory/hardware/passive.
func isPassive(ds loader.Dataset, d *models.DeviceConfig) bool {
	origin, ok := ds.Origins[any(d)]
	return ok && strings.Contains("/"+filepath.ToSlash(origin.File), passiveInventory)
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
		tc.slots = slots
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

// assumedPSUCount holds the number of PSUs of models the library has no
// entry for and that do not have the usual two. It only feeds a proposal
// that is printed, or written into the device type's file with a comment
// saying it is a guess; nothing here reaches NetBox without being in the YAML.
var assumedPSUCount = map[string]int{
	"poweredgexe9680": 6,
}

// proposeAssumed builds the block for a type the library says nothing about:
// a bay per PSU for the number of PSUs the model is known to have, else two,
// which is what nearly every rack server and switch has. It is a guess, and
// is marked as one wherever it appears.
func (tc *psuTypeCheck) proposeAssumed() {
	n := assumedPSUCount[squash(tc.dt.Model)]
	if n == 0 {
		n = 2
	}
	tc.assumed = true
	tc.proposalWhat = plural(n, "PSU bay")
	tc.proposal = []string{"module_bays:"}
	for i := 1; i <= n; i++ {
		tc.slots = append(tc.slots, i)
		tc.proposal = append(tc.proposal, fmt.Sprintf(`  - { name: "PSU-%d", position: "%d" }`, i, i))
	}
}

// proposeFixedPorts turns a proposal of PSU bays into a fixed power port per
// PSU, named as the bay would be. It is for a model no PSU module can be
// named for (storage systems, mostly: the library has their bays but not
// their PSUs). A bay would stay empty, and the device without the power
// ports its rack's feeds are cabled to. The ports carry no rating: declare
// one, or a draw, when the data sheet gives it.
func (tc *psuTypeCheck) proposeFixedPorts() {
	tc.fixed = true
	tc.proposalWhat = plural(len(tc.slots), "fixed power port")
	tc.proposal = []string{"power_ports:"}
	for _, n := range tc.slots {
		tc.proposal = append(tc.proposal, fmt.Sprintf(`  - { name: "PSU-%d" }`, n))
	}
	tc.slots = nil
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
	if overall == "" {
		overall = tc.guess
	}
	tc.suggestion = map[string]string{}
	for _, bay := range bayNames {
		if best := mostCommon(perBay[bay]); best != "" {
			tc.suggestion[bay] = best
		} else {
			tc.suggestion[bay] = overall
		}
	}
}

// knownPSUs are PSUs the community library has no module type for, by the
// model they ship in. Where one is guessed for a device, --write declares it
// in the data directory (guessedModuleTypes), marked as a guess like every
// other: nothing here reaches NetBox without being in the YAML.
var knownPSUs = map[string]*models.ModuleType{
	"poweredgexe9680": {
		Model:        "PowerEdge XE9680 PSU 2800W",
		Slug:         "poweredge-xe9680-psu-2800w",
		Manufacturer: "Dell",
		Description:  "2800 W power supply of the PowerEdge XE9680",
		PowerPorts:   []models.PowerPortTemplate{{Name: "PSU-{module}", Type: "iec-60320-c20", MaximumDraw: 2800}},
	},
	// The library has the A300's two PSU bays but no PSU. Dell gives the
	// chassis's draw, not the PSU's rating: 1230 W at most at 25 °C (4197
	// BTU/hr, 2023 sheet) and 1070 W (3651 BTU/hr, current product page).
	// Either PSU carries the whole chassis when the other fails, so each port
	// declares all of it, as a server's PSU does.
	"powerscalea300": {
		Model:        "PowerScale A300 PSU",
		Slug:         "powerscale-a300-psu",
		Manufacturer: "Dell",
		Description:  "Power supply of the PowerScale (Isilon) A300 chassis; draw per Dell's spec sheet for the whole chassis",
		PowerPorts:   []models.PowerPortTemplate{{Name: "PSU-{module}", MaximumDraw: 1230, AllocatedDraw: 1070}},
	},
}

// knownPSU returns the known PSU of that model name, nil when there is none.
func knownPSU(model string) *models.ModuleType {
	for _, mt := range knownPSUs {
		if strings.EqualFold(mt.Model, model) {
			return mt
		}
	}
	return nil
}

// guessedModuleTypes is the file --write declares known PSUs in, below the
// data directory.
const guessedModuleTypes = "definitions/module_types/psu-guessed.yaml"

// usualPSU is the PSU proposed for a server no PSU is known of, by the start
// of its model name: the supply most of that line ships with. Like every
// guess here it is only printed, or written into the YAML marked as a guess;
// `scan` reports the part the machine really has.
var usualPSU = map[string]string{
	"poweredge": "7DWXY", // Dell 1400 W Platinum, C14
}

// guessPSUModule proposes a PSU module type for a device type none of whose
// devices installs one. The PSU the model is known to ship with comes first
// (knownPSUs); then a PSU whose description names the model ("S3048-ON 200W
// AC PSU"), from the repository before the library and with normal airflow
// before reverse; failing both the usual PSU of the server line, when the
// repository or the library has it. "" means there is nothing to go on.
func guessPSUModule(dt *models.DeviceType, repo []*models.ModuleType, lib *loader.ReferenceLibrary) (model, why string) {
	candidates := append([]*models.ModuleType(nil), repo...)
	if lib != nil {
		for i := range lib.ModuleTypes {
			if mt := lib.ModuleTypes[i].ModuleType; len(mt.PowerPorts) > 0 && sameMaker(mt.Manufacturer, dt.Manufacturer) {
				candidates = append(candidates, mt)
			}
		}
	}

	words := strings.Fields(dt.Model)
	if len(words) == 0 {
		return "", ""
	}
	mt := knownPSUs[squash(dt.Model)]
	if mt == nil {
		// Under its current product name: "Isilon A300 Chassis" is the
		// PowerScale A300.
		mt = knownPSUs[modelCore(dt.Model)]
	}
	if mt != nil && sameMaker(mt.Manufacturer, dt.Manufacturer) {
		return mt.Model, fmt.Sprintf("the PSU that model ships with%s", psuRating(mt))
	}
	if token := strings.ToLower(words[len(words)-1]); len(token) >= 4 {
		var named []*models.ModuleType
		for _, mt := range candidates {
			if strings.Contains(strings.ToLower(mt.Description), token) {
				named = append(named, mt)
			}
		}
		sort.SliceStable(named, func(i, j int) bool {
			ni := strings.Contains(strings.ToLower(named[i].Description), "normal airflow")
			nj := strings.Contains(strings.ToLower(named[j].Description), "normal airflow")
			return ni && !nj
		})
		if len(named) > 0 {
			return named[0].Model, fmt.Sprintf("its description names the %s%s", words[len(words)-1], psuRating(named[0]))
		}
	}

	model = squash(dt.Model)
	for prefix, usual := range usualPSU {
		if !strings.HasPrefix(model, prefix) {
			continue
		}
		for _, mt := range candidates {
			if strings.EqualFold(mt.Model, usual) {
				return mt.Model, fmt.Sprintf("the usual PSU of that server line%s", psuRating(mt))
			}
		}
	}
	return "", ""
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
	if m, ok := findLibraryTypeExact(lib, dt); m != nil {
		return m, ok
	}
	// The same hardware under an older or plainer name: "Isilon A300
	// Chassis" for the library's "PowerScale A300". Never exact.
	model := modelCore(dt.Model)
	var cores []*loader.LibraryDeviceType
	for i := range lib.DeviceTypes {
		cand := &lib.DeviceTypes[i]
		if sameMaker(cand.Manufacturer, dt.Manufacturer) && len(model) >= 4 && modelCore(cand.Model) == model {
			cores = append(cores, cand)
		}
	}
	// A chassis and its node can share the core ("PowerScale H700 Chassis",
	// "PowerScale H700"): the one in the same place wins.
	var placed []*loader.LibraryDeviceType
	for _, c := range cores {
		if c.SubdeviceRole == dt.SubdeviceRole {
			placed = append(placed, c)
		}
	}
	switch {
	case len(placed) == 1:
		return placed[0], false
	case len(cores) == 1:
		return cores[0], false
	}
	return nil, false
}

// modelAliases are older product names the library files under their new
// name.
var modelAliases = map[string]string{
	"isilon": "powerscale",
	"emc":    "",
}

// modelWords are words a model name carries for the form, not the hardware.
var modelWords = map[string]bool{"chassis": true, "enclosure": true}

// modelCore is a model name with the aliases applied and the form words
// dropped, squashed.
func modelCore(model string) string {
	var b strings.Builder
	for _, w := range strings.Fields(strings.ToLower(model)) {
		if modelWords[squash(w)] {
			continue
		}
		if alias, ok := modelAliases[squash(w)]; ok {
			w = alias
		}
		b.WriteString(squash(w))
	}
	return b.String()
}

// findLibraryTypeExact is findLibraryType on the model as it is written.
func findLibraryTypeExact(lib *loader.ReferenceLibrary, dt *models.DeviceType) (match *loader.LibraryDeviceType, exact bool) {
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
func (r *psuReport) copyModuleTypes(dataDir, moduleLibrary string) error {
	for _, c := range r.copies {
		if c.lib == nil && c.known != nil {
			if err := declareKnownPSU(filepath.Join(dataDir, guessedModuleTypes), c.known); err != nil {
				return err
			}
			c.copied = true
			continue
		}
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

// declareKnownPSU appends a known PSU to the file of guessed module types,
// creating the file with a note on what it is.
func declareKnownPSU(path string, mt *models.ModuleType) error {
	var b strings.Builder
	if _, err := os.Stat(path); os.IsNotExist(err) {
		b.WriteString("# Module types declared by `netbox-gitops psu --write` as a guess: PSUs the\n")
		b.WriteString("# community library has no module type for. Check the rating and the inlet,\n")
		b.WriteString("# and add part_number: with the Dell part `netbox-gitops scan` reports, so\n")
		b.WriteString("# the scan can compare it with the machine.\n")
	}
	fmt.Fprintf(&b, "- model: %q\n", mt.Model)
	if mt.Slug != "" {
		fmt.Fprintf(&b, "  slug: %q\n", mt.Slug)
	}
	fmt.Fprintf(&b, "  manufacturer: %q\n  description: %q\n  power_ports:\n", mt.Manufacturer, mt.Description)
	for _, p := range mt.PowerPorts {
		line := fmt.Sprintf("    - { name: %q", p.Name)
		if p.Type != "" {
			line += fmt.Sprintf(", type: %q", p.Type)
		}
		if p.MaximumDraw > 0 {
			line += fmt.Sprintf(", maximum_draw: %d", p.MaximumDraw)
		}
		if p.AllocatedDraw > 0 {
			line += fmt.Sprintf(", allocated_draw: %d", p.AllocatedDraw)
		}
		b.WriteString(line + " }\n")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(b.String())
	return err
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
			case tc.assumed:
				if tc.lib != nil {
					fmt.Fprintf(w, "    The library's %s %s (%s) declares no PSUs either.", tc.lib.Manufacturer, tc.lib.Model, r.relLib(tc.lib.Path))
				} else {
					fmt.Fprintf(w, "    The library has no %s %s.", tc.dt.Manufacturer, tc.dt.Model)
				}
				what := tc.proposalWhat
				if tc.fixed {
					what += " (no PSU module can be named for it, so ports rather than bays)"
				}
				fmt.Fprintf(w, " A guess: %s. Add to the device type, and correct the number if it is wrong:\n", what)
				for _, line := range tc.proposal {
					fmt.Fprintf(w, "        %s\n", line)
				}
				if len(tc.dt.ModuleBays) > 0 {
					fmt.Fprintln(w, "    The type has module_bays already: add the entries to that list.")
				}
			case tc.proposal != nil:
				guess := ""
				if !tc.exact {
					guess = " — matched on part of the model name or an older product name, check that it is the same hardware"
				}
				what := tc.proposalWhat
				if tc.fixed {
					what = plural(len(tc.proposal)-1, "PSU bay") + ", and no PSU module for them; one fixed power port per PSU instead"
				}
				fmt.Fprintf(w, "    The library's %s %s (%s) has %s%s. Add to the device type:\n",
					tc.lib.Manufacturer, tc.lib.Model, r.relLib(tc.lib.Path), what, guess)
				for _, line := range tc.proposal {
					fmt.Fprintf(w, "        %s\n", line)
				}
				if tc.proposal[0] == "module_bays:" && len(tc.dt.ModuleBays) > 0 {
					fmt.Fprintln(w, "    The type has module_bays already: add the entries to that list.")
				}
			default:
				fmt.Fprintln(w, `    Write them by hand: module_bays: [{ name: "PSU-1", position: "1" }, ...], one per PSU;`)
				fmt.Fprintln(w, "    or run this with --library to take them from the community library.")
			}
		}
	}

	fmt.Fprintln(w, "\n2. PSU modules: which PSU sits in each bay of each device")
	withBays, explained, gaps, guessed := false, false, false, false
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
			fmt.Fprintf(w, "    Installed on this type so far: %s. The same for these, as a guess, in their modules:\n", tally(tc.installed))
		} else if tc.guess != "" {
			fmt.Fprintf(w, "    None of this type installs a PSU yet. A guess: %s, %s. In their modules:\n", tc.guess, tc.guessWhy)
			guessed = true
		} else if !explained {
			explained = true
			fmt.Fprintln(w, "    None of this type installs a PSU yet, so the YAML cannot say which part it is.")
			fmt.Fprintln(w, "    `netbox-gitops scan --dry-run` prints these lines with the part each iDRAC reports;")
			fmt.Fprintln(w, "    without reach to the iDRACs, fill in the module type yourself:")
		} else {
			fmt.Fprintln(w, "    None of this type installs a PSU yet either:")
		}
		gaps = true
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
		if !known && tc.guess == "" && len(r.repoPSUs) > 0 {
			fmt.Fprintf(w, "    PSU module types in this repository: %s\n", psuList(r.repoPSUs))
		}
	}
	if guessed {
		fmt.Fprintln(w, "  A guessed PSU is a starting point: `netbox-gitops scan` reports the part each machine really has,")
		fmt.Fprintln(w, "  and sets the rating it reads on the power ports.")
	}
	if gaps {
		fmt.Fprintln(w, "  Where the lines go: in the file's defaults: when the whole batch has the same PSUs. A device")
		fmt.Fprintln(w, "  with a modules: list of its own does not take the one in defaults, and needs the lines itself.")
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
		case c.known != nil && c.lib == nil && c.copied:
			fmt.Fprintf(w, "  ✓ %s: declared in %s\n", head, guessedModuleTypes)
		case c.known != nil && c.lib == nil:
			todo++
			fmt.Fprintf(w, "  ✗ %s: not declared, and the library has no module type for it.\n", head)
			fmt.Fprintf(w, "    --write declares it in %s%s, as a guess.\n", guessedModuleTypes, psuRating(c.known))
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
	if r.passive > 0 {
		fmt.Fprintf(w, "%s under inventory/hardware/passive not looked at: passive hardware has no PSU.\n", plural(r.passive, "device"))
	}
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
