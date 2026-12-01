// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"bytes"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
)

// This file edits a YAML file as text.
//
// Re-encoding a parsed file loses its blank lines and re-flows what the
// author spaced by hand, which would turn one changed value into a diff of
// the whole file. So the parsed nodes are used to find where something is,
// and only those lines are rewritten: a value on its own line is replaced in
// place, a new key is a new line, and where the structure itself changes
// (one port taken out of a range, an address list that grows) the smallest
// entry that holds the change is written again and everything around it is
// left as it was.
//
// Every operation takes the file's text and returns the new text. It parses
// the text it is given, so operations can follow each other without any of
// them knowing what the previous one moved.

// entryNameKey is the key that identifies an entry of an object's list.
const entryNameKey = "name"

// target says where in a file a key is set: the object (by its position
// among the file's objects), and optionally one entry of one of its lists.
type target struct {
	// item is the object's zero-based position among the file's objects.
	item int
	// list and entry select an entry of a list of the object, e.g.
	// "interfaces" and "eth0". Empty means the object itself.
	list, entry string
	// sub selects a mapping below that, e.g. "custom_fields".
	sub string
}

// setKey sets a key of the target to a value, or removes it when the value
// is nil. keys are the spellings the key may have in the file (`site`,
// `site_slug`); the first is used when the key is new.
func setKey(path, text string, t target, keys []string, value interface{}) (string, error) {
	if fields, bare := bareEntry(path, text, t); bare && t.sub == "" {
		// `eth0: "10.0.0.1/24"` or `eth0:` — the entry has no mapping to
		// put a key into, so it is written again as one.
		for _, k := range keys {
			delete(fields, k)
		}
		if value != nil {
			fields[keys[0]] = value
		}
		lines, object, err := locate(path, text, target{item: t.item})
		if err != nil {
			return "", err
		}
		_, list := findKey(object, []string{t.list})
		for i := 0; i+1 < len(list.Content); i += 2 {
			if list.Content[i].Value == t.entry {
				var v interface{} = fields
				if ip, only := fields["ip"].(string); only && len(fields) == 1 {
					v = ip
				}
				return replaceMapEntry(lines, list, i, []mapEntry{{t.entry, v}})
			}
		}
	}
	lines, mapping, err := locate(path, text, t)
	if err != nil {
		return "", err
	}
	if mapping.Style&yaml.FlowStyle != 0 {
		return setKeyFlow(lines, mapping, keys, value)
	}

	keyNode, valueNode := findKey(mapping, keys)
	switch {
	case keyNode == nil && value == nil:
		return text, nil
	case keyNode == nil:
		block, err := encodeEntry(keys[0], value, mapping)
		if err != nil {
			return "", err
		}
		anchor := insertAfter(mapping)
		indent := strings.Repeat(" ", firstKeyColumn(mapping)-1)
		return splice(lines, anchor, anchor, indentLines(block, indent, indent)), nil
	case value == nil:
		if keyNode == mapping.Content[0] {
			return "", fmt.Errorf("%s is the first key of its entry and cannot be removed on its own", keyNode.Value)
		}
		return splice(lines, keyNode.Line-1, maxInt(nodeEnd(valueNode), keyNode.Line), nil), nil
	}

	// A plain value on the key's own line is replaced where it stands, so
	// the quoting, the spacing and a comment after it stay.
	if scalar, ok := scalarValue(value); ok && valueNode.Kind == yaml.ScalarNode &&
		valueNode.Line == keyNode.Line && valueNode.Style&(yaml.LiteralStyle|yaml.FoldedStyle) == 0 &&
		!strings.Contains(valueNode.Value, "\n") {
		line := lines[valueNode.Line-1]
		start, end, err := scalarSpan(line, valueNode.Column)
		if err != nil {
			return "", err
		}
		rendered, err := formatScalar(scalar, valueNode.Style)
		if err != nil {
			return "", err
		}
		lines[valueNode.Line-1] = line[:start] + rendered + line[end:]
		return strings.Join(lines, "\n"), nil
	}

	// A list written on one line is replaced between its brackets, so a
	// comment behind it stays.
	if list, ok := value.([]interface{}); ok && valueNode.Kind == yaml.SequenceNode &&
		valueNode.Style&yaml.FlowStyle != 0 && valueNode.Line == keyNode.Line && nodeEnd(valueNode) == valueNode.Line {
		line := lines[valueNode.Line-1]
		start := valueNode.Column - 1
		if end := flowEnd(line, start); end > start {
			var v yaml.Node
			if err := v.Encode(list); err != nil {
				return "", err
			}
			v.Style = yaml.FlowStyle
			quoted := len(valueNode.Content) > 0 && valueNode.Content[0].Style&yaml.DoubleQuotedStyle != 0
			if len(valueNode.Content) == 0 {
				quoted = prefersQuotes(mapping)
			}
			styleStrings(&v, quoted)
			rendered, err := encodeNode(&v)
			if err != nil {
				return "", err
			}
			if rendered = strings.TrimRight(rendered, "\n"); !strings.Contains(rendered, "\n") {
				lines[valueNode.Line-1] = line[:start] + rendered + line[end:]
				return strings.Join(lines, "\n"), nil
			}
		}
	}

	// Anything else replaces the key's lines. A list that was written on
	// one line stays on one line.
	block, err := encodeEntryLike(keyNode.Value, value, valueNode, mapping)
	if err != nil {
		return "", err
	}
	prefix := lines[keyNode.Line-1][:keyNode.Column-1]
	indent := strings.Repeat(" ", keyNode.Column-1)
	return splice(lines, keyNode.Line-1, maxInt(nodeEnd(valueNode), keyNode.Line), indentLines(block, prefix, indent)), nil
}

