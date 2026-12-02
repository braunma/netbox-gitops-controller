// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// matchFixture is a NetBox with the device foundation of seedDeviceFoundation
// and a second site, "old".
type matchFixture struct {
	f              *fakeNetBox
	c              *client.NetBoxClient
	siteID, oldID  int
	roleID, typeID int
	log            *bytes.Buffer
}

func newMatchFixture(t *testing.T) *matchFixture {
	t.Helper()
	// The client's logger writes where the default output was when it was
	// made.
	log := &bytes.Buffer{}
	previous := utils.DefaultOutput()
	utils.SetDefaultOutput(log)
	t.Cleanup(func() { utils.SetDefaultOutput(previous) })

	f, c := newFakeNetBox(t)
	old := f.seed("dcim", "sites", client.Object{"name": "Old", "slug": "old"})
	siteID, roleID, typeID := seedDeviceFoundation(t, f, c)
	return &matchFixture{f: f, c: c, siteID: siteID, oldID: utils.GetIDFromObject(old), roleID: roleID, typeID: typeID, log: log}
}

// seedDevice puts a device into NetBox at a site, rendered as NetBox
// renders a device's site, and returns its ID.
func (m *matchFixture) seedDevice(name string, siteID int, managed bool) int {
	slug := "berlin-dc"
	if siteID == m.oldID {
		slug = "old"
	}
	tags := []interface{}{}
	if managed {
		tags = append(tags, map[string]interface{}{"id": m.c.ManagedTagID(), "slug": constants.ManagedTagSlug})
	}
	dev := m.f.seed("dcim", "devices", client.Object{
		"name": name, "site": map[string]interface{}{"id": siteID, "slug": slug},
		"role": m.roleID, "device_type": m.typeID, "status": "active", "tags": tags,
	})
	return utils.GetIDFromObject(dev)
}

func (m *matchFixture) device(id int) client.Object {
	for _, d := range m.f.objects("dcim", "devices") {
		if utils.GetIDFromObject(d) == id {
			return d
		}
	}
	return nil
}

func (m *matchFixture) reconcile(t *testing.T, devices ...*models.DeviceConfig) error {
	t.Helper()
	return NewDeviceReconciler(m.c).ReconcileDevices(devices)
}

// 1. Two managed devices of one name: the YAML's device could be either, so
// the run stops before it writes and names both.
func TestMatchTwoManagedDevicesOfOneNameStopTheRun(t *testing.T) {
	m := newMatchFixture(t)
	a := m.seedDevice("sw-01", m.siteID, true)
	b := m.seedDevice("sw-01", m.oldID, true)
	c := m.seedDevice("sw-02", m.siteID, true)
	d := m.seedDevice("sw-02", m.oldID, true)

	err := m.reconcile(t, testDevice("sw-03"), testDevice("sw-01"), testDevice("sw-02"))
	if err == nil {
		t.Fatal("expected an error for the duplicate devices")
	}
	m.f.requireMutationCount(t, 0)
	msg := err.Error()
	for _, want := range []string{
		fmt.Sprintf("sw-01 (ID %d, site berlin-dc)", a), fmt.Sprintf("sw-01 (ID %d, site old)", b),
		fmt.Sprintf("sw-02 (ID %d, site berlin-dc)", c), fmt.Sprintf("sw-02 (ID %d, site old)", d),
		"remove the " + constants.ManagedTagSlug + " tag",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error does not name %q:\n%s", want, msg)
		}
	}
}

// 2. A device NetBox holds at the declared site without the managed tag is
// found by the fallback and adopted, not created a second time.
func TestMatchAdoptsUntaggedDeviceAtDeclaredSite(t *testing.T) {
	m := newMatchFixture(t)
	id := m.seedDevice("sw-01", m.siteID, false)

	if err := m.reconcile(t, testDevice("sw-01")); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	if got := len(m.f.objects("dcim", "devices")); got != 1 {
		t.Fatalf("expected the device to be adopted, got %d devices", got)
	}
	if !m.c.HasManagedTag(m.device(id)) {
		t.Errorf("the adopted device is not tagged %s: %v", constants.ManagedTagSlug, m.device(id)["tags"])
	}
}

// 3. An untagged device of the same name at another site may be unrelated:
// it is left alone and the declared device is created.
func TestMatchLeavesUntaggedDeviceAtOtherSite(t *testing.T) {
	m := newMatchFixture(t)
	id := m.seedDevice("sw-01", m.oldID, false)

	if err := m.reconcile(t, testDevice("sw-01")); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	if got := len(m.f.objects("dcim", "devices")); got != 2 {
		t.Fatalf("expected a new device next to the untagged one, got %d devices", got)
	}
	for _, mut := range m.f.mutationLog() {
		if mut.path == fmt.Sprintf("/api/dcim/devices/%d/", id) {
			t.Errorf("the untagged device was written to: %+v", mut)
		}
	}
}

