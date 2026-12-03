// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"net/url"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// Work order 09: a cable is the unordered pair of its sides, each a set of
// typed terminations (object type + object ID).

func typedTerms(objectType string, id int) []interface{} {
	return []interface{}{map[string]interface{}{"object_type": objectType, "object_id": id}}
}

func endpointOn(device string, deviceID int, port, objectType string, id int) *CableEndpoint {
	return &CableEndpoint{DeviceName: device, PortName: port, ObjectType: objectType, ObjectID: id, DeviceID: deviceID}
}

// seedCable stores a cable and sets the cable reference on its ports, as
// NetBox does.
func seedCable(f *fakeNetBox, cable client.Object) client.Object {
	cable = f.seed("dcim", "cables", cable)
	f.mu.Lock()
	f.setCableRefLocked(cable, map[string]interface{}{"id": cable["id"]})
	f.mu.Unlock()
	return cable
}

func TestCableJoinsComparesTypedTerminations(t *testing.T) {
	cable := client.Object{
		"a_terminations": typedTerms("dcim.frontport", 10),
		"b_terminations": typedTerms("dcim.interface", 20),
	}
	tests := []struct {
		name string
		a, b *CableEndpoint
		want bool
	}{
		{"same typed ends", endpointOn("pp", 0, "1", "dcim.frontport", 10), endpointOn("sw", 0, "e0", "dcim.interface", 20), true},
		{"same typed ends reversed", endpointOn("sw", 0, "e0", "dcim.interface", 20), endpointOn("pp", 0, "1", "dcim.frontport", 10), true},
		{"interface with the front port's ID", endpointOn("srv", 0, "e0", "dcim.interface", 10), endpointOn("sw", 0, "e0", "dcim.interface", 20), false},
		{"rear port with the front port's ID", endpointOn("pp", 0, "R1", "dcim.rearport", 10), endpointOn("sw", 0, "e0", "dcim.interface", 20), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cableJoins(cable, tt.a, tt.b); got != tt.want {
				t.Errorf("cableJoins() = %v, want %v", got, tt.want)
			}
		})
	}

	// A side is a set: a cable with a second termination on one side is not
	// the declared one-to-one cable.
	multi := client.Object{
		"a_terminations": append(typedTerms("dcim.interface", 10), typedTerms("dcim.interface", 11)...),
		"b_terminations": typedTerms("dcim.interface", 20),
	}
	if cableJoins(multi, endpointOn("a", 0, "e0", "dcim.interface", 10), endpointOn("b", 0, "e0", "dcim.interface", 20)) {
		t.Error("cableJoins() matched a cable whose A side holds two terminations")
	}
}

// An interface and a front port with the same ID are different ends. A cable
// on front port 10 is neither the declared cable from interface 10 nor a
// cable that blocks it, whether the ports are read in bulk or one by one.
func TestReconcileCableInterfaceAndFrontPortWithSameIDDoNotMatch(t *testing.T) {
	for _, bulk := range []bool{true, false} {
		t.Run(fmt.Sprintf("bulk=%v", bulk), func(t *testing.T) {
			f, c := newFakeNetBox(t)
			f.seed("dcim", "interfaces", client.Object{"id": 10, "name": "eth0", "device": map[string]interface{}{"id": 1}})
			f.seed("dcim", "interfaces", client.Object{"id": 20, "name": "eth0", "device": map[string]interface{}{"id": 2}})
			f.seed("dcim", "interfaces", client.Object{"id": 30, "name": "eth9", "device": map[string]interface{}{"id": 2}})
			f.seed("dcim", "front-ports", client.Object{"id": 10, "name": "1", "device": map[string]interface{}{"id": 3}})
			// Front port 10 is cabled to interface 30: it shares only the ID
			// with interface 10 and nothing with interface 20.
			seedCable(f, client.Object{"id": 5, "tags": managedTags(c),
				"a_terminations": typedTerms("dcim.frontport", 10),
				"b_terminations": typedTerms("dcim.interface", 30)})
			f.resetMutations()

			devA, devB := 1, 2
			if !bulk {
				devA, devB = 0, 0
			}
			cr := NewCableReconciler(c)
			if bulk {
				cr.LoadCables([]int{1, 2})
			}
			if err := cr.ReconcileCable(endpointOn("srv-01", devA, "eth0", "dcim.interface", 10),
				endpointOn("sw-01", devB, "eth0", "dcim.interface", 20), nil); err != nil {
				t.Fatalf("ReconcileCable() error = %v", err)
			}

			muts := f.requireMutationCount(t, 1)
			if muts[0].method != "POST" || muts[0].path != "/api/dcim/cables/" {
				t.Fatalf("mutation = %s %s, want only the POST of the declared cable (cable 5 is on a front port)", muts[0].method, muts[0].path)
			}
			if len(f.objects("dcim", "cables")) != 2 {
				t.Errorf("the front port's cable was touched: %v", f.objects("dcim", "cables"))
			}
		})
	}
}

