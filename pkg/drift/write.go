// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"fmt"
	"os"
	"sort"

	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
)

// edit is how one finding is written into its file.
type edit struct {
	// list and entry address a part of the object ("interfaces", "eth0"),
	// sub a mapping below that ("custom_fields").
	list, entry, sub string
	// keys are the spellings of the key, key the one findings are named by.
	keys  []string
	key   string
	value interface{}
	// added and removed change a list of names (tags, tagged VLANs): they
	// are applied to the list the entry itself writes, so names that reach
	// the object from the file's defaults are not copied onto it. value is
	// the list the object then has, for the check.
	added, removed []string
	// add is a new entry of the list, with its fields.
	add map[string]interface{}
	// addresses change the addresses of an interface, and wantAddresses is
	// the list they lead to.
	addresses     []addrOp
	wantAddresses []map[string]interface{}
}

// WriteOptions configure Write.
type WriteOptions struct {
	// Reload loads the data directory again. Every file that was edited is
	// loaded back and checked: the object must now say what NetBox holds,
	// and nothing else in the repository may have changed. A file that
	// fails is put back as it was. Nil skips the check.
	Reload func() (*loader.Dataset, error)
}

// Write puts every change that can be written into the files of the data
// directory. It never touches NetBox. What it wrote is marked on the
// findings; what it could not write says why.
func Write(rep *Report, opts WriteOptions) error {
	byFile := map[string][]int{}
	for i, f := range rep.Findings {
		if f.edit == nil || f.Class != Changed {
			continue
		}
		if f.File == "" {
			rep.Findings[i].NotWritten = "its file is not known"
			continue
		}
		byFile[f.File] = append(byFile[f.File], i)
	}
	files := make([]string, 0, len(byFile))
	for file := range byFile {
		files = append(files, file)
	}
	sort.Strings(files)

	var before map[string]map[string]*declared
	if opts.Reload != nil {
		ds, err := opts.Reload()
		if err != nil {
			return fmt.Errorf("the data directory does not load, so nothing was written: %w", err)
		}
		before = indexDataset(ds)
	}

	for _, file := range files {
		content, err := os.ReadFile(file) // #nosec G304 -- a file of the data directory
		if err != nil {
			return err
		}
		pending := append([]int(nil), byFile[file]...)
		// A file is written, loaded back and checked. A finding that does
		// not read back is taken out and the file is done again without
		// it, so one stubborn value does not cost the others.
		for round := 0; round < 3 && len(pending) > 0; round++ {
			text, applied, lines := applyAll(rep, file, string(content), pending)
			if len(applied) == 0 || text == string(content) {
				break
			}
			if err := os.WriteFile(file, []byte(text), 0o644); err != nil { // #nosec G306 -- repository file
				return err
			}
			if opts.Reload == nil {
				markWritten(rep, applied, lines)
				break
			}
			after, failed, fatal := verify(rep, file, text, applied, lines, before, opts)
			if fatal == "" && len(failed) == 0 {
				markWritten(rep, applied, lines)
				// The next file is checked against the repository as it
				// is now, with this file's changes in it.
				before = after
				break
			}
			if err := os.WriteFile(file, content, 0o644); err != nil { // #nosec G306 -- repository file
				return err
			}
			if fatal != "" {
				for _, i := range applied {
					rep.Findings[i].NotWritten = fatal
				}
				break
			}
			pending = pending[:0]
			for _, i := range applied {
				if _, bad := failed[i]; bad {
					rep.Findings[i].NotWritten = failed[i]
				} else {
					pending = append(pending, i)
				}
			}
		}
		// A finding that is neither written nor refused (the rounds ran
		// out, or the edit left the file as it was) is not in the file, and
		// must not be reported as recorded.
		for _, i := range byFile[file] {
			if f := &rep.Findings[i]; !f.Written && f.NotWritten == "" {
				f.NotWritten = "it could not be written without failing the check of the file; change it by hand"
			}
		}
	}
	return nil
}

