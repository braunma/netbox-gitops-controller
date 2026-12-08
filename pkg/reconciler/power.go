// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// Power port fields the sync manages. Nothing else on a power port is written:
// the ports themselves come from the device type, and their cables are not
// modelled yet.
const (
	fieldMaximumDraw   = "maximum_draw"
	fieldAllocatedDraw = "allocated_draw"
)

// reconcilePowerPorts gives a device the power ports of its device type and
// sets their draw.
//
// NetBox copies a device type's power port templates only when it creates a
// device, so PSUs added to a device type later would never reach the devices
// that already exist. A template port the device lacks is therefore created
// here, as device bays are. Ports are never deleted.
//
// Where the device declares `power:`, the YAML owns the fields it sets and
// every power port of the device gets them. Where it does not, a port whose
// draw NetBox holds no value for is filled from the device type's template.
// That fills in a value added to a device type after its devices were
// created. A value already there is left alone: it was set by `scan`,
// by hand, or by an earlier template, and the YAML does not claim it.
func (dr *DeviceReconciler) reconcilePowerPorts(deviceID int, device *models.DeviceConfig) error {
	templates := dr.powerPortTemplates(device)
	// A power block with only feeds sets no draw: that is cabling, done by
	// reconcileFeedCables.
	if !device.Power.DeclaresDraw() && len(templates) == 0 {
		return nil
	}

	ports, err := dr.componentsOf("power-ports", deviceID)
	if err != nil {
		return fmt.Errorf("failed to list power ports: %w", err)
	}
	if err := dr.createMissingPowerPorts(deviceID, device, templates, ports); err != nil {
		return err
	}
	if len(ports) == 0 {
		// In a dry run the PSU modules this sync would install are not there
		// yet, and their ports with them.
		pending := dr.client.IsDryRun() && len(device.Modules) > 0
		if device.Power.DeclaresDraw() && len(templates) == 0 && !pending {
			dr.logger.Warning("%s declares power but has no power ports in NetBox; install its PSU modules or give device type %s power_ports",
				device.Name, device.DeviceTypeSlug)
		}
		return nil
	}

	inlets := dr.pduInlets(device)
	// A copy is sorted: the list is shared with the cabling steps.
	ports = append([]client.Object(nil), ports...)
	sort.Slice(ports, func(i, j int) bool { return portName(ports[i]) < portName(ports[j]) })
	for _, port := range ports {
		name := portName(port)
		current := portDraw{maximum: drawValue(port[fieldMaximumDraw]), allocated: drawValue(port[fieldAllocatedDraw])}
		if inlets[name] && !device.Power.DeclaresDraw() {
			if err := dr.clearInletDraw(device, port, current); err != nil {
				return err
			}
			continue
		}
		desired := desiredDraw(device.Power, templates[name], current)

		update := desired.diff(current)
		if len(update) == 0 {
			continue
		}
		if desired.maximum > 0 && desired.allocated > desired.maximum {
			// NetBox refuses this, and the cause is a value somebody else set:
			// say so instead of failing the whole device on a 400.
			dr.logger.Warning("%s %s: allocated_draw %d W would exceed maximum_draw %d W; not changed. Declare both in the device's power block.",
				device.Name, name, desired.allocated, desired.maximum)
			continue
		}

		id := utils.GetIDFromObject(port)
		if id == 0 {
			continue
		}
		if err := dr.client.Update("dcim", "power-ports", id, update); err != nil {
			return fmt.Errorf("failed to set the draw of power port %s: %w", name, err)
		}
		dr.logger.Info("  %s %s: %s", device.Name, name, describeDrawChange(current, desired))
	}
	return nil
}