// ensureEntry makes sure the object has an entry of its own for one name in
// one of its lists, so that a key can be set on it without touching any
// other entry. An entry written as part of a range (`Eth1/{1-48}`) is taken
// out of the range; a name that has no entry (it comes from the device type
// or from the file's defaults) gets one that holds only its name.
func ensureEntry(path, text string, t target) (string, error) {
	lines, object, err := locate(path, text, target{item: t.item})
	if err != nil {
		return "", err
	}
	_, list := findKey(object, []string{t.list})
	if list == nil {
		entry := map[string]interface{}{entryNameKey: t.entry}
		return setKey(path, text, target{item: t.item}, []string{t.list}, []interface{}{entry})
	}

	switch list.Kind {
	case yaml.SequenceNode:
		for _, item := range list.Content {
			name := entryName(item)
			if name == t.entry {
				return text, nil
			}
			at, count, ok := loader.RangeIndex(name, t.entry)
			if !ok {
				continue
			}
			if list.Style&yaml.FlowStyle != 0 {
				return "", fmt.Errorf("the %s of this entry are written on one line with a range; split %q by hand", t.list, name)
			}
			var parts []*yaml.Node
			for _, span := range rangeParts(at, count) {
				// Every field that counts along with the name (a
				// description "Uplink {1-48}", an address) is cut with it.
				clone := cloneNode(item)
				respan(clone, span[0], span[1])
				setEntryName(clone, loader.SpanRange(name, span[0], span[1]))
				parts = append(parts, clone)
			}
			block, err := encodeNode(&yaml.Node{Kind: yaml.SequenceNode, Content: parts})
			if err != nil {
				return "", err
			}
			indent := strings.Repeat(" ", list.Column-1)
			return splice(lines, item.Line-1, nodeEnd(item), indentLines(block, indent, indent)), nil
		}
		// Not listed: add an entry at the end of the list.
		if list.Style&yaml.FlowStyle != 0 || len(list.Content) == 0 {
			var current []interface{}
			if err := list.Decode(&current); err != nil {
				return "", err
			}
			current = append(current, map[string]interface{}{entryNameKey: t.entry})
			return setKey(path, text, target{item: t.item}, []string{t.list}, current)
		}
		block, err := encodeNode(&yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{
			mappingNode(entryNameKey, t.entry, list.Content[0]),
		}})
		if err != nil {
			return "", err
		}
		indent := strings.Repeat(" ", list.Column-1)
		end := nodeEnd(list)
		return splice(lines, end, end, indentLines(block, indent, indent)), nil

	case yaml.MappingNode:
		// The short form: entries keyed by name.
		for i := 0; i+1 < len(list.Content); i += 2 {
			key, value := list.Content[i], list.Content[i+1]
			if key.Value == t.entry {
				// Also `eth0: "10.0.0.1/24"` and `eth0:`; setKey widens
				// those when it has something to put in.
				return text, nil
			}
			at, count, ok := loader.RangeIndex(key.Value, t.entry)
			if !ok {
				continue
			}
			var parts []mapEntry
			for _, span := range rangeParts(at, count) {
				clone := cloneNode(value)
				respan(clone, span[0], span[1])
				var fields interface{}
				if err := clone.Decode(&fields); err != nil {
					return "", err
				}
				parts = append(parts, mapEntry{loader.SpanRange(key.Value, span[0], span[1]), fields})
			}
			return replaceMapEntry(lines, list, i, parts)
		}
		if list.Style&yaml.FlowStyle != 0 {
			return "", fmt.Errorf("the %s of this entry are written on one line; add %q by hand", t.list, t.entry)
		}
		block, err := encodeNode(mappingNode(t.entry, map[string]interface{}{}, nil))
		if err != nil {
			return "", err
		}
		indent := strings.Repeat(" ", list.Column-1)
		end := nodeEnd(list)
		return splice(lines, end, end, indentLines(block, indent, indent)), nil
	}
	return "", fmt.Errorf("%s is neither a list nor a mapping", t.list)
}

