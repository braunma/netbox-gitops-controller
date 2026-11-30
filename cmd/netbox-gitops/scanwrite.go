// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// drawWish is the draw a scan measured on one device, kept for
// `scan --write-power` until every host is scanned.
type drawWish struct {
	device             *models.DeviceConfig
	maximum, allocated int
}

// drawPlan is the draw one device entry of a file should get.
type drawPlan struct {
	name               string
	maximum, allocated int
}

// drawEdit is what --write-power did for one device.
type drawEdit struct {
	path, name string
	fields     string
	// skipped says why nothing was written; "" when the values are in.
	skipped string
}

// drawFields renders the draw as the fields of a power block, the ones that
// were measured only.
func drawFields(maximum, allocated int) string {
	var parts []string
	if maximum > 0 {
		parts = append(parts, "maximum_draw: "+strconv.Itoa(maximum))
	}
	if allocated > 0 {
		parts = append(parts, "allocated_draw: "+strconv.Itoa(allocated))
	}
	return strings.Join(parts, ", ")
}

// writeScannedDraw writes the measured draw into the inventory files, into
// each device's own entry: the values differ from server to server, so they
// never go into a file's defaults. A device whose YAML declares a draw
// already (its entry or its file's defaults) is not changed; the run says
// where the measurement differs. A device whose YAML gives it no power port
// is left out: the draw would have nothing to go on. It returns the lines to
// print.
func writeScannedDraw(wishes []drawWish, origins map[any]loader.Origin, psus psuContext) ([]string, error) {
	byFile := map[string][]drawPlan{}
	var notes []string
	for _, w := range wishes {
		d := w.device
		fields := drawFields(w.maximum, w.allocated)
		if d.Power.DeclaresDraw() {
			if (w.maximum > 0 && w.maximum != d.Power.MaximumDraw) || (w.allocated > 0 && w.allocated != d.Power.AllocatedDraw) {
				notes = append(notes, fmt.Sprintf("  … %s: the YAML declares %s, the scan measured %s; not changed",
					d.Name, drawFields(d.Power.MaximumDraw, d.Power.AllocatedDraw), fields))
			}
			continue
		}
		if !hasPowerPorts(d, psus.deviceTypes[d.DeviceTypeSlug], psus.catalog) {
			notes = append(notes, fmt.Sprintf("  … %s: no power ports in the YAML, so no draw written; install its PSU modules first (see `netbox-gitops psu`)", d.Name))
			continue
		}
		file := origins[any(d)].File
		if file == "" {
			notes = append(notes, fmt.Sprintf("  ✗ %s: no file to write to; add by hand: power: { %s }", d.Name, fields))
			continue
		}
		byFile[file] = append(byFile[file], drawPlan{name: d.Name, maximum: w.maximum, allocated: w.allocated})
	}

	files := make([]string, 0, len(byFile))
	for f := range byFile {
		files = append(files, f)
	}
	sort.Strings(files)
	comment := "# Power draw measured by `scan --write-power` on " + time.Now().Format("2006-01-02") +
		": PSU capacity and the peak the BMC recorded."
	var lines []string
	for _, path := range files {
		content, err := os.ReadFile(path)
		if err != nil {
			return lines, err
		}
		updated, edits := addDrawToInventory(content, byFile[path], comment)
		for _, e := range edits {
			if e.skipped != "" {
				lines = append(lines, fmt.Sprintf("  ✗ %s: %s: %s", path, e.name, e.skipped),
					"        power: { "+e.fields+" }")
			} else {
				lines = append(lines, fmt.Sprintf("  ✓ %s: %s: %s", path, e.name, e.fields))
			}
		}
		if updated != nil {
			if err := os.WriteFile(path, updated, 0o644); err != nil {
				return lines, err
			}
		}
	}
	return append(lines, notes...), nil
}

// addDrawToInventory adds the planned draw to the device entries of one file
// and returns the new file, nil when nothing could be written. An entry
// without a power block gets one; an entry with one gets the fields added
// to it, in its own style. One entry at a time, reading the file again in
// between: every insertion moves the lines below it.
func addDrawToInventory(content []byte, plans []drawPlan, comment string) ([]byte, []drawEdit) {
	var edits []drawEdit
	var updated []byte
	current := content
	for _, p := range plans {
		fields := drawFields(p.maximum, p.allocated)
		edit := drawEdit{name: p.name, fields: fields}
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
			if e := f.oneLineEntry(p.name); e != nil {
				out, why := addDrawToOneLineEntry(f, e, p, comment)
				if out == nil {
					edit.skipped = why
				} else if next, ok := checkedDraw(out, len(f.entries), p); ok {
					current, updated = next, next
				} else {
					edit.skipped = "the file's layout does not take the line; add it by hand"
				}
			} else {
				edit.skipped = "its entry's name is not written out (a range?); add the line by hand"
			}
			edits = append(edits, edit)
			continue
		}
		out, why := addDrawToEntry(f, index, p, comment)
		if out == nil {
			edit.skipped = why
		} else if next, ok := checkedDraw(out, len(f.entries), p); ok {
			current, updated = next, next
		} else {
			edit.skipped = "the file's layout does not take the line; add it by hand"
		}
		edits = append(edits, edit)
	}
	return updated, edits
}

