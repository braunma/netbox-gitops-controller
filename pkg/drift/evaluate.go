// SPDX-License-Identifier: Apache-2.0

package drift

// Evaluation: from the history of each changed object to findings.

import (
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
)

// evaluate turns the histories into findings.
func (d *detector) evaluate() {
	ids := make([]objectID, 0, len(d.changes))
	for id := range d.changes {
		ids = append(ids, id)
	}
	// Objects before their parts, so that a deleted or undeclared device
	// answers for its interfaces and addresses.
	sort.Slice(ids, func(i, j int) bool {
		if a, b := typeOrder(ids[i].typ), typeOrder(ids[j].typ); a != b {
			return a < b
		}
		if ids[i].typ != ids[j].typ {
			return ids[i].typ < ids[j].typ
		}
		return ids[i].id < ids[j].id
	})
	for _, id := range ids {
		h := d.read(d.changes[id])
		d.rep.Reverted += h.reverted
		d.rep.Overwritten += h.overwritten
		_, model, _ := strings.Cut(id.typ, ".")
		for _, lost := range h.lost {
			d.rep.Lost = append(d.rep.Lost, model+" "+lost)
		}
		if h.created == nil && h.deleted == nil && len(h.fields) == 0 {
			continue
		}
		if id.typ == "dcim.macaddress" && d.evaluateMAC(id, h) {
			continue
		}
		before := len(d.rep.Findings)
		switch {
		case id.typ == "ipam.ipaddress":
			d.evaluateAddress(id, h)
		case kindOf(id.typ) != nil:
			d.evaluateObject(kindOf(id.typ), id, h)
		case partOf(id.typ) != nil:
			d.evaluatePart(partOf(id.typ), id, h)
		default:
			d.evaluateOther(id, h)
		}
		d.stake(id, h, before)
	}
	d.evaluateAddresses()
	d.safetyNet(d.handled)
}

// stake marks the findings made for an object since `from` with whether a
// sync would undo what they are about.
func (d *detector) stake(id objectID, h history, from int) {
	if len(d.rep.Findings) == from {
		return
	}
	d.handled[id] = true
	p := d.plannedFor(id)
	fields, deletes := p.changes()
	owned := ownedBy(h, fields)
	for i := from; i < len(d.rep.Findings); i++ {
		f := &d.rep.Findings[i]
		// Of the fields a sync would set back, the finding answers for the
		// one it is about; a conflict next to it stays in the plan.
		ref := planRef{ep: d.endpointOf(id.typ), id: id.id, owned: ownedNames(h), fresh: p == nil}
		for _, name := range owned {
			if name == f.Field || planAliases[name] == f.Field {
				ref.fields = append(ref.fields, name)
			}
		}
		f.refs = append(f.refs, ref)
		if f.staked != nil {
			continue
		}
		switch f.Class {
		case Deleted, Conflict:
			f.staked = boolPtr(true)
		case Untagged:
			f.staked = boolPtr(false)
		default:
			f.staked = boolPtr(deletes || len(fields) > 0)
		}
	}
}

func typeOrder(typ string) int {
	switch {
	case typ == "ipam.ipaddress":
		return 2
	case kindOf(typ) != nil:
		return 0
	case partOf(typ) != nil:
		return 1
	}
	return 3
}

func (d *detector) add(f Finding) { d.rep.Findings = append(d.rep.Findings, f) }

