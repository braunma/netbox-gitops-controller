// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// rackPowerOptions are the flags of `rackpower`: what a rack without a power
// block is proposed, or written, to have.
type rackPowerOptions struct {
	watts   int
	voltage int
	feeds   []string
	panel   string
	// amperage replaces watts for a rack whose circuits are known; phase,
	// supply and maxUtilization are written only when set.
	amperage       int
	phase          string
	supply         string
	maxUtilization int
	write          bool
	// drawPercent is the share of the PSU rating a device no scan reaches
	// and no type gives a typical draw is proposed; 0 proposes none.
	drawPercent int
	// drawDefaults is --draw-default, KEY=WATTS.
	drawDefaults []string
}

var rackPowerFlags rackPowerOptions

// newRackPowerCommand builds the `rackpower` subcommand.
func newRackPowerCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rackpower",
		Short: "Say which racks and devices declare no power feeds, and hand over the lines to add",
		Long: `Say which racks and devices declare no power feeds, and hand over the lines to add.

It reads the YAML and nothing else. Two declarations build on each other:

  1. Racks. A rack says what it is supplied with: power: { panel, feeds,
     voltage, watts }. The sync creates the power panel at the rack's site
     and one power feed per name. A rack without the block gets one proposed
     from the flags: --watts is what each feed delivers, and it is the one
     value this command cannot know, so it has no default.
  2. Devices. A device says which of its rack's feeds its power ports go to:
     power: { feeds: ["A", "B"] } cables PSU-1 to feed A, PSU-2 to feed B,
     PSU-3 to A again. Every device with PSUs in a rack that declares power
     gets the rack's feeds proposed. Passive hardware and devices without
     PSUs (run ` + "`netbox-gitops psu`" + ` first) are left out.
  3. Draw. NetBox adds up the allocated_draw of the power ports on a feed;
     a device without one counts as 0 W. Each device on a feed whose YAML
     declares no allocated_draw is proposed the most exact value there is:
     nothing for a device a scan source in collectors.yaml reaches
     (` + "`scan --write-power`" + ` proposes the measurement), nothing where its device or
     module type gives a typical draw already (the sync fills it in), else
     the typical draw the library's entry gives (--library), else the
     --draw-default for its device type or role (storage=550: watts per
     power port, from the data sheet), else --draw-percent of the PSU
     rating, written as a guess. PDUs are left out:
     their load is what is plugged into them.

With an A and a B feed, each feed is declared with the whole rack: either
carries all of it when the other fails. That is also how a device's draw is
declared, so NetBox's rack utilisation comes out as draw over capacity.

Without --write nothing is changed: the lines are printed for you to paste.
With --write they are written, into the file's defaults: when every rack (or
device) of the file lacks them, else into each entry. Lines are inserted
under a comment that says where they come from; nothing that is there is
rewritten. An entry this cannot edit is named with the line to add by hand.
Review what was written with git diff. To be more exact later, change the
block on one rack, or the feeds on one device.

Exit codes: 0 when the run completed, whatever it found.`,
		RunE:         runRackPower,
		SilenceUsage: true,
	}
	f := &rackPowerFlags
	cmd.Flags().IntVar(&f.watts, "watts", 0, "What each feed of a rack without a power block delivers, in watts (this or --amperage is required to write rack power)")
	cmd.Flags().IntVar(&f.amperage, "amperage", 0, "The rating of each feed of a rack without a power block, in amperes, instead of --watts")
	cmd.Flags().StringVar(&f.phase, "phase", "", "Phase written for a rack without a power block: single-phase or three-phase (default: left out, which NetBox makes single-phase)")
	cmd.Flags().StringVar(&f.supply, "supply", "", "Supply written for a rack without a power block: ac or dc (default: left out, which NetBox makes ac)")
	cmd.Flags().IntVar(&f.maxUtilization, "max-utilization", 0, "Share of each feed that may be drawn, in percent, written for a rack without a power block, e.g. 80 (default: left out, which is 100)")
	cmd.Flags().IntVar(&f.voltage, "voltage", 230, "Voltage written for a rack without a power block")
	cmd.Flags().StringSliceVar(&f.feeds, "feeds", []string{"A", "B"}, "Feed names written for a rack without a power block")
	cmd.Flags().StringVar(&f.panel, "panel", "", "Power panel name written for a rack without a power block (default: the rack's site)")
	cmd.Flags().BoolVar(&f.write, "write", false, "Write the missing power blocks into the rack files, and the missing power.feeds and draw into the inventory files")
	cmd.Flags().IntVar(&f.drawPercent, "draw-percent", 50, "Share of the PSU rating, in percent, proposed as the draw of a device no scan reaches and no type gives a typical draw (0: propose none)")
	cmd.Flags().StringSliceVar(&f.drawDefaults, "draw-default", nil, "Draw per power port for the devices of a device type or role the library gives no figure for, as <slug>=<watts> (repeatable, or comma-separated)")
	cmd.Flags().StringVar(&typeLibrary, "library", "",
		"Clone of the community device type library to take typical draws and PSU ratings from (default $"+libraryCloneEnv+")")
	return cmd
}

