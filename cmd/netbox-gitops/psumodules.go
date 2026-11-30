// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// psuModuleEdit is what `psu --write` did about the empty PSU bays of the
// devices of one inventory file.
type psuModuleEdit struct {
	path string
	// devices are the devices the lines are for.
	devices []string
	// inDefaults is true when the lines went into the file's defaults.
	inDefaults bool
	// what names the module types written and what the guess rests on.
	what string
	// skipped says why nothing was written; "" when the lines are in.
	skipped string
}

// psuModulePlan is the modules: lines one device lacks.
type psuModulePlan struct {
	device  string
	items   []string
	comment string
	what    string
}

// modulePlans returns, per inventory file, the lines for every device with an
// empty PSU bay and a module type to put in it. Every line is a guess: what
// the type's other devices install, or the PSU guessed for the type.
func (r *psuReport) modulePlans(ds loader.Dataset) (plans map[string][]psuModulePlan, unknown []string) {
	byName := map[string]*models.DeviceConfig{}
	for _, d := range ds.Devices {
		byName[d.Name] = d
	}
	plans = map[string][]psuModulePlan{}
	for _, tc := range r.types {
		fromSiblings := mostCommon(tc.installed) != ""
		for _, gap := range tc.gaps {
			plan := psuModulePlan{device: gap.device}
			types := map[string]bool{}
			for _, bay := range gap.bays {
				mt := tc.suggestion[bay]
				if mt == "" {
					plan.items = nil
					break
				}
				types[mt] = true
				plan.items = append(plan.items, fmt.Sprintf("- { name: %q, module_type: %q }", bay, mt))
			}
			if len(plan.items) == 0 {
				unknown = append(unknown, gap.device)
				continue
			}
			names := make([]string, 0, len(types))
			for mt := range types {
				names = append(names, mt)
			}
			sort.Strings(names)
			basis := tc.guessWhy
			if fromSiblings {
				basis = fmt.Sprintf("what other %s install", tc.dt.Slug)
			}
			plan.what = fmt.Sprintf("%s — a guess: %s", strings.Join(names, ", "), basis)
			plan.comment = fmt.Sprintf("# PSUs: a guess, %s. `netbox-gitops scan` reports the real part.", basis)

			origin, ok := ds.Origins[any(byName[gap.device])]
			if !ok {
				unknown = append(unknown, gap.device)
				continue
			}
			plans[origin.File] = append(plans[origin.File], plan)
		}
	}
	sort.Strings(unknown)
	return plans, unknown
}

// writeModules adds the PSU modules: lines to the inventory files. Where
// every device of a file lacks the same lines and none has a modules: list of
// its own, they go into the file's defaults once; otherwise into each device.
// A device that takes its modules from defaults cannot get lines of its own
// (its list would replace the one in defaults), and is named instead.
func (r *psuReport) writeModules(ds loader.Dataset) ([]psuModuleEdit, error) {
	plans, _ := r.modulePlans(ds)
	perFile := map[string]int{}
	for _, d := range ds.Devices {
		if origin, ok := ds.Origins[any(d)]; ok {
			perFile[origin.File]++
		}
	}
	files := make([]string, 0, len(plans))
	for f := range plans {
		files = append(files, f)
	}
	sort.Strings(files)

	var edits []psuModuleEdit
	for _, path := range files {
		content, err := os.ReadFile(path)
		if err != nil {
			return edits, err
		}
		updated, fileEdits := addModulesToInventory(content, plans[path], perFile[path])
		for i := range fileEdits {
			fileEdits[i].path = path
		}
		edits = append(edits, fileEdits...)
		if updated != nil {
			if err := os.WriteFile(path, updated, 0o644); err != nil {
				return edits, err
			}
		}
	}
	return edits, nil
}

// inventoryFile is the parts of a device inventory file the PSU lines go
// into: the entries, and the file's defaults when it has them.
type inventoryFile struct {
	lines    []string
	defaults *yaml.Node
	// defaultsEnd and listEnd are the line counts the defaults mapping and
	// the device list end before.
	defaultsEnd, listEnd int
	entries              []*yaml.Node
	// oneLine are the entries written on one line, `- { name: ... }`: a
	// key can go inside the braces, never a line of its own.
	oneLine []*yaml.Node
}

// oneLineEntry returns the entry written on one line whose name is name, nil
// when there is none.
func (f *inventoryFile) oneLineEntry(name string) *yaml.Node {
	for _, e := range f.oneLine {
		if mappingValue(e, "name") == name {
			return e
		}
	}
	return nil
}

// addToOneLineEntry adds `text` (a `key: value` in flow style) inside the
// braces of an entry written on one line, with the comment on a line of its
// own above the entry. It returns nil when the entry's braces do not close
// on its line.
func addToOneLineEntry(lines []string, entry *yaml.Node, text, comment string) []string {
	line := lines[entry.Line-1]
	closing := flowMappingEnd(line, entry.Column-1)
	if closing < 0 {
		return nil
	}
	out := append([]string{}, lines...)
	out[entry.Line-1] = strings.TrimRight(line[:closing], " ") + ", " + text + " " + line[closing:]
	indent := len(line) - len(strings.TrimLeft(line, " "))
	out = append(out[:entry.Line-1], append([]string{strings.Repeat(" ", indent) + comment}, out[entry.Line-1:]...)...)
	return out
}