// rangeParts returns the index spans one entry at `at` cuts a range of
// count names into: what is before it, itself, what is after it.
func rangeParts(at, count int) [][2]int {
	var out [][2]int
	if at > 0 {
		out = append(out, [2]int{0, at - 1})
	}
	out = append(out, [2]int{at, at})
	if at < count-1 {
		out = append(out, [2]int{at + 1, count - 1})
	}
	return out
}

// respan cuts every ranged string of an entry (the entry itself when it is
// a bare string, else its fields) to the names from i to j, as the loader
// counts them along with the name.
func respan(node *yaml.Node, i, j int) {
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag == "!!str" || node.Tag == "" {
			node.Value = loader.SpanRange(node.Value, i, j)
		}
	case yaml.MappingNode:
		for k := 1; k < len(node.Content); k += 2 {
			if v := node.Content[k]; v.Kind == yaml.ScalarNode {
				respan(v, i, j)
			}
		}
	}
}

// removeEntry takes one entry out of a list of the object.
func removeEntry(path, text string, t target) (string, error) {
	text, err := ensureEntry(path, text, t)
	if err != nil {
		return "", err
	}
	lines, object, err := locate(path, text, target{item: t.item})
	if err != nil {
		return "", err
	}
	_, list := findKey(object, []string{t.list})
	if list == nil {
		return text, nil
	}
	if list.Style&yaml.FlowStyle != 0 {
		return "", fmt.Errorf("the %s of this entry are written on one line; remove %q by hand", t.list, t.entry)
	}
	switch list.Kind {
	case yaml.SequenceNode:
		if len(list.Content) == 1 && entryName(list.Content[0]) == t.entry {
			return setKey(path, text, target{item: t.item}, []string{t.list}, nil)
		}
		for _, item := range list.Content {
			if entryName(item) == t.entry {
				return splice(lines, item.Line-1, nodeEnd(item), nil), nil
			}
		}
	case yaml.MappingNode:
		if len(list.Content) == 2 && list.Content[0].Value == t.entry {
			return setKey(path, text, target{item: t.item}, []string{t.list}, nil)
		}
		for i := 0; i+1 < len(list.Content); i += 2 {
			if list.Content[i].Value == t.entry {
				return splice(lines, list.Content[i].Line-1, maxInt(nodeEnd(list.Content[i+1]), list.Content[i].Line), nil), nil
			}
		}
	}
	return text, nil
}

type mapEntry struct {
	key   string
	value interface{}
}

