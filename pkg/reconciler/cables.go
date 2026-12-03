// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// CableReconciler handles cable reconciliation with full idempotency.
//
// A cable is known by its two sides, each a set of typed terminations
// (object type + object ID): an interface and a front port with the same ID
// are different ends. The cables on the ports of a run are read in bulk, a
// listing per chunk of devices (LoadCables), and kept in byTerm as the run
// changes them, so a converged run reads no cable port by port.
type CableReconciler struct {
	client         *client.NetBoxClient
	logger         *utils.Logger
	processedPairs map[string]bool // Track processed cable pairs to avoid duplicates

	// byTerm holds, for every termination whose cable is known, that cable;
	// a nil value means the termination is known to carry none. All cables
	// of a device in devicesLoaded are in it, so a termination of such a
	// device that is missing carries none either.
	byTerm        map[cableTerm]client.Object
	devicesLoaded map[int]bool
}

// NewCableReconciler creates a new cable reconciler
func NewCableReconciler(c *client.NetBoxClient) *CableReconciler {
	return &CableReconciler{
		client:         c,
		logger:         c.Logger(),
		processedPairs: make(map[string]bool),
		byTerm:         map[cableTerm]client.Object{},
		devicesLoaded:  map[int]bool{},
	}
}

// cableColorMap maps color names to hex codes
var cableColorMap = map[string]string{
	"purple": "800080",
	"blue":   "0000ff",
	"yellow": "ffff00",
	"red":    "ff0000",
	"white":  "ffffff",
	"black":  "000000",
	"gray":   "808080",
	"grey":   "808080",
	"orange": "ffa500",
	"green":  "008000",
}

// normalizeColor converts color names to hex codes and strips # prefix
func normalizeColor(colorInput string) string {
	if colorInput == "" {
		return ""
	}

	// Convert to lowercase and trim
	raw := strings.ToLower(strings.TrimSpace(colorInput))

	// Try to map color name to hex
	if hexCode, ok := cableColorMap[raw]; ok {
		return hexCode
	}

	// Already hex format, strip # if present
	raw = strings.TrimPrefix(raw, "#")

	// Return as-is (could be hex without #, or invalid)
	return raw
}

// CableEndpoint represents one end of a cable
type CableEndpoint struct {
	DeviceName string
	PortName   string
	ObjectType string // "dcim.interface", "dcim.frontport", "dcim.rearport"
	ObjectID   int
	// DeviceID is the device the port belongs to. When it is set, the
	// port's cable is answered from one listing of that device's cables
	// (LoadCables); 0 reads the port's cable on its own.
	DeviceID int
}