// evaluateObject handles an object the YAML declares on its own: a device,
// a VLAN, a site.
func (d *detector) evaluateObject(k *kind, id objectID, h history) {
	cur, orig := h.snapshot()
	user, at := h.who()
	origKey, curKey := k.key(d, orig), k.key(d, cur)
	// The sync says which declaration it reconciled this object for.
	// Where it has not looked at the object (renamed by hand, deleted), the
	// identity it had before people changed it finds the declaration.
	var mine *declared
	key := origKey
	if dec := d.declaredBy(id); dec != nil && dec.kind == k {
		mine, key = dec, dec.key
	}
	if mine == nil {
		mine = d.head[k.typ][origKey]
	}
	if mine == nil {
		mine, key = d.head[k.typ][curKey], curKey
	}
	raw := d.raw[k.endpoint][id.id]

	if h.deleted != nil || raw == nil {
		if mine == nil || h.deleted == nil {
			return
		}
		if d.exists(k, key) {
			// Deleted, and created again since (by the next sync, or by
			// hand): the YAML's object is there.
			return
		}
		d.add(Finding{
			Class: Deleted, Kind: k.label, Object: key, User: user, Time: at,
			File: mine.file, Line: mine.line,
			Note: "deleted in NetBox, still declared: the next full sync creates it again. Remove it from the YAML to keep it deleted",
		})
		return
	}
	if mine == nil {
		d.unmanaged(k, raw, user, at)
		return
	}

	theirs := d.theirs[k.typ][k.key(d, raw)]
	var base map[string]interface{}
	if b := d.base[k.typ][origKey]; b != nil {
		base = b.values
	}
	c := &comparison{
		d: d, kind: k.label, object: key, file: mine.file, line: mine.line,
		fields: k.fields, keys: k.keys, mine: mine.values, theirs: orEmpty(theirs), base: base,
		absent: theirs == nil, raw: raw, id: id,
	}
	c.run(h)
}

// evaluateOther reports a change to something the detector does not write.
func (d *detector) evaluateOther(id objectID, h history) {
	if h.last == nil {
		return
	}
	if id.typ == "dcim.cabletermination" {
		// The two ends of a cable are logged with it; the cable's own
		// entry, or the deleted device's, answers for them.
		return
	}
	if h.deleted != nil {
		// Whether a sync creates it again is the plan's to say; the safety
		// net reports it then, with the file that declares it.
		_, orig := h.snapshot()
		if d.recreated(id, orig) == nil {
			d.rep.Recorded++
		}
		return
	}
	_, model, _ := strings.Cut(id.typ, ".")
	if h.created == nil {
		// Changed by hand. What of it a sync would set back is the safety
		// net's to report, with the file that declares the object; the rest
		// a sync leaves alone, and the YAML has no place for it.
		fields, _ := d.plannedFor(id).changes()
		if len(ownedBy(h, fields)) == 0 {
			d.rep.NotCarried = append(d.rep.NotCarried, model+" "+h.last.Repr+": "+strings.Join(ownedNames(h), ", "))
		}
		return
	}
	if p := d.plannedFor(id); p != nil {
		if fields, deletes := p.changes(); !deletes {
			// Made by hand and declared since: the sync reconciled it for a
			// declaration and keeps it. Adding the gitops tag is taking it
			// under management, not setting anything back; whatever else a
			// sync would write on it is the safety net's to report.
			undone := false
			for _, name := range ownedBy(h, fields) {
				undone = undone || name != "tags"
			}
			if !undone {
				d.handled[id] = true
				d.rep.Recorded++
			}
			return
		}
	}
	// Made by hand: nobody declares it. Whether a sync touches it (a cable
	// in the way of a declared one) is marked from the plan.
	user, at := h.who()
	f := Finding{
		Class: Unsupported, Kind: model, Object: h.last.Repr, User: user, Time: at,
		Note: "created by hand; the detector does not write this kind of object, so check whether the YAML should follow",
	}
	d.nameByDevice(&f, id, h)
	d.add(f)
}

// exists reports whether NetBox holds an object of a kind under an identity.
func (d *detector) exists(k *kind, key string) bool {
	if d.present == nil {
		d.present = map[string]map[string]bool{}
	}
	if d.present[k.typ] == nil {
		keys := make(map[string]bool, len(d.raw[k.endpoint]))
		for _, raw := range d.raw[k.endpoint] {
			keys[k.key(d, raw)] = true
		}
		d.present[k.typ] = keys
	}
	return d.present[k.typ][key]
}

func hasManagedTag(raw client.Object) bool {
	tags, _ := raw["tags"].([]interface{})
	for _, t := range tags {
		if m, ok := t.(map[string]interface{}); ok && m["slug"] == constants.ManagedTagSlug {
			return true
		}
	}
	return false
}
