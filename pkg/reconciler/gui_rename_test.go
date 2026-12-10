// SPDX-License-Identifier: Apache-2.0

package reconciler

// Work order 13: a device or VM renamed in the NetBox GUI, or a VLAN whose
// VID was changed there, is found by its secondary identity among the
// unclaimed managed objects and set back to the YAML, not created again.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// requests counts every read the fake answered since the last reset.
func (f *fakeNetBox) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.lists {
		n += c
	}
	for _, c := range f.gets {
		n += c
	}
	return n
}

// secondRunIsQuiet runs reconcile a second time and fails on any write or
// any change in the recorder.
func secondRunIsQuiet(t *testing.T, f *fakeNetBox, c *client.NetBoxClient, reconcile func() error) {
	t.Helper()
	f.resetMutations()
	before := len(c.Recorder().Records())
	if err := reconcile(); err != nil {
		t.Fatalf("second run: %v", err)
	}
	f.requireMutationCount(t, 0)
	for _, r := range c.Recorder().Records()[before:] {
		if r.Action != client.ActionUnchanged {
			t.Errorf("second run recorded %s %s %s", r.Action, r.Endpoint, r.Object)
		}
	}
}

// managedTags is the tag list of a managed object as NetBox renders it.
func (m *matchFixture) managedTags() []interface{} {
	return []interface{}{map[string]interface{}{"id": m.c.ManagedTagID(), "slug": constants.ManagedTagSlug}}
}

// seedDeviceWith puts a managed device with extra fields at the fixture's
// site and returns its ID.
func (m *matchFixture) seedDeviceWith(name string, fields client.Object) int {
	obj := client.Object{
		"name": name, "site": map[string]interface{}{"id": m.siteID, "slug": "berlin-dc"},
		"role": m.roleID, "device_type": m.typeID, "status": "active", "tags": m.managedTags(),
	}
	for k, v := range fields {
		obj[k] = v
	}
	return utils.GetIDFromObject(m.f.seed("dcim", "devices", obj))
}

// seedRack puts rack R01 at the fixture's site and loads it into the cache.
func (m *matchFixture) seedRack(t *testing.T) int {
	t.Helper()
	rack := m.f.seed("dcim", "racks", client.Object{"name": "R01", "site": m.siteID})
	if err := m.c.Cache().LoadSite("berlin-dc"); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}
	return utils.GetIDFromObject(rack)
}

func inSlot(rackID int) client.Object {
	return client.Object{"rack": map[string]interface{}{"id": rackID, "name": "R01"}, "position": 10.0,
		"face": map[string]interface{}{"value": "front", "label": "Front"}}
}

func withSerial(serial string) deviceOption {
	return func(d *models.DeviceConfig) { d.Serial = serial }
}
func withAssetTag(tag string) deviceOption { return func(d *models.DeviceConfig) { d.AssetTag = tag } }

// requireReverted checks that the device phase updated device id, and only
// it, back to the declared name, and created nothing.
func (m *matchFixture) requireReverted(t *testing.T, id int, name string) {
	t.Helper()
	for _, mut := range m.f.mutationLog() {
		if mut.path == "/api/dcim/devices/" || (strings.HasPrefix(mut.path, "/api/dcim/devices/") && mut.path != fmt.Sprintf("/api/dcim/devices/%d/", id)) {
			t.Errorf("unexpected write: %s %s", mut.method, mut.path)
		}
	}
	if got := len(m.f.objects("dcim", "devices")); got != 1 {
		t.Fatalf("expected the device to be reverted, got %d devices", got)
	}
	if got := m.device(id)["name"]; got != name {
		t.Errorf("device name = %v, want %s", got, name)
	}
}