// ReconcileCable reconciles a cable between two endpoints (IDEMPOTENT)
func (cr *CableReconciler) ReconcileCable(aEnd, bEnd *CableEndpoint, link *models.LinkConfig) error {
	if aEnd == nil || bEnd == nil {
		return fmt.Errorf("cable endpoints cannot be nil")
	}

	cr.logger.Debug("┌─ Cable Reconciliation ─────────────────────────")
	cr.logger.Debug("│ A-End: %s [%s] → %s (ID: %d)", aEnd.DeviceName, aEnd.PortName, aEnd.ObjectType, aEnd.ObjectID)
	cr.logger.Debug("│ B-End: %s [%s] → %s (ID: %d)", bEnd.DeviceName, bEnd.PortName, bEnd.ObjectType, bEnd.ObjectID)

	// Create a canonical pair ID (sorted to ensure A->B == B->A)
	pairID := cr.createPairID(aEnd, bEnd)

	if cr.processedPairs[pairID] {
		cr.logger.Debug("│ Status: Already processed (idempotent)")
		cr.logger.Debug("└────────────────────────────────────────────────")
		return nil
	}

	// Mark as processed
	cr.processedPairs[pairID] = true

	// The cables on both ports, each found by its typed termination.
	onA, err := cr.cableOn(aEnd)
	if err != nil {
		return fmt.Errorf("failed to read the cable on %s[%s]: %w", aEnd.DeviceName, aEnd.PortName, err)
	}
	onB, err := cr.cableOn(bEnd)
	if err != nil {
		return fmt.Errorf("failed to read the cable on %s[%s]: %w", bEnd.DeviceName, bEnd.PortName, err)
	}

	var existing client.Object
	for _, c := range []client.Object{onA, onB} {
		if c != nil && cableJoins(c, aEnd, bEnd) {
			existing = c
			break
		}
	}

	if existing != nil {
		cr.logger.Debug("│ Status: Cable exists (ID: %v)", existing["id"])
		cr.claim(existing)

		// Verify the cable is correct
		if cr.verifyCable(existing, aEnd, bEnd, link) {
			cr.logger.Debug("│ Action: No changes needed")
			cr.logger.Debug("└────────────────────────────────────────────────")
			return nil
		}

		// Update cable if needed
		cr.logger.Info("│ Action: Updating cable configuration")
		if err := cr.updateCable(existing, link); err != nil {
			return fmt.Errorf("failed to update cable: %w", err)
		}
		cr.logger.Success("│ Result: Cable updated successfully")
	} else {
		// No cable joins A and B. A cable on either port blocks the
		// declared one; it was found by the port's typed termination, so it
		// is replaced.
		cr.logger.Debug("│ No existing cable found")
		if onA != nil {
			cr.logger.Warning("│ Local port has cable to DIFFERENT device")
			cr.logger.Warning("│ Existing cable ID %d blocks our connection", utils.GetIDFromObject(onA))
			if err := cr.deleteBlocking(onA, "wrong cable on local port"); err != nil {
				return fmt.Errorf("failed to delete wrong cable on local port: %w", err)
			}
		}
		if onB != nil && (onA == nil || utils.GetIDFromObject(onB) != utils.GetIDFromObject(onA)) {
			cr.logger.Warning("│ Peer port has cable to DIFFERENT device")
			cr.logger.Warning("│ Existing cable ID %d blocks our connection", utils.GetIDFromObject(onB))
			what := "blocking cable"
			if bEnd.ObjectType == "dcim.rearport" {
				// A patch panel backbone cable to the wrong panel.
				what = "wrong backbone cable"
			}
			if err := cr.deleteBlocking(onB, what); err != nil {
				return fmt.Errorf("failed to delete blocking cable: %w", err)
			}
		}

		// Create new cable
		cr.logger.Info("│ Action: Creating new cable")
		if err := cr.createCable(aEnd, bEnd, link); err != nil {
			return fmt.Errorf("failed to create cable: %w", err)
		}
		cr.logger.Success("│ Result: Cable created successfully")
	}

	cr.logger.Debug("└────────────────────────────────────────────────")
	return nil
}

// createPairID creates a canonical identifier for a cable pair (order-independent)
func (cr *CableReconciler) createPairID(aEnd, bEnd *CableEndpoint) string {
	// Create stable IDs for both ends
	aID := fmt.Sprintf("%s:%s:%d", aEnd.ObjectType, aEnd.DeviceName, aEnd.ObjectID)
	bID := fmt.Sprintf("%s:%s:%d", bEnd.ObjectType, bEnd.DeviceName, bEnd.ObjectID)

	// Sort to ensure A->B == B->A
	ids := []string{aID, bID}
	sort.Strings(ids)

	return fmt.Sprintf("%s <-> %s", ids[0], ids[1])
}

// cableTerm is one typed end of a cable: NetBox's (object_type, object_id).
type cableTerm struct {
	objectType string
	objectID   int
}

func (e *CableEndpoint) term() cableTerm {
	return cableTerm{objectType: e.ObjectType, objectID: e.ObjectID}
}

// cablePortFilters names, per termination type, the cable filter that
// selects the cable on one port of that type.
var cablePortFilters = map[string]string{
	"dcim.interface": "interface_id",
	"dcim.frontport": "frontport_id",
	"dcim.rearport":  "rearport_id",
}

// LoadCables reads the cables of these devices, a chunk of devices per
// request, and indexes them by their typed terminations. A chunk whose
// listing fails stays unloaded; its ports are then read on their own.
func (cr *CableReconciler) LoadCables(deviceIDs []int) {
	seen := map[int]bool{}
	var todo []int
	for _, id := range deviceIDs {
		if id > 0 && !cr.devicesLoaded[id] && !seen[id] {
			seen[id] = true
			todo = append(todo, id)
		}
	}
	sort.Ints(todo)
	for start := 0; start < len(todo); start += powerChunk {
		chunk := todo[start:min(start+powerChunk, len(todo))]
		cables, err := cr.client.Filter("dcim", "cables", map[string]interface{}{"device_id": chunk})
		if err != nil {
			cr.logger.Debug("  → could not list the cables of %d devices at once, reading them port by port: %v", len(chunk), err)
			continue
		}
		for _, cable := range cables {
			cr.index(cable)
		}
		for _, id := range chunk {
			cr.devicesLoaded[id] = true
		}
	}
}

