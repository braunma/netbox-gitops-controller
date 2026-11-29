// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// psuTypeEdit is one device type file `psu --write` added a PSU block to, or
// one it could not, with the reason.
type psuTypeEdit struct {
	slug string
	path string
	// what is the block that was added: "2 PSU bays".
	what string
	// source is the library file the block comes from.
	source string
	// guessed is true when the library entry was matched on part of the
	// model name: the block is written, and the reader is told to check.
	guessed bool
	// assumed is true when the block is a guess: the library has nothing on
	// the model's PSUs.
	assumed bool
	// skipped says why nothing was written; "" when the block is in.
	skipped string
}

// writeDeviceTypes adds the proposed PSU block to the file of every device
// type that declares no PSUs and has a library entry that does. Only the
// native files under definitions/device_types are edited, and only by adding
// lines: nothing that is there is rewritten, so comments and layout stay.
func (r *psuReport) writeDeviceTypes(dataDir string) ([]psuTypeEdit, error) {
	root := filepath.Join(dataDir, "definitions", "device_types")
	var edits []psuTypeEdit
	for _, tc := range r.types {
		if tc.state != psuByNothing || tc.proposal == nil {
			continue
		}
		edit := psuTypeEdit{slug: tc.dt.Slug, what: tc.proposalWhat, assumed: tc.assumed}
		what := strings.ToUpper(tc.proposalWhat[:1]) + tc.proposalWhat[1:]
		comment := what + ": a guess, the community library has nothing on this model's PSUs. Correct the number if it is wrong."
		if !tc.assumed {
			edit.source, edit.guessed = r.relLib(tc.lib.Path), !tc.exact
			comment = fmt.Sprintf("%s, from devicetype-library %s", what, edit.source)
		}
		comment = "# " + comment
		path, err := findDeviceTypeFile(root, tc.dt.Slug)
		if err != nil {
			edit.skipped = err.Error()
			edits = append(edits, edit)
			continue
		}
		edit.path = path
		content, err := os.ReadFile(path)
		if err != nil {
			return edits, err
		}
		updated, err := addToDeviceType(content, tc.dt.Slug, tc.proposal, comment)
		if err != nil {
			edit.skipped = err.Error()
			edits = append(edits, edit)
			continue
		}
		if err := os.WriteFile(path, updated, 0o644); err != nil {
			return edits, err
		}
		edits = append(edits, edit)
	}
	return edits, nil
}

// findDeviceTypeFile returns the native device type file that declares slug.
func findDeviceTypeFile(root, slug string) (string, error) {
	var found []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		ext := strings.ToLower(filepath.Ext(path))
		if d.IsDir() || (ext != ".yaml" && ext != ".yml") {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if entries, err := deviceTypeEntries(content); err == nil {
			for _, e := range entries {
				if mappingValue(e, "slug") == slug {
					found = append(found, path)
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("looking for the file of %s: %w", slug, err)
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("no file under %s declares slug %q (a type from a library root is not edited)", root, slug)
	case 1:
		return found[0], nil
	}
	sort.Strings(found)
	return "", fmt.Errorf("slug %q is declared in several files: %s", slug, strings.Join(found, ", "))
}

// deviceTypeEntries returns the entries of a native device type file: a list
// of mappings, or one mapping that is the file's only device type.
func deviceTypeEntries(content []byte) ([]*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, fmt.Errorf("not a list of device types")
	}
	if root := doc.Content[0]; root.Kind == yaml.MappingNode && len(root.Content) > 0 &&
		root.Style&yaml.FlowStyle == 0 && mappingValue(root, "slug") != "" {
		// A file that is one device type, which the loader accepts and
		// earlier exports wrote.
		return []*yaml.Node{root}, nil
	}
	if doc.Content[0].Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("not a list of device types")
	}
	var entries []*yaml.Node
	for _, e := range doc.Content[0].Content {
		if e.Kind == yaml.MappingNode && len(e.Content) > 0 {
			entries = append(entries, e)
		}
	}
	return entries, nil
}

// mappingValue returns the scalar value of key in a mapping node, "" when it
// has none.
func mappingValue(m *yaml.Node, key string) string {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1].Value
		}
	}
	return ""
}

