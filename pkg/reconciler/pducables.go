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

const typePowerOutlet = "dcim.poweroutlet"

// pduWish is one device that declares power.pdus, kept until every device
// and its ports exist.
type pduWish struct {
	device   *models.DeviceConfig
	deviceID int
}

// pduPlan is one power port to cable to a free outlet of a PDU.
type pduPlan struct {
	device, port string
	portID       int
	pdu          string
	pduID        int
	// drop is the cable the port has to leave first, 0 for none.
	drop int
	// outletID and outlet are the free outlet chosen for the port.
	outletID int
	outlet   string
}

// planPDUCables decides, for every device that declares power.pdus, where
// each of its power ports goes: the ports in the order of their names, the
// PDUs in turn. A port already on an outlet of the PDU it is given stays
// there. A port on a feed comes off it (reconcileFeedCables takes it off);
// a port on an outlet of another PDU moves when its cable carries the
// managed tag, and is reported otherwise. A port cabled to anything else is
// reported and left alone.
//
// The outlet is chosen here, before anything is taken off: a port whose PDU
// has no free outlet left is reported and stays where it is, on its feed or
// its old outlet.
//
// It runs before reconcileFeedCables, which needs to know the ports that
// leave a feed, and applyPDUCables runs after it, once they are off.
func (dr *DeviceReconciler) planPDUCables() error {
	dr.pduPlans, dr.offFeeds, dr.stayOnFeed = nil, map[int]int{}, map[int]bool{}
	if len(dr.pduWishes) == 0 {
		return nil
	}
	dr.logger.Info("Cabling the power ports of %d devices to their PDUs...", len(dr.pduWishes))
	dr.usedOutlets = map[int]bool{}
	outlets := map[int][]client.Object{} // PDU ID → its outlets, by name

	for _, wish := range dr.pduWishes {
		device := wish.device
		if wish.deviceID == 0 {
			dr.logger.DryRun("CREATE", "Power cables: %s to PDUs %s", device.Name, strings.Join(device.Power.PDUs, ", "))
			continue
		}
		ports, err := dr.client.Filter("dcim", "power-ports", map[string]interface{}{"device_id": wish.deviceID})
		if err != nil {
			return fmt.Errorf("failed to list the power ports of %s: %w", device.Name, err)
		}
		if len(ports) == 0 {
			if dr.client.IsDryRun() {
				dr.logger.DryRun("CREATE", "Power cables: %s to PDUs %s", device.Name, strings.Join(device.Power.PDUs, ", "))
			} else {
				dr.logger.Warning("%s declares power.pdus but has no power ports in NetBox; install its PSU modules or give device type %s power_ports",
					device.Name, device.DeviceTypeSlug)
			}
			continue
		}
		sort.Slice(ports, func(i, j int) bool { return naturalLess(portName(ports[i]), portName(ports[j])) })

		for i, port := range ports {
			pduName := device.Power.PDUs[i%len(device.Power.PDUs)]
			pduID, err := dr.findPDU(device, pduName)
			if err != nil {
				return err
			}
			if pduID == 0 {
				if dr.client.IsDryRun() {
					dr.logger.DryRun("CREATE", "Power cable: %s[%s] to PDU %s", device.Name, portName(port), pduName)
				} else {
					dr.logger.Warning("%s %s: PDU %s is not in NetBox; declare it, so the sync creates it", device.Name, portName(port), pduName)
				}
				continue
			}
			plan := pduPlan{device: device.Name, port: portName(port), portID: utils.GetIDFromObject(port), pdu: pduName, pduID: pduID}

			peerType, _ := port["link_peers_type"].(string)
			peers, _ := port["link_peers"].([]interface{})
			cableID := utils.GetIDFromObject(port["cable"])
			onFeed := 0
			if cableID != 0 && len(peers) == 0 {
				// A cable with no far end: the port cannot take another
				// while it has this one.
				cable, err := dr.client.Get("dcim", "cables", cableID)
				if err != nil {
					return fmt.Errorf("failed to read the cable of %s %s: %w", device.Name, portName(port), err)
				}
				if managed := dr.client.ManagedTagID(); managed != 0 && !cableHasTag(cable, managed) {
					dr.logger.Warning("%s %s has a cable with no far end that the sync did not make; left as it is (power.pdus would put it on %s)",
						device.Name, portName(port), pduName)
					dr.client.MarkSeen("dcim", "cables", cableID)
					continue
				}
				plan.drop = cableID
			}
			if cableID != 0 && len(peers) > 0 {
				peer, _ := peers[0].(map[string]interface{})
				peerID := utils.GetIDFromObject(peer)
				switch peerType {
				case typePowerOutlet:
					owner, err := dr.outletDevice(peer)
					if err != nil {
						return err
					}
					if owner == pduID {
						// Where the YAML puts it already.
						dr.usedOutlets[peerID] = true
						if cable, err := dr.client.Get("dcim", "cables", cableID); err == nil {
							dr.cableReconciler.claim(cable)
						} else {
							dr.client.MarkSeen("dcim", "cables", cableID)
						}
						continue
					}
					cable, err := dr.client.Get("dcim", "cables", cableID)
					if err != nil {
						return fmt.Errorf("failed to read the cable of %s %s: %w", device.Name, portName(port), err)
					}
					if managed := dr.client.ManagedTagID(); managed != 0 && !cableHasTag(cable, managed) {
						dr.logger.Warning("%s %s is on outlet %s of another PDU by a cable the sync did not make; left as it is (power.pdus would put it on %s)",
							device.Name, portName(port), strings.TrimSpace(portName(peer)), pduName)
						dr.client.MarkSeen("dcim", "cables", cableID)
						continue
					}
					plan.drop = cableID
				case typePowerFeed:
					onFeed = peerID
				default:
					dr.logger.Warning("%s %s is cabled to %s, not to a PDU outlet; left as it is (power.pdus would put it on %s)",
						device.Name, portName(port), strings.TrimSpace(portName(peer)), pduName)
					dr.client.MarkSeen("dcim", "cables", cableID)
					continue
				}
			}

			// The outlet, before the port leaves anything.
			list, ok := outlets[pduID]
			if !ok {
				list, err = dr.client.Filter("dcim", "power-outlets", map[string]interface{}{"device_id": pduID})
				if err != nil {
					return fmt.Errorf("failed to list the outlets of PDU %s: %w", pduName, err)
				}
				sort.Slice(list, func(i, j int) bool { return naturalLess(portName(list[i]), portName(list[j])) })
				outlets[pduID] = list
			}
			for _, o := range list {
				id := utils.GetIDFromObject(o)
				if utils.GetIDFromObject(o["cable"]) == 0 && !dr.usedOutlets[id] {
					plan.outletID, plan.outlet = id, portName(o)
					break
				}
			}
			if plan.outletID == 0 {
				if len(list) == 0 && dr.client.IsDryRun() {
					// The outlets this sync would create are not there yet.
					dr.logger.DryRun("CREATE", "Power cable: %s[%s] to PDU %s", device.Name, portName(port), pduName)
				} else if cableID != 0 {
					dr.logger.Warning("%s %s: PDU %s has no free outlet left; the port stays where it is", device.Name, portName(port), pduName)
				} else {
					dr.logger.Warning("%s %s: PDU %s has no free outlet left; the port is not cabled", device.Name, portName(port), pduName)
				}
				if cableID != 0 {
					dr.client.MarkSeen("dcim", "cables", cableID)
				}
				if onFeed != 0 {
					dr.stayOnFeed[plan.portID] = true
				}
				continue
			}
			dr.usedOutlets[plan.outletID] = true
			if onFeed != 0 {
				dr.offFeeds[plan.portID] = onFeed
			}
			dr.pduPlans = append(dr.pduPlans, plan)
		}
	}
	return nil
}