// The old comparison looked at object IDs only: a cable from front port 10 to
// interface 20 looked like the declared cable interface 10 <-> interface 20,
// so nothing was created. Compared by type, it is a different cable, and as
// it occupies interface 20 it is replaced.
func TestReconcileCableFrontPortCableIsNotTheInterfaceCable(t *testing.T) {
	f, c := newFakeNetBox(t)
	f.seed("dcim", "interfaces", client.Object{"id": 10, "name": "eth0", "device": map[string]interface{}{"id": 1}})
	f.seed("dcim", "interfaces", client.Object{"id": 20, "name": "eth0", "device": map[string]interface{}{"id": 2}})
	f.seed("dcim", "front-ports", client.Object{"id": 10, "name": "1", "device": map[string]interface{}{"id": 3}})
	seedCable(f, client.Object{"id": 5, "tags": managedTags(c),
		"a_terminations": typedTerms("dcim.frontport", 10),
		"b_terminations": typedTerms("dcim.interface", 20)})
	f.resetMutations()

	cr := NewCableReconciler(c)
	cr.LoadCables([]int{1, 2})
	if err := cr.ReconcileCable(endpointOn("srv-01", 1, "eth0", "dcim.interface", 10),
		endpointOn("sw-01", 2, "eth0", "dcim.interface", 20), nil); err != nil {
		t.Fatalf("ReconcileCable() error = %v", err)
	}
	muts := f.requireMutationCount(t, 2)
	if muts[0].method != "DELETE" || muts[0].path != "/api/dcim/cables/5/" {
		t.Errorf("first mutation = %s %s, want DELETE of cable 5 that occupies interface 20", muts[0].method, muts[0].path)
	}
	if muts[1].method != "POST" {
		t.Errorf("second mutation = %s %s, want the POST of interface 10 <-> interface 20", muts[1].method, muts[1].path)
	}
}

// A blocking cable is deleted only when it is found on the declared port's
// typed termination: a cable on rear port 20 does not block interface 20,
// one on interface 20 does.
func TestReconcileCableReplacesBlockingCableOnlyWhenTypedEndsMatch(t *testing.T) {
	f, c := newFakeNetBox(t)
	f.seed("dcim", "interfaces", client.Object{"id": 10, "name": "eth0", "device": map[string]interface{}{"id": 1}})
	f.seed("dcim", "interfaces", client.Object{"id": 20, "name": "eth0", "device": map[string]interface{}{"id": 2}})
	f.seed("dcim", "interfaces", client.Object{"id": 30, "name": "eth9", "device": map[string]interface{}{"id": 2}})
	f.seed("dcim", "rear-ports", client.Object{"id": 20, "name": "R1", "device": map[string]interface{}{"id": 2}})
	f.seed("dcim", "rear-ports", client.Object{"id": 40, "name": "R1", "device": map[string]interface{}{"id": 4}})
	// Cable 6 joins rear port 20 (same ID as interface 20) to rear port 40.
	seedCable(f, client.Object{"id": 6, "tags": managedTags(c),
		"a_terminations": typedTerms("dcim.rearport", 20),
		"b_terminations": typedTerms("dcim.rearport", 40)})
	f.resetMutations()

	cr := NewCableReconciler(c)
	cr.LoadCables([]int{1, 2})
	if err := cr.ReconcileCable(endpointOn("srv-01", 1, "eth0", "dcim.interface", 10),
		endpointOn("sw-01", 2, "eth0", "dcim.interface", 20), nil); err != nil {
		t.Fatalf("ReconcileCable() error = %v", err)
	}
	muts := f.requireMutationCount(t, 1)
	if muts[0].method != "POST" {
		t.Fatalf("mutation = %s %s, want only the POST: the rear port's cable does not block interface 20", muts[0].method, muts[0].path)
	}

	// Now interface 20 carries a cable to interface 30: that one blocks.
	f2, c2 := newFakeNetBox(t)
	f2.seed("dcim", "interfaces", client.Object{"id": 10, "name": "eth0", "device": map[string]interface{}{"id": 1}})
	f2.seed("dcim", "interfaces", client.Object{"id": 20, "name": "eth0", "device": map[string]interface{}{"id": 2}})
	f2.seed("dcim", "interfaces", client.Object{"id": 30, "name": "eth9", "device": map[string]interface{}{"id": 2}})
	seedCable(f2, client.Object{"id": 7, "tags": managedTags(c2),
		"a_terminations": typedTerms("dcim.interface", 20),
		"b_terminations": typedTerms("dcim.interface", 30)})
	f2.resetMutations()

	cr2 := NewCableReconciler(c2)
	cr2.LoadCables([]int{1, 2})
	if err := cr2.ReconcileCable(endpointOn("srv-01", 1, "eth0", "dcim.interface", 10),
		endpointOn("sw-01", 2, "eth0", "dcim.interface", 20), nil); err != nil {
		t.Fatalf("ReconcileCable() error = %v", err)
	}
	muts = f2.requireMutationCount(t, 2)
	if muts[0].method != "DELETE" || muts[0].path != "/api/dcim/cables/7/" {
		t.Errorf("first mutation = %s %s, want DELETE /api/dcim/cables/7/", muts[0].method, muts[0].path)
	}
	if muts[1].method != "POST" {
		t.Errorf("second mutation = %s %s, want POST", muts[1].method, muts[1].path)
	}
}