func runRackPower(cmd *cobra.Command, args []string) error {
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
	if err := loadPowerDefaults(dataDir); err != nil {
		logger.Error("Failed to read the power defaults", err)
		return err
	}
	opts := rackPowerFlags
	if err := opts.validateRackFlags(); err != nil {
		return err
	}
	if opts.drawPercent < 0 || opts.drawPercent > 100 {
		return fmt.Errorf("--draw-percent must be between 0 and 100")
	}
	drawDefaults, err := parseDrawDefaults(opts.drawDefaults)
	if err != nil {
		return err
	}

	dataset, err := loadScanDataset(utils.NewDiscardLogger())
	if err != nil {
		return err
	}
	var lib *loader.ReferenceLibrary
	if root := resolveTypeLibrary(); root != "" {
		if lib, err = loader.LoadReferenceLibrary(root, makersInUse(dataset)); err != nil {
			logger.Error("Failed to read the library", err)
			return err
		}
	}
	// What the scan measures is read once: writing feeds and draw does not
	// change which devices a scan source selects.
	scanned, scanNote := scanCoverage(dataset)
	ctx := drawContext{scanned: scanned, scanNote: scanNote, lib: lib, defaults: drawDefaults}
	report := checkRackPower(dataset, opts, ctx)
	out := utils.DefaultOutput()

	if opts.write {
		var written []string
		if len(report.rackGaps) > 0 && !opts.sized() {
			written = append(written, "  ✗ racks: not written; say what each feed delivers with --watts or --amperage")
		} else {
			edits, err := writePowerLines(report.rackPlans())
			if err != nil {
				logger.Error("Failed to write a rack file", err)
				return err
			}
			lines, changed := powerEditLines(edits, "rack")
			written = append(written, lines...)
			if changed {
				// The devices are proposed the feeds of their rack, so read
				// the racks just written before looking at the devices.
				if dataset, err = loadScanDataset(utils.NewDiscardLogger()); err != nil {
					return err
				}
				report = checkRackPower(dataset, opts, ctx)
			}
		}
		edits, err := writePowerLines(report.devicePlans())
		if err != nil {
			logger.Error("Failed to write an inventory file", err)
			return err
		}
		lines, changed := powerEditLines(edits, "device")
		written = append(written, lines...)
		if changed {
			if dataset, err = loadScanDataset(utils.NewDiscardLogger()); err != nil {
				return err
			}
			report = checkRackPower(dataset, opts, ctx)
		}
		// The draw, for the devices on feeds now, those just written included.
		lines, changed, err = report.draw.writeDraw()
		written = append(written, lines...)
		if err != nil {
			logger.Error("Failed to write an inventory file", err)
			return err
		}
		if changed {
			if dataset, err = loadScanDataset(utils.NewDiscardLogger()); err != nil {
				return err
			}
			report = checkRackPower(dataset, opts, ctx)
		}
		printWritten(out, written)
	}
	report.render(out)
	return nil
}