// replaceMapEntry replaces the i-th key of a block mapping with other keys.
func replaceMapEntry(lines []string, mapping *yaml.Node, i int, entries []mapEntry) (string, error) {
	if mapping.Style&yaml.FlowStyle != 0 {
		return "", fmt.Errorf("the entry is written on one line; edit it by hand")
	}
	key, value := mapping.Content[i], mapping.Content[i+1]
	node := &yaml.Node{Kind: yaml.MappingNode}
	for _, e := range entries {
		var v yaml.Node
		if err := v.Encode(e.value); err != nil {
			return "", err
		}
		if m, ok := e.value.(map[string]interface{}); ok && len(m) == 0 {
			v = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}
		}
		orderKeys(&v)
		styleStrings(&v, prefersQuotes(mappingOrNil(value)))
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: e.key, Style: key.Style}, &v)
	}
	block, err := encodeNode(node)
	if err != nil {
		return "", err
	}
	indent := strings.Repeat(" ", key.Column-1)
	return splice(lines, key.Line-1, maxInt(nodeEnd(value), key.Line), indentLines(block, indent, indent)), nil
}

func mappingOrNil(n *yaml.Node) *yaml.Node {
	if n != nil && n.Kind == yaml.MappingNode {
		return n
	}
	return nil
}

// setKeyFlow sets a key in a mapping written on one line (`{ name: eth0,
// mode: access }`): the mapping is written again, on its line.
func setKeyFlow(lines []string, mapping *yaml.Node, keys []string, value interface{}) (string, error) {
	if nodeEnd(mapping) != mapping.Line {
		return "", fmt.Errorf("the entry is a flow mapping over several lines; edit it by hand")
	}
	keyNode, _ := findKey(mapping, keys)
	clone := cloneNode(mapping)
	// Comments are carried by the line, not by the re-encoded node.
	clone.HeadComment, clone.LineComment, clone.FootComment = "", "", ""
	switch {
	case value == nil && keyNode == nil:
		return strings.Join(lines, "\n"), nil
	case value == nil:
		for i := 0; i+1 < len(clone.Content); i += 2 {
			if clone.Content[i].Value == keyNode.Value {
				clone.Content = append(clone.Content[:i], clone.Content[i+2:]...)
				break
			}
		}
	default:
		var v yaml.Node
		if err := v.Encode(value); err != nil {
			return "", err
		}
		flow(&v)
		if keyNode == nil {
			clone.Content = append(clone.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: keys[0]}, &v)
		} else {
			for i := 0; i+1 < len(clone.Content); i += 2 {
				if clone.Content[i].Value == keyNode.Value {
					clone.Content[i+1] = &v
				}
			}
		}
	}
	styleStrings(clone, prefersQuotes(mapping))
	block, err := encodeNode(clone)
	if err != nil {
		return "", err
	}
	rendered := strings.TrimRight(block, "\n")
	if strings.Contains(rendered, "\n") {
		return "", fmt.Errorf("the entry no longer fits on one line; edit it by hand")
	}
	line := lines[mapping.Line-1]
	start := mapping.Column - 1
	end := flowEnd(line, start)
	if end < 0 {
		return "", fmt.Errorf("cannot find the end of the entry on its line")
	}
	// `{ a: 1 }` stays spaced the way it was written.
	if strings.HasPrefix(line[start:], "{ ") && strings.HasPrefix(rendered, "{") && !strings.HasPrefix(rendered, "{ ") {
		rendered = "{ " + rendered[1:len(rendered)-1] + " }"
	}
	lines[mapping.Line-1] = line[:start] + rendered + line[end:]
	return strings.Join(lines, "\n"), nil
}

