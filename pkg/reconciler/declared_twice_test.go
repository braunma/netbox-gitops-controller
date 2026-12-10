// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// 15e A3: two declarations of one kind with one key stop the run before any
// write, naming both and their files, for every kind on the driver: before,
// the second silently overwrote the first.
func TestOneKeyDeclaredTwiceStopsTheRun(t *testing.T) {
	f, c := newFakeNetBox(t)
	seedDeviceFoundation(t, f, c)
	first, second := testDevice("sw-01"), testDevice("sw-01")
	first.Serial, second.Serial = "A", "B"
	vlans := []*models.VLAN{{Name: "a", VID: 10, SiteSlug: testSiteSlug}, {Name: "b", VID: 10, SiteSlug: testSiteSlug}}
	files := map[any]string{first: "devices/a.yaml", second: "devices/b.yaml", vlans[0]: "vlans/a.yaml", vlans[1]: "vlans/b.yaml"}
	c.SetOrigin(func(obj any) string { return files[obj] })

	f.resetMutations()
	err := NewDeviceReconciler(c).ReconcileDevices([]*models.DeviceConfig{first, second})
	if err == nil || !strings.Contains(err.Error(), "devices/a.yaml") || !strings.Contains(err.Error(), "devices/b.yaml") {
		t.Fatalf("error = %v, want one naming both declarations of sw-01 and their files", err)
	}
	f.requireMutationCount(t, 0)

	err = NewNetworkReconciler(c).ReconcileVLANs(vlans)
	if err == nil || !strings.Contains(err.Error(), "vlans/a.yaml") || !strings.Contains(err.Error(), "vlans/b.yaml") {
		t.Fatalf("error = %v, want one naming both declarations of VID 10 and their files", err)
	}
	f.requireMutationCount(t, 0)
}

// 15e A4: a rename_from naming a key another declaration of the kind
// declares (two devices that swap names) stops the run before any write:
// before, each kept its object and the two swapped their attributes.
func TestSwapThroughRenameFromStopsTheRun(t *testing.T) {
	f, c := newFakeNetBox(t)
	seedDeviceFoundation(t, f, c)
	a, b := testDevice("sw-a"), testDevice("sw-b")
	a.Serial, b.Serial = "A", "B"
	if err := NewDeviceReconciler(c).ReconcileDevices([]*models.DeviceConfig{a, b}); err != nil {
		t.Fatal(err)
	}
	a.Name, a.RenameFrom = "sw-b", "sw-a"
	b.Name, b.RenameFrom = "sw-a", "sw-b"
	f.resetMutations()
	err := NewDeviceReconciler(c).ReconcileDevices([]*models.DeviceConfig{a, b})
	if err == nil || !strings.Contains(err.Error(), "swap names") {
		t.Fatalf("error = %v, want the swap refused", err)
	}
	f.requireMutationCount(t, 0)
}