// powerGap is one rack or device that lacks its power declaration.
type powerGap struct {
	name string
	file string
	// line is the `power: { ... }` line it should get.
	line string
}

// rackPowerReport is what `rackpower` found.
type rackPowerReport struct {
	opts rackPowerOptions
	// racks is the number of racks declared; withPower how many declare
	// power.
	racks, withPower int
	rackGaps         []powerGap
	// fed is the number of devices that declare power.feeds.
	fed        int
	deviceGaps []powerGap
	// noPSU are devices in a rack with power that have no PSU declared;
	// waiting are devices with PSUs whose rack declares no power yet.
	noPSU, waiting []string
	// filePop is the number of racks or devices each file declares.
	filePop map[string]int
	// draw is the third step: the draw of the devices on feeds.
	draw *drawCheck
}

// checkRackPower finds the racks without a power block and the devices with
// PSUs that do not say which feeds they are on.
func checkRackPower(ds loader.Dataset, opts rackPowerOptions, ctx drawContext) *rackPowerReport {
	r := &rackPowerReport{opts: opts, racks: len(ds.Racks), filePop: map[string]int{}}

	for _, rack := range ds.Racks {
		file := ds.Origins[any(rack)].File
		r.filePop["rack\x00"+file]++
		if rack.Power != nil {
			r.withPower++
			continue
		}
		panel := opts.panel
		if panel == "" {
			panel = rack.SiteSlug
		}
		r.rackGaps = append(r.rackGaps, powerGap{name: rack.Name, file: file, line: rackPowerLine(panel, opts)})
	}

	moduleTypes := newPSUCatalog(ds.ModuleTypes)
	deviceTypes := map[string]*models.DeviceType{}
	for _, dt := range ds.DeviceTypes {
		deviceTypes[dt.Slug] = dt
	}
	// The PDUs of each rack, by name: a device with power outlets. They are
	// looked at though passive hardware is not, which is where they are
	// often filed.
	pdu := func(d *models.DeviceConfig) bool {
		var modules []*models.ModuleType
		for _, m := range d.Modules {
			if mt := moduleTypes.byRef[m.ModuleTypeSlug]; mt != nil {
				modules = append(modules, mt)
			}
		}
		return isPDU(deviceTypes[d.DeviceTypeSlug], modules)
	}
	pdusOf := map[*models.Rack][]string{}
	for _, d := range ds.Devices {
		if d.RackSlug == "" || d.ParentDevice != "" || !pdu(d) {
			continue
		}
		if rack := findRack(ds.Racks, d); rack != nil {
			pdusOf[rack] = append(pdusOf[rack], d.Name)
		}
	}
	for _, names := range pdusOf {
		sort.Slice(names, func(i, j int) bool { return naturalLess(names[i], names[j]) })
	}

	// onFeeds are the devices on a feed or behind a PDU, or proposed to be:
	// the draw step looks at those.
	var onFeeds []*models.DeviceConfig
	for _, d := range ds.Devices {
		file := ds.Origins[any(d)].File
		r.filePop["device\x00"+file]++
		isPDU := pdu(d)
		if (isPassive(ds, d) && !isPDU) || d.RackSlug == "" {
			continue
		}
		if d.Power.Cabled() {
			r.fed++
			if !isPDU {
				onFeeds = append(onFeeds, d)
			}
			continue
		}
		hasPSU := hasPowerPorts(d, deviceTypes[d.DeviceTypeSlug], moduleTypes)
		rack := findRack(ds.Racks, d)
		switch {
		case rack == nil:
			// An unknown rack is the loader's and yamlcheck's to report.
		case rack.Power == nil:
			if hasPSU {
				r.waiting = append(r.waiting, d.Name)
			}
		case !hasPSU:
			r.noPSU = append(r.noPSU, d.Name)
		case isPDU:
			// The PDUs of a rack on its feeds in turn: the first PDU's first
			// inlet on the first feed, the second PDU's on the second.
			at := slices.Index(pdusOf[rack], d.Name)
			r.deviceGaps = append(r.deviceGaps, powerGap{name: d.Name, file: file,
				line: "power: { feeds: " + flowList(rotate(rack.Power.Feeds, at)) + " }"})
		case len(pdusOf[rack]) > 0:
			r.deviceGaps = append(r.deviceGaps, powerGap{name: d.Name, file: file,
				line: "power: { pdus: " + flowList(pdusOf[rack]) + " }"})
			onFeeds = append(onFeeds, d)
		default:
			r.deviceGaps = append(r.deviceGaps, powerGap{name: d.Name, file: file,
				line: "power: { feeds: " + flowList(rack.Power.Feeds) + " }"})
			onFeeds = append(onFeeds, d)
		}
	}
	sort.Strings(r.noPSU)
	sort.Strings(r.waiting)
	r.draw = checkDraw(ds, onFeeds, ctx, opts.drawPercent)
	return r
}