// flowEnd returns the index just past the bracket that closes the flow
// collection starting at start, or -1.
func flowEnd(line string, start int) int {
	depth := 0
	var quote byte
	for i := start; i < len(line); i++ {
		ch := line[i]
		if quote != 0 {
			if ch == '\\' && quote == '"' {
				i++
			} else if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// locate parses the text and returns its lines and the mapping the target
// names.
func locate(path, text string, t target) ([]string, *yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(doc.Content) == 0 {
		return nil, nil, fmt.Errorf("%s declares nothing", path)
	}
	items, _, err := loader.ItemNodes(path, doc.Content[0])
	if err != nil {
		return nil, nil, err
	}
	if t.item < 0 || t.item >= len(items) {
		return nil, nil, fmt.Errorf("%s: entry %d is not where the loader said it was", path, t.item+1)
	}
	lines := strings.Split(text, "\n")
	fileQuotes = quotesIn(text)
	object := items[t.item]
	if object.Kind != yaml.MappingNode {
		return nil, nil, fmt.Errorf("%s: entry %d is not a mapping", path, t.item+1)
	}
	if t.sub != "" {
		outer := t
		outer.sub = ""
		_, mapping, err := locate(path, text, outer)
		if err != nil {
			return nil, nil, err
		}
		_, nested := findKey(mapping, []string{t.sub})
		if nested == nil || nested.Kind != yaml.MappingNode {
			return nil, nil, fmt.Errorf("%s: entry %d has no %s of its own", path, t.item+1, t.sub)
		}
		return lines, nested, nil
	}
	if t.list == "" {
		return lines, object, nil
	}
	_, list := findKey(object, []string{t.list})
	if list == nil {
		return nil, nil, fmt.Errorf("%s: entry %d has no %s", path, t.item+1, t.list)
	}
	switch list.Kind {
	case yaml.SequenceNode:
		for _, item := range list.Content {
			if item.Kind == yaml.MappingNode && entryName(item) == t.entry {
				return lines, item, nil
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(list.Content); i += 2 {
			if list.Content[i].Value == t.entry && list.Content[i+1].Kind == yaml.MappingNode {
				return lines, list.Content[i+1], nil
			}
		}
	}
	return nil, nil, fmt.Errorf("%s: entry %d has no %s entry %q of its own", path, t.item+1, t.list, t.entry)
}

// bareEntry reports whether the target is an entry of the short form that is
// not written as a mapping — `eth0: "10.0.0.1/24"` (an address alone) or
// `eth0:` (the name alone) — and returns it as the fields it stands for.
func bareEntry(path, text string, t target) (map[string]interface{}, bool) {
	if t.list == "" {
		return nil, false
	}
	_, object, err := locate(path, text, target{item: t.item})
	if err != nil {
		return nil, false
	}
	_, list := findKey(object, []string{t.list})
	if list == nil || list.Kind != yaml.MappingNode {
		return nil, false
	}
	for i := 0; i+1 < len(list.Content); i += 2 {
		value := list.Content[i+1]
		if list.Content[i].Value != t.entry || value.Kind != yaml.ScalarNode {
			continue
		}
		fields := map[string]interface{}{}
		if value.Tag != "!!null" && value.Value != "" {
			fields["ip"] = value.Value
		}
		return fields, true
	}
	return nil, false
}

// ownEntry reports whether the object writes the named list entry itself,
// under exactly that name.
func ownEntry(path, text string, t target) bool {
	_, _, err := locate(path, text, t)
	return err == nil
}

func findKey(mapping *yaml.Node, keys []string) (*yaml.Node, *yaml.Node) {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		for _, key := range keys {
			if mapping.Content[i].Value == key {
				return mapping.Content[i], mapping.Content[i+1]
			}
		}
	}
	return nil, nil
}

func entryName(item *yaml.Node) string {
	_, v := findKey(item, []string{entryNameKey})
	if v == nil {
		return ""
	}
	return v.Value
}

func setEntryName(item *yaml.Node, name string) {
	if _, v := findKey(item, []string{entryNameKey}); v != nil {
		v.Value = name
	}
}

// nodeEnd returns the last 1-based line a node occupies.
func nodeEnd(n *yaml.Node) int {
	end := n.Line
	if n.Kind == yaml.ScalarNode {
		if n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			end += strings.Count(strings.TrimRight(n.Value, "\n"), "\n") + 1
		}
		return end
	}
	for _, c := range n.Content {
		if e := nodeEnd(c); e > end {
			end = e
		}
	}
	return end
}

// insertAfter returns the line a new key of a block mapping goes after: the
// last key that is a plain value on its own line, so a new `status` joins
// the object's other simple fields instead of landing below its interfaces.
func insertAfter(mapping *yaml.Node) int {
	anchor := 0
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		key, value := mapping.Content[i], mapping.Content[i+1]
		if value.Line == key.Line && nodeEnd(value) == key.Line && key.Line > anchor {
			anchor = key.Line
		}
	}
	if anchor == 0 && len(mapping.Content) > 0 {
		anchor = nodeEnd(mapping)
	}
	return anchor
}

func firstKeyColumn(mapping *yaml.Node) int {
	if len(mapping.Content) > 0 {
		return mapping.Content[0].Column
	}
	return mapping.Column
}

// splice replaces lines[from:to] (zero-based, to exclusive) with others.
func splice(lines []string, from, to int, with []string) string {
	if to > len(lines) {
		to = len(lines)
	}
	out := make([]string, 0, len(lines)+len(with))
	out = append(out, lines[:from]...)
	out = append(out, with...)
	out = append(out, lines[to:]...)
	return strings.Join(out, "\n")
}

// indentLines splits an encoded block into lines, the first one behind
// prefix and the others behind indent.
func indentLines(block, prefix, indent string) []string {
	raw := strings.Split(strings.TrimRight(block, "\n"), "\n")
	out := make([]string, 0, len(raw))
	for i, line := range raw {
		switch {
		case i == 0:
			out = append(out, prefix+line)
		case line == "":
			out = append(out, "")
		default:
			out = append(out, indent+line)
		}
	}
	return out
}

func encodeNode(n *yaml.Node) (string, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(n); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// encodeEntry renders `key: value` for a key that is new to a mapping, in
// the style of the keys around it.
func encodeEntry(key string, value interface{}, sibling *yaml.Node) (string, error) {
	return encodeEntryLike(key, value, nil, sibling)
}

// encodeEntryLike renders `key: value`, shaped like the value it replaces:
// a list written on one line stays on one line.
func encodeEntryLike(key string, value interface{}, old, sibling *yaml.Node) (string, error) {
	var v yaml.Node
	if err := v.Encode(value); err != nil {
		return "", err
	}
	orderKeys(&v)
	quoted := prefersQuotes(sibling)
	styleStrings(&v, quoted)
	if v.Kind == yaml.SequenceNode && allScalars(&v) {
		// A list of names reads best on one line, which is also how the
		// hand-written files spell tags and VLAN lists.
		if old == nil || old.Kind != yaml.SequenceNode || old.Style&yaml.FlowStyle != 0 || len(old.Content) == 0 {
			v.Style = yaml.FlowStyle
		}
	}
	return encodeNode(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Value: key}, &v,
	}})
}

