// SPDX-License-Identifier: Apache-2.0

package facts

import (
	"reflect"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
)

// powerAPI holds the power ports of one device and records every write.
type powerAPI struct {
	ports   []client.Object
	dryRun  bool
	updates []map[string]interface{}
}

func (f *powerAPI) Filter(app, endpoint string, filters map[string]interface{}) ([]client.Object, error) {
	if endpoint != "power-ports" || filters["device_id"] != 7 {
		return nil, nil
	}
	return f.ports, nil
}

func (f *powerAPI) Update(app, endpoint string, id int, data map[string]interface{}) error {
	f.updates = append(f.updates, map[string]interface{}{"endpoint": app + "/" + endpoint, "id": id, "data": data})
	return nil
}

func (f *powerAPI) IsDryRun() bool { return f.dryRun }

func port(id int, name string, maximum, allocated interface{}) client.Object {
	return client.Object{"id": float64(id), "name": name, "maximum_draw": maximum, "allocated_draw": allocated}
}

func TestWritePowerDrawSendsOnlyWhatDiffers(t *testing.T) {
	api := &powerAPI{ports: []client.Object{
		port(12, "PSU2", nil, nil),
		port(11, "PSU1", float64(1400), float64(500)),
	}}
	w := NewWriter(api, nil, "hw_")

	report, err := w.WritePowerDraw(7, 1400, 660)
	if err != nil {
		t.Fatal(err)
	}
	want := []map[string]interface{}{
		{"endpoint": "dcim/power-ports", "id": 11, "data": map[string]interface{}{"allocated_draw": 660}},
		{"endpoint": "dcim/power-ports", "id": 12, "data": map[string]interface{}{"maximum_draw": 1400, "allocated_draw": 660}},
	}
	if !reflect.DeepEqual(api.updates, want) {
		t.Errorf("updates = %v\nwant      %v", api.updates, want)
	}
	if report.Ports != 2 || len(report.Changes) != 3 {
		t.Errorf("report = %+v; want 2 ports and 3 changes", report)
	}

	// Unchanged input writes nothing.
	api.ports = []client.Object{port(11, "PSU1", float64(1400), float64(660))}
	api.updates = nil
	if report, _ := w.WritePowerDraw(7, 1400, 660); len(api.updates) != 0 || len(report.Changes) != 0 {
		t.Errorf("an unchanged port was written: %v", api.updates)
	}
}

func TestWritePowerDrawKeepsWhatWasNotDerived(t *testing.T) {
	api := &powerAPI{ports: []client.Object{port(11, "PSU1", float64(1100), nil)}}
	w := NewWriter(api, nil, "hw_")

	// No PSU rating read: the maximum NetBox holds stays.
	if _, err := w.WritePowerDraw(7, 0, 450); err != nil {
		t.Fatal(err)
	}
	want := map[string]interface{}{"allocated_draw": 450}
	if len(api.updates) != 1 || !reflect.DeepEqual(api.updates[0]["data"], want) {
		t.Errorf("updates = %v; want only %v", api.updates, want)
	}

	// An allocated draw above the maximum NetBox holds is refused, not sent.
	api.updates = nil
	report, _ := w.WritePowerDraw(7, 0, 1500)
	if len(api.updates) != 0 || !reflect.DeepEqual(report.Refused, []string{"PSU1"}) {
		t.Errorf("updates = %v, refused = %v; want nothing sent and PSU1 refused", api.updates, report.Refused)
	}
}

func TestWritePowerDrawDryRun(t *testing.T) {
	api := &powerAPI{dryRun: true, ports: []client.Object{port(11, "PSU1", nil, nil)}}
	report, err := NewWriter(api, nil, "hw_").WritePowerDraw(7, 1400, 660)
	if err != nil {
		t.Fatal(err)
	}
	if len(api.updates) != 0 || len(report.Changes) != 2 {
		t.Errorf("dry run: updates = %v, changes = %v; want none sent and two reported", api.updates, report.Changes)
	}
}
