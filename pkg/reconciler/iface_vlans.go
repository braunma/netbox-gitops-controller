// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// setInterfaceVLANs puts an interface's 802.1Q mode and VLANs into its
// payload. A key the YAML does not write is left as NetBox has it, like every
// key the YAML says nothing about. Two spellings are statements that remove:
// `tagged_vlans: []` takes the port out of every tagged VLAN, and
// `mode: none` takes it out of 802.1Q altogether, with its untagged and
// tagged VLANs. Before, neither could be said: an empty list was dropped as
// if it were absent, so a port kept its last tagged VLAN for good.
// resolve finds a VLAN by name for the interface's site; warn reports one it
// does not find.
func setInterfaceVLANs(payload map[string]interface{}, mode, untagged string, tagged []string, resolve func(string) (int, bool), warn func(kind, name string)) {
	if mode == models.InterfaceModeNone {
		// Clear, not nil: a nil payload value is never sent.
		payload["mode"] = client.Clear
		payload["untagged_vlan"] = client.Clear
		payload["tagged_vlans"] = []int{}
		return
	}
	if mode != "" {
		payload["mode"] = mode
	}
	if untagged != "" {
		if id, ok := resolve(untagged); ok {
			payload["untagged_vlan"] = id
		} else {
			warn("Untagged", untagged)
		}
	}
	if tagged == nil {
		return
	}
	ids := []int{}
	for _, name := range tagged {
		if id, ok := resolve(name); ok {
			ids = append(ids, id)
		} else {
			warn("Tagged", name)
		}
	}
	// A list whose every VLAN is missing is not the empty list: sending it
	// would take the port out of VLANs the YAML still names.
	if len(ids) > 0 || len(tagged) == 0 {
		payload["tagged_vlans"] = ids
	}
}