func TestGUIRenamedDeviceIsReverted(t *testing.T) {
	cases := []struct {
		name   string
		fields func(rackID int) client.Object
		opts   []deviceOption
		by     string
	}{
		{"asset tag", func(int) client.Object { return client.Object{"asset_tag": "A-1", "serial": "S-OLD"} },
			[]deviceOption{withAssetTag("A-1"), withSerial("S-1")}, "asset tag A-1"},
		{"serial", func(int) client.Object { return client.Object{"serial": "S-1"} },
			[]deviceOption{withSerial("S-1")}, "serial S-1"},
		{"slot", inSlot, []deviceOption{inRack("R01", 10)}, "slot (rack R01, position 10, front)"},
		{"slot with serial", func(r int) client.Object { o := inSlot(r); o["serial"] = "S-1"; return o },
			[]deviceOption{inRack("R01", 10), withSerial("S-1"), withAssetTag("A-NEW")}, "serial S-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newMatchFixture(t)
			rackID := m.seedRack(t)
			id := m.seedDeviceWith("sw-01-renamed-in-gui", tc.fields(rackID))
			devices := func() []*models.DeviceConfig { return []*models.DeviceConfig{testDevice("sw-01", tc.opts...)} }

			m.f.resetMutations()
			if err := m.reconcile(t, devices()...); err != nil {
				t.Fatalf("ReconcileDevices() error = %v", err)
			}
			m.requireReverted(t, id, "sw-01")
			want := fmt.Sprintf("Device sw-01 (ID: %d) is called sw-01-renamed-in-gui in NetBox (found by its %s): renamed in NetBox, reverted", id, tc.by)
			if !strings.Contains(m.log.String(), want) {
				t.Errorf("log does not contain %q:\n%s", want, m.log.String())
			}
			secondRunIsQuiet(t, m.f, m.c, func() error { return m.reconcile(t, devices()...) })
		})
	}
}

// Renamed in the YAML without rename_from: the declaration under the new
// name finds the managed device by its serial and renames it.
func TestDeviceRenamedInYAMLWithoutRenameFromIsUpdated(t *testing.T) {
	m := newMatchFixture(t)
	id := m.seedDeviceWith("sw-old", client.Object{"serial": "S-1"})

	if err := m.reconcile(t, testDevice("sw-new", withSerial("S-1"))); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	m.requireReverted(t, id, "sw-new")
}

func TestDeviceSecondaryIdentityOfTwoDevicesStopsTheRun(t *testing.T) {
	t.Run("two candidates", func(t *testing.T) {
		m := newMatchFixture(t)
		a := m.seedDeviceWith("sw-a", client.Object{"serial": "S-1"})
		b := m.seedDeviceWith("sw-b", client.Object{"serial": "S-1"})
		err := m.reconcile(t, testDevice("sw-01", withSerial("S-1")))
		if err == nil {
			t.Fatal("expected an error for two devices of one serial")
		}
		m.f.requireMutationCount(t, 0)
		for _, want := range []string{fmt.Sprintf("sw-a (ID %d", a), fmt.Sprintf("sw-b (ID %d", b), "serial S-1",
			"nothing was changed in the device phase"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error does not contain %q:\n%v", want, err)
			}
		}
	})
	t.Run("two declarations", func(t *testing.T) {
		m := newMatchFixture(t)
		m.seedDeviceWith("sw-gui", client.Object{"serial": "S-1"})
		err := m.reconcile(t, testDevice("sw-01", withSerial("S-1")), testDevice("sw-02", withSerial("S-1")))
		if err == nil || !strings.Contains(err.Error(), "devices sw-01 (by serial S-1) and sw-02 (by serial S-1) both identify") {
			t.Fatalf("expected an error naming both declarations, got %v", err)
		}
		m.f.requireMutationCount(t, 0)
	})
}