// 4. rename_from: the managed device under the old name is renamed.
func TestMatchRenameFrom(t *testing.T) {
	m := newMatchFixture(t)
	id := m.seedDevice("sw-old", m.siteID, true)

	dev := testDevice("sw-01")
	dev.RenameFrom = "sw-old"
	if err := m.reconcile(t, dev); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	stored := m.f.objects("dcim", "devices")
	if len(stored) != 1 {
		t.Fatalf("expected the device to be renamed, got %d devices", len(stored))
	}
	if got := m.device(id)["name"]; got != "sw-01" {
		t.Errorf("device name = %v, want sw-01", got)
	}
}

// 5. rename_from and a new site in one run: one update does both.
func TestMatchRenameFromAndSiteMoveInOneRun(t *testing.T) {
	m := newMatchFixture(t)
	id := m.seedDevice("sw-old", m.oldID, true)

	dev := testDevice("sw-01")
	dev.RenameFrom = "sw-old"
	if err := m.reconcile(t, dev); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("/api/dcim/devices/%d/", id) {
		t.Fatalf("expected one update of device %d, got %+v", id, muts[0])
	}
	got := m.device(id)
	if got["name"] != "sw-01" || utils.GetIDFromObject(got["site"]) != m.siteID {
		t.Errorf("device = name %v, site %v; want sw-01 at %d", got["name"], got["site"], m.siteID)
	}
}

// 6. rename_from while managed devices exist under both names: the one under
// the new name is the device, the old one is not touched.
func TestMatchRenameFromWithBothNamesManaged(t *testing.T) {
	m := newMatchFixture(t)
	oldID := m.seedDevice("sw-old", m.siteID, true)
	newID := m.seedDevice("sw-01", m.oldID, true)

	dev := testDevice("sw-01")
	dev.RenameFrom = "sw-old"
	if err := m.reconcile(t, dev); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	if got := m.device(oldID)["name"]; got != "sw-old" {
		t.Errorf("the device under the old name was renamed to %v", got)
	}
	if got := utils.GetIDFromObject(m.device(newID)["site"]); got != m.siteID {
		t.Errorf("the device under the new name is at site %d, want %d", got, m.siteID)
	}
	for _, mut := range m.f.mutationLog() {
		if mut.path == fmt.Sprintf("/api/dcim/devices/%d/", oldID) {
			t.Errorf("the device under the old name was written to: %+v", mut)
		}
	}
	if !strings.Contains(m.log.String(), "managed devices exist under both names") {
		t.Errorf("no warning about the two names:\n%s", m.log.String())
	}
}

