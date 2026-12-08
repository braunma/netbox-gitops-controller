// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// evaluateMAC handles a MAC address object whose value a person changed.
// Since NetBox 4.2 an interface's MAC is an object of its own, while the
// YAML writes it as the interface's mac_address. A changed value is a change
// of that key on the interface the MAC is assigned to: it is compared there,
// reported with the file and line of the interface, and staked by what the
// plan does to the interface. Before, it was listed as a field the YAML has
// no key for, while the sync set the YAML's MAC back as a new object.
// It reports false when the change is not of that shape; the caller then
// handles the MAC as any other object.
func (d *detector) evaluateMAC(id objectID, h history) bool {
	o, changed := h.fields["mac_address"]
	if !changed || h.created != nil || h.deleted != nil {
		return false
	}
	cur, _ := h.snapshot()
	ref := d.assignment(cur)
	p := partOf(ref.typ)
	if p == nil || p.fields["primary_mac_address"] == nil {
		return false
	}
	raw := d.raw[p.endpoint][ref.id]
	if raw == nil {
		return false
	}
	// The interface as it is now, with its MAC as the one change.
	entry := &client.ObjectChange{
		ObjectType: ref.typ, ObjectID: ref.id, Action: "update",
		User: h.last.User, Time: h.last.Time, Repr: text(raw, "name"),
		Post: map[string]interface{}(raw),
	}
	hi := history{
		fields: map[string]owned{"primary_mac_address": o},
		first:  entry, last: entry,
	}
	iface := objectID{typ: ref.typ, id: ref.id}
	before := len(d.rep.Findings)
	d.evaluatePart(p, iface, hi)
	if len(d.rep.Findings) == before {
		return false
	}
	d.stake(iface, hi, before)
	// The sync sets the YAML's MAC back as a new MAC object on the
	// interface, and makes it the primary one: that is undoing the change
	// as much as an update of the interface is.
	for _, r := range d.creates["dcim/mac-addresses"] {
		if utils.GetIDFromObject(r.Fields["assigned_object_id"]) != ref.id {
			continue
		}
		for i := before; i < len(d.rep.Findings); i++ {
			d.rep.Findings[i].staked = boolPtr(true)
		}
	}
	d.handled[id] = true
	return true
}
