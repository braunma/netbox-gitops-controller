// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
)

func vlanNamed(ds *loader.Dataset, name string) interface{} {
	for _, v := range ds.VLANs {
		if v.Name == name {
			return v
		}
	}
	return nil
}

// A device renamed in the GUI is found by the sync through its secondary
// identity (work order 13) and planned as an update of the same object,
// with its name set back. drift reports that as one rename of the existing
// device, at stake: not as a deletion, not as an object created again, and
// its interfaces are not reported as going with it.
func TestAGUIRenameTheSyncRevertsIsARenameOfTheExistingDevice(t *testing.T) {
	dir, nb, load := fixture(t)
	head := load()
	nb.set("dcim/devices", 2, "name", "srv-02-gui")
	nb.change("alice", "update", "dcim.device", 2,
		data{"name": "srv-02", "site": 1.0, "serial": "S2"}, data{"name": "srv-02-gui", "site": 1.0, "serial": "S2"})
	plan := []client.ChangeRecord{
		{Action: client.ActionUpdate, App: "dcim", Endpoint: "devices", ID: 2, Object: "name=srv-02",
			Fields: map[string]interface{}{"name": "srv-02"}, Subject: deviceNamed(head, "srv-02")},
		{Action: client.ActionUnchanged, App: "dcim", Endpoint: "interfaces", ID: 21},
	}
	rep := detectWithPlan(t, nb, dir, head, head, plan)
	f := only(t, rep, Changed, "name")
	if f.Object != "fra1/srv-02" || f.New != "srv-02-gui" || !f.AtStake() || !strings.HasSuffix(f.File, "fra1.yaml") {
		t.Errorf("got %+v (at stake %v)", f, f.AtStake())
	}
	if err := Write(rep, WriteOptions{Reload: func() (*loader.Dataset, error) { return load(), nil }}); err != nil {
		t.Fatal(err)
	}
	if !rep.Findings[0].Written {
		t.Errorf("not written: %s", rep.Findings[0].NotWritten)
	}
}

// The same for a VLAN whose VID was changed in the GUI: the sync finds it by
// its name at its site and sets the VID back on the same VLAN.
func TestAGUIVIDChangeTheSyncRevertsIsAChangeOfTheExistingVLAN(t *testing.T) {
	dir, nb, load := fixture(t)
	head := load()
	nb.set("ipam/vlans", 1, "vid", 11.0)
	nb.change("alice", "update", "ipam.vlan", 1,
		data{"name": "mgmt", "vid": 10.0, "site": 1.0}, data{"name": "mgmt", "vid": 11.0, "site": 1.0})
	plan := []client.ChangeRecord{{
		Action: client.ActionUpdate, App: "ipam", Endpoint: "vlans", ID: 1, Object: "name=mgmt",
		Fields: map[string]interface{}{"vid": 10}, Subject: vlanNamed(head, "mgmt"),
	}}
	rep := detectWithPlan(t, nb, dir, head, head, plan)
	f := only(t, rep, Changed, "vid")
	if f.Object != "fra1/10" || !f.AtStake() {
		t.Errorf("got %+v (at stake %v)", f, f.AtStake())
	}
}
