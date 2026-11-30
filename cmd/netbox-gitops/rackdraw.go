// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/collectors"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// The third step of `rackpower`: the draw NetBox adds up. A rack's
// utilisation is the allocated_draw of the power ports on its feeds over what
// the feeds deliver, so a device on a feed with no allocated draw counts as
// 0 W. For every such device the most exact value there is is taken:
//
//  1. a draw the YAML declares;
//  2. the draw `scan` measures, for a device a scan source reaches: nothing
//     is written for it, `scan --write-power` proposes the measurement;
//  3. the typical draw (allocated_draw) of its device type or PSU module
//     type, in the YAML or, with --library, in the community library;
//  4. a draw --draw-default gives the device's type or role, for hardware
//     the library has no figure for (storage, mostly): the data sheet's;
//  5. a share of the PSU rating (maximum_draw), --draw-percent, written as a
//     guess.
//
// A PDU is left out: its load is what is plugged into it.

// drawSource says where a proposed draw comes from.
type drawSource int

const (
	// drawFromTemplate: the YAML's device or module type declares it; the
	// sync fills it into the ports already, so nothing is written.
	drawFromTemplate drawSource = iota
	// drawFromLibrary: the library's entry for the type declares it.
	drawFromLibrary
	// drawFromRating: a share of the PSU rating, a guess.
	drawFromRating
	// drawFromDefault: --draw-default for the device's type or role.
	drawFromDefault
)

// drawGap is one device on a feed that would count as 0 W, and the draw it
// is proposed.
type drawGap struct {
	name, file string
	allocated  int
	// rating is the PSU rating a guess is a share of; 0 for a library value.
	rating int
	source drawSource
	// from names what the value was taken from, for the report and the
	// comment above the line.
	from string
	// capped is true when the value was more than the device's declared
	// maximum_draw and was cut to it: the YAML refuses a larger one.
	capped bool
}

// within cuts the proposed draw to the device's declared maximum_draw.
func (g drawGap) within(d *models.DeviceConfig) drawGap {
	if d.Power != nil && d.Power.MaximumDraw > 0 && g.allocated > d.Power.MaximumDraw {
		g.allocated, g.capped = d.Power.MaximumDraw, true
	}
	return g
}

// drawCheck is what the draw step found.
type drawCheck struct {
	percent int
	// declared is the number of devices on feeds whose YAML declares an
	// allocated draw.
	declared int
	// fromTypes are the devices whose type gives the draw already.
	fromTypes []string
	gaps      []drawGap
	// scanned are the devices a scan source reaches; pdus the PDUs on a
	// feed; noRating the devices nothing gives a draw or a rating.
	scanned, pdus, noRating []string
	// scanNote says why the scan coverage is unknown; "" when it is known.
	scanNote string
}

// drawContext is what the draw step reads besides the dataset.
type drawContext struct {
	// scanned holds the devices a scan source reaches, by name.
	scanned map[string]bool
	// scanNote says why scanned is unknown; the step then writes nothing.
	scanNote string
	lib      *loader.ReferenceLibrary
	// defaults is --draw-default: watts per port, by device type slug or
	// role slug.
	defaults map[string]int
}

// scanCoverage returns the devices the scan sources of collectors.yaml reach:
// those `scan` measures, so a guess is never written for them. No
// configuration, or one without scan sources, reaches none. A configuration
// that cannot be read, or whose sources do not divide the inventory, leaves
// the coverage unknown: note says why.
func scanCoverage(ds loader.Dataset) (scanned map[string]bool, note string) {
	scanned = map[string]bool{}
	path := resolveCollectorsConfig()
	cfg, err := collectors.LoadConfig(path)
	if err != nil {
		if os.IsNotExist(err) {
			return scanned, ""
		}
		return nil, fmt.Sprintf("%s cannot be read (%v)", path, err)
	}
	var sources []collectors.Source
	for _, src := range cfg.Sources {
		if src.IsScan() {
			sources = append(sources, src)
		}
	}
	if len(sources) == 0 {
		return scanned, ""
	}
	assignment, err := collectors.AssignTargets(sources, ds.Devices, ds.DeviceTypes)
	if err != nil {
		return nil, fmt.Sprintf("the scan sources in %s do not divide the inventory cleanly (%v)", path, err)
	}
	for _, targets := range assignment.Targets {
		for _, t := range targets {
			scanned[t.Device] = true
		}
	}
	return scanned, ""
}