func markWritten(rep *Report, applied []int, lines map[int]int) {
	for _, i := range applied {
		rep.Findings[i].Written = true
		rep.Findings[i].NotWritten = ""
		rep.Findings[i].Line = lines[i]
	}
}

// applyAll applies the findings to the text of one file. It returns the new
// text, the findings that went in, and the line each one's object starts on
// in the new text.
func applyAll(rep *Report, file, text string, findings []int) (string, []int, map[int]int) {
	// Findings are found by the line their object starts on; an edit that
	// adds or removes lines moves the ones below it.
	lines := make(map[int]int, len(findings))
	for _, i := range findings {
		lines[i] = rep.Findings[i].Line
	}
	var applied []int
	for _, i := range findings {
		f := &rep.Findings[i]
		items, defaults, err := fileItems(file, text)
		if err != nil {
			f.NotWritten = err.Error()
			continue
		}
		item := -1
		for n, node := range items {
			if node.Line == lines[i] {
				item = n
			}
		}
		if item < 0 {
			f.NotWritten = "its entry is not where the loader said it was"
			continue
		}
		next, err := applyEdit(file, text, item, f.edit, defaults)
		if err != nil {
			f.NotWritten = err.Error()
			continue
		}
		if by := countLines(next) - countLines(text); by != 0 {
			for _, j := range findings {
				if lines[j] > lines[i] {
					lines[j] += by
				}
			}
		}
		text = next
		applied = append(applied, i)
	}
	return text, applied, lines
}

func countLines(s string) int {
	n := 1
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			n++
		}
	}
	return n
}

// fileItems parses a file into its objects and the keys of its defaults.
func fileItems(file, text string) ([]*yaml.Node, map[string]bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", file, err)
	}
	if len(doc.Content) == 0 {
		return nil, nil, fmt.Errorf("%s declares nothing", file)
	}
	items, defaultsNode, err := loader.ItemNodes(file, doc.Content[0])
	if err != nil {
		return nil, nil, err
	}
	defaults := map[string]bool{}
	if defaultsNode != nil && defaultsNode.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(defaultsNode.Content); i += 2 {
			defaults[defaultsNode.Content[i].Value] = true
		}
	}
	return items, defaults, nil
}

// applyEdit writes one finding into the text.
func applyEdit(file, text string, item int, e *edit, defaults map[string]bool) (string, error) {
	t := target{item: item, list: e.list, entry: e.entry}
	var err error
	if e.list != "" {
		if text, err = ensureEntry(file, text, t); err != nil {
			return "", err
		}
	}
	switch {
	case e.add != nil:
		keys := make([]string, 0, len(e.add))
		for k := range e.add {
			if k != entryNameKey {
				keys = append(keys, k)
			}
		}
		sortByKeyOrder(keys)
		for _, k := range keys {
			if text, err = setKey(file, text, t, []string{k}, e.add[k]); err != nil {
				return "", err
			}
		}
		return text, nil
	case e.addresses != nil:
		return applyAddresses(file, text, t, e.addresses)
	case e.sub != "":
		nested := t
		nested.sub = e.sub
		if _, _, err := locate(file, text, nested); err != nil {
			return setKey(file, text, t, []string{e.sub}, map[string]interface{}{e.keys[0]: e.value})
		}
		return setKey(file, text, nested, e.keys, e.value)
	}

	if len(e.added) > 0 || len(e.removed) > 0 {
		return applyNames(file, text, t, e)
	}

	value := e.value
	if empty(value) {
		value = nil
		// Taking the key out is not enough where the file's defaults would
		// then fill it in again: say "empty" on the object itself.
		if e.list == "" {
			for _, k := range e.keys {
				if defaults[k] {
					value = ""
				}
			}
		}
	}
	return setKey(file, text, t, e.keys, value)
}