// addToDeviceType adds a block ("module_bays:" or "power_ports:" and its
// items, as propose builds it) to the entry of a device type file that
// declares slug, and returns the new file. The lines are inserted into the
// text: at the end of the entry, or at the end of the entry's list of that
// name when it has one already. A list written in flow style ([a, b]) cannot
// take a line, and is an error.
func addToDeviceType(content []byte, slug string, block []string, comment string) ([]byte, error) {
	entries, err := deviceTypeEntries(content)
	if err != nil {
		return nil, err
	}
	index := -1
	for i, e := range entries {
		if mappingValue(e, "slug") == slug {
			index = i
			break
		}
	}
	if index < 0 {
		return nil, fmt.Errorf("slug %q not found", slug)
	}
	entry := entries[index]

	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	end := len(lines)
	if index+1 < len(entries) {
		end = entries[index+1].Line - 1
	}
	key := strings.TrimSuffix(block[0], ":")
	existing := listLength(entry, key)
	out, err := addListItems(lines, entry, end, key, block[1:], comment)
	if err != nil {
		return nil, err
	}
	updated := []byte(strings.Join(out, "\n") + "\n")

	// The file must still be what it was plus the block; anything else is a
	// layout this cannot edit, and the file is left alone.
	after, err := deviceTypeEntries(updated)
	if err != nil || len(after) != len(entries) {
		return nil, fmt.Errorf("the file's layout does not take the block; add it by hand")
	}
	want := len(block) - 1 + existing
	if got := listLength(after[index], key); got != want {
		return nil, fmt.Errorf("the file's layout does not take the block; add it by hand")
	}
	return updated, nil
}

// addListItems adds items ("- { ... }" lines) to the list under key in the
// mapping m of a file given as lines, and returns the new lines. m ends
// before line count end, less the blank lines and the comments that head
// what follows. A list that is there already gets the items at its end, in
// its own indentation; otherwise the key is added at the end of m. The
// comment goes above the items. A list written in flow style ([a, b]) cannot
// take a line, and is an error.
func addListItems(lines []string, m *yaml.Node, end int, key string, items []string, comment string) ([]string, error) {
	keyIndent := m.Content[0].Column - 1
	at := trimTrailing(lines, m.Line, end, keyIndent)

	existing := -1
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			existing = i
		}
	}
	var insert []string
	if existing < 0 {
		pad := strings.Repeat(" ", keyIndent)
		insert = append(insert, pad+comment, pad+key+":")
		for _, item := range items {
			insert = append(insert, pad+"  "+strings.TrimLeft(item, " "))
		}
	} else {
		list := m.Content[existing+1]
		refusal := fmt.Errorf("%s is not a list with one entry per line; add the entries by hand", key)
		if list.Kind != yaml.SequenceNode || list.Style&yaml.FlowStyle != 0 || len(list.Content) == 0 {
			return nil, refusal
		}
		first := lines[list.Content[0].Line-1]
		dash := len(first) - len(strings.TrimLeft(first, " "))
		if !strings.HasPrefix(strings.TrimLeft(first, " "), "-") {
			return nil, refusal
		}
		// The list ends where the mapping's next key starts.
		if existing+2 < len(m.Content) {
			at = trimTrailing(lines, list.Content[0].Line, m.Content[existing+2].Line-1, keyIndent)
		}
		pad := strings.Repeat(" ", dash)
		insert = append(insert, pad+comment)
		for _, item := range items {
			insert = append(insert, pad+strings.TrimLeft(item, " "))
		}
	}

	out := make([]string, 0, len(lines)+len(insert))
	out = append(out, lines[:at]...)
	out = append(out, insert...)
	out = append(out, lines[at:]...)
	return out, nil
}

// trimTrailing moves end (a count of lines) back over the blank lines before
// it, and over comment lines indented no deeper than limit: those head what
// follows. It never goes back past from, a 1-based line.
func trimTrailing(lines []string, from, end, limit int) int {
	if end > len(lines) {
		end = len(lines)
	}
	for end > from {
		line := lines[end-1]
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if trimmed == "" || (strings.HasPrefix(trimmed, "#") && indent <= limit) {
			end--
			continue
		}
		break
	}
	return end
}

// listLength returns the number of items of the list under key in a mapping.
func listLength(m *yaml.Node, key string) int {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return len(m.Content[i+1].Content)
		}
	}
	return 0
}