// checkDraw looks at every device that is, or is proposed to be, on a feed.
func checkDraw(ds loader.Dataset, onFeeds []*models.DeviceConfig, ctx drawContext, percent int) *drawCheck {
	c := &drawCheck{percent: percent, scanNote: ctx.scanNote}
	deviceTypes := map[string]*models.DeviceType{}
	for _, dt := range ds.DeviceTypes {
		deviceTypes[dt.Slug] = dt
	}
	moduleTypes := newPSUCatalog(ds.ModuleTypes)

	for _, d := range onFeeds {
		dt := deviceTypes[d.DeviceTypeSlug]
		var modules []*models.ModuleType
		for _, m := range d.Modules {
			if mt := moduleTypes.byRef[m.ModuleTypeSlug]; mt != nil {
				modules = append(modules, mt)
			}
		}
		switch {
		case d.Power != nil && d.Power.AllocatedDraw > 0:
			c.declared++
			continue
		case isPDU(dt, modules):
			c.pdus = append(c.pdus, d.Name)
			continue
		case ctx.scanned == nil:
			// Unknown coverage: a guess might hide a measurement.
			continue
		case ctx.scanned[d.Name]:
			c.scanned = append(c.scanned, d.Name)
			continue
		}

		file := ds.Origins[any(d)].File
		if typical, _ := typicalDraw(dt, modules); typical > 0 {
			c.fromTypes = append(c.fromTypes, d.Name)
			continue
		}
		if typical, from := libraryTypicalDraw(ctx.lib, dt, d.Modules); typical > 0 {
			c.gaps = append(c.gaps, drawGap{name: d.Name, file: file, allocated: typical, source: drawFromLibrary, from: from}.within(d))
			continue
		}
		if w, key := drawDefault(ctx.defaults, d); w > 0 {
			c.gaps = append(c.gaps, drawGap{name: d.Name, file: file, allocated: w, source: drawFromDefault, from: key}.within(d))
			continue
		}
		rating, from := powerRating(d, dt, modules, ctx.lib)
		if rating > 0 && percent > 0 {
			c.gaps = append(c.gaps, drawGap{name: d.Name, file: file, allocated: max(1, rating*percent/100),
				rating: rating, source: drawFromRating, from: from})
			continue
		}
		c.noRating = append(c.noRating, d.Name)
	}
	sort.Strings(c.fromTypes)
	sort.Strings(c.scanned)
	sort.Strings(c.pdus)
	sort.Strings(c.noRating)
	return c
}

// drawDefault is the --draw-default for a device: its device type's, else
// its role's.
func drawDefault(defaults map[string]int, d *models.DeviceConfig) (int, string) {
	if w := defaults[d.DeviceTypeSlug]; w > 0 {
		return w, d.DeviceTypeSlug + "=" + fmt.Sprint(w)
	}
	if w := defaults[d.RoleSlug]; w > 0 {
		return w, d.RoleSlug + "=" + fmt.Sprint(w)
	}
	return 0, ""
}

// parseDrawDefaults reads --draw-default: KEY=WATTS, KEY a device type or
// role slug.
func parseDrawDefaults(entries []string) (map[string]int, error) {
	out := map[string]int{}
	for _, e := range entries {
		key, value, ok := strings.Cut(strings.TrimSpace(e), "=")
		var w int
		if ok {
			_, err := fmt.Sscanf(strings.TrimSpace(value), "%d", &w)
			ok = err == nil && w > 0 && strings.TrimSpace(key) != ""
		}
		if !ok {
			return nil, fmt.Errorf("--draw-default %q: want <device type or role>=<watts per power port>, e.g. storage=550", e)
		}
		out[strings.TrimSpace(key)] = w
	}
	return out, nil
}

// isPDU reports whether a device hands power on: it has power outlets, from
// its type or a module. What a device is called, or its role, says nothing.
func isPDU(dt *models.DeviceType, modules []*models.ModuleType) bool {
	if dt != nil && len(dt.PowerOutlets) > 0 {
		return true
	}
	for _, mt := range modules {
		if len(mt.PowerOutlets) > 0 {
			return true
		}
	}
	return false
}

// typicalDraw is the highest allocated_draw the YAML's device type or the
// device's PSU modules give a power port: the sync fills it into a port that
// has none.
func typicalDraw(dt *models.DeviceType, modules []*models.ModuleType) (int, string) {
	best, from := 0, ""
	if dt != nil {
		for _, p := range dt.PowerPorts {
			if p.AllocatedDraw > best {
				best, from = p.AllocatedDraw, "device type "+dt.Slug
			}
		}
	}
	for _, mt := range modules {
		for _, p := range mt.PowerPorts {
			if p.AllocatedDraw > best {
				best, from = p.AllocatedDraw, "module type "+mt.Model
			}
		}
	}
	return best, from
}

