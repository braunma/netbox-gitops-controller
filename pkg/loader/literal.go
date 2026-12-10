// SPDX-License-Identifier: Apache-2.0

package loader

import (
	"strconv"

	"gopkg.in/yaml.v3"
)

// literal is an unquoted number whose text does not read back the same:
// `color: 009688`, `color: 000000`, `slot: 01`. Decoded into a generic map it
// would turn into 9688 or 0 and lose the digits a string field needs, so the
// text is kept as written and the typed decode reads it again: a string field
// gets "009688", a number field the number.
type literal string

// MarshalYAML writes the text back unquoted, so the typed decode resolves it
// as YAML does for the field it lands in.
func (l literal) MarshalYAML() (interface{}, error) {
	return &yaml.Node{Kind: yaml.ScalarNode, Value: string(l)}, nil
}

// decodeRaw decodes a node into a generic value the way node.Decode does,
// except that an unquoted number that does not read back as written keeps its
// text (see literal).
func decodeRaw(node *yaml.Node, out *map[string]interface{}) error {
	if err := node.Decode(out); err != nil {
		return err
	}
	keepLiterals(node, *out)
	return nil
}

func keepLiterals(node *yaml.Node, value interface{}) interface{} {
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	switch node.Kind {
	case yaml.MappingNode:
		m, ok := value.(map[string]interface{})
		if !ok {
			return value
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i].Value
			if v, ok := m[key]; ok {
				m[key] = keepLiterals(node.Content[i+1], v)
			}
		}
	case yaml.SequenceNode:
		s, ok := value.([]interface{})
		if !ok || len(s) != len(node.Content) {
			return value
		}
		for i := range s {
			s[i] = keepLiterals(node.Content[i], s[i])
		}
	case yaml.ScalarNode:
		if node.Style != 0 {
			return value
		}
		var text string
		switch v := value.(type) {
		case int:
			text = strconv.Itoa(v)
		case int64:
			text = strconv.FormatInt(v, 10)
		case uint64:
			text = strconv.FormatUint(v, 10)
		case float64:
			out, err := yaml.Marshal(v)
			if err != nil {
				return value
			}
			text = string(out[:len(out)-1])
		default:
			return value
		}
		if text != node.Value {
			return literal(node.Value)
		}
	}
	return value
}
