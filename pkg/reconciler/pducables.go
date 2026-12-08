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
	// subject is the declaration the cable is made for, so the plan and
	// drift name the file that declares it.
	subject *models.DeviceConfig
	portID  int
	pdu     string
	pduID   int
	// drop is the cable the port has to leave first, 0 for none.
	drop int
	// outletID and outlet are the free outlet chosen for the port.
	outletID int
	outlet   string
}

// pduDrop is an outlet cable the sync made for a device that no longer
// declares power.pdus.
type pduDrop struct {
	cableID              int
	device, port, outlet string
}

// pduCandidate is a power port that needs an outlet, as planPDUCables found
// it.
type pduCandidate struct {
	plan pduPlan
	// cableID is the cable the port has now, onFeed the feed it is on.
	cableID, onFeed int
	// oldOutlet is the outlet the port leaves if it moves, 0 for none.
	oldOutlet int
}

// planPDUCables decides, for every device that declares power.pdus, where
// each of its power ports goes: the ports in the order of their names, the
// PDUs in turn. A port already on an outlet of the PDU it is given stays
// there. A port on a feed comes off it (reconcileFeedCables takes it off);
// a port on an outlet of another PDU moves when its cable carries the
// managed tag, and is reported otherwise. A port cabled to anything else is
// reported and left alone.
//
// A device this run reconciled that declares neither power.pdus nor
// power.feeds is no longer behind a PDU: an outlet cable the sync made for
// it comes off, in this run, so the outlet is free for the next device. A
// cable made by hand stays.
//
// The outlets are chosen here, before anything is taken off, and with the
// outlets this run frees counted as free: two servers that swap PDUs both
// move. A port whose PDU has no outlet left is reported and stays where it
// is, on its feed or its old outlet, and the run is marked incomplete so the
// next sync tries again.
//
// It runs before reconcileFeedCables, which needs to know the ports that
// leave a feed, and applyPDUCables runs after it, once they are off.
func (dr *DeviceReconciler) planPDUCables() error {
	dr.pduPlans, dr.pduDrops = nil, nil
	dr.offFeeds, dr.stayOnFeed, dr.leftFeeds = map[int]int{}, map[int]bool{}, map[int]bool{}
	dr.usedOutlets = map[int]bool{}
	managed := dr.client.ManagedTagID()

	// The cables on the ports this step looks at, read together.
	var cableIDs []int
	note := func(ports []client.Object) {
		for _, p := range ports {
			if id := utils.GetIDFromObject(p["cable"]); id != 0 {
				cableIDs = append(cableIDs, id)
			}
		}
	}
	var unwished []int
	for _, id := range dr.reconciledIDs() {
		// Only where the ports were listed with everyone else's: this is
		// tidying up, not worth a request per device.
		if ports, ok := dr.client.Listed("dcim", "power-ports", "device_id", id); ok && dr.noPowerWish[id] {
			unwished = append(unwished, id)
			note(ports)
		}
	}
	for _, wish := range dr.pduWishes {
		if wish.deviceID == 0 {
			continue
		}
		ports, err := dr.componentsOf("power-ports", wish.deviceID)
		if err != nil {
			return fmt.Errorf("failed to list the power ports of %s: %w", wish.device.Name, err)
		}
		note(ports)
	}
	dr.client.Load("dcim", "cables", "id", cableIDs)

	// What is no longer declared.
	freed := map[int]bool{}
	for _, deviceID := range unwished {
		ports, _ := dr.client.Listed("dcim", "power-ports", "device_id", deviceID)
		for _, port := range sortedPorts(ports) {
			cableID := utils.GetIDFromObject(port["cable"])
			peers, _ := port["link_peers"].([]interface{})
			if cableID == 0 || len(peers) == 0 {
				continue
			}
			peer, _ := peers[0].(map[string]interface{})
			switch peerType, _ := port["link_peers_type"].(string); peerType {
			case typePowerFeed:
				dr.leftFeeds[utils.GetIDFromObject(peer)] = true
			case typePowerOutlet:
				cable, err := dr.cable(cableID)
				if err != nil {
					return fmt.Errorf("failed to read the cable of %s %s: %w", dr.reconciledNames[deviceID], portName(port), err)
				}
				// Without a managed tag nothing says whose the cable is.
				if managed == 0 || !cableHasTag(cable, managed) {
					continue
				}
				dr.pduDrops = append(dr.pduDrops, pduDrop{cableID: cableID, device: dr.reconciledNames[deviceID],
					port: portName(port), outlet: strings.TrimSpace(portName(peer))})
				freed[utils.GetIDFromObject(peer)] = true
			}
		}
	}

	if len(dr.pduWishes) == 0 {
		return nil
	}
	dr.logger.Info("Cabling the power ports of %d devices to their PDUs...", len(dr.pduWishes))

	var candidates []pduCandidate
	for _, wish := range dr.pduWishes {
		device := wish.device
		if wish.deviceID == 0 {
			dr.logger.DryRun("CREATE", "Power cables: %s to PDUs %s", device.Name, strings.Join(device.Power.PDUs, ", "))
			continue
		}
		ports, err := dr.componentsOf("power-ports", wish.deviceID)
		if err != nil {
			return fmt.Errorf("failed to list the power ports of %s: %w", device.Name, err)
		}
		if len(ports) == 0 {
			if dr.client.IsDryRun() {
				dr.logger.DryRun("CREATE", "Power cables: %s to PDUs %s", device.Name, strings.Join(device.Power.PDUs, ", "))
			} else {
				dr.logger.Warning("%s declares power.pdus but has no power ports in NetBox; install its PSU modules or give device type %s power_ports",
					device.Name, device.DeviceTypeSlug)
				dr.powerCableSkipped()
			}
			continue
		}

		for i, port := range sortedPorts(ports) {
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
					dr.powerCableSkipped()
				}
				continue
			}
			cand := pduCandidate{plan: pduPlan{device: device.Name, subject: device, port: portName(port), portID: utils.GetIDFromObject(port), pdu: pduName, pduID: pduID}}

			peerType, _ := port["link_peers_type"].(string)
			peers, _ := port["link_peers"].([]interface{})
			cableID := utils.GetIDFromObject(port["cable"])
			cand.cableID = cableID
			if cableID != 0 && len(peers) == 0 {
				// A cable with no far end: the port cannot take another
				// while it has this one.
				cable, err := dr.cable(cableID)
				if err != nil {
					return fmt.Errorf("failed to read the cable of %s %s: %w", device.Name, portName(port), err)
				}
				if managed != 0 && !cableHasTag(cable, managed) {
					dr.logger.Warning("%s %s has a cable with no far end that the sync did not make; left as it is (power.pdus would put it on %s)",
						device.Name, portName(port), pduName)
					dr.client.MarkSeen("dcim", "cables", cableID)
					continue
				}
				cand.plan.drop = cableID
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
					cable, err := dr.cable(cableID)
					if owner == pduID {
						// Where the YAML puts it already.
						dr.usedOutlets[peerID] = true
						if err == nil {
							dr.cableReconciler.claim(cable)
						} else {
							dr.client.MarkSeen("dcim", "cables", cableID)
						}
						continue
					}
					if err != nil {
						return fmt.Errorf("failed to read the cable of %s %s: %w", device.Name, portName(port), err)
					}
					if managed != 0 && !cableHasTag(cable, managed) {
						dr.logger.Warning("%s %s is on outlet %s of another PDU by a cable the sync did not make; left as it is (power.pdus would put it on %s)",
							device.Name, portName(port), strings.TrimSpace(portName(peer)), pduName)
						dr.client.MarkSeen("dcim", "cables", cableID)
						continue
					}
					cand.plan.drop, cand.oldOutlet = cableID, peerID
				case typePowerFeed:
					cand.onFeed = peerID
				default:
					dr.logger.Warning("%s %s is cabled to %s, not to a PDU outlet; left as it is (power.pdus would put it on %s)",
						device.Name, portName(port), strings.TrimSpace(portName(peer)), pduName)
					dr.client.MarkSeen("dcim", "cables", cableID)
					continue
				}
			}
			candidates = append(candidates, cand)
		}
	}

	// The outlets of each PDU a candidate names, by name.
	outlets := map[int][]client.Object{}
	for _, cand := range candidates {
		if _, ok := outlets[cand.plan.pduID]; ok {
			continue
		}
		list, err := dr.componentsOf("power-outlets", cand.plan.pduID)
		if err != nil {
			return fmt.Errorf("failed to list the outlets of PDU %s: %w", cand.plan.pdu, err)
		}
		outlets[cand.plan.pduID] = sortedPorts(list)
	}

	// The outlet of each candidate. An outlet a moving port leaves counts as
	// free; a port that finds no outlet does not move after all, so its old
	// outlet is taken again and the others are chosen anew.
	type choice struct {
		id   int
		name string
	}
	stays := map[int]bool{}
	var chosen map[int]choice
	for {
		chosen = map[int]choice{}
		free := map[int]bool{}
		for id := range freed {
			free[id] = true
		}
		for i, cand := range candidates {
			if cand.oldOutlet != 0 && !stays[i] {
				free[cand.oldOutlet] = true
			}
		}
		taken := map[int]bool{}
		for id := range dr.usedOutlets {
			taken[id] = true
		}
		again := false
		for i, cand := range candidates {
			if stays[i] {
				continue
			}
			for _, o := range outlets[cand.plan.pduID] {
				id := utils.GetIDFromObject(o)
				if (utils.GetIDFromObject(o["cable"]) == 0 || free[id]) && !taken[id] {
					chosen[i], taken[id] = choice{id, portName(o)}, true
					break
				}
			}
			if _, ok := chosen[i]; !ok && cand.oldOutlet != 0 {
				stays[i], again = true, true
			}
		}
		if !again {
			break
		}
	}

	for i, cand := range candidates {
		plan := cand.plan
		if c, ok := chosen[i]; ok {
			plan.outletID, plan.outlet = c.id, c.name
			dr.usedOutlets[c.id] = true
			if cand.onFeed != 0 {
				dr.offFeeds[plan.portID] = cand.onFeed
			}
			dr.pduPlans = append(dr.pduPlans, plan)
			continue
		}
		switch {
		case dr.client.IsDryRun() && (len(outlets[plan.pduID]) == 0 || dr.plannedOutlets[plan.pduID] > 0):
			// The outlets this sync would create are not there yet.
			dr.logger.DryRun("CREATE", "Power cable: %s[%s] to PDU %s", plan.device, plan.port, plan.pdu)
		case cand.cableID != 0:
			dr.logger.Warning("%s %s: PDU %s has no free outlet left; the port stays where it is", plan.device, plan.port, plan.pdu)
			dr.powerCableSkipped()
		default:
			dr.logger.Warning("%s %s: PDU %s has no free outlet left; the port is not cabled", plan.device, plan.port, plan.pdu)
			dr.powerCableSkipped()
		}
		if cand.cableID != 0 {
			dr.client.MarkSeen("dcim", "cables", cand.cableID)
		}
		if cand.onFeed != 0 {
			dr.stayOnFeed[plan.portID] = true
		}
	}
	return nil
}