// applyPDUCables carries out the plans: each port off the cable it has to
// leave, then onto the outlet planPDUCables chose for it.
func (dr *DeviceReconciler) applyPDUCables() error {
	for _, plan := range dr.pduPlans {
		if plan.drop != 0 {
			if err := dr.client.Delete("dcim", "cables", plan.drop); err != nil {
				return fmt.Errorf("failed to take %s %s off its cable: %w", plan.device, plan.port, err)
			}
		}
		payload := map[string]interface{}{
			"a_terminations": terminations(typePowerOutlet, []int{plan.outletID}),
			"b_terminations": terminations(typePowerPort, []int{plan.portID}),
			"status":         "connected",
		}
		payload = dr.client.Tags().InjectTag(payload, dr.client.ManagedTagID())
		created, err := dr.client.Create("dcim", "cables", payload)
		if err != nil {
			return fmt.Errorf("failed to cable %s %s to PDU %s: %w", plan.device, plan.port, plan.pdu, err)
		}
		dr.client.MarkSeen("dcim", "cables", utils.GetIDFromObject(created))
		if !dr.client.IsDryRun() {
			dr.logger.Success("  + %s %s: cabled to %s outlet %s", plan.device, plan.port, plan.pdu, plan.outlet)
		}
	}
	return nil
}

// findPDU returns the ID of the PDU a device names, at the device's site; 0
// when NetBox has no such device.
func (dr *DeviceReconciler) findPDU(device *models.DeviceConfig, name string) (int, error) {
	key := device.SiteSlug + "\x00" + name
	if id, ok := dr.pduIDs[key]; ok {
		return id, nil
	}
	found, err := dr.client.Filter("dcim", "devices", map[string]interface{}{"name": name})
	if err != nil {
		return 0, fmt.Errorf("failed to look up PDU %s: %w", name, err)
	}
	id := 0
	for _, d := range found {
		site, _ := d["site"].(map[string]interface{})
		if device.SiteSlug == "" || site == nil || site["slug"] == device.SiteSlug || site["name"] == device.SiteSlug {
			id = utils.GetIDFromObject(d)
			break
		}
	}
	if dr.pduIDs == nil {
		dr.pduIDs = map[string]int{}
	}
	dr.pduIDs[key] = id
	return id, nil
}

// outletDevice returns the device of an outlet a port's link_peers names.
// NetBox nests the device there; where it does not, the outlet is read.
func (dr *DeviceReconciler) outletDevice(peer map[string]interface{}) (int, error) {
	if id := utils.GetIDFromObject(peer["device"]); id != 0 {
		return id, nil
	}
	outlet, err := dr.client.Get("dcim", "power-outlets", utils.GetIDFromObject(peer))
	if err != nil {
		return 0, fmt.Errorf("failed to read power outlet %d: %w", utils.GetIDFromObject(peer), err)
	}
	return utils.GetIDFromObject(outlet["device"]), nil
}
