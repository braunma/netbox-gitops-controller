// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

const (
	typePowerFeed = "dcim.powerfeed"
	typePowerPort = "dcim.powerport"
)

// reconcileRackPower creates what a rack's `power:` block declares: the power
// panel at the rack's site and one feed per declared name. panels holds the
// panels this run has applied already, by site and name, so the racks of a
// site share one request. The site is keyed by its slug, not its ID: in a dry
// run every new site has ID 0, and each still needs its own panel.
//
// feedIDs holds, per declared feed, the feed matchFeeds found for it on the
// rack (0, or a nil slice, for none): that one is updated by its ID, with its
// new name and panel, so its cable stays. Any other is looked up by panel and
// name, as before.
func (fr *FoundationReconciler) reconcileRackPower(rack *models.Rack, siteID, rackID int, feedIDs []int, panels map[string]int) error {
	p := rack.Power
	if p == nil {
		return nil
	}

	panelKey := rack.SiteSlug + "\x00" + p.Panel
	panelID, done := panels[panelKey]
	if !done {
		obj, err := fr.client.Apply("dcim", "power-panels",
			map[string]interface{}{"site_id": siteID, "name": p.Panel},
			map[string]interface{}{"site": siteID, "name": p.Panel})
		if err != nil {
			return fmt.Errorf("failed to reconcile power panel %s of rack %s: %w", p.Panel, rack.Name, err)
		}
		panelID = utils.GetIDFromObject(obj)
		panels[panelKey] = panelID
	}

	amperage := p.FeedAmperage()
	if p.Watts > 0 && p.FeedWatts() != p.Watts {
		fr.logger.Debug("  %s: %d W per feed at %d V is %d A, which NetBox shows as %d W",
			rack.Name, p.Watts, p.Voltage, amperage, p.FeedWatts())
	}
	for i, feed := range p.Feeds {
		name := models.FeedName(rack.Name, feed)
		payload := map[string]interface{}{
			"power_panel": panelID,
			"rack":        rackID,
			"name":        name,
			"voltage":     p.Voltage,
			"amperage":    amperage,
			// NetBox defaults it to 80; the YAML says it, 100 when left out.
			"max_utilization": p.Utilization(),
		}
		// Sent when left out as well: a feed that was three-phase or DC
		// goes back to what the YAML says once the field is removed.
		payload["phase"] = p.FeedPhase()
		payload["supply"] = p.FeedSupply()
		var err error
		// The rack declares its feeds: the plan says so, for drift to point
		// at the rack's file.
		previous := fr.client.Recorder().SetSubject(rack)
		if i < len(feedIDs) && feedIDs[i] > 0 {
			_, err = fr.client.ApplyByID("dcim", "power-feeds", feedIDs[i], "", payload)
		} else {
			_, err = fr.client.Apply("dcim", "power-feeds",
				map[string]interface{}{"power_panel_id": panelID, "name": name}, payload)
		}
		fr.client.Recorder().SetSubject(previous)
		if err != nil {
			return fmt.Errorf("failed to reconcile power feed %s: %w", name, err)
		}
	}
	return nil
}

// feedWish is one device that declares power.feeds, kept until every device
// and its ports exist.
type feedWish struct {
	device   *models.DeviceConfig
	deviceID int
	// rackID and rackName are the device's rack where reconcileDevice knows
	// it; 0 when the device has to be read for it.
	rackID   int
	rackName string
}

// feedCable is the one cable of a power feed as this run found it and as it
// should be. A feed takes a single cable, whose other end holds every power
// port fed from it.
type feedCable struct {
	feedID   int
	feedName string
	cable    client.Object // nil when the feed has no cable yet
	// feedSide is "a" or "b": the end of the existing cable the feed is on.
	feedSide string
	// had are the ports on the cable when the run read it; want is what it
	// should hold.
	had  map[int]bool
	want map[int]bool
	// owner is the device of each port in had.
	owner map[int]int
	// handMade: untagged, never changed; where a declaration (who) would, the phase stops.
	handMade bool
	who      string
	// whoDevice is the declaration of who, for the plan and drift.
	whoDevice *models.DeviceConfig
}

