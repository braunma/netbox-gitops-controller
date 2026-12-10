// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"fmt"
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// The plan of a full sync is the complete difference between the YAML and
// NetBox, for every kind of object the sync manages and by the sync's own
// rules. The detector uses it for three things it must not work out a
// second time, because a second set of rules can disagree with the first:
//
//   - which declaration a NetBox object belongs to (the plan records, for
//     every object the sync looked at, the declared object it did so for);
//   - whether a sync would undo what a person did (it would, exactly when
//     the plan changes the object), which is what the exit code means;
//   - that nothing a sync would undo is left out of the report: whatever
//     the plan changes on an object a person wrote, and no finding covers,
//     is reported for a person to look at, whatever kind of object it is.

// planned is what the plan says about one NetBox object.
type planned struct {
	records []client.ChangeRecord
}

// subject returns the declared object the sync looked at this one for.
func (p *planned) subject() interface{} {
	if p == nil {
		return nil
	}
	for _, r := range p.records {
		if r.Subject != nil {
			return r.Subject
		}
	}
	return nil
}

// changes reports whether a sync would update or delete the object, and
// which fields it would write.
func (p *planned) changes() (fields []string, deletes bool) {
	if p == nil {
		return nil, false
	}
	seen := map[string]bool{}
	for _, r := range p.records {
		switch r.Action {
		case client.ActionDelete:
			deletes = true
		case client.ActionUpdate:
			for f := range r.Fields {
				if !seen[f] {
					seen[f] = true
					fields = append(fields, f)
				}
			}
		}
	}
	sort.Strings(fields)
	return fields, deletes
}

// indexPlan sorts the plan by the object each record is about.
func (d *detector) indexPlan(records []client.ChangeRecord) {
	d.plan = map[string]map[int]*planned{}
	d.creates = map[string][]client.ChangeRecord{}
	for _, r := range records {
		ep := r.App + "/" + r.Endpoint
		if r.ID == 0 {
			if r.Action == client.ActionCreate {
				d.creates[ep] = append(d.creates[ep], r)
			}
			continue
		}
		if d.plan[ep] == nil {
			d.plan[ep] = map[int]*planned{}
		}
		p := d.plan[ep][r.ID]
		if p == nil {
			p = &planned{}
			d.plan[ep][r.ID] = p
		}
		p.records = append(p.records, r)
	}
}

// endpoints of the kinds of object whose change log entries carry no URL
// any more (the object is gone) and that no kind or part describes.
var otherEndpoints = map[string]string{
	"dcim.cable": "dcim/cables", "dcim.frontport": "dcim/front-ports", "dcim.rearport": "dcim/rear-ports",
	"dcim.module": "dcim/modules", "dcim.modulebay": "dcim/module-bays", "dcim.devicebay": "dcim/device-bays",
	"dcim.powerport": "dcim/power-ports", "dcim.poweroutlet": "dcim/power-outlets",
	"dcim.powerfeed": "dcim/power-feeds", "dcim.powerpanel": "dcim/power-panels",
	"dcim.consoleport": "dcim/console-ports", "dcim.consoleserverport": "dcim/console-server-ports",
	"dcim.devicetype": "dcim/device-types", "dcim.moduletype": "dcim/module-types",
	"dcim.manufacturer": "dcim/manufacturers", "dcim.inventoryitem": "dcim/inventory-items",
	"ipam.service": "ipam/services", "ipam.iprange": "ipam/ip-ranges", "ipam.aggregate": "ipam/aggregates",
	"ipam.asn": "ipam/asns", "ipam.rir": "ipam/rirs", "ipam.routetarget": "ipam/route-targets",
	"extras.customfield": "extras/custom-fields",
}

// endpointOf returns where a kind of object is listed.
func (d *detector) endpointOf(typ string) string {
	if ep := d.endpoints[typ]; ep != "" {
		return ep
	}
	if k := kindOf(typ); k != nil {
		return k.endpoint
	}
	if p := partOf(typ); p != nil {
		return p.endpoint
	}
	return otherEndpoints[typ]
}

// plannedFor returns what the plan says about an object, nil when the sync
// did not look at it.
func (d *detector) plannedFor(id objectID) *planned {
	return d.plan[d.endpointOf(id.typ)][id.id]
}

// declaredBy returns the declaration the sync reconciled an object for.
func (d *detector) declaredBy(id objectID) *declared {
	if subject := d.plannedFor(id).subject(); subject != nil {
		return d.subjects[subject]
	}
	return nil
}