// index records a cable on each of its typed terminations.
func (cr *CableReconciler) index(cable client.Object) {
	for _, side := range []string{"a", "b"} {
		for _, t := range cableSide(cable, side) {
			cr.byTerm[t] = cable
		}
	}
}

// forget records that the terminations of a cable the run removed carry no
// cable any more.
func (cr *CableReconciler) forget(cable client.Object) {
	for _, side := range []string{"a", "b"} {
		for _, t := range cableSide(cable, side) {
			cr.byTerm[t] = nil
		}
	}
}

// cableOn returns the cable on a port, or nil when it carries none. It is
// answered from the bulk listing of the port's device; a port whose device
// is not known (DeviceID 0, or its listing failed) is read on its own, by
// the cable filter for its kind of port.
func (cr *CableReconciler) cableOn(e *CableEndpoint) (client.Object, error) {
	t := e.term()
	if cable, known := cr.byTerm[t]; known {
		return cable, nil
	}
	if e.DeviceID > 0 && !cr.devicesLoaded[e.DeviceID] {
		cr.LoadCables([]int{e.DeviceID})
	}
	if e.DeviceID > 0 && cr.devicesLoaded[e.DeviceID] {
		return cr.byTerm[t], nil
	}

	filter, ok := cablePortFilters[e.ObjectType]
	if !ok {
		return nil, fmt.Errorf("unknown endpoint type: %s", e.ObjectType)
	}
	cables, err := cr.client.Filter("dcim", "cables", map[string]interface{}{filter: e.ObjectID})
	if err != nil {
		return nil, err
	}
	cr.byTerm[t] = nil
	for _, cable := range cables {
		// Only a cable that names this typed termination is the port's.
		if cableHasTerm(cable, t) {
			cr.index(cable)
		}
	}
	return cr.byTerm[t], nil
}

// cableSide returns the typed terminations of one side ("a" or "b") of a
// cable, as NetBox 3.3+ returns them in a_terminations / b_terminations.
func cableSide(cable client.Object, side string) []cableTerm {
	var raw []interface{}
	switch v := cable[side+"_terminations"].(type) {
	case []interface{}:
		raw = v
	case []map[string]interface{}:
		for _, m := range v {
			raw = append(raw, m)
		}
	}
	var out []cableTerm
	for _, term := range raw {
		m, ok := term.(map[string]interface{})
		if !ok {
			continue
		}
		objectType, _ := m["object_type"].(string)
		id := utils.GetIDFromObject(m["object_id"])
		if objectType == "" || id == 0 {
			continue
		}
		out = append(out, cableTerm{objectType: objectType, objectID: id})
	}
	return out
}

// cableHasTerm reports whether a typed termination is on either side of a
// cable.
func cableHasTerm(cable client.Object, t cableTerm) bool {
	return slices.Contains(cableSide(cable, "a"), t) || slices.Contains(cableSide(cable, "b"), t)
}

// sideIs reports whether a side of a cable is exactly the set holding the
// one typed termination t.
func sideIs(terms []cableTerm, t cableTerm) bool {
	if len(terms) == 0 {
		return false
	}
	for _, have := range terms {
		if have != t {
			return false
		}
	}
	return true
}

// cableJoins reports whether a cable is the declared one. A cable's key is
// the unordered pair of its sides, each a set of typed terminations; the
// declared cable's sides are {a} and {b}.
func cableJoins(cable client.Object, aEnd, bEnd *CableEndpoint) bool {
	sa, sb := cableSide(cable, "a"), cableSide(cable, "b")
	a, b := aEnd.term(), bEnd.term()
	return (sideIs(sa, a) && sideIs(sb, b)) || (sideIs(sa, b) && sideIs(sb, a))
}

// matchesEndpoint reports whether one side ("a" or "b") of a cable holds the
// typed termination of an endpoint.
func (cr *CableReconciler) matchesEndpoint(cable client.Object, side string, endpoint *CableEndpoint) bool {
	return slices.Contains(cableSide(cable, side), endpoint.term())
}