// rotate returns the list started at its at-th entry: the feeds of the
// at-th PDU of a rack.
func rotate(list []string, at int) []string {
	if len(list) == 0 || at <= 0 {
		return list
	}
	at %= len(list)
	return append(append([]string{}, list[at:]...), list[:at]...)
}

// naturalLess orders names with the number at their end as a number:
// pdu-2 before pdu-10.
func naturalLess(a, b string) bool {
	ai, bi := len(a), len(b)
	for ai > 0 && a[ai-1] >= '0' && a[ai-1] <= '9' {
		ai--
	}
	for bi > 0 && b[bi-1] >= '0' && b[bi-1] <= '9' {
		bi--
	}
	if a[:ai] != b[:bi] || ai == len(a) || bi == len(b) || len(a)-ai > 9 || len(b)-bi > 9 {
		return a < b
	}
	an, _ := strconv.Atoi(a[ai:])
	bn, _ := strconv.Atoi(b[bi:])
	if an != bn {
		return an < bn
	}
	return a < b
}

// rackPowerLine is the power block a rack without one is proposed.
// Fields left at their default are not written: the block says only what
// was chosen.
func rackPowerLine(panel string, opts rackPowerOptions) string {
	fields := []string{
		fmt.Sprintf("panel: %q", panel),
		"feeds: " + flowList(opts.feeds),
		fmt.Sprintf("voltage: %d", opts.voltage),
	}
	if opts.phase != "" {
		fields = append(fields, fmt.Sprintf("phase: %q", opts.phase))
	}
	if opts.supply != "" {
		fields = append(fields, fmt.Sprintf("supply: %q", opts.supply))
	}
	switch {
	case opts.amperage > 0:
		fields = append(fields, "amperage: "+strconv.Itoa(opts.amperage))
	case opts.watts > 0:
		fields = append(fields, "watts: "+strconv.Itoa(opts.watts))
	default:
		fields = append(fields, "watts: TODO")
	}
	if opts.maxUtilization > 0 {
		fields = append(fields, "max_utilization: "+strconv.Itoa(opts.maxUtilization))
	}
	return "power: { " + strings.Join(fields, ", ") + " }"
}

// sized reports whether the flags say what a feed delivers.
func (o rackPowerOptions) sized() bool {
	return o.watts > 0 || o.amperage > 0
}