// reconcileFeedCables cables the power ports of the devices that declare
// power.feeds to the feeds of their rack: the ports in the order of their
// names, the feeds in turn.
//
// The YAML decides for every device this run reconciled: a port of such a
// device is on a feed's cable only where its power.feeds puts it, so a device
// that no longer lists a feed is taken off it. A port of a device the run did
// not reconcile (not declared, or unchanged in a change-based run) stays where
// it is. A port cabled to something that is not a feed, a PDU outlet for one,
// is reported and left alone: that cabling is more exact than a feed list.
func (dr *DeviceReconciler) reconcileFeedCables() error {
	if len(dr.feedWishes) == 0 && len(dr.offFeeds) == 0 && len(dr.leftFeeds) == 0 {
		return nil
	}
	if len(dr.feedWishes) > 0 {
		dr.logger.Info("Cabling the power ports of %d devices to their rack's feeds...", len(dr.feedWishes))
	}

	feedsByRack := map[int]map[string]client.Object{} // rack ID → feed name → feed
	cables := map[int]*feedCable{}                    // feed ID → its cable
	var order []int                                   // feed IDs, in the order first met

	loadCable := func(feed client.Object) (*feedCable, error) {
		id := utils.GetIDFromObject(feed)
		if fc, ok := cables[id]; ok {
			return fc, nil
		}
		name, _ := feed["name"].(string)
		fc := &feedCable{feedID: id, feedName: name, feedSide: "a", had: map[int]bool{}, want: map[int]bool{}, owner: map[int]int{}}
		if ref, ok := feed["cable"].(map[string]interface{}); ok {
			cable, err := dr.client.Get("dcim", "cables", utils.GetIDFromObject(ref))
			if err != nil {
				return nil, fmt.Errorf("failed to read the cable of power feed %s: %w", name, err)
			}
			fc.cable = cable
			managed := dr.client.ManagedTagID()
			fc.handMade = managed != 0 && !cableHasTag(cable, managed)
			if hasTermination(cable, "b", typePowerFeed, id) {
				fc.feedSide = "b"
			}
			for _, portID := range terminationIDs(cable, otherSide(fc.feedSide), typePowerPort) {
				fc.had[portID], fc.want[portID] = true, true
				owner, err := dr.portOwner(cable, otherSide(fc.feedSide), portID)
				if err != nil {
					return nil, fmt.Errorf("failed to read power port %d on the cable of power feed %s: %w", portID, name, err)
				}
				fc.owner[portID] = owner
			}
		}
		cables[id] = fc
		order = append(order, id)
		return fc, nil
	}
	// need loads the cable of a feed a declaration (who) needs.
	need := func(feed client.Object, who string, whoDevice ...*models.DeviceConfig) (*feedCable, error) {
		fc, err := loadCable(feed)
		if err == nil && fc.who == "" {
			fc.who = who
			if len(whoDevice) > 0 {
				fc.whoDevice = whoDevice[0]
			}
		}
		return fc, err
	}
	// PDU outlet cables to take off once no hand-made feed cable stops the phase.
	var offOutlets []func() error

	// The ports of wishing devices whose place this run could not decide (the
	// feed they name is not in NetBox yet): they stay where they are.
	undecided := map[int]bool{}

	for _, wish := range dr.feedWishes {
		device := wish.device
		if wish.deviceID == 0 {
			dr.logger.DryRun("CREATE", "Power cables: %s to feeds %s of rack %s",
				device.Name, strings.Join(device.Power.Feeds, ", "), device.RackSlug)
			continue
		}
		rackID, rackName := wish.rackID, wish.rackName
		if rackID == 0 || rackName == "" {
			obj, err := dr.client.Get("dcim", "devices", wish.deviceID)
			if err != nil {
				return fmt.Errorf("failed to read device %s: %w", device.Name, err)
			}
			rack, _ := obj["rack"].(map[string]interface{})
			rackID = utils.GetIDFromObject(rack)
			rackName, _ = rack["name"].(string)
		}
		if rackID == 0 {
			dr.logger.Warning("%s declares power.feeds but is in no rack in NetBox; its power ports are not cabled", device.Name)
			dr.powerCableSkipped()
			continue
		}

		feeds, ok := feedsByRack[rackID]
		if !ok {
			list, err := dr.client.Filter("dcim", "power-feeds", map[string]interface{}{"rack_id": rackID})
			if err != nil {
				return fmt.Errorf("failed to list the power feeds of rack %s: %w", rackName, err)
			}
			feeds = make(map[string]client.Object, len(list))
			for _, f := range list {
				name, _ := f["name"].(string)
				feeds[name] = f
			}
			feedsByRack[rackID] = feeds
		}

		ports, err := dr.componentsOf("power-ports", wish.deviceID)
		if err != nil {
			return fmt.Errorf("failed to list the power ports of %s: %w", device.Name, err)
		}
		if len(ports) == 0 {
			if dr.client.IsDryRun() {
				dr.logger.DryRun("CREATE", "Power cables: %s to feeds %s of rack %s",
					device.Name, strings.Join(device.Power.Feeds, ", "), rackName)
			} else {
				dr.logger.Warning("%s declares power.feeds but has no power ports in NetBox; install its PSU modules or give device type %s power_ports",
					device.Name, device.DeviceTypeSlug)
				dr.powerCableSkipped()
			}
			continue
		}
		ports = append([]client.Object(nil), ports...)
		sort.Slice(ports, func(i, j int) bool { return naturalLess(portName(ports[i]), portName(ports[j])) })

		for i, port := range ports {
			declared := device.Power.Feeds[i%len(device.Power.Feeds)]
			feedName := models.FeedName(rackName, declared)
			feed, ok := feeds[feedName]
			if !ok {
				undecided[utils.GetIDFromObject(port)] = true
				if dr.client.IsDryRun() {
					dr.logger.DryRun("CREATE", "Power cable: %s[%s] to feed %s", device.Name, portName(port), feedName)
				} else {
					dr.logger.Warning("%s %s: rack %s has no power feed %s in NetBox; run the foundation phase so the rack's power block is applied",
						device.Name, portName(port), rackName, feedName)
					dr.powerCableSkipped()
				}
				continue
			}
			target, err := need(feed, device.Name, device)
			if err != nil {
				return err
			}
			portID := utils.GetIDFromObject(port)

			// Where the port is now.
			peerType, _ := port["link_peers_type"].(string)
			peers, _ := port["link_peers"].([]interface{})
			if port["cable"] != nil && len(peers) > 0 {
				peer, _ := peers[0].(map[string]interface{})
				if peerType != typePowerFeed {
					peerName, _ := peer["name"].(string)
					// An outlet cable the sync made is what power.pdus put
					// there, and the device declares feeds now: it comes off.
					// Any other cabling is left alone.
					cableID := utils.GetIDFromObject(port["cable"])
					moved := false
					if peerType == typePowerOutlet && cableID != 0 {
						// A cable that cannot be read is not known to be the
						// sync's, and is left alone like any other.
						cable, err := dr.cable(cableID)
						if managed := dr.client.ManagedTagID(); err == nil && (managed == 0 || cableHasTag(cable, managed)) {
							name, port, outlet := device.Name, portName(port), strings.TrimSpace(peerName)
							offOutlets = append(offOutlets, func() error {
								if err := dr.client.Delete("dcim", "cables", cableID); err != nil {
									return fmt.Errorf("failed to take %s %s off outlet %s: %w", name, port, outlet, err)
								}
								dr.logger.Info("  - %s %s: off PDU outlet %s, onto feed %s", name, port, outlet, feedName)
								return nil
							})
							moved = true
						}
					}
					if !moved {
						dr.logger.Warning("%s %s is cabled to %s, not to a power feed; left as it is (power.feeds would put it on %s)",
							device.Name, portName(port), strings.TrimSpace(peerName), feedName)
						continue
					}
				} else if current := utils.GetIDFromObject(peer); current != target.feedID {
					// On another feed: take it off there first. The peer as a
					// link peer carries no cable, so read the feed.
					other, err := dr.client.Get("dcim", "power-feeds", current)
					if err != nil {
						return fmt.Errorf("failed to read the power feed %s %s is on: %w", device.Name, portName(port), err)
					}
					from, err := need(other, device.Name, device)
					if err != nil {
						return err
					}
					delete(from.want, portID)
				}
			}
			target.want[portID] = true
			dr.feedPorts[portID] = true
		}
	}

	// The ports planPDUCables moves from a feed to a PDU come off the feed.
	offIDs := make([]int, 0, len(dr.offFeeds))
	for portID := range dr.offFeeds {
		offIDs = append(offIDs, portID)
	}
	sort.Ints(offIDs)
	for _, portID := range offIDs {
		feed, err := dr.client.Get("dcim", "power-feeds", dr.offFeeds[portID])
		if err != nil {
			return fmt.Errorf("failed to read the power feed of power port %d: %w", portID, err)
		}
		fc, err := need(feed, fmt.Sprintf("the PDU cabling of power port %d", portID))
		if err != nil {
			return err
		}
		delete(fc.want, portID)
	}

	// The feeds a reconciled device without power.feeds or power.pdus still
	// has a port on: where the sync made the feed's cable, the rule below
	// takes the port off. A cable made by hand is not the YAML's to undo.
	leftIDs := make([]int, 0, len(dr.leftFeeds))
	for feedID := range dr.leftFeeds {
		leftIDs = append(leftIDs, feedID)
	}
	sort.Ints(leftIDs)
	for _, feedID := range leftIDs {
		if _, loaded := cables[feedID]; loaded {
			continue
		}
		feed, err := dr.client.Get("dcim", "power-feeds", feedID)
		if err != nil {
			return fmt.Errorf("failed to read power feed %d: %w", feedID, err)
		}
		cableID := utils.GetIDFromObject(feed["cable"])
		if cableID == 0 {
			continue
		}
		cable, err := dr.cable(cableID)
		if err != nil {
			return fmt.Errorf("failed to read the cable of power feed %v: %w", feed["name"], err)
		}
		if managed := dr.client.ManagedTagID(); managed != 0 && !cableHasTag(cable, managed) {
			dr.client.MarkSeen("dcim", "cables", cableID)
			continue
		}
		if _, err := loadCable(feed); err != nil {
			return err
		}
	}

	// A port of a device this run reconciled is only where its YAML put it
	// above: one still on a feed it was not put on comes off.
	for _, id := range order {
		fc := cables[id]
		for portID := range fc.had {
			if dr.reconciled[fc.owner[portID]] && !undecided[portID] && !dr.feedPorts[portID] && !dr.stayOnFeed[portID] {
				delete(fc.want, portID)
			}
		}
	}

	for _, id := range order {
		fc, want := cables[id], []int{}
		for portID := range fc.want {
			want = append(want, portID)
		}
		if fc.handMade && !sameSet(fc.had, want) {
			return dr.handMadeFeedCable(fc, fc.who)
		}
	}
	for _, off := range offOutlets {
		if err := off(); err != nil {
			return err
		}
	}
	// Two passes: a port has one cable, so it must be off its old feed before
	// it goes onto the new one.
	for _, id := range order {
		if err := dr.applyFeedCable(cables[id], true); err != nil {
			return err
		}
	}
	for _, id := range order {
		if err := dr.applyFeedCable(cables[id], false); err != nil {
			return err
		}
	}
	return nil
}