// createMissingPowerPorts creates the template ports the device does not have,
// with the draw it should hold. They carry the managed tag like every other
// object of the device; power ports are not pruned.
func (dr *DeviceReconciler) createMissingPowerPorts(deviceID int, device *models.DeviceConfig,
	templates map[string]models.PowerPortTemplate, existing []client.Object) error {
	have := make(map[string]bool, len(existing))
	for _, p := range existing {
		have[portName(p)] = true
	}
	names := make([]string, 0, len(templates))
	for name := range templates {
		if !have[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	inlets := dr.pduInlets(device)
	for _, name := range names {
		tmpl := templates[name]
		draw := desiredDraw(device.Power, tmpl, portDraw{})
		if inlets[name] && !device.Power.DeclaresDraw() {
			draw = portDraw{} // NetBox adds up the outlets of a port with none
		}
		if draw.maximum > 0 && draw.allocated > draw.maximum {
			// Validated on both sides; only a mix of the two can get here.
			dr.logger.Warning("%s %s: allocated_draw %d W would exceed maximum_draw %d W; created without an allocated draw. Declare both in the device's power block.",
				device.Name, name, draw.allocated, draw.maximum)
			draw.allocated = 0
		}
		payload := map[string]interface{}{"device": deviceID, "name": name}
		if tmpl.Type != "" {
			payload["type"] = tmpl.Type
		}
		if tmpl.Label != "" {
			payload["label"] = tmpl.Label
		}
		if tmpl.Description != "" {
			payload["description"] = tmpl.Description
		}
		for field, v := range draw.diff(portDraw{}) {
			payload[field] = v
		}
		payload = dr.client.Tags().InjectTag(payload, dr.client.ManagedTagID())
		if _, err := dr.client.Create("dcim", "power-ports", payload); err != nil {
			return fmt.Errorf("failed to create power port %s: %w", name, err)
		}
		if !dr.client.IsDryRun() { // a dry run has logged the request it did not send
			dr.logger.Success("  + %s: created power port %s from device type %s", device.Name, name, device.DeviceTypeSlug)
		}
	}
	return nil
}

// reconcilePowerOutlets gives a device the power outlets of its device type.
//
// NetBox copies a device type's outlet templates only when it creates a
// device, so outlets added to a PDU's type later would never reach the PDUs
// that already exist, and the devices whose power.pdus names them would find
// no free outlet. A template outlet the device lacks is therefore created
// here, as power ports are. Outlets are never changed or deleted.
func (dr *DeviceReconciler) reconcilePowerOutlets(deviceID int, device *models.DeviceConfig) error {
	dt := dr.deviceTypes[device.DeviceTypeSlug]
	if dt == nil || len(dt.PowerOutlets) == 0 {
		return nil
	}
	existing, err := dr.componentsOf("power-outlets", deviceID)
	if err != nil {
		return fmt.Errorf("failed to list power outlets: %w", err)
	}
	have := make(map[string]bool, len(existing))
	for _, o := range existing {
		have[portName(o)] = true
	}
	var missing []models.PowerOutletTemplate
	for _, t := range dt.PowerOutlets {
		if !have[t.Name] {
			missing = append(missing, t)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	ports, err := dr.componentsOf("power-ports", deviceID)
	if err != nil {
		return fmt.Errorf("failed to list power ports: %w", err)
	}
	inlets := make(map[string]int, len(ports))
	for _, p := range ports {
		inlets[portName(p)] = utils.GetIDFromObject(p)
	}
	for _, tmpl := range missing {
		payload := map[string]interface{}{"device": deviceID, "name": tmpl.Name}
		if tmpl.Type != "" {
			payload["type"] = tmpl.Type
		}
		if tmpl.Label != "" {
			payload["label"] = tmpl.Label
		}
		if tmpl.Description != "" {
			payload["description"] = tmpl.Description
		}
		if tmpl.FeedLeg != "" {
			payload["feed_leg"] = tmpl.FeedLeg
		}
		if tmpl.PowerPort != "" {
			if id := inlets[tmpl.PowerPort]; id != 0 {
				payload["power_port"] = id
			} else if !dr.client.IsDryRun() {
				// Without its inlet NetBox would not count what is plugged
				// into the outlet: say so, and create it all the same.
				dr.logger.Warning("%s outlet %s: power port %s it is fed from is not on the device; created without it",
					device.Name, tmpl.Name, tmpl.PowerPort)
			}
		}
		payload = dr.client.Tags().InjectTag(payload, dr.client.ManagedTagID())
		if _, err := dr.client.Create("dcim", "power-outlets", payload); err != nil {
			return fmt.Errorf("failed to create power outlet %s: %w", tmpl.Name, err)
		}
		if !dr.client.IsDryRun() {
			dr.logger.Success("  + %s: created power outlet %s from device type %s", device.Name, tmpl.Name, device.DeviceTypeSlug)
		}
	}
	if dr.client.IsDryRun() {
		dr.plannedOutlets[deviceID] = len(missing)
	}
	return nil
}

// reconcilePower reconciles the power ports and outlets of every device of
// the run, once all of them exist: the ports and outlets are listed for many
// devices per request instead of once per device.
func (dr *DeviceReconciler) reconcilePower() error {
	var withOutlets []int
	for _, job := range dr.powerJobs {
		if dt := dr.deviceTypes[job.device.DeviceTypeSlug]; dt != nil && len(dt.PowerOutlets) > 0 {
			withOutlets = append(withOutlets, job.deviceID)
		}
	}
	// Every reconciled device, not only those with a job: the cabling steps
	// look at the ports of all of them.
	loadComponents(dr.client, "dcim", "device_id", dr.reconciledIDs(), "power-ports")
	loadComponents(dr.client, "dcim", "device_id", withOutlets, "power-outlets")
	defer dr.client.Recorder().SetSubject(nil)
	for _, job := range dr.powerJobs {
		// What the plan records for the ports and outlets names the device
		// that declares them, for drift to point at.
		dr.client.Recorder().SetSubject(job.device)
		if err := dr.reconcilePowerPorts(job.deviceID, job.device); err != nil {
			return fmt.Errorf("failed to reconcile device %s: failed to reconcile power ports: %w", job.device.Name, err)
		}
		if err := dr.reconcilePowerOutlets(job.deviceID, job.device); err != nil {
			return fmt.Errorf("failed to reconcile device %s: failed to reconcile power outlets: %w", job.device.Name, err)
		}
	}
	return nil
}

// pduInlets returns the names of the device type's power ports that feed
// its outlets: the inlets of a PDU.
func (dr *DeviceReconciler) pduInlets(device *models.DeviceConfig) map[string]bool {
	dt := dr.deviceTypes[device.DeviceTypeSlug]
	if dt == nil {
		return nil
	}
	out := map[string]bool{}
	for _, o := range dt.PowerOutlets {
		if o.PowerPort != "" {
			out[o.PowerPort] = true
		}
	}
	return out
}

// clearInletDraw takes the draw off a PDU's inlet. NetBox adds up what is
// plugged into a power port's outlets only when the port has neither a
// maximum_draw nor an allocated_draw; with either, it takes the port's own
// values, and a PDU's inlet carries the PDU's rating from its device type,
// which NetBox copies onto it. The rack would then count nothing behind the
// PDU. A PDU whose YAML declares a draw keeps it: that is a measurement of
// the whole PDU.
func (dr *DeviceReconciler) clearInletDraw(device *models.DeviceConfig, port client.Object, current portDraw) error {
	if current == (portDraw{}) {
		return nil
	}
	id := utils.GetIDFromObject(port)
	if id == 0 {
		return nil
	}
	update := map[string]interface{}{fieldMaximumDraw: nil, fieldAllocatedDraw: nil}
	if err := dr.client.Update("dcim", "power-ports", id, update); err != nil {
		return fmt.Errorf("failed to clear the draw of PDU inlet %s: %w", portName(port), err)
	}
	dr.logger.Info("  %s %s: maximum_draw %s and allocated_draw %s cleared, so NetBox adds up what is plugged into the PDU's outlets",
		device.Name, portName(port), watts(current.maximum), watts(current.allocated))
	return nil
}

// powerPortTemplates returns the device type's power port templates by name.
func (dr *DeviceReconciler) powerPortTemplates(device *models.DeviceConfig) map[string]models.PowerPortTemplate {
	dt := dr.deviceTypes[device.DeviceTypeSlug]
	if dt == nil || len(dt.PowerPorts) == 0 {
		return nil
	}
	out := make(map[string]models.PowerPortTemplate, len(dt.PowerPorts))
	for _, t := range dt.PowerPorts {
		out[t.Name] = t
	}
	return out
}

// portDraw is the draw of one port in watts; 0 means NetBox holds no value.
type portDraw struct {
	maximum, allocated int
}

// desiredDraw is what a port should hold. A value the YAML declares wins;
// otherwise the template fills a field NetBox holds nothing for; otherwise
// the field keeps what it has.
func desiredDraw(declared *models.PowerDraw, tmpl models.PowerPortTemplate, current portDraw) portDraw {
	out := current
	if declared != nil && declared.MaximumDraw > 0 {
		out.maximum = declared.MaximumDraw
	} else if current.maximum == 0 && tmpl.MaximumDraw > 0 {
		out.maximum = tmpl.MaximumDraw
	}
	if declared != nil && declared.AllocatedDraw > 0 {
		out.allocated = declared.AllocatedDraw
	} else if current.allocated == 0 && tmpl.AllocatedDraw > 0 {
		out.allocated = tmpl.AllocatedDraw
	}
	return out
}

// diff returns the fields of d that differ from current, as a PATCH payload.
func (d portDraw) diff(current portDraw) map[string]interface{} {
	update := map[string]interface{}{}
	if d.maximum != current.maximum {
		update[fieldMaximumDraw] = d.maximum
	}
	if d.allocated != current.allocated {
		update[fieldAllocatedDraw] = d.allocated
	}
	return update
}

func describeDrawChange(from, to portDraw) string {
	var parts []string
	if from.maximum != to.maximum {
		parts = append(parts, fmt.Sprintf("maximum_draw %s → %d W", watts(from.maximum), to.maximum))
	}
	if from.allocated != to.allocated {
		parts = append(parts, fmt.Sprintf("allocated_draw %s → %d W", watts(from.allocated), to.allocated))
	}
	return strings.Join(parts, ", ")
}

func watts(v int) string {
	if v == 0 {
		return "(unset)"
	}
	return fmt.Sprintf("%d W", v)
}

func portName(o client.Object) string {
	name, _ := o["name"].(string)
	return name
}

// drawValue reads a draw NetBox returned: a JSON number, or null.
func drawValue(v interface{}) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}