// A device in the declared slot is another device when its device type, its
// serial or its asset tag says so: it is not taken, and the declared one is
// created.
func TestDeviceInTheSlotThatIsAnotherDeviceIsNotTaken(t *testing.T) {
	cases := []struct {
		name   string
		fields func(m *matchFixture, rackID int) client.Object
		opts   []deviceOption
		why    string
	}{
		{"device type", func(m *matchFixture, r int) client.Object {
			other := m.f.seed("dcim", "device-types", client.Object{"model": "R650", "slug": "r650"})
			o := inSlot(r)
			o["device_type"] = utils.GetIDFromObject(other)
			return o
		}, nil, "its device type is not c9300"},
		{"serial", func(m *matchFixture, r int) client.Object { o := inSlot(r); o["serial"] = "S-OLD"; return o },
			[]deviceOption{withSerial("S-NEW")}, "its serial is not S-NEW"},
		{"asset tag", func(m *matchFixture, r int) client.Object { o := inSlot(r); o["asset_tag"] = "A-OLD"; return o },
			[]deviceOption{withAssetTag("A-NEW")}, "its asset tag is not A-NEW"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newMatchFixture(t)
			rackID := m.seedRack(t)
			id := m.seedDeviceWith("sw-swapped", tc.fields(m, rackID))
			m.f.resetMutations()

			opts := append([]deviceOption{inRack("R01", 10)}, tc.opts...)
			if err := m.reconcile(t, testDevice("sw-01", opts...)); err != nil {
				t.Fatalf("ReconcileDevices() error = %v", err)
			}
			if got := len(m.f.objects("dcim", "devices")); got != 2 {
				t.Fatalf("expected a new device next to the swapped one, got %d devices", got)
			}
			if got := m.device(id)["name"]; got != "sw-swapped" {
				t.Errorf("the device in the slot was renamed to %v", got)
			}
			if !strings.Contains(m.log.String(), tc.why) {
				t.Errorf("log does not say %q:\n%s", tc.why, m.log.String())
			}
		})
	}
}

// Without a secondary field in the YAML a renamed device is not looked for:
// the declared one is created, as before.
func TestDeviceWithoutSecondaryFieldsIsCreatedAsBefore(t *testing.T) {
	m := newMatchFixture(t)
	rackID := m.seedRack(t)
	fields := inSlot(rackID)
	fields["serial"] = "S-1"
	m.seedDeviceWith("sw-gui", fields)
	m.f.resetMutations()

	if err := m.reconcile(t, testDevice("sw-01")); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	if got := len(m.f.objects("dcim", "devices")); got != 2 {
		t.Fatalf("expected the device to be created, got %d devices", got)
	}
}

// What drift reads: the plan of a dry run is one update of the existing
// device, by its ID, with its name set back; no create.
func TestDevicePlanForAGUIRenameIsAnUpdate(t *testing.T) {
	m := newMatchFixture(t)
	id := m.seedDeviceWith("sw-gui", client.Object{"serial": "S-1"})
	m.c.SetDryRun(true)

	if err := m.reconcile(t, testDevice("sw-01", withSerial("S-1"))); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	var changes []client.ChangeRecord
	for _, r := range m.c.Recorder().Changes() {
		if r.Endpoint == "devices" {
			changes = append(changes, r)
		}
	}
	if len(changes) != 1 || changes[0].Action != client.ActionUpdate || changes[0].ID != id || changes[0].Fields["name"] != "sw-01" {
		t.Fatalf("plan = %+v, want one update of device %d setting its name", changes, id)
	}
}

// A converged run reads no more when the YAML declares secondary fields:
// the fallback is never asked.
func TestDeviceConvergedRunWithSecondaryFieldsMakesNoExtraRequest(t *testing.T) {
	count := func(opts ...deviceOption) int {
		m := newMatchFixture(t)
		m.seedRack(t)
		devices := func() []*models.DeviceConfig {
			return []*models.DeviceConfig{testDevice("sw-01", opts...), testDevice("sw-02")}
		}
		if err := m.reconcile(t, devices()...); err != nil {
			t.Fatalf("first run: %v", err)
		}
		m.f.resetMutations()
		if err := m.reconcile(t, devices()...); err != nil {
			t.Fatalf("second run: %v", err)
		}
		m.f.requireMutationCount(t, 0)
		return m.f.requests()
	}
	plain := count(inRack("R01", 10))
	if got := count(inRack("R01", 10), withSerial("S-1"), withAssetTag("A-1")); got != plain {
		t.Errorf("converged run with secondary fields made %d requests, without %d", got, plain)
	}
}