// applyFeedCable brings a feed's cable to the ports it should hold. With
// removalsOnly it only takes ports off; the second call puts the new ones on.
func (dr *DeviceReconciler) applyFeedCable(fc *feedCable, removalsOnly bool) error {
	ports := make([]int, 0, len(fc.want))
	for id := range fc.want {
		if removalsOnly && !fc.had[id] {
			continue
		}
		ports = append(ports, id)
	}
	sort.Ints(ports)

	if fc.cable == nil {
		if removalsOnly || len(ports) == 0 {
			return nil
		}
		payload := map[string]interface{}{
			"a_terminations": terminations(typePowerFeed, []int{fc.feedID}),
			"b_terminations": terminations(typePowerPort, ports),
			"status":         "connected",
		}
		payload = dr.client.Tags().InjectTag(payload, dr.client.ManagedTagID())
		dr.client.Recorder().SetSubject(fc.whoDevice)
		created, err := dr.client.CreateAs("dcim", "cables", fmt.Sprintf("power feed %s <-> %s", fc.feedName, fc.who), payload)
		dr.client.Recorder().SetSubject(nil)
		if err != nil {
			return fmt.Errorf("failed to cable power feed %s: %w", fc.feedName, err)
		}
		if !dr.client.IsDryRun() {
			dr.logger.Success("  + power feed %s: cabled to %d power ports", fc.feedName, len(ports))
		}
		fc.cable, fc.had = created, setOf(ports)
		return nil
	}

	cableID := utils.GetIDFromObject(fc.cable)
	if !removalsOnly {
		dr.cableReconciler.claim(fc.cable)
	}
	if sameSet(fc.had, ports) {
		return nil
	}
	if len(ports) == 0 {
		// A feed's cable with nothing on it is no cable.
		if err := dr.client.Delete("dcim", "cables", cableID); err != nil {
			return fmt.Errorf("failed to remove the cable of power feed %s: %w", fc.feedName, err)
		}
		dr.logger.Info("  - power feed %s: no power port left on it, cable removed", fc.feedName)
		fc.cable, fc.had = nil, map[int]bool{}
		return nil
	}
	// Both ends are sent: NetBox replaces the terminations it is given.
	update := map[string]interface{}{
		fc.feedSide + "_terminations":            terminations(typePowerFeed, []int{fc.feedID}),
		otherSide(fc.feedSide) + "_terminations": terminations(typePowerPort, ports),
	}
	if err := dr.client.Update("dcim", "cables", cableID, update); err != nil {
		return fmt.Errorf("failed to update the cable of power feed %s: %w", fc.feedName, err)
	}
	dr.logger.Info("  ⟳ power feed %s: %d → %d power ports", fc.feedName, len(fc.had), len(ports))
	fc.had = setOf(ports)
	return nil
}

