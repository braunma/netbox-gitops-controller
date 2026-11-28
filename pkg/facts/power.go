// SPDX-License-Identifier: Apache-2.0

package facts

import (
	"fmt"
	"sort"
)

// Power port fields a scan may write. They are the only fields outside the
// device's custom fields a scan ever touches, and only on a device whose YAML
// declares no `power:` block.
const (
	FieldMaximumDraw   = "maximum_draw"
	FieldAllocatedDraw = "allocated_draw"
)

// PowerReport is what a power draw write did to one device.
type PowerReport struct {
	// Ports is the number of power ports the device has in NetBox.
	Ports int
	// Changes lists each field written, as "<port> <field>", sorted.
	Changes []Change
	// Refused names the ports left alone because the result would put the
	// allocated draw above the maximum, which NetBox refuses.
	Refused []string
}

// WritePowerDraw sets maximum_draw and allocated_draw on every power port of
// the device. A value of 0 means "not derived" and leaves that field alone.
// In a dry run it reports what it would change and writes nothing.
//
// The caller decides whether the scan owns the fields: a device whose YAML
// declares `power:` must not be passed here, because the sync owns them
// there and would write the YAML values back.
func (w *Writer) WritePowerDraw(deviceID int, maximum, allocated int) (PowerReport, error) {
	var report PowerReport
	if deviceID <= 0 || (maximum <= 0 && allocated <= 0) {
		return report, nil
	}

	ports, err := w.api.Filter("dcim", "power-ports", map[string]interface{}{"device_id": deviceID})
	if err != nil {
		return report, fmt.Errorf("listing power ports: %w", err)
	}
	report.Ports = len(ports)
	sort.Slice(ports, func(i, j int) bool { return name(ports[i]) < name(ports[j]) })

	for _, port := range ports {
		portName := name(port)
		curMax, _ := number(port[FieldMaximumDraw])
		curAlloc, _ := number(port[FieldAllocatedDraw])

		newMax, newAlloc := int(curMax), int(curAlloc)
		if maximum > 0 {
			newMax = maximum
		}
		if allocated > 0 {
			newAlloc = allocated
		}
		if newMax > 0 && newAlloc > newMax {
			report.Refused = append(report.Refused, portName)
			continue
		}

		payload := map[string]interface{}{}
		var changes []Change
		if newMax != int(curMax) {
			payload[FieldMaximumDraw] = newMax
			changes = append(changes, Change{Field: portName + " " + FieldMaximumDraw, Old: port[FieldMaximumDraw], New: newMax})
		}
		if newAlloc != int(curAlloc) {
			payload[FieldAllocatedDraw] = newAlloc
			changes = append(changes, Change{Field: portName + " " + FieldAllocatedDraw, Old: port[FieldAllocatedDraw], New: newAlloc})
		}
		if len(payload) == 0 {
			continue
		}
		if !w.api.IsDryRun() {
			id, ok := objectID(port)
			if !ok {
				return report, fmt.Errorf("power port %s: NetBox returned it without an id", portName)
			}
			if err := w.api.Update("dcim", "power-ports", id, payload); err != nil {
				return report, fmt.Errorf("power port %s: writing the draw: %w", portName, err)
			}
		}
		report.Changes = append(report.Changes, changes...)
	}
	return report, nil
}

func name(obj map[string]interface{}) string {
	n, _ := obj["name"].(string)
	return n
}