// --- VMs ---

func (m *vmMatchFixture) seedVMWithID(name string, clusterID, vmid int) int {
	id := m.seedVM(name, clusterID, true)
	m.vm(id)["custom_fields"] = map[string]interface{}{"vmid": float64(vmid)}
	return id
}

func testVMWithID(name string, vmid int) *models.VMConfig {
	vm := testVM(name)
	vm.VMID = vmid
	return vm
}

func TestGUIRenamedVMIsReverted(t *testing.T) {
	m := newVMMatchFixture(t)
	id := m.seedVMWithID("web-01-gui", m.newID, 101)
	vms := func() []*models.VMConfig { return []*models.VMConfig{testVMWithID("web-01", 101)} }

	if err := m.reconcile(vms()...); err != nil {
		t.Fatalf("ReconcileVMs() error = %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("/api/virtualization/virtual-machines/%d/", id) {
		t.Fatalf("expected one update of VM %d, got %+v", id, muts[0])
	}
	if got := m.vm(id)["name"]; got != "web-01" {
		t.Errorf("VM name = %v, want web-01", got)
	}
	want := fmt.Sprintf("VM web-01 (ID: %d) is called web-01-gui in NetBox (found by its vmid 101 in cluster new): renamed in NetBox, reverted", id)
	if !strings.Contains(m.log.String(), want) {
		t.Errorf("log does not contain %q:\n%s", want, m.log.String())
	}
	secondRunIsQuiet(t, m.f, m.c, func() error { return m.reconcile(vms()...) })
}

func TestVMRenamedInYAMLWithoutRenameFromIsUpdated(t *testing.T) {
	m := newVMMatchFixture(t)
	id := m.seedVMWithID("web-old", m.newID, 101)

	if err := m.reconcile(testVMWithID("web-new", 101)); err != nil {
		t.Fatalf("ReconcileVMs() error = %v", err)
	}
	if got := len(m.f.objects("virtualization", "virtual-machines")); got != 1 || m.vm(id)["name"] != "web-new" {
		t.Fatalf("expected VM %d renamed to web-new, got %d VMs, name %v", id, got, m.vm(id)["name"])
	}
}

func TestVMSecondaryIdentityOfTwoVMsStopsTheRun(t *testing.T) {
	m := newVMMatchFixture(t)
	m.seedVMWithID("web-a", m.newID, 101)
	m.seedVMWithID("web-b", m.newID, 101)

	err := m.reconcile(testVMWithID("web-01", 101))
	if err == nil || !strings.Contains(err.Error(), "vmid 101 in cluster new") {
		t.Fatalf("expected an error for two VMs of one vmid, got %v", err)
	}
	m.f.requireMutationCount(t, 0)
}

// The vmid identifies a VM only within its cluster, and only when the YAML
// declares it.
func TestVMWithoutSecondaryMatchIsCreatedAsBefore(t *testing.T) {
	t.Run("other cluster", func(t *testing.T) {
		m := newVMMatchFixture(t)
		m.seedVMWithID("web-gui", m.oldID, 101)
		if err := m.reconcile(testVMWithID("web-01", 101)); err != nil {
			t.Fatalf("ReconcileVMs() error = %v", err)
		}
		if got := len(m.f.objects("virtualization", "virtual-machines")); got != 2 {
			t.Fatalf("expected a new VM, got %d VMs", got)
		}
	})
	t.Run("no vmid declared", func(t *testing.T) {
		m := newVMMatchFixture(t)
		m.seedVMWithID("web-gui", m.newID, 101)
		if err := m.reconcile(testVM("web-01")); err != nil {
			t.Fatalf("ReconcileVMs() error = %v", err)
		}
		if got := len(m.f.objects("virtualization", "virtual-machines")); got != 2 {
			t.Fatalf("expected a new VM, got %d VMs", got)
		}
	})
}

func TestVMPlanForAGUIRenameIsAnUpdate(t *testing.T) {
	m := newVMMatchFixture(t)
	id := m.seedVMWithID("web-gui", m.newID, 101)
	m.c.SetDryRun(true)

	if err := m.reconcile(testVMWithID("web-01", 101)); err != nil {
		t.Fatalf("ReconcileVMs() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	var changes []client.ChangeRecord
	for _, r := range m.c.Recorder().Changes() {
		if r.Endpoint == "virtual-machines" {
			changes = append(changes, r)
		}
	}
	if len(changes) != 1 || changes[0].Action != client.ActionUpdate || changes[0].ID != id {
		t.Fatalf("plan = %+v, want one update of VM %d", changes, id)
	}
}

func TestVMConvergedRunWithVMIDMakesNoExtraRequest(t *testing.T) {
	count := func(vmid int) int {
		m := newVMMatchFixture(t)
		vms := func() []*models.VMConfig { return []*models.VMConfig{testVMWithID("web-01", vmid), testVM("web-02")} }
		if err := m.reconcile(vms()...); err != nil {
			t.Fatalf("first run: %v", err)
		}
		m.f.resetMutations()
		if err := m.reconcile(vms()...); err != nil {
			t.Fatalf("second run: %v", err)
		}
		m.f.requireMutationCount(t, 0)
		return m.f.requests()
	}
	if plain, got := count(0), count(101); got != plain {
		t.Errorf("converged run with a vmid made %d requests, without %d", got, plain)
	}
}

// --- VLANs ---

func TestGUIChangedVIDIsReverted(t *testing.T) {
	for _, group := range []string{"", "fabric"} {
		t.Run("group="+group, func(t *testing.T) {
			m := newVLANMatchFixture(t)
			groupID := 0
			if group != "" {
				groupID = m.groupID
			}
			id := m.seedVLAN("storage", 299, m.berlin, groupID, true)
			vlans := func() []*models.VLAN { return []*models.VLAN{testVLAN("storage", 200, "berlin-dc", group)} }

			if err := m.reconcile(vlans()...); err != nil {
				t.Fatalf("ReconcileVLANs() error = %v", err)
			}
			muts := m.f.requireMutationCount(t, 1)
			if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("/api/ipam/vlans/%d/", id) {
				t.Fatalf("expected one update of VLAN %d, got %+v", id, muts[0])
			}
			if got := utils.GetIDFromObject(m.vlan(id)["vid"]); got != 200 {
				t.Errorf("VID = %d, want 200", got)
			}
			if want := fmt.Sprintf("VLAN storage (ID: %d) has VID 299 in NetBox, not 200", id); !strings.Contains(m.log.String(), want) ||
				!strings.Contains(m.log.String(), "renamed in NetBox, reverted") {
				t.Errorf("log does not contain %q:\n%s", want, m.log.String())
			}
			secondRunIsQuiet(t, m.f, m.c, func() error { return m.reconcile(vlans()...) })
		})
	}
}

func TestVLANVIDChangedInYAMLWithoutRenameFromIsUpdated(t *testing.T) {
	m := newVLANMatchFixture(t)
	id := m.seedVLAN("storage", 201, m.berlin, 0, true)

	if err := m.reconcile(testVLAN("storage", 210, "berlin-dc", "")); err != nil {
		t.Fatalf("ReconcileVLANs() error = %v", err)
	}
	if got := len(m.f.objects("ipam", "vlans")); got != 1 || utils.GetIDFromObject(m.vlan(id)["vid"]) != 210 {
		t.Fatalf("expected VLAN %d at VID 210, got %d VLANs, VID %v", id, got, m.vlan(id)["vid"])
	}
}

func TestVLANSecondaryIdentityOfTwoVLANsStopsTheRun(t *testing.T) {
	m := newVLANMatchFixture(t)
	m.seedVLAN("storage", 201, m.berlin, 0, true)
	m.seedVLAN("storage", 202, m.berlin, 0, true)

	err := m.reconcile(testVLAN("storage", 210, "berlin-dc", ""))
	if err == nil || !strings.Contains(err.Error(), "name storage in site berlin-dc") {
		t.Fatalf("expected an error for two VLANs of one name, got %v", err)
	}
	m.f.requireMutationCount(t, 0)
}

// A VLAN of the name in another scope is another VLAN: the declared one is
// created, as before.
func TestVLANOfTheNameElsewhereIsNotTaken(t *testing.T) {
	m := newVLANMatchFixture(t)
	m.seedVLAN("storage", 201, m.munich, 0, true)
	m.seedVLAN("storage", 202, m.berlin, m.groupID, true)

	if err := m.reconcile(testVLAN("storage", 210, "berlin-dc", "")); err != nil {
		t.Fatalf("ReconcileVLANs() error = %v", err)
	}
	if got := len(m.f.objects("ipam", "vlans")); got != 3 {
		t.Fatalf("expected a new VLAN, got %d VLANs", got)
	}
}

func TestVLANPlanForAGUIVIDChangeIsAnUpdate(t *testing.T) {
	m := newVLANMatchFixture(t)
	id := m.seedVLAN("storage", 299, m.berlin, 0, true)
	m.c.SetDryRun(true)

	if err := m.reconcile(testVLAN("storage", 200, "berlin-dc", "")); err != nil {
		t.Fatalf("ReconcileVLANs() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	var changes []client.ChangeRecord
	for _, r := range m.c.Recorder().Changes() {
		if r.Endpoint == "vlans" {
			changes = append(changes, r)
		}
	}
	if len(changes) != 1 || changes[0].Action != client.ActionUpdate || changes[0].ID != id {
		t.Fatalf("plan = %+v, want one update of VLAN %d", changes, id)
	}
}

func TestVLANConvergedRunMakesNoExtraRequest(t *testing.T) {
	m := newVLANMatchFixture(t)
	vlans := func() []*models.VLAN {
		return []*models.VLAN{testVLAN("storage", 200, "berlin-dc", ""), testVLAN("mgmt", 100, "berlin-dc", "fabric")}
	}
	if err := m.reconcile(vlans()...); err != nil {
		t.Fatalf("first run: %v", err)
	}
	m.f.resetMutations()
	if err := m.reconcile(vlans()...); err != nil {
		t.Fatalf("second run: %v", err)
	}
	m.f.requireMutationCount(t, 0)
	// The managed VLANs, listed once, and each applied by its ID: no
	// lookup by VID or by name, which is what the fallbacks would ask.
	queries := m.f.listQueries("/api/ipam/vlans/")
	// The VLANs applied by ID are answered from the listing.
	if len(queries) != 1 || !strings.Contains(queries[0], "tag=") {
		t.Fatalf("VLAN list requests = %v, want the tag listing only", queries)
	}
	for _, q := range queries[1:] {
		if !strings.HasPrefix(q, "id=") {
			t.Errorf("VLAN looked up by %s", q)
		}
	}
}

// A run limited to sw-b (--device, a change-based sync) leaves sw-a, which
// the YAML moved from slot 10 to slot 12, to itself: sw-b, declared in slot
// 10, is created, and sw-a keeps its name.
func TestDeviceOutOfScopeKeepsItsObject(t *testing.T) {
	m := newMatchFixture(t)
	rackID := m.seedRack(t)
	a := m.seedDeviceWith("sw-a", inSlot(rackID))
	m.f.resetMutations()

	dr := NewDeviceReconciler(m.c)
	dr.SetOutOfScope([]*models.DeviceConfig{testDevice("sw-a", inRack("R01", 12))})
	if err := dr.ReconcileDevices([]*models.DeviceConfig{testDevice("sw-b", inRack("R01", 10))}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	if got := m.device(a)["name"]; got != "sw-a" {
		t.Errorf("the device out of scope was renamed to %v", got)
	}
	if got := len(m.f.objects("dcim", "devices")); got != 2 {
		t.Errorf("expected sw-b created next to sw-a, got %d devices", got)
	}
}