// handMadeFeedCable is the error for a declaration (who) that needs a feed
// whose cable was made by hand: the sync does not change or delete it.
func (dr *DeviceReconciler) handMadeFeedCable(fc *feedCable, who string) error {
	reaches := map[string]bool{}
	for _, owner := range fc.owner {
		dev, _ := dr.client.Get("dcim", "devices", owner)
		reaches[cmp.Or(objectName(dev), fmt.Sprintf("device %d", owner))] = true
	}
	return fmt.Errorf("power feed %s: %s declares it, but its cable %d is not tagged %s (made by hand) and reaches [%s];"+
		" the sync does not change or delete a cable it did not make, and nothing was changed in the power cable phase."+
		" Recable it by hand, or tag the cable %s to hand it to the sync",
		fc.feedName, who, utils.GetIDFromObject(fc.cable), constants.ManagedTagSlug,
		strings.Join(slices.Sorted(maps.Keys(reaches)), ", "), constants.ManagedTagSlug)
}

// powerCableSkipped notes that a power cable the YAML declares could not be
// made. The run is then not recorded as having brought NetBox to its commit,
// so the next sync is a full one and tries again, and prune leaves the
// cables alone: the same as for a network cable whose port is missing.
func (dr *DeviceReconciler) powerCableSkipped() {
	dr.client.MarkReconcileIncomplete("dcim", "cables")
}