// recreated returns the record with which a sync would create again an
// object a person deleted: a planned create whose lookup the deleted object
// answered to.
func (d *detector) recreated(id objectID, deleted map[string]interface{}) *client.ChangeRecord {
	creates := d.creates[d.endpointOf(id.typ)]
	if id.typ == "dcim.cable" {
		return d.recabled(id.id, creates)
	}
	for i := range creates {
		r := &creates[i]
		if len(r.Lookup) == 0 {
			continue
		}
		match := true
		for key, want := range r.Lookup {
			if !sameLookup(deleted, key, want) {
				match = false
				break
			}
		}
		if match {
			return r
		}
	}
	return nil
}

// recabled finds the planned cable that would replace a deleted one: a
// cable has no identity but its ends, and the ends of a deleted cable are in
// the change log as entries of their own.
func (d *detector) recabled(cableID int, creates []client.ChangeRecord) *client.ChangeRecord {
	type end struct {
		typ string
		id  int
	}
	ends := map[end]bool{}
	for id, entries := range d.changes {
		if id.typ != "dcim.cabletermination" {
			continue
		}
		for _, e := range entries {
			if e.Action != "delete" || utils.GetIDFromObject(e.Pre["cable"]) != cableID {
				continue
			}
			typ, _ := e.Pre["termination_type"].(string)
			if typ == "" {
				typ = d.objectTypes[utils.GetIDFromObject(e.Pre["termination_type"])]
			}
			ends[end{typ, utils.GetIDFromObject(e.Pre["termination_id"])}] = true
		}
	}
	if len(ends) == 0 {
		return nil
	}
	for i := range creates {
		for _, side := range []string{"a_terminations", "b_terminations"} {
			for _, t := range terminations(creates[i].Fields[side]) {
				typ, _ := t["object_type"].(string)
				if ends[end{typ, utils.GetIDFromObject(t["object_id"])}] {
					return &creates[i]
				}
			}
		}
	}
	return nil
}

