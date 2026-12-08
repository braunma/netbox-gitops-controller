// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"reflect"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// TestSetInterfaceVLANs covers a-03: an empty list and `mode: none` are
// statements that remove; a key left out is left alone.
func TestSetInterfaceVLANs(t *testing.T) {
	ids := map[string]int{"a": 1, "b": 2}
	resolve := func(n string) (int, bool) { id, ok := ids[n]; return id, ok }
	warn := func(string, string) {}
	for _, tc := range []struct {
		name     string
		mode     string
		untagged string
		tagged   []string
		want     map[string]interface{}
	}{
		{"left out", "", "", nil, map[string]interface{}{}},
		{"empty list removes", "tagged", "", []string{}, map[string]interface{}{"mode": "tagged", "tagged_vlans": []int{}}},
		{"list", "tagged", "a", []string{"b"}, map[string]interface{}{"mode": "tagged", "untagged_vlan": 1, "tagged_vlans": []int{2}}},
		{"all missing is not empty", "tagged", "", []string{"zz"}, map[string]interface{}{"mode": "tagged"}},
		{"mode none", models.InterfaceModeNone, "a", []string{"b"}, map[string]interface{}{"mode": client.Clear, "untagged_vlan": client.Clear, "tagged_vlans": []int{}}},
	} {
		payload := map[string]interface{}{}
		setInterfaceVLANs(payload, tc.mode, tc.untagged, tc.tagged, resolve, warn)
		if !reflect.DeepEqual(payload, tc.want) {
			t.Errorf("%s: payload %#v, want %#v", tc.name, payload, tc.want)
		}
	}
}
