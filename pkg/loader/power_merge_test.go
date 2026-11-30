// SPDX-License-Identifier: Apache-2.0

package loader

import (
	"reflect"
	"testing"
)

// `power` is merged with the defaults field by field; a rack's watts and
// amperage replace each other, and so do a device's feeds and pdus.
func TestMergeDefaultsPower(t *testing.T) {
	m := func(kv ...interface{}) map[string]interface{} {
		out := map[string]interface{}{}
		for i := 0; i < len(kv); i += 2 {
			out[kv[i].(string)] = kv[i+1]
		}
		return out
	}
	feeds := []interface{}{"A", "B"}
	cases := []struct {
		name                 string
		defaults, item, want map[string]interface{}
	}{
		{"device draw keeps the feeds", m("feeds", feeds), m("allocated_draw", 900),
			m("feeds", feeds, "allocated_draw", 900)},
		{"rack overrides the watts", m("panel", "p", "voltage", 230, "watts", 15000), m("watts", 22000),
			m("panel", "p", "voltage", 230, "watts", 22000)},
		{"amperage replaces watts", m("panel", "p", "voltage", 230, "watts", 15000), m("voltage", 400, "amperage", 32),
			m("panel", "p", "voltage", 400, "amperage", 32)},
		{"watts replace amperage", m("voltage", 230, "amperage", 32), m("watts", 9000),
			m("voltage", 230, "watts", 9000)},
		{"pdus replace the feeds", m("feeds", feeds, "allocated_draw", 900), m("pdus", []interface{}{"pdu-a"}),
			m("pdus", []interface{}{"pdu-a"}, "allocated_draw", 900)},
		{"feeds replace the pdus", m("pdus", []interface{}{"pdu-a"}), m("feeds", feeds),
			m("feeds", feeds)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := mergeDefaults(m("power", tc.defaults), m("name", "x", "power", tc.item))
			if !reflect.DeepEqual(got["power"], tc.want) {
				t.Errorf("power = %v, want %v", got["power"], tc.want)
			}
			if !reflect.DeepEqual(tc.defaults, mergeDefaults(m("power", tc.defaults), m("name", "y"))["power"]) {
				t.Errorf("the defaults were modified: %v", tc.defaults)
			}
		})
	}
}
