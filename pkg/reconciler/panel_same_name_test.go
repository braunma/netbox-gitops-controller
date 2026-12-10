// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// TestRearLinkStaysOnRearPort covers a-05: a panel's rear port "1" and front
// port "1" both declare a link. The rear link used to be laid on the front
// port, because the sources went through a map keyed by device and port name.
func TestRearLinkStaysOnRearPort(t *testing.T) {
	f, c := newFakeNetBox(t)
	pp := map[string]interface{}{"slug": models.PatchPanelRole}
	f.seed("dcim", "devices", client.Object{"id": 1, "name": "ppx", "role": pp})
	f.seed("dcim", "devices", client.Object{"id": 2, "name": "pp01", "role": pp})
	f.seed("dcim", "devices", client.Object{"id": 3, "name": "sw01", "role": map[string]interface{}{"slug": "switch"}})
	f.seed("dcim", "rear-ports", client.Object{"id": 806, "name": "10", "device": map[string]interface{}{"id": 2}})
	f.seed("dcim", "interfaces", client.Object{"id": 1869, "name": "Ethernet7", "device": map[string]interface{}{"id": 3}})

	dr := NewDeviceReconciler(c)
	panel := &models.DeviceConfig{Name: "ppx", RoleSlug: models.PatchPanelRole}
	dr.pendingCables = []pendingCable{
		{sourceDevice: "ppx", deviceID: 1, subject: panel, sourcePort: "1", sourceType: "dcim.rearport", sourceID: 700,
			sourceRole: models.PatchPanelRole, link: &models.LinkConfig{PeerDevice: "pp01", PeerPort: "10"}},
		{sourceDevice: "ppx", deviceID: 1, subject: panel, sourcePort: "1", sourceType: "dcim.frontport", sourceID: 845,
			sourceRole: models.PatchPanelRole, link: &models.LinkConfig{PeerDevice: "sw01", PeerPort: "Ethernet7"}},
	}
	if err := dr.reconcilePendingCables(); err != nil {
		t.Fatal(err)
	}
	var ends [][2]string
	for _, m := range f.mutations {
		if m.method != "POST" || m.path != "/api/dcim/cables/" {
			continue
		}
		a := m.body["a_terminations"].([]interface{})[0].(map[string]interface{})
		b := m.body["b_terminations"].([]interface{})[0].(map[string]interface{})
		ends = append(ends, [2]string{a["object_type"].(string), b["object_type"].(string)})
	}
	want := [][2]string{{"dcim.rearport", "dcim.rearport"}, {"dcim.frontport", "dcim.interface"}}
	if len(ends) != 2 || ends[0] != want[0] || ends[1] != want[1] {
		t.Fatalf("cables created %v, want %v", ends, want)
	}
}