// sortedPorts returns a copy of the ports or outlets in the order of their
// names, PSU-2 before PSU-10. The lists are shared between the power steps.
func sortedPorts(list []client.Object) []client.Object {
	out := append([]client.Object(nil), list...)
	sort.Slice(out, func(i, j int) bool { return naturalLess(portName(out[i]), portName(out[j])) })
	return out
}

// applyPDUCables carries out the plans: every cable that has to go first,
// so the outlets they free can be taken, then each port onto the outlet
// planPDUCables chose for it.
func (dr *DeviceReconciler) applyPDUCables() error {
	for _, drop := range dr.pduDrops {
		if err := dr.client.Delete("dcim", "cables", drop.cableID); err != nil {
			return fmt.Errorf("failed to take %s %s off outlet %s: %w", drop.device, drop.port, drop.outlet, err)
		}
		dr.logger.Info("  - %s %s: off PDU outlet %s, its YAML no longer declares power.pdus", drop.device, drop.port, drop.outlet)
	}
	for _, plan := range dr.pduPlans {
		if plan.drop != 0 {
			if err := dr.client.Delete("dcim", "cables", plan.drop); err != nil {
				return fmt.Errorf("failed to take %s %s off its cable: %w", plan.device, plan.port, err)
			}
		}
	}
	for _, plan := range dr.pduPlans {
		payload := map[string]interface{}{
			"a_terminations": terminations(typePowerOutlet, []int{plan.outletID}),
			"b_terminations": terminations(typePowerPort, []int{plan.portID}),
			"status":         "connected",
		}
		payload = dr.client.Tags().InjectTag(payload, dr.client.ManagedTagID())
		dr.client.Recorder().SetSubject(plan.subject)
		_, err := dr.client.CreateAs("dcim", "cables", fmt.Sprintf("%s[%s] <-> %s[%s]", plan.device, plan.port, plan.pdu, plan.outlet), payload)
		dr.client.Recorder().SetSubject(nil)
		if err != nil {
			return fmt.Errorf("failed to cable %s %s to PDU %s: %w", plan.device, plan.port, plan.pdu, err)
		}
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