// Done when, item 7: rename_from naming a device NetBox holds only without the managed tag:
// renaming it could take something unrelated, and creating the device under
// its new name would leave two objects for one device. The run stops before
// the device phase writes.
func TestMatchRenameFromUnmanagedDeviceStopsTheRun(t *testing.T) {
	m := newMatchFixture(t)
	id := m.seedDevice("sw-old", m.oldID, false)

	dev := testDevice("sw-01")
	dev.RenameFrom = "sw-old"
	err := m.reconcile(t, testDevice("sw-02"), dev)
	if err == nil {
		t.Fatal("expected an error for a rename_from onto an unmanaged device")
	}
	m.f.requireMutationCount(t, 0)
	for _, want := range []string{
		"rename_from sw-old matches an object that is not managed by this tool",
		fmt.Sprintf("sw-old (ID %d, site old)", id),
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
	if got := len(m.f.objects("dcim", "devices")); got != 1 {
		t.Errorf("expected only the untagged device, got %d devices", got)
	}
}

// 7. A second run over what the first one made changes nothing.
func TestMatchSecondRunRecordsNoChanges(t *testing.T) {
	m := newMatchFixture(t)
	m.seedDevice("sw-old", m.oldID, true)
	m.seedDevice("sw-02", m.siteID, false)

	devices := func() []*models.DeviceConfig {
		renamed := testDevice("sw-01")
		renamed.RenameFrom = "sw-old"
		return []*models.DeviceConfig{renamed, testDevice("sw-02"), testDevice("sw-03")}
	}
	if err := m.reconcile(t, devices()...); err != nil {
		t.Fatalf("first ReconcileDevices() error = %v", err)
	}

	m.f.resetMutations()
	before := len(m.c.Recorder().Records())
	if err := m.reconcile(t, devices()...); err != nil {
		t.Fatalf("second ReconcileDevices() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	for _, r := range m.c.Recorder().Records()[before:] {
		if r.Action != client.ActionUnchanged {
			t.Errorf("second run recorded %s %s %s", r.Action, r.Endpoint, r.Object)
		}
	}
	if got := len(m.f.objects("dcim", "devices")); got != 3 {
		t.Errorf("expected 3 devices, got %d", got)
	}
}

// 8. A run over fewer devices than devicePreloadMinimum, which lists no
// device in full, still finds a managed device at another site.
func TestMatchSmallRunFindsMovedDevice(t *testing.T) {
	m := newMatchFixture(t)
	id := m.seedDevice("sw-01", m.oldID, true)

	if err := m.reconcile(t, testDevice("sw-01")); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	stored := m.f.objects("dcim", "devices")
	if len(stored) != 1 || utils.GetIDFromObject(stored[0]) != id {
		t.Fatalf("expected device %d to be moved, got %v", id, stored)
	}
	if got := utils.GetIDFromObject(stored[0]["site"]); got != m.siteID {
		t.Errorf("device site = %d, want %d", got, m.siteID)
	}
}

// A converged run large enough to list every device looks none of them up
// one by one: the matched devices are found in the listing by their ID.
func TestMatchLargeConvergedRunListsDevicesOnly(t *testing.T) {
	m := newMatchFixture(t)
	var devices []*models.DeviceConfig
	for i := 0; i < devicePreloadMinimum; i++ {
		devices = append(devices, testDevice(fmt.Sprintf("sw-%02d", i)))
	}
	if err := m.reconcile(t, devices...); err != nil {
		t.Fatalf("first ReconcileDevices() error = %v", err)
	}

	m.f.resetMutations()
	if err := m.reconcile(t, devices...); err != nil {
		t.Fatalf("second ReconcileDevices() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	// Every device, once: the managed ones are taken from that listing.
	if got := m.f.listCount("/api/dcim/devices/"); got != 1 {
		t.Errorf("device list requests = %d, want 1", got)
	}
}

// 9. A managed device the YAML does not declare is named only by a run over
// every declared device, and never deleted.
func TestMatchReportsUndeclaredDevicesOnlyWhenAsked(t *testing.T) {
	for _, report := range []bool{false, true} {
		t.Run(fmt.Sprintf("report=%v", report), func(t *testing.T) {
			m := newMatchFixture(t)
			id := m.seedDevice("sw-gone", m.siteID, true)

			dr := NewDeviceReconciler(m.c)
			dr.ReportUndeclared(report)
			if err := dr.ReconcileDevices([]*models.DeviceConfig{testDevice("sw-01")}); err != nil {
				t.Fatalf("ReconcileDevices() error = %v", err)
			}
			named := strings.Contains(m.log.String(), fmt.Sprintf("sw-gone (ID %d, site berlin-dc)", id))
			if named != report {
				t.Errorf("undeclared device named = %v, want %v:\n%s", named, report, m.log.String())
			}
			for _, mut := range m.f.mutationLog() {
				if mut.method == "DELETE" {
					t.Errorf("a device was deleted: %+v", mut)
				}
			}
			if m.device(id) == nil {
				t.Error("the undeclared device is gone")
			}
		})
	}
}

// A dry run plans what the apply does: the same match, nothing written.
func TestMatchDryRunPlansTheRename(t *testing.T) {
	m := newMatchFixture(t)
	id := m.seedDevice("sw-old", m.oldID, true)
	m.c.SetDryRun(true)

	dev := testDevice("sw-01")
	dev.RenameFrom = "sw-old"
	if err := m.reconcile(t, dev); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	var changes []client.ChangeRecord
	for _, r := range m.c.Recorder().Changes() {
		if r.Endpoint == "devices" {
			changes = append(changes, r)
		}
	}
	if len(changes) != 1 || changes[0].Action != client.ActionUpdate || changes[0].ID != id || changes[0].Object != "name=sw-01" {
		t.Fatalf("plan = %+v, want one update of device %d", changes, id)
	}
}

// The console names a device matched by ID by its name, as the plan does.
func TestMatchUpdateLogNamesTheDevice(t *testing.T) {
	m := newMatchFixture(t)
	id := m.seedDevice("sw-01", m.oldID, true)

	if err := m.reconcile(t, testDevice("sw-01")); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	if want := fmt.Sprintf("Updating devices (ID: %d): name=sw-01", id); !strings.Contains(m.log.String(), want) {
		t.Errorf("log does not contain %q:\n%s", want, m.log.String())
	}
	if strings.Contains(m.log.String(), fmt.Sprintf("id=%d", id)) {
		t.Errorf("log names the device by its ID:\n%s", m.log.String())
	}
}