// applyNames adds names to and removes names from a list the entry writes.
func applyNames(file, text string, t target, e *edit) (string, error) {
	_, node, err := locate(file, text, t)
	if err != nil {
		return "", err
	}
	var own []string
	if _, value := findKey(node, e.keys); value != nil {
		if err := value.Decode(&own); err != nil {
			return "", fmt.Errorf("%s is not a list of names", e.key)
		}
	}
	for _, r := range e.removed {
		if !contains(own, r) {
			return "", fmt.Errorf("%q is not in the %s this entry writes (it comes from the file's defaults, which every entry of the file shares); take it out by hand", r, e.key)
		}
	}
	want := patch(own, append([]string{}, e.added...), e.removed)
	if len(want) == 0 {
		return setKey(file, text, t, e.keys, nil)
	}
	return setKey(file, text, t, e.keys, toList(want))
}

func sortByKeyOrder(keys []string) {
	rank := func(key string) int {
		for i, k := range keyOrder {
			if k == key {
				return i
			}
		}
		return len(keyOrder)
	}
	sort.SliceStable(keys, func(i, j int) bool {
		if a, b := rank(keys[i]), rank(keys[j]); a != b {
			return a < b
		}
		return keys[i] < keys[j]
	})
}

// applyAddresses rewrites the addresses of one interface entry. It works on
// what the entry itself writes, so a value the loader derives (the VRF of an
// address, from its prefix) is not written out along the way.
func applyAddresses(file, text string, t target, ops []addrOp) (string, error) {
	entry, bare := bareEntry(file, text, t)
	if !bare {
		_, node, err := locate(file, text, t)
		if err != nil {
			return "", err
		}
		if err := node.Decode(&entry); err != nil {
			return "", err
		}
	}
	var err error
	list := addresses(entry)
	for _, op := range ops {
		at := findAddress(list, op.address)
		switch op.op {
		case "remove":
			if at < 0 {
				return "", fmt.Errorf("address %s is not written on this entry (it comes from the file's defaults); remove it by hand", op.address)
			}
			list = append(list[:at], list[at+1:]...)
		case "add":
			if at < 0 {
				list = append(list, op.entry)
			}
		case "set":
			if at < 0 {
				return "", fmt.Errorf("address %s is not written on this entry (it comes from the file's defaults); change it by hand", op.address)
			}
			for k, v := range op.fields {
				if empty(v) {
					delete(list[at], k)
				} else {
					list[at][k] = v
				}
			}
		}
	}

	short := func(m map[string]interface{}, keepRole bool) interface{} {
		out := map[string]interface{}{}
		for k, v := range m {
			if k == "address_role" && !keepRole {
				continue
			}
			out[k] = v
		}
		if len(out) == 1 {
			return text0(out, "address")
		}
		return out
	}
	var ip, ips, role interface{}
	switch len(list) {
	case 0:
	case 1:
		ip = short(list[0], false)
		if r := text0(list[0], "address_role"); r != "" {
			role = r
		}
	default:
		var all []interface{}
		for _, m := range list {
			all = append(all, short(m, true))
		}
		ips = all
	}
	for _, set := range []struct {
		key   string
		value interface{}
	}{{"ip", ip}, {"ips", ips}, {"address_role", role}} {
		if text, err = setKey(file, text, t, []string{set.key}, set.value); err != nil {
			return "", err
		}
	}
	return text, nil
}

func text0(m map[string]interface{}, key string) string { return text(m, key) }