// libraryTypicalDraw is the allocated_draw the library's entry for the
// device type, or for one of its PSU modules, gives a power port.
func libraryTypicalDraw(lib *loader.ReferenceLibrary, dt *models.DeviceType, modules []models.ModuleConfig) (int, string) {
	if lib == nil {
		return 0, ""
	}
	best, from := 0, ""
	if dt != nil {
		if entry, _ := findLibraryType(lib, dt); entry != nil {
			for _, p := range entry.PowerPorts {
				if p.AllocatedDraw > best {
					best, from = p.AllocatedDraw, "the library's "+entry.Model
				}
			}
		}
	}
	for _, m := range modules {
		if entry := findLibraryModule(lib, m.ModuleTypeSlug); entry != nil {
			for _, p := range entry.PowerPorts {
				if p.AllocatedDraw > best {
					best, from = p.AllocatedDraw, "the library's "+entry.Model
				}
			}
		}
	}
	return best, from
}

// powerRating is the most one power port of the device can draw: the YAML's
// maximum_draw, else its device type's or PSU modules', else the library's.
func powerRating(d *models.DeviceConfig, dt *models.DeviceType, modules []*models.ModuleType, lib *loader.ReferenceLibrary) (int, string) {
	if d.Power != nil && d.Power.MaximumDraw > 0 {
		return d.Power.MaximumDraw, "its declared maximum_draw"
	}
	best, from := 0, ""
	if dt != nil {
		for _, p := range dt.PowerPorts {
			if p.MaximumDraw > best {
				best, from = p.MaximumDraw, "device type "+dt.Slug
			}
		}
	}
	for _, mt := range modules {
		for _, p := range mt.PowerPorts {
			if p.MaximumDraw > best {
				best, from = p.MaximumDraw, "PSU "+mt.Model
			}
		}
	}
	if best > 0 || lib == nil {
		return best, from
	}
	if dt != nil {
		if entry, _ := findLibraryType(lib, dt); entry != nil {
			for _, p := range entry.PowerPorts {
				if p.MaximumDraw > best {
					best, from = p.MaximumDraw, "the library's "+entry.Model
				}
			}
		}
	}
	for _, m := range d.Modules {
		if entry := findLibraryModule(lib, m.ModuleTypeSlug); entry != nil {
			for _, p := range entry.PowerPorts {
				if p.MaximumDraw > best {
					best, from = p.MaximumDraw, "the library's PSU "+entry.Model
				}
			}
		}
	}
	return best, from
}

// drawComment is the comment written above a proposed draw.
func (g drawGap) comment(percent int) string {
	if g.capped {
		g.capped = false
		return g.comment(percent) + " Cut to the declared maximum_draw."
	}
	if g.source == drawFromDefault {
		return "# Power draw: the default for " + strings.SplitN(g.from, "=", 2)[0] + " (`rackpower --draw-default " + g.from + "`), per power port. No scan source reaches this device; replace it with a measurement when you have one."
	}
	if g.source == drawFromLibrary {
		return "# Power draw: the typical draw of " + g.from + ", written by `rackpower --write`. No scan source reaches this device; replace it with a measurement when you have one."
	}
	return fmt.Sprintf("# Power draw: a guess by `rackpower --write`, %d %% of the %d W rating (%s). No scan source reaches this device; replace it with a measurement when you have one.",
		percent, g.rating, g.from)
}