// A cable between two ports that already is as declared is left alone on the
// next run, here between an interface and a front port that share an ID.
func TestReconcileCableCorrectCableSecondRunChangesNothing(t *testing.T) {
	f, c := newFakeNetBox(t)
	f.seed("dcim", "interfaces", client.Object{"id": 7, "name": "eth0", "device": map[string]interface{}{"id": 1}})
	f.seed("dcim", "front-ports", client.Object{"id": 7, "name": "1", "device": map[string]interface{}{"id": 2}})
	link := &models.LinkConfig{CableType: "cat6a", Color: "blue", Length: 2, LengthUnit: "m"}
	a := endpointOn("srv-01", 1, "eth0", "dcim.interface", 7)
	b := endpointOn("pp-01", 2, "1", "dcim.frontport", 7)

	first := NewCableReconciler(c)
	first.LoadCables([]int{1, 2})
	if err := first.ReconcileCable(a, b, link); err != nil {
		t.Fatalf("first ReconcileCable() error = %v", err)
	}
	f.requireMutationCount(t, 1)

	for _, ends := range [][2]*CableEndpoint{{a, b}, {b, a}} {
		f.resetMutations()
		next := NewCableReconciler(c)
		next.LoadCables([]int{1, 2})
		if err := next.ReconcileCable(ends[0], ends[1], link); err != nil {
			t.Fatalf("second ReconcileCable() error = %v", err)
		}
		f.requireMutationCount(t, 0)
	}
}

// A converged run reads the cables of its devices in one listing per chunk
// of devices: no cable is read by ID and no port is read for its cable.
func TestReconcileDevicesConvergedRunReadsCablesInBulk(t *testing.T) {
	f, c := newFakeNetBox(t)
	seedDeviceFoundation(t, f, c)

	const pairs = 30
	var devices []*models.DeviceConfig
	for i := 0; i < pairs; i++ {
		a, b := fmt.Sprintf("srv-%02d", i), fmt.Sprintf("sw-%02d", i)
		devices = append(devices,
			testDevice(a, withInterfaces(testInterface("eth0", "1000base-t", linkedTo(b, "eth0", "cat6")))),
			testDevice(b, withInterfaces(testInterface("eth0", "1000base-t", linkedTo(a, "eth0", "cat6")))),
		)
	}
	if err := NewDeviceReconciler(c).ReconcileDevices(devices); err != nil {
		t.Fatalf("first ReconcileDevices() error = %v", err)
	}
	if n := len(f.objects("dcim", "cables")); n != pairs {
		t.Fatalf("expected %d cables after the first run, got %d", pairs, n)
	}

	f.resetMutations()
	if err := NewDeviceReconciler(c).ReconcileDevices(devices); err != nil {
		t.Fatalf("second ReconcileDevices() error = %v", err)
	}
	f.requireMutationCount(t, 0)

	if n := f.getCount("dcim", "cables"); n != 0 {
		t.Errorf("a converged run read %d cables by ID, want 0", n)
	}
	queries := f.listQueries("/api/dcim/cables/")
	// 60 devices, 50 per listing.
	if len(queries) != 2 {
		t.Errorf("cables were listed %d times for %d devices, want 2 (one per 50 devices): %v", len(queries), 2*pairs, queries)
	}
	for _, q := range queries {
		v, _ := url.ParseQuery(q)
		if len(v["device_id"]) == 0 {
			t.Errorf("cable listing %q is not by device", q)
		}
		for _, perPort := range []string{"interface_id", "frontport_id", "rearport_id", "termination_a_id", "termination_b_id"} {
			if v.Has(perPort) {
				t.Errorf("cable listing %q reads one port", q)
			}
		}
	}
	for _, path := range []string{"/api/dcim/interfaces/", "/api/dcim/front-ports/", "/api/dcim/rear-ports/"} {
		for _, q := range f.listQueries(path) {
			if v, _ := url.ParseQuery(q); v.Has("id") {
				t.Errorf("a converged run read a port by ID for its cable: %s?%s", path, q)
			}
		}
	}
}