// addDrawToEntry returns the file's lines with the draw added to the
// index-th entry, or nil and why not.
func addDrawToEntry(f *inventoryFile, index int, p drawPlan, comment string) ([]string, string) {
	entry := f.entries[index]
	end := f.entryEnd(index)
	fields := drawFields(p.maximum, p.allocated)

	var key, value *yaml.Node
	for i := 0; i+1 < len(entry.Content); i += 2 {
		if entry.Content[i].Value == "power" {
			key, value = entry.Content[i], entry.Content[i+1]
			if i+2 < len(entry.Content) {
				end = entry.Content[i+2].Line - 1
			}
		}
	}
	if key == nil {
		return addKeyLine(f.lines, entry, end, "power: { "+fields+" }", comment), ""
	}
	if value.Kind != yaml.MappingNode {
		return nil, "its power: is not a mapping; add the fields by hand"
	}
	pad := strings.Repeat(" ", key.Column-1)
	withComment := func(lines []string) []string {
		out := make([]string, 0, len(lines)+1)
		out = append(out, lines[:key.Line-1]...)
		out = append(out, pad+comment)
		return append(out, lines[key.Line-1:]...)
	}

	if value.Style&yaml.FlowStyle != 0 {
		// power: { feeds: ["A", "B"] } — the fields go before its closing
		// brace, on the same line.
		line := f.lines[value.Line-1]
		closing := flowMappingEnd(line, value.Column-1)
		if closing < 0 {
			return nil, "its power: block spans more than one line; add the fields by hand"
		}
		inner := strings.TrimSpace(line[value.Column:closing])
		sep := ", "
		if inner == "" {
			sep = " "
		}
		head := strings.TrimRight(line[:closing], " ")
		tail := " " + line[closing:]
		if inner == "" {
			head, tail = line[:value.Column], " "+strings.TrimLeft(line[value.Column:], " ")
		}
		lines := append([]string{}, f.lines...)
		lines[value.Line-1] = head + sep + fields + tail
		return withComment(lines), ""
	}

	// A block mapping: one line per field, at its indentation, after the
	// fields it has.
	indent := value.Content[0].Column - 1
	at := trimTrailing(f.lines, value.Line, end, indent)
	fieldPad := strings.Repeat(" ", indent)
	var add []string
	if p.maximum > 0 {
		add = append(add, fieldPad+"maximum_draw: "+strconv.Itoa(p.maximum))
	}
	if p.allocated > 0 {
		add = append(add, fieldPad+"allocated_draw: "+strconv.Itoa(p.allocated))
	}
	lines := make([]string, 0, len(f.lines)+len(add))
	lines = append(lines, f.lines[:at]...)
	lines = append(lines, add...)
	lines = append(lines, f.lines[at:]...)
	return withComment(lines), ""
}

// addDrawToOneLineEntry adds the draw to an entry written on one line: into
// its power block when it has one on that line, else as a power block of
// its own, the comment on a line above the entry.
func addDrawToOneLineEntry(f *inventoryFile, entry *yaml.Node, p drawPlan, comment string) ([]string, string) {
	fields := drawFields(p.maximum, p.allocated)
	var value *yaml.Node
	for i := 0; i+1 < len(entry.Content); i += 2 {
		if entry.Content[i].Value == "power" {
			value = entry.Content[i+1]
		}
	}
	if value == nil {
		if out := addToOneLineEntry(f.lines, entry, "power: { "+fields+" }", comment); out != nil {
			return out, ""
		}
		return nil, "its entry does not close on its line; add the fields by hand"
	}
	if value.Kind != yaml.MappingNode || value.Line != entry.Line {
		return nil, "its power: is not a mapping on the entry's line; add the fields by hand"
	}
	line := f.lines[value.Line-1]
	closing := flowMappingEnd(line, value.Column-1)
	if closing < 0 {
		return nil, "its power: block spans more than one line; add the fields by hand"
	}
	sep := ", "
	if strings.TrimSpace(line[value.Column:closing]) == "" {
		sep = " "
	}
	out := append([]string{}, f.lines...)
	out[value.Line-1] = strings.TrimRight(line[:closing], " ") + sep + fields + " " + line[closing:]
	indent := len(line) - len(strings.TrimLeft(line, " "))
	return append(out[:entry.Line-1], append([]string{strings.Repeat(" ", indent) + comment}, out[entry.Line-1:]...)...), ""
}

// flowMappingEnd returns the index of the brace that closes the flow mapping
// opening at start in line, -1 when it does not close on that line.
func flowMappingEnd(line string, start int) int {
	if start >= len(line) || line[start] != '{' {
		return -1
	}
	depth := 0
	var quote byte
	for i := start; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '{' || c == '[':
			depth++
		case c == '}' || c == ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// checkedDraw joins the lines and makes sure the file still reads as the same
// inventory, with the device now declaring the draw that was planned.
func checkedDraw(lines []string, entries int, p drawPlan) ([]byte, bool) {
	updated, ok := checkedInventory(lines, entries)
	if !ok {
		return nil, false
	}
	var doc struct {
		Defaults map[string]interface{}   `yaml:"defaults"`
		Devices  []map[string]interface{} `yaml:"devices"`
		Items    []map[string]interface{} `yaml:"items"`
	}
	var list []map[string]interface{}
	if err := yaml.Unmarshal(updated, &doc); err == nil {
		list = append(doc.Devices, doc.Items...)
	} else if err := yaml.Unmarshal(updated, &list); err != nil {
		return nil, false
	}
	for _, d := range list {
		if d["name"] != p.name {
			continue
		}
		power, _ := d["power"].(map[string]interface{})
		return updated, power != nil && drawValueIs(power["maximum_draw"], p.maximum) &&
			drawValueIs(power["allocated_draw"], p.allocated)
	}
	return nil, false
}

// drawValueIs reports whether a decoded field holds want; a want of 0 means
// the field is not written.
func drawValueIs(v interface{}, want int) bool {
	if want == 0 {
		return true
	}
	n, ok := v.(int)
	return ok && n == want
}