// verifyCable checks if an existing cable matches the desired configuration
func (cr *CableReconciler) verifyCable(cable client.Object, aEnd, bEnd *CableEndpoint, link *models.LinkConfig) bool {
	if link == nil {
		return true // No specific config to verify
	}

	// Check cable type
	if link.CableType != "" {
		if cableType, ok := cable["type"].(string); ok {
			if cableType != link.CableType {
				cr.logger.Debug("│ Cable type mismatch: %s != %s", cableType, link.CableType)
				return false
			}
		}
	}

	// Check color (normalize color name to hex for comparison)
	if link.Color != "" {
		normalizedColor := normalizeColor(link.Color)
		if color, ok := cable["color"].(string); ok {
			// NetBox stores color without # prefix
			if color != normalizedColor {
				cr.logger.Debug("│ Cable color mismatch: %s != %s (normalized: %s)", color, link.Color, normalizedColor)
				return false
			}
		}
	}

	// Check length
	if link.Length > 0 {
		if length, ok := cable["length"].(float64); ok {
			if length != link.Length {
				cr.logger.Debug("│ Cable length mismatch: %f != %f", length, link.Length)
				return false
			}
		}
	}

	return true
}

// createCable creates a new cable
func (cr *CableReconciler) createCable(aEnd, bEnd *CableEndpoint, link *models.LinkConfig) error {
	payload := map[string]interface{}{
		"a_terminations": []map[string]interface{}{
			{
				"object_type": aEnd.ObjectType,
				"object_id":   aEnd.ObjectID,
			},
		},
		"b_terminations": []map[string]interface{}{
			{
				"object_type": bEnd.ObjectType,
				"object_id":   bEnd.ObjectID,
			},
		},
		"status": "connected",
	}

	if link != nil {
		if link.CableType != "" {
			payload["type"] = link.CableType
			cr.logger.Debug("│   Type: %s", link.CableType)
		}
		if link.Color != "" {
			normalizedColor := normalizeColor(link.Color)
			payload["color"] = normalizedColor
			cr.logger.Debug("│   Color: %s (normalized: %s)", link.Color, normalizedColor)
		}
		if link.Length > 0 {
			payload["length"] = link.Length
			cr.logger.Debug("│   Length: %.2f %s", link.Length, link.LengthUnit)
		}
		if link.LengthUnit != "" {
			payload["length_unit"] = link.LengthUnit
		}
	}

	// A cable the controller creates is managed like everything else it
	// creates: it carries the gitops tag, so prune can tell it from a cable
	// somebody patched by hand.
	payload = cr.client.Tags().InjectTag(payload, cr.client.ManagedTagID())

	if cr.client.IsDryRun() {
		cr.logger.DryRun("CREATE", "Cable: %s[%s] <-> %s[%s]",
			aEnd.DeviceName, aEnd.PortName, bEnd.DeviceName, bEnd.PortName)
		// The plan counts the cable like everything else an apply creates.
		cr.client.Recorder().Record(client.ChangeRecord{
			Action: client.ActionCreate, App: "dcim", Endpoint: "cables",
			Object: fmt.Sprintf("%s[%s] <-> %s[%s]", aEnd.DeviceName, aEnd.PortName, bEnd.DeviceName, bEnd.PortName),
			Fields: payload,
		})
		return nil
	}

	created, err := cr.client.Create("dcim", "cables", payload)
	if err != nil {
		return err
	}
	cr.client.MarkSeen("dcim", "cables", utils.GetIDFromObject(created))
	// Both ports now carry the new cable, whatever the response holds.
	cr.byTerm[aEnd.term()] = created
	cr.byTerm[bEnd.term()] = created
	return nil
}

// claim records an existing cable as this run's: it is marked seen, so prune
// keeps it, and if it lacks the managed tag (created before cables were
// tagged, or patched by hand to exactly what the YAML declares) the tag is
// added, so from now on it is managed like the ports it joins.
func (cr *CableReconciler) claim(cable client.Object) {
	id := utils.GetIDFromObject(cable)
	if id == 0 {
		return
	}
	cr.client.MarkSeen("dcim", "cables", id)
	managed := cr.client.ManagedTagID()
	if managed == 0 || cableHasTag(cable, managed) {
		// The plan says for every object the sync looked at that it did; a
		// reader of it (the drift detector) tells a declared cable from one
		// nobody declares by this record.
		cr.client.Recorder().Record(client.ChangeRecord{
			Action: client.ActionUnchanged, App: "dcim", Endpoint: "cables",
			Object: fmt.Sprintf("id=%d", id), ID: id,
		})
		return
	}
	cr.logger.Info("│ Adopting cable ID %d: adding the managed tag", id)
	// Update sends nothing in a dry run but still records the change, so the
	// plan counts the adoption the apply will make.
	update := cr.client.Tags().InjectTag(map[string]interface{}{"tags": cable["tags"]}, managed)
	if err := cr.client.Update("dcim", "cables", id, update); err != nil {
		cr.logger.Warning("│ Could not tag cable ID %d: %v", id, err)
	}
}