// mappingNode builds `key: value` as a node, with strings quoted the way
// like's are.
func mappingNode(key string, value interface{}, like *yaml.Node) *yaml.Node {
	var v yaml.Node
	_ = v.Encode(value)
	if m, ok := value.(map[string]interface{}); ok && len(m) == 0 {
		v = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}
	}
	orderKeys(&v)
	styleStrings(&v, prefersQuotes(like))
	return &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: key}, &v}}
}

// keyOrder is the order the keys of a written entry are put in: the name
// first, then roughly the order the hand-written files use. Keys not listed
// follow in alphabetical order.
var keyOrder = []string{
	"name", "address", "type", "enabled", "label", "description", "mtu", "mode",
	"untagged_vlan", "tagged_vlans", "ip", "ips", "address_role", "vrf", "status",
	"role", "dns_name", "members", "tags", "link",
}

func orderKeys(n *yaml.Node) {
	for _, c := range n.Content {
		orderKeys(c)
	}
	if n.Kind != yaml.MappingNode {
		return
	}
	rank := func(key string) int {
		for i, k := range keyOrder {
			if k == key {
				return i
			}
		}
		return len(keyOrder)
	}
	type pair struct{ k, v *yaml.Node }
	pairs := make([]pair, 0, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		pairs = append(pairs, pair{n.Content[i], n.Content[i+1]})
	}
	for i := 1; i < len(pairs); i++ {
		for j := i; j > 0; j-- {
			a, b := pairs[j-1], pairs[j]
			ra, rb := rank(a.k.Value), rank(b.k.Value)
			if ra < rb || (ra == rb && a.k.Value <= b.k.Value) {
				break
			}
			pairs[j-1], pairs[j] = b, a
		}
	}
	n.Content = n.Content[:0]
	for _, p := range pairs {
		n.Content = append(n.Content, p.k, p.v)
	}
}

// prefersQuotes reports whether the string values of a mapping are mostly
// double-quoted, so that a new value is written the same way.
func prefersQuotes(mapping *yaml.Node) bool {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return fileQuotes
	}
	quoted, plain := 0, 0
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		v := mapping.Content[i+1]
		if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
			continue
		}
		if v.Style&yaml.DoubleQuotedStyle != 0 {
			quoted++
		} else {
			plain++
		}
	}
	if quoted == plain {
		return fileQuotes
	}
	return quoted > plain
}