// writeDraw writes the proposed draw into each device's own entry: the
// values are per device, and a file's defaults may hold the feeds. It
// returns the lines to print and whether a file changed.
func (c *drawCheck) writeDraw() ([]string, bool, error) {
	type plan struct {
		drawPlan
		comment string
	}
	byFile := map[string][]plan{}
	var files []string
	var lines []string
	for _, g := range c.gaps {
		if g.file == "" {
			lines = append(lines, fmt.Sprintf("  ✗ %s: no file to write to; add by hand: power: { allocated_draw: %d }", g.name, g.allocated))
			continue
		}
		if _, ok := byFile[g.file]; !ok {
			files = append(files, g.file)
		}
		byFile[g.file] = append(byFile[g.file], plan{drawPlan{name: g.name, allocated: g.allocated}, g.comment(c.percent)})
	}
	sort.Strings(files)

	changed := false
	for _, path := range files {
		content, err := os.ReadFile(path)
		if err != nil {
			return lines, changed, err
		}
		// One plan at a time: each carries its own comment.
		current, wrote := content, false
		for _, p := range byFile[path] {
			updated, edits := addDrawToInventory(current, []drawPlan{p.drawPlan}, p.comment)
			e := edits[0]
			if e.skipped != "" {
				lines = append(lines, fmt.Sprintf("  ✗ %s: %s: %s", path, e.name, e.skipped),
					"        power: { "+e.fields+" }")
				continue
			}
			lines = append(lines, fmt.Sprintf("  ✓ %s: %s: %s", path, e.name, e.fields))
			current, wrote = updated, true
		}
		if wrote {
			if err := os.WriteFile(path, current, 0o644); err != nil {
				return lines, changed, err
			}
			changed = true
		}
	}
	return lines, changed, nil
}

// render prints the draw step.
func (c *drawCheck) render(w io.Writer) {
	fmt.Fprintln(w, "3. Draw: what NetBox adds up for each device on a feed or behind a PDU")
	if c.scanNote != "" {
		fmt.Fprintf(w, "  ✗ not checked: %s. Nothing is proposed while it is unknown which devices `scan` measures.\n", c.scanNote)
		fmt.Fprintln(w)
		return
	}
	if c.declared+len(c.fromTypes)+len(c.scanned)+len(c.gaps)+len(c.noRating)+len(c.pdus) == 0 {
		fmt.Fprintln(w, "  No device is on a feed yet: the draw is looked at once its rack declares power.")
		fmt.Fprintln(w)
		return
	}
	if c.declared > 0 {
		fmt.Fprintf(w, "  ✓ allocated_draw declared: %s\n", plural(c.declared, "device"))
	}
	if len(c.fromTypes) > 0 {
		fmt.Fprintf(w, "  ✓ typical draw from their device or module type: %s: %s\n", plural(len(c.fromTypes), "device"), shortList(c.fromTypes, 6))
	}
	if len(c.scanned) > 0 {
		fmt.Fprintf(w, "  … measured by `scan` (run idrac_scan): %s: %s\n", plural(len(c.scanned), "device"), shortList(c.scanned, 6))
	}
	var library, defaults, rating []string
	for _, g := range c.gaps {
		line := fmt.Sprintf("%s: allocated_draw: %d (%s)", g.name, g.allocated, g.from)
		if g.capped {
			line += ", cut to its declared maximum_draw"
		}
		switch g.source {
		case drawFromLibrary:
			library = append(library, line)
		case drawFromDefault:
			defaults = append(defaults, line)
		default:
			rating = append(rating, line)
		}
	}
	if len(defaults) > 0 {
		fmt.Fprintf(w, "  ✗ no draw, the --draw-default for their type or role: %s\n", plural(len(defaults), "device"))
		for _, l := range defaults {
			fmt.Fprintln(w, "        "+l)
		}
	}
	if len(library) > 0 {
		fmt.Fprintf(w, "  ✗ no draw, the library's typical draw: %s\n", plural(len(library), "device"))
		for _, l := range library {
			fmt.Fprintln(w, "        "+l)
		}
	}
	if len(rating) > 0 {
		fmt.Fprintf(w, "  ✗ no draw, a guess at %d %% of the PSU rating: %s\n", c.percent, plural(len(rating), "device"))
		for _, l := range rating {
			fmt.Fprintln(w, "        "+l)
		}
	}
	if len(c.noRating) > 0 {
		hint := "declare power: { allocated_draw: <watts> }, or pass --draw-default <role or device type>=<watts per port> from the data sheet"
		if c.percent == 0 {
			hint += ", or pass --draw-percent to guess from the PSU rating"
		}
		fmt.Fprintf(w, "  ✗ no draw and nothing to take one from: %s: %s; %s\n",
			plural(len(c.noRating), "device"), shortList(c.noRating, 6), hint)
	}
	if len(c.pdus) > 0 {
		fmt.Fprintf(w, "  … left out, PDUs (their load is what is plugged into them): %s\n", strings.Join(c.pdus, ", "))
	}
	fmt.Fprintln(w)
}

// open reports whether the step still has something to do.
func (c *drawCheck) open() bool {
	return c.scanNote == "" && len(c.gaps)+len(c.noRating) > 0
}