// parseInventory reads a device file: a list of devices, or a mapping with
// `defaults:` and the list under `devices:` or `items:`.
func parseInventory(content []byte) (*inventoryFile, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, fmt.Errorf("the file is empty")
	}
	f := &inventoryFile{lines: strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")}
	f.listEnd = len(f.lines)
	root := doc.Content[0]
	var list *yaml.Node
	switch root.Kind {
	case yaml.SequenceNode:
		list = root
	case yaml.MappingNode:
		for i := 0; i+1 < len(root.Content); i += 2 {
			end := len(f.lines)
			if i+2 < len(root.Content) {
				end = root.Content[i+2].Line - 1
			}
			switch key, value := root.Content[i].Value, root.Content[i+1]; {
			case key == "defaults" && value.Kind == yaml.MappingNode && len(value.Content) > 0 && value.Style&yaml.FlowStyle == 0:
				f.defaults, f.defaultsEnd = value, end
			case (key == "devices" || key == "items") && value.Kind == yaml.SequenceNode:
				list, f.listEnd = value, end
			}
		}
	}
	if list == nil {
		return nil, fmt.Errorf("no list of devices found")
	}
	for _, e := range list.Content {
		if e.Kind != yaml.MappingNode || len(e.Content) == 0 {
			continue
		}
		if e.Style&yaml.FlowStyle == 0 {
			f.entries = append(f.entries, e)
		} else if flowMappingEnd(f.lines[e.Line-1], e.Column-1) >= 0 {
			f.oneLine = append(f.oneLine, e)
		}
	}
	return f, nil
}

// entryEnd is the line count the i-th entry ends before.
func (f *inventoryFile) entryEnd(i int) int {
	if i+1 < len(f.entries) {
		return f.entries[i+1].Line - 1
	}
	return f.listEnd
}

func hasKey(m *yaml.Node, key string) bool {
	if m == nil {
		return false
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return true
		}
	}
	return false
}

// addModulesToInventory adds the plans' lines to one inventory file and
// returns the new file, nil when nothing could be written. total is the
// number of devices the file declares.
func addModulesToInventory(content []byte, plans []psuModulePlan, total int) ([]byte, []psuModuleEdit) {
	names := make([]string, 0, len(plans))
	for _, p := range plans {
		names = append(names, p.device)
	}
	f, err := parseInventory(content)
	if err != nil {
		return nil, []psuModuleEdit{{devices: names, skipped: err.Error()}}
	}

	// Into defaults, once: every device of the file lacks the same lines, and
	// none has a list of its own that would replace the one in defaults.
	same := len(plans) == total
	for _, p := range plans {
		same = same && strings.Join(p.items, "\n") == strings.Join(plans[0].items, "\n")
	}
	ownLists := false
	for _, e := range f.entries {
		ownLists = ownLists || hasKey(e, "modules")
	}
	if same && f.defaults != nil && !ownLists {
		out, err := addListItems(f.lines, f.defaults, f.defaultsEnd, "modules", plans[0].items, plans[0].comment)
		if err == nil {
			if updated, ok := checkedInventory(out, len(f.entries)); ok {
				return updated, []psuModuleEdit{{devices: names, inDefaults: true, what: plans[0].what}}
			}
			err = fmt.Errorf("the file's layout does not take the lines; add them by hand")
		}
		return nil, []psuModuleEdit{{devices: names, skipped: err.Error()}}
	}

	// Into each device. One at a time, reading the file again in between:
	// every insertion moves the lines below it.
	var edits []psuModuleEdit
	var updated []byte
	current := content
	for _, p := range plans {
		f, err := parseInventory(current)
		if err != nil {
			edits = append(edits, psuModuleEdit{devices: []string{p.device}, skipped: err.Error()})
			continue
		}
		index := -1
		for i, e := range f.entries {
			if mappingValue(e, "name") == p.device {
				index = i
			}
		}
		var out []string
		switch {
		case index < 0:
			err = fmt.Errorf("its entry was not found by name (a name written as a range?); add the lines by hand")
		case !hasKey(f.entries[index], "modules") && hasKey(f.defaults, "modules"):
			err = fmt.Errorf("it takes its modules from the file's defaults, and a list of its own would replace that one; add the lines to defaults or to the device by hand")
		default:
			out, err = addListItems(f.lines, f.entries[index], f.entryEnd(index), "modules", p.items, p.comment)
		}
		if err == nil {
			if next, ok := checkedInventory(out, len(f.entries)); ok {
				current, updated = next, next
				edits = append(edits, psuModuleEdit{devices: []string{p.device}, what: p.what})
				continue
			}
			err = fmt.Errorf("the file's layout does not take the lines; add them by hand")
		}
		edits = append(edits, psuModuleEdit{devices: []string{p.device}, skipped: err.Error()})
	}
	return updated, edits
}

// checkedInventory joins the lines and makes sure the result still reads as
// the same inventory file: anything else is a layout this cannot edit.
func checkedInventory(lines []string, entries int) ([]byte, bool) {
	updated := []byte(strings.Join(lines, "\n") + "\n")
	after, err := parseInventory(updated)
	if err != nil || len(after.entries) != entries {
		return nil, false
	}
	return updated, true
}