// terminations reads the ends of a cable out of a payload.
func terminations(v interface{}) []map[string]interface{} {
	switch list := v.(type) {
	case []map[string]interface{}:
		return list
	case []interface{}:
		var out []map[string]interface{}
		for _, item := range list {
			if m, ok := item.(map[string]interface{}); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// sameLookup compares one key of a lookup ("site_id": 3, "name": "x") with
// the logged data of an object ("site": 3, "name": "x").
func sameLookup(data map[string]interface{}, key string, want interface{}) bool {
	have, ok := data[key]
	if !ok {
		have, ok = data[strings.TrimSuffix(key, "_id")]
	}
	if !ok {
		return false
	}
	if a, b := utils.GetIDFromObject(have), utils.GetIDFromObject(want); a != 0 || b != 0 {
		if _, isText := want.(string); !isText {
			return a == b
		}
	}
	return fmt.Sprint(have) == fmt.Sprint(want)
}

// ownedBy returns the fields of a planned update that a person wrote last.
// The plan names fields as the API takes them and the change log as the
// model has them; where the two differ, both are tried.
func ownedBy(h history, fields []string) []string {
	var out []string
	for _, f := range fields {
		if f == "custom_fields" {
			for logged := range h.fields {
				if strings.HasPrefix(logged, "custom_fields.") {
					out = append(out, logged)
				}
			}
			continue
		}
		for _, name := range []string{f, f + "_id", strings.TrimSuffix(f, "_id"), planAliases[f]} {
			if _, ok := h.fields[name]; ok && name != "" {
				out = append(out, f)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

var planAliases = map[string]string{
	"role": "device_role", "device_role": "role",
	"primary_mac_address": "mac_address", "mac_address": "primary_mac_address",
}

// safetyNet reports what a sync would undo that nothing has reported yet.
// handled says which objects have a finding of their own.
func (d *detector) safetyNet(handled map[objectID]bool) {
	ids := make([]objectID, 0, len(d.changes))
	for id := range d.changes {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if ids[i].typ != ids[j].typ {
			return ids[i].typ < ids[j].typ
		}
		return ids[i].id < ids[j].id
	})
	for _, id := range ids {
		if handled[id] {
			continue
		}
		h := d.read(d.changes[id])
		if h.last == nil {
			continue
		}
		user, at := h.who()
		_, model, _ := strings.Cut(id.typ, ".")
		f := Finding{Class: Unsupported, Kind: model, Object: h.last.Repr, User: user, Time: at, staked: boolPtr(true)}
		d.nameByDevice(&f, id, h)

		if h.deleted != nil {
			_, orig := h.snapshot()
			r := d.recreated(id, orig)
			if r == nil {
				continue
			}
			f.Class = Deleted
			if id.typ == "dcim.cable" && r.Object != "" {
				// A cable is known by its ends, not by its number.
				f.Object = r.Object
			}
			f.Note = "deleted in NetBox, still declared: the next full sync creates it again. Remove it from the YAML to keep it deleted"
			d.place(&f, r.Subject)
			d.add(f)
			continue
		}
		p := d.plannedFor(id)
		fields, deletes := p.changes()
		f.refs = []planRef{{ep: d.endpointOf(id.typ), id: id.id, fields: ownedBy(h, fields), owned: ownedNames(h)}}
		if deletes && (h.created != nil || len(h.fields) > 0) {
			// A part of something that has a finding of its own (a port of
			// a renamed device), or of something the YAML took out since
			// the last sync, goes with it.
			if top, ok := d.topOf(id, h); ok {
				if d.handled[top] {
					continue
				}
				if k := kindOf(top.typ); k != nil && d.base != nil {
					if raw := d.raw[k.endpoint][top.id]; raw != nil {
						key := k.key(d, raw)
						if d.base[k.typ][key] != nil && d.head[k.typ][key] == nil {
							continue
						}
					}
				}
			}
			f.Class = Unmanaged
			f.Note = "changed by hand and not declared: the next pruning sync deletes it, with what was changed on it"
			d.add(f)
			continue
		}
		owned := ownedBy(h, fields)
		if len(owned) == 0 {
			continue
		}
		f.Note = "a sync would set " + strings.Join(owned, ", ") +
			" back to what the YAML says; the detector could not put the change into the YAML, so do it by hand or let the sync revert it"
		d.place(&f, p.subject())
		d.add(f)
	}
}

// nameByDevice names a finding about a part of a device (a power port
// "PSU1") with the device, as Object, and the part as Entry: the part's own
// name is the same on every server.
func (d *detector) nameByDevice(f *Finding, id objectID, h history) {
	if id.typ == "ipam.ipaddress" {
		return
	}
	top, ok := d.topOf(id, h)
	if !ok {
		return
	}
	if k := kindOf(top.typ); k != nil {
		if raw := d.raw[k.endpoint][top.id]; raw != nil && text(raw, "name") != "" {
			f.Object, f.Entry = text(raw, "name"), h.last.Repr
		}
	}
}

// topOf returns the device or virtual machine an object is a part of.
func (d *detector) topOf(id objectID, h history) (objectID, bool) {
	data, _ := h.snapshot()
	if id.typ == "ipam.ipaddress" {
		ref := d.assignment(data)
		p := partOf(ref.typ)
		if p == nil {
			return objectID{}, false
		}
		if iface := d.raw[p.endpoint][ref.id]; iface != nil {
			if parent := idOf(iface[p.parentField]); parent != 0 {
				return objectID{p.parent, parent}, true
			}
		}
		return objectID{}, false
	}
	for key, typ := range map[string]string{"device": "dcim.device", "virtual_machine": "virtualization.virtualmachine"} {
		if parent := idOf(data[key]); parent != 0 {
			return objectID{typ, parent}, true
		}
	}
	return objectID{}, false
}

// place gives a finding the file and line of the declaration it belongs to.
func (d *detector) place(f *Finding, subject interface{}) {
	if dec := d.subjects[subject]; dec != nil {
		f.File, f.Line = dec.file, dec.line
		return
	}
	if origin, ok := d.opts.Head.Origins[subject]; ok && subject != nil {
		f.File, f.Line = origin.File, origin.Line
	}
}

// planRef names a NetBox object a finding is about, and the fields of it
// that a sync would have set back.
type planRef struct {
	ep     string
	id     int
	fields []string
	// owned are all the fields of the object a person wrote last, by the
	// names the change log has for them.
	owned []string
	// fresh is set when the sync had not looked at the object before the
	// write: nobody declared it.
	fresh bool
}

// ownedNames lists the fields of a history a person wrote last.
func ownedNames(h history) []string {
	out := make([]string, 0, len(h.fields))
	for f := range h.fields {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

func boolPtr(b bool) *bool { return &b }

// Violation is something a second plan shows after the findings were
// written that the first plan did not: the write did not do what it claimed.
type Violation struct {
	Endpoint, Object string
	Reason           string
}

func (v Violation) String() string {
	return fmt.Sprintf("%s %s: %s", v.Endpoint, v.Object, v.Reason)
}

// Prove compares the plan of a full sync before the findings were written
// with the plan after. Writing what people changed into the YAML may only
// ever make the plan smaller: a change the second plan holds and the first
// did not is the write's own doing, and so is a field of a written finding
// that the second plan would still set back.
func Prove(rep *Report, before, after []client.ChangeRecord) []Violation {
	type key struct {
		action     client.ChangeAction
		ep, object string
		id         int
	}
	had := map[key]map[string]bool{}
	index := func(r client.ChangeRecord) key {
		k := key{action: r.Action, ep: r.App + "/" + r.Endpoint, id: r.ID}
		if r.ID == 0 {
			k.object = r.Object
		}
		return k
	}
	for _, r := range before {
		if r.Action == client.ActionUnchanged {
			continue
		}
		k := index(r)
		if had[k] == nil {
			had[k] = map[string]bool{}
		}
		for f := range r.Fields {
			had[k][f] = true
		}
	}
	// What the written findings are about: the fields each answers for, the
	// fields of the object people wrote, and whether the sync had looked at
	// the object before.
	type about struct {
		fields, owned map[string]bool
		fresh         bool
	}
	written := map[string]map[int]*about{}
	for _, f := range rep.Findings {
		if !f.Written {
			continue
		}
		for _, ref := range f.refs {
			if written[ref.ep] == nil {
				written[ref.ep] = map[int]*about{}
			}
			a := written[ref.ep][ref.id]
			if a == nil {
				a = &about{fields: map[string]bool{}, owned: map[string]bool{}, fresh: ref.fresh}
				written[ref.ep][ref.id] = a
			}
			for _, name := range ref.fields {
				a.fields[name] = true
			}
			for _, name := range ref.owned {
				a.owned[name] = true
			}
		}
	}
	ownedField := func(a *about, field string) bool {
		for _, name := range []string{field, field + "_id", strings.TrimSuffix(field, "_id"), planAliases[field]} {
			if name != "" && a.owned[name] {
				return true
			}
		}
		return false
	}
	var out []Violation
	for _, r := range after {
		if r.Action == client.ActionUnchanged {
			continue
		}
		k := index(r)
		ep := k.ep
		label := r.Object
		if r.ID != 0 {
			label = fmt.Sprintf("%s (ID %d)", r.Object, r.ID)
		}
		a := written[ep][r.ID]
		fields, known := had[k]
		// An object the first plan deleted, it replaced: the declaration it
		// belongs to was not found on it (renamed by hand, or a part of
		// something renamed) and was created anew. With the write the sync
		// finds it again, and what it sets on it now, the first plan set by
		// replacing it.
		_, replaced := had[key{action: client.ActionDelete, ep: ep, id: r.ID}]
		replaced = replaced && r.ID != 0
		if !known && r.Action == client.ActionUpdate && (a != nil || replaced) {
			// The object of a written finding is now declared, or declared
			// differently, and the sync updates it for the first time. That
			// is what recording it means, as long as the sync does not set
			// back what the person wrote. Taking an object nobody declared
			// under management adds the gitops tag; that is no setting back.
			if a == nil {
				continue
			}
			for f := range r.Fields {
				if f == "tags" && a.fresh {
					continue
				}
				if ownedField(a, f) {
					out = append(out, Violation{ep, label, "a sync would now set " + f + " back although the object was written into the YAML"})
				}
			}
			continue
		}
		if !known {
			out = append(out, Violation{ep, label, fmt.Sprintf("a sync would now %s it, which it would not have before the write", r.Action)})
			continue
		}
		if r.Action != client.ActionUpdate {
			continue
		}
		for f := range r.Fields {
			if !fields[f] {
				out = append(out, Violation{ep, label, "a sync would now change " + f + ", which it would not have before the write"})
			}
		}
		if a == nil {
			continue
		}
		for f := range a.fields {
			if _, still := r.Fields[f]; still {
				out = append(out, Violation{ep, label, "a sync would still set " + f + " back although it was written into the YAML"})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}