// verify loads the repository back after one file was written. It returns
// the findings that did not read back with the reason for each, or a reason
// that condemns the whole file.
func verify(rep *Report, file, text string, applied []int, lines map[int]int, before map[string]map[string]*declared, opts WriteOptions) (map[string]map[string]*declared, map[int]string, string) {
	ds, err := opts.Reload()
	if err != nil {
		return nil, nil, fmt.Sprintf("with this change the repository no longer loads (%v)", firstLine(err.Error()))
	}
	after := indexDataset(ds)
	items, _, err := fileItems(file, text)
	if err != nil {
		return nil, nil, err.Error()
	}

	// The objects of the file after the edit, by the line they start on.
	byLine := map[int]*declared{}
	keyOf := map[*declared]string{}
	for typ, objs := range after {
		for key, o := range objs {
			if o.file == file {
				byLine[o.line] = o
				keyOf[o] = typ + "\x00" + key
			}
		}
	}

	failed := map[int]string{}
	touched := map[string]bool{}
	for _, i := range applied {
		f := rep.Findings[i]
		item := -1
		for n, node := range items {
			if node.Line == lines[i] {
				item = n
			}
		}
		var obj *declared
		if item >= 0 {
			obj = byLine[items[item].Line]
		}
		if obj == nil {
			failed[i] = "after the change its entry could not be found again"
			continue
		}
		touched[keyOf[obj]] = true
		if reason := readsBack(obj.values, f.edit); reason != "" {
			failed[i] = reason
		}
	}
	if len(failed) > 0 {
		return nil, failed, ""
	}

	// Nothing but the objects that were meant to change may have changed.
	for typ, objs := range after {
		for key, o := range objs {
			id := typ + "\x00" + key
			if touched[id] {
				continue
			}
			was := before[typ][key]
			if was == nil || !same("", was.values, o.values) {
				return nil, nil, fmt.Sprintf("the change would also have changed %s, which nobody touched; the file was left as it was", key)
			}
		}
	}
	// An object may leave its old identity only when a finding was about
	// it (a rename, a move to another site): that is the point of the edit.
	about := map[string]bool{}
	for _, i := range applied {
		f := rep.Findings[i]
		for _, k := range kinds {
			if k.label == f.Kind {
				about[k.typ+"\x00"+f.Object] = true
			}
		}
	}
	for typ, objs := range before {
		for key := range objs {
			if after[typ][key] == nil && !about[typ+"\x00"+key] {
				return nil, nil, fmt.Sprintf("the change would have dropped %s from the repository; the file was left as it was", key)
			}
		}
	}
	return after, nil, ""
}

// readsBack checks that an object, as loaded after the edit, holds what the
// edit meant to write. It returns the reason when it does not.
func readsBack(values map[string]interface{}, e *edit) string {
	m := values
	if e.list != "" {
		name := e.entry
		if e.key == entryNameKey {
			name = fmt.Sprint(e.value)
		}
		m = findEntry(values[e.list], name)
		if m == nil {
			return "the entry was written, but the file does not load it back (it is declared somewhere else)"
		}
	}
	switch {
	case e.add != nil:
		for k, v := range e.add {
			if !same(k, m[k], v) {
				return fmt.Sprintf("%s was written as %s, but the file loads it back as %s", k, show(v), show(m[k]))
			}
		}
		return ""
	case e.addresses != nil:
		got := addresses(m)
		if len(got) != len(e.wantAddresses) {
			return fmt.Sprintf("the addresses were written, but the file loads back %d of them instead of %d (some come from the file's defaults)", len(got), len(e.wantAddresses))
		}
		for _, want := range e.wantAddresses {
			at := findAddress(got, text(want, "address"))
			if at < 0 {
				return fmt.Sprintf("address %s was written, but the file does not load it back", text(want, "address"))
			}
			for k, v := range want {
				if k != "address" && !same(k, got[at][k], v) {
					return fmt.Sprintf("%s of address %s was written as %s, but the file loads it back as %s", k, text(want, "address"), show(v), show(got[at][k]))
				}
			}
		}
		return ""
	case e.sub != "":
		m, _ = m[e.sub].(map[string]interface{})
	}
	if !same(e.key, m[e.key], e.value) {
		return fmt.Sprintf("it was written as %s, but the file loads it back as %s (the value comes from somewhere else: the file's defaults, a range or a rule)", show(e.value), show(m[e.key]))
	}
	return ""
}

func firstLine(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			return s[:i]
		}
	}
	return s
}