// validateRackFlags checks the flags as the YAML they become is checked, so
// --write never writes a block the next run refuses.
func (o rackPowerOptions) validateRackFlags() error {
	var errs []string
	if o.voltage <= 0 {
		errs = append(errs, "--voltage must be a positive number of volts")
	}
	if len(o.feeds) == 0 {
		errs = append(errs, "--feeds must name at least one feed")
	}
	if o.watts < 0 || o.amperage < 0 {
		errs = append(errs, "--watts and --amperage must be positive")
	}
	if o.watts > 0 && o.amperage > 0 {
		errs = append(errs, "set --watts or --amperage, not both: each is what one feed delivers")
	}
	if o.phase != "" && !slices.Contains(models.FeedPhases, o.phase) {
		errs = append(errs, fmt.Sprintf("--phase %q: one of %s", o.phase, strings.Join(models.FeedPhases, ", ")))
	}
	if o.supply != "" && !slices.Contains(models.FeedSupplies, o.supply) {
		errs = append(errs, fmt.Sprintf("--supply %q: one of %s", o.supply, strings.Join(models.FeedSupplies, ", ")))
	}
	if o.supply == "dc" && o.phase == models.PhaseThree {
		errs = append(errs, "--supply dc is single-phase: NetBox refuses a three-phase DC feed")
	}
	if o.maxUtilization < 0 || o.maxUtilization > 100 {
		errs = append(errs, "--max-utilization is a percentage from 1 to 100")
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func flowList(items []string) string {
	quoted := make([]string, 0, len(items))
	for _, s := range items {
		quoted = append(quoted, strconv.Quote(s))
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// findRack returns the rack a device is in: by slug or name, at the device's
// site.
func findRack(racks []*models.Rack, d *models.DeviceConfig) *models.Rack {
	for _, r := range racks {
		if (r.Slug == d.RackSlug || r.Name == d.RackSlug) && (d.SiteSlug == "" || r.SiteSlug == d.SiteSlug) {
			return r
		}
	}
	return nil
}

// hasPowerPorts reports whether the YAML gives a device power ports: fixed
// ones on its device type, or a module whose type has them (a PSU).
func hasPowerPorts(d *models.DeviceConfig, dt *models.DeviceType, moduleTypes *psuCatalog) bool {
	if dt != nil && len(dt.PowerPorts) > 0 {
		return true
	}
	for _, m := range d.Modules {
		if mt := moduleTypes.byRef[m.ModuleTypeSlug]; mt != nil && len(mt.PowerPorts) > 0 {
			return true
		}
	}
	return false
}

// powerPlan is the line one entry of a file should get.
type powerPlan struct {
	name    string
	line    string
	comment string
}

// powerFilePlan is everything `--write` adds to one file.
type powerFilePlan struct {
	path  string
	plans []powerPlan
	// total is the number of entries the file declares.
	total int
}

func (r *rackPowerReport) rackPlans() []powerFilePlan {
	size := fmt.Sprintf("%d W", r.opts.watts)
	if r.opts.amperage > 0 {
		size = fmt.Sprintf("%d A", r.opts.amperage)
	}
	comment := fmt.Sprintf("# Power: a default written by `rackpower --write`, %s per feed. Correct it on the racks that differ.", size)
	return r.filePlans(r.rackGaps, "rack", comment)
}

func (r *rackPowerReport) devicePlans() []powerFilePlan {
	return r.filePlans(r.deviceGaps, "device",
		"# Power ports to the rack's feeds, or its PDUs, in turn (the first to the first), written by `rackpower --write`.")
}

func (r *rackPowerReport) filePlans(gaps []powerGap, kind, comment string) []powerFilePlan {
	byFile := map[string]*powerFilePlan{}
	var files []string
	for _, g := range gaps {
		if g.file == "" {
			continue
		}
		fp, ok := byFile[g.file]
		if !ok {
			fp = &powerFilePlan{path: g.file, total: r.filePop[kind+"\x00"+g.file]}
			byFile[g.file] = fp
			files = append(files, g.file)
		}
		fp.plans = append(fp.plans, powerPlan{name: g.name, line: g.line, comment: comment})
	}
	sort.Strings(files)
	out := make([]powerFilePlan, 0, len(files))
	for _, f := range files {
		out = append(out, *byFile[f])
	}
	return out
}

// powerEdit is what `--write` did for some entries of one file.
type powerEdit struct {
	path       string
	names      []string
	inDefaults bool
	line       string
	// skipped says why nothing was written; "" when the line is in.
	skipped string
}

// writePowerLines adds the planned power lines to their files.
func writePowerLines(files []powerFilePlan) ([]powerEdit, error) {
	var edits []powerEdit
	for _, fp := range files {
		content, err := os.ReadFile(fp.path)
		if err != nil {
			return edits, err
		}
		updated, fileEdits := addPowerLines(content, fp.plans, fp.total)
		for i := range fileEdits {
			fileEdits[i].path = fp.path
		}
		edits = append(edits, fileEdits...)
		if updated != nil {
			if err := os.WriteFile(fp.path, updated, 0o644); err != nil {
				return edits, err
			}
		}
	}
	return edits, nil
}

// addPowerLines adds a `power:` line to the entries of one file and returns
// the new file, nil when nothing could be written. Where every entry of the
// file lacks the same line and the file has defaults, it goes there once;
// otherwise into each entry. An entry (or the defaults) that has a power
// block already is not edited: the line would be a second `power` key.
func addPowerLines(content []byte, plans []powerPlan, total int) ([]byte, []powerEdit) {
	names := make([]string, 0, len(plans))
	for _, p := range plans {
		names = append(names, p.name)
	}
	f, err := parseInventory(content)
	if err != nil {
		return nil, []powerEdit{{names: names, line: plans[0].line, skipped: err.Error()}}
	}

	same := len(plans) == total
	for _, p := range plans {
		same = same && p.line == plans[0].line
	}
	if same && f.defaults != nil {
		edit := powerEdit{names: names, line: plans[0].line}
		if hasKey(f.defaults, "power") {
			edit.skipped = "the file's defaults have a power block already; add the fields to it by hand"
			return nil, []powerEdit{edit}
		}
		out := addKeyLine(f.lines, f.defaults, f.defaultsEnd, plans[0].line, plans[0].comment)
		if updated, ok := checkedInventory(out, len(f.entries)); ok {
			edit.inDefaults = true
			return updated, []powerEdit{edit}
		}
		edit.skipped = "the file's layout does not take the line; add it by hand"
		return nil, []powerEdit{edit}
	}

	// Into each entry. One at a time, reading the file again in between:
	// every insertion moves the lines below it.
	var edits []powerEdit
	var updated []byte
	current := content
	for _, p := range plans {
		edit := powerEdit{names: []string{p.name}, line: p.line}
		f, err := parseInventory(current)
		if err != nil {
			edit.skipped = err.Error()
			edits = append(edits, edit)
			continue
		}
		index := -1
		for i, e := range f.entries {
			if mappingValue(e, "name") == p.name {
				index = i
			}
		}
		if index < 0 {
			// An entry written on one line takes the block inside its braces.
			if e := f.oneLineEntry(p.name); e != nil {
				switch {
				case hasKey(e, "power"):
					edit.skipped = "it has a power block already; add the fields to it by hand"
				default:
					out := addToOneLineEntry(f.lines, e, p.line, p.comment)
					if next, ok := checkedInventory(out, len(f.entries)); out != nil && ok && oneLineHasPower(next, p.name) {
						current, updated = next, next
					} else {
						edit.skipped = "the file's layout does not take the line; add it by hand"
					}
				}
				edits = append(edits, edit)
				continue
			}
		}
		switch {
		case index < 0:
			edit.skipped = "its entry's name is not written out (a range?); add the line by hand"
		case hasKey(f.entries[index], "power"):
			edit.skipped = "it has a power block already; add the fields to it by hand"
		default:
			out := addKeyLine(f.lines, f.entries[index], f.entryEnd(index), p.line, p.comment)
			if next, ok := checkedInventory(out, len(f.entries)); ok {
				current, updated = next, next
			} else {
				edit.skipped = "the file's layout does not take the line; add it by hand"
			}
		}
		edits = append(edits, edit)
	}
	return updated, edits
}

// oneLineHasPower reports whether the file's entry named name now has a
// power key: the check that an insertion into a one-line entry landed where
// it was meant to.
func oneLineHasPower(content []byte, name string) bool {
	f, err := parseInventory(content)
	if err != nil {
		return false
	}
	e := f.oneLineEntry(name)
	return e != nil && hasKey(e, "power")
}

// addKeyLine adds one `key: value` line, under its comment, at the end of the
// mapping m of a file given as lines. m ends before line count end.
func addKeyLine(lines []string, m *yaml.Node, end int, line, comment string) []string {
	indent := m.Content[0].Column - 1
	at := trimTrailing(lines, m.Line, end, indent)
	pad := strings.Repeat(" ", indent)
	out := make([]string, 0, len(lines)+2)
	out = append(out, lines[:at]...)
	out = append(out, pad+comment, pad+line)
	out = append(out, lines[at:]...)
	return out
}

// powerEditLines renders what --write did, and whether any file changed.
func powerEditLines(edits []powerEdit, kind string) (lines []string, changed bool) {
	for _, e := range edits {
		who := plural(len(e.names), kind) + " (" + shortList(e.names, 4) + ")"
		switch {
		case e.skipped != "":
			lines = append(lines, fmt.Sprintf("  ✗ %s: %s: %s", e.path, who, e.skipped),
				"        "+e.line)
		case e.inDefaults:
			lines, changed = append(lines, fmt.Sprintf("  ✓ %s: defaults, for %s: %s", e.path, who, e.line)), true
		default:
			lines, changed = append(lines, fmt.Sprintf("  ✓ %s: %s: %s", e.path, who, e.line)), true
		}
	}
	return lines, changed
}

// render prints the report.
func (r *rackPowerReport) render(w io.Writer) {
	fmt.Fprintln(w, "1. Racks: the feeds of each rack and what they deliver")
	if r.withPower > 0 {
		fmt.Fprintf(w, "  ✓ power declared: %s\n", plural(r.withPower, "rack"))
	}
	renderPowerGaps(w, r.rackGaps, "rack", "no power block")
	if len(r.rackGaps) > 0 && !r.opts.sized() {
		fmt.Fprintln(w, "    Replace TODO with what each feed delivers, or pass --watts or --amperage.")
	}
	if r.racks == 0 {
		fmt.Fprintln(w, "  No racks declared.")
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, "2. Devices: which feeds or PDUs the power ports are cabled to")
	if r.fed > 0 {
		fmt.Fprintf(w, "  ✓ power.feeds or power.pdus declared: %s\n", plural(r.fed, "device"))
	}
	renderPowerGaps(w, r.deviceGaps, "device", "no power.feeds or power.pdus")
	if len(r.waiting) > 0 {
		fmt.Fprintf(w, "  … waiting for their rack's power block: %s: %s\n",
			plural(len(r.waiting), "device"), shortList(r.waiting, 6))
	}
	if len(r.noPSU) > 0 {
		fmt.Fprintf(w, "  … left out, no PSUs in the YAML (see `netbox-gitops psu`): %s: %s\n",
			plural(len(r.noPSU), "device"), shortList(r.noPSU, 6))
	}
	fmt.Fprintln(w)

	r.draw.render(w)

	if len(r.rackGaps)+len(r.deviceGaps)+len(r.waiting) == 0 && !r.draw.open() {
		fmt.Fprintln(w, "Nothing to add: every rack declares its power, every device with PSUs its feeds, and every device on a feed has a draw or is scanned.")
	}
}

// renderPowerGaps prints the gaps grouped by file and line.
func renderPowerGaps(w io.Writer, gaps []powerGap, kind, lacks string) {
	type group struct {
		file, line string
		names      []string
	}
	var groups []*group
	index := map[string]*group{}
	for _, g := range gaps {
		key := g.file + "\x00" + g.line
		if index[key] == nil {
			index[key] = &group{file: g.file, line: g.line}
			groups = append(groups, index[key])
		}
		index[key].names = append(index[key].names, g.name)
	}
	for _, g := range groups {
		fmt.Fprintf(w, "  ✗ %s: %s with %s: %s\n", g.file, plural(len(g.names), kind), lacks, shortList(g.names, 6))
		fmt.Fprintf(w, "        %s\n", g.line)
	}
}