// cableHasTag reports whether a fetched cable carries the tag with this ID.
func cableHasTag(cable client.Object, tagID int) bool {
	tags, _ := cable["tags"].([]interface{})
	for _, t := range tags {
		switch v := t.(type) {
		case map[string]interface{}:
			if utils.GetIDFromObject(v) == tagID {
				return true
			}
		case float64:
			if int(v) == tagID {
				return true
			}
		case int:
			if v == tagID {
				return true
			}
		}
	}
	return false
}

// updateCable updates an existing cable
func (cr *CableReconciler) updateCable(cable client.Object, link *models.LinkConfig) error {
	if link == nil {
		return nil
	}

	cableID := utils.GetIDFromObject(cable)
	if cableID == 0 {
		return fmt.Errorf("cable has no ID")
	}

	updates := make(map[string]interface{})

	if link.CableType != "" {
		updates["type"] = link.CableType
	}
	if link.Color != "" {
		updates["color"] = normalizeColor(link.Color)
	}
	if link.Length > 0 {
		updates["length"] = link.Length
	}
	if link.LengthUnit != "" {
		updates["length_unit"] = link.LengthUnit
	}

	// Only what differs is sent, and planned: a cable that already is as
	// declared is not a change.
	before := map[string]interface{}{}
	for key, want := range updates {
		if sameCableValue(cable[key], want) {
			delete(updates, key)
			continue
		}
		before[key] = cable[key]
	}
	if len(updates) == 0 {
		return nil
	}

	if cr.client.IsDryRun() {
		cr.logger.DryRun("UPDATE", "Cable ID %d with %v", cableID, updates)
		cr.client.Recorder().Record(client.ChangeRecord{
			Action: client.ActionUpdate, App: "dcim", Endpoint: "cables",
			Object: fmt.Sprintf("id=%d", cableID), Fields: updates, ID: cableID, Before: before,
		})
		return nil
	}

	return cr.client.Update("dcim", "cables", cableID, updates)
}

// deleteBlocking deletes a cable that occupies a port of the declared cable
// (forced, without the managed-tag check: the documented behaviour). It was
// found by the port's typed termination, never by an object ID alone.
func (cr *CableReconciler) deleteBlocking(cable client.Object, what string) error {
	cableID := utils.GetIDFromObject(cable)
	if cableID == 0 {
		return fmt.Errorf("cable has no ID")
	}
	cr.logger.Info("│ Deleting %s ID %d (forced)", what, cableID)
	if cr.client.IsDryRun() {
		cr.logger.DryRun("DELETE", "%s ID %d", what, cableID)
		cr.recordPlannedDelete(cableID)
	} else {
		if err := cr.client.Delete("dcim", "cables", cableID); err != nil {
			return err
		}
		cr.logger.Success("│ Deleted %s", what)
	}
	cr.forget(cable)
	return nil
}

// recordPlannedDelete puts into the plan a cable a dry run would delete.
func (cr *CableReconciler) recordPlannedDelete(cableID int) {
	cr.client.Recorder().Record(client.ChangeRecord{
		Action: client.ActionDelete, App: "dcim", Endpoint: "cables",
		Object: fmt.Sprintf("id=%d", cableID), ID: cableID,
	})
}

// sameCableValue compares what NetBox holds in a cable attribute with what
// the YAML declares for it. NetBox returns a choice as {value, label}, and a
// number as a float; an unset attribute as null or "".
func sameCableValue(have, want interface{}) bool {
	if m, ok := have.(map[string]interface{}); ok {
		have = m["value"]
	}
	if have == nil {
		have = ""
	}
	a, aNum := cableNumber(have)
	b, bNum := cableNumber(want)
	if aNum && bNum {
		return a == b
	}
	return fmt.Sprint(have) == fmt.Sprint(want)
}

func cableNumber(v interface{}) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	}
	return 0, false
}