// portOwner returns the device of a power port on a fetched cable. NetBox
// nests the port, with its device, in the termination; where it does not,
// the port is read.
func (dr *DeviceReconciler) portOwner(cable client.Object, side string, portID int) (int, error) {
	list, _ := cable[side+"_terminations"].([]interface{})
	for _, t := range list {
		m, _ := t.(map[string]interface{})
		if m == nil || utils.GetIDFromObject(m["object_id"]) != portID {
			continue
		}
		if obj, ok := m["object"].(map[string]interface{}); ok {
			if id := utils.GetIDFromObject(obj["device"]); id != 0 {
				return id, nil
			}
		}
	}
	port, err := dr.client.Get("dcim", "power-ports", portID)
	if err != nil {
		return 0, err
	}
	return utils.GetIDFromObject(port["device"]), nil
}

func otherSide(side string) string {
	if side == "a" {
		return "b"
	}
	return "a"
}

func terminations(objectType string, ids []int) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(ids))
	for _, id := range ids {
		out = append(out, map[string]interface{}{"object_type": objectType, "object_id": id})
	}
	return out
}

// terminationIDs returns the IDs of the objects of one type on one end of a
// fetched cable.
func terminationIDs(cable client.Object, side, objectType string) []int {
	list, _ := cable[side+"_terminations"].([]interface{})
	var ids []int
	for _, t := range list {
		m, ok := t.(map[string]interface{})
		if !ok {
			continue
		}
		if ot, _ := m["object_type"].(string); ot != objectType {
			continue
		}
		if n, ok := m["object_id"].(float64); ok {
			ids = append(ids, int(n))
		}
	}
	return ids
}

func hasTermination(cable client.Object, side, objectType string, id int) bool {
	for _, got := range terminationIDs(cable, side, objectType) {
		if got == id {
			return true
		}
	}
	return false
}

func setOf(ids []int) map[int]bool {
	out := make(map[int]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func sameSet(have map[int]bool, ids []int) bool {
	if len(have) != len(ids) {
		return false
	}
	for _, id := range ids {
		if !have[id] {
			return false
		}
	}
	return true
}

// naturalLess orders names so that the number at their end counts as a
// number: PSU-2 before PSU-10.
func naturalLess(a, b string) bool {
	ap, an := splitTrailingNumber(a)
	bp, bn := splitTrailingNumber(b)
	if ap != bp {
		return ap < bp
	}
	if an != bn {
		return an < bn
	}
	return a < b
}

func splitTrailingNumber(s string) (prefix string, n int) {
	i := len(s)
	for i > 0 && s[i-1] >= '0' && s[i-1] <= '9' {
		i--
	}
	if i == len(s) || len(s)-i > 9 {
		return s, -1
	}
	for _, c := range s[i:] {
		n = n*10 + int(c-'0')
	}
	return s[:i], n
}