// fileQuotes is whether the file being edited writes its strings in double
// quotes, for a new value with no neighbour to take the style from. It is
// set by locate, for the one edit that follows.
var fileQuotes bool

func quotesIn(text string) bool {
	quoted, values := 0, 0
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || !strings.Contains(trimmed, ": ") {
			continue
		}
		values++
		if strings.Contains(trimmed, ": \"") {
			quoted++
		}
	}
	return quoted*3 >= values && quoted > 0
}

func styleStrings(n *yaml.Node, quoted bool) {
	if !quoted {
		return
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!str" {
			n.Style = yaml.DoubleQuotedStyle
		}
	case yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 {
			styleStrings(n.Content[i], quoted)
		}
	default:
		for _, c := range n.Content {
			styleStrings(c, quoted)
		}
	}
}

func flow(n *yaml.Node) {
	if n.Kind == yaml.SequenceNode || n.Kind == yaml.MappingNode {
		n.Style = yaml.FlowStyle
	}
	for _, c := range n.Content {
		flow(c)
	}
}

func allScalars(n *yaml.Node) bool {
	for _, c := range n.Content {
		if c.Kind != yaml.ScalarNode {
			return false
		}
	}
	return true
}

func cloneNode(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, child := range n.Content {
		c.Content[i] = cloneNode(child)
	}
	return &c
}

// scalarValue reports whether a value is written as one YAML scalar.
func scalarValue(value interface{}) (interface{}, bool) {
	switch value.(type) {
	case string, bool, int, int64, float64:
		return value, true
	}
	return nil, false
}

// formatScalar renders a scalar, keeping the quoting the author used where
// the value is still a string. The encoder decides what must be quoted: it
// knows that "on" and "yes" would come back as booleans.
func formatScalar(value interface{}, style yaml.Style) (string, error) {
	node := &yaml.Node{}
	if err := node.Encode(value); err != nil {
		return "", err
	}
	if _, isString := value.(string); isString && style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0 {
		node.Style = style & (yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle)
	}
	out, err := yaml.Marshal(node)
	if err != nil {
		return "", err
	}
	text := strings.TrimRight(string(out), "\n")
	if strings.Contains(text, "\n") {
		return "", fmt.Errorf("value %q does not fit on one line", value)
	}
	return text, nil
}

// scalarSpan returns the byte range of the scalar that starts at a 1-based
// column of a line, so it can be replaced without touching the indentation
// before it or a comment after it.
func scalarSpan(line string, column int) (int, int, error) {
	start := column - 1
	if start < 0 || start >= len(line) {
		return 0, 0, fmt.Errorf("the value does not start where the parser said it does")
	}
	switch line[start] {
	case '"':
		for i := start + 1; i < len(line); i++ {
			if line[i] == '\\' {
				i++
				continue
			}
			if line[i] == '"' {
				return start, i + 1, nil
			}
		}
		return 0, 0, fmt.Errorf("the quoted value is not closed on its line")
	case '\'':
		for i := start + 1; i < len(line); i++ {
			if line[i] == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++
					continue
				}
				return start, i + 1, nil
			}
		}
		return 0, 0, fmt.Errorf("the quoted value is not closed on its line")
	}
	end := len(line)
	for i := start + 1; i < len(line); i++ {
		if line[i] == '#' && (line[i-1] == ' ' || line[i-1] == '\t') {
			end = i
			break
		}
		// Inside a flow collection the value ends at the separator.
		if line[i] == ',' || line[i] == '}' || line[i] == ']' {
			if inFlow(line, start) {
				end = i
				break
			}
		}
	}
	for end > start && (line[end-1] == ' ' || line[end-1] == '\t') {
		end--
	}
	return start, end, nil
}

// inFlow reports whether position at of a line lies inside a flow
// collection opened earlier on the same line.
func inFlow(line string, at int) bool {
	depth := 0
	for i := 0; i < at; i++ {
		switch line[i] {
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		}
	}
	return depth > 0
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
