// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

func moduleWrites(f *fakeNetBox) []recordedRequest {
	var out []recordedRequest
	for _, m := range f.mutations {
		if len(m.path) >= len("/api/dcim/modules/") && m.path[:len("/api/dcim/modules/")] == "/api/dcim/modules/" {
			out = append(out, m)
		}
	}
	return out
}

// TestNewModuleAdoptsItsPorts covers a-01: a module installed into an empty
// bay adopts a port of its name that exists already, instead of NetBox
// refusing the module because of it.
func TestNewModuleAdoptsItsPorts(t *testing.T) {
	f, c := newFakeNetBox(t)
	c.Cache().Register("module_types", 5, "scn-nic-2p")
	f.seed("dcim", "module-bays", client.Object{"id": 30, "name": "OCP-1", "device": map[string]interface{}{"id": 1}})

	dr := NewDeviceReconciler(c)
	dev := &models.DeviceConfig{Name: "srv01", Modules: []models.ModuleConfig{{Name: "OCP-1", ModuleTypeSlug: "scn-nic-2p"}}}
	if err := dr.reconcileModules(1, dev); err != nil {
		t.Fatal(err)
	}
	w := moduleWrites(f)
	if len(w) != 1 || w[0].method != "POST" || w[0].body["adopt_components"] != true {
		t.Fatalf("want one POST with adopt_components, got %+v", w)
	}
}

// TestModuleTypeChangeReinstalls covers a-04: a module whose type changes is
// removed and installed again, so its ports are those of the new type.
func TestModuleTypeChangeReinstalls(t *testing.T) {
	f, c := newFakeNetBox(t)
	c.Cache().Register("module_types", 5, "scn-nic-2p")
	c.Cache().Register("module_types", 6, "ocp-25g-2p")
	f.seed("dcim", "module-bays", client.Object{"id": 30, "name": "OCP-1", "device": map[string]interface{}{"id": 1}})
	f.seed("dcim", "modules", client.Object{"id": 179, "device": map[string]interface{}{"id": 1},
		"module_bay": map[string]interface{}{"id": 30}, "module_type": map[string]interface{}{"id": 5}, "status": "active"})
	// A port of the old module with the sync's cable: the cable goes first,
	// or it would stay with one end on the switch.
	f.seed("dcim", "cables", client.Object{"id": 500, "tags": managedTags(c)})
	f.seed("dcim", "power-ports", client.Object{"id": 40, "name": "PSU1", "module": map[string]interface{}{"id": 179},
		"device": map[string]interface{}{"id": 1}, "cable": map[string]interface{}{"id": 500}})

	dr := NewDeviceReconciler(c)
	dev := &models.DeviceConfig{Name: "srv01", Modules: []models.ModuleConfig{{Name: "OCP-1", ModuleTypeSlug: "ocp-25g-2p"}}}
	if err := dr.reconcileModules(1, dev); err != nil {
		t.Fatal(err)
	}
	cableGone := -1
	for i, m := range f.mutations {
		if m.method == "DELETE" && m.path == "/api/dcim/cables/500/" {
			cableGone = i
		}
		if m.method == "DELETE" && m.path == "/api/dcim/modules/179/" && (cableGone < 0 || cableGone > i) {
			t.Fatalf("module removed before its cable: %+v", f.mutations)
		}
	}
	if cableGone < 0 {
		t.Fatalf("cable 500 not deleted: %+v", f.mutations)
	}
	w := moduleWrites(f)
	if len(w) != 2 || w[0].method != "DELETE" || w[0].path != "/api/dcim/modules/179/" || w[1].method != "POST" {
		t.Fatalf("want DELETE of 179 then POST, got %+v", w)
	}

	// The same type again is an update in place, not a reinstall.
	f.resetMutations()
	dev.Modules[0].ModuleTypeSlug = "ocp-25g-2p"
	if err := NewDeviceReconciler(c).reconcileModules(1, dev); err != nil {
		t.Fatal(err)
	}
	for _, m := range moduleWrites(f) {
		if m.method != "PATCH" {
			t.Fatalf("second run: want no reinstall, got %s %s", m.method, m.path)
		}
	}
}
