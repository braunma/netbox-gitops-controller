// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// An IP address is its own object in NetBox and a line of an interface in
// the YAML. So a change to an address is first collected per interface —
// the one it sits on now and the one it sat on before, which is how an
// address moved from one interface to another is taken out at the old place
// and put in at the new — and each interface's addresses are then compared
// as one list.

// ifaceRef names an interface by NetBox type and ID.
type ifaceRef struct {
	typ string
	id  int
}

// addressTouch is one address a person changed, seen from one interface.
type addressTouch struct {
	id int
	h  history
	// before and now are the address before the person's changes and as it
	// is.
	before, now string
}

// addrOp is one change to the addresses an interface declares.
type addrOp struct {
	// op is "add", "remove" or "set".
	op      string
	address string
	// entry is the address to add; fields are the keys to set.
	entry  map[string]interface{}
	fields map[string]interface{}
}

// addressKeys are the keys of an address a person's change can be written
// to, by the name the change log has for them.
var addressKeys = map[string]string{
	"address": "address", "dns_name": "dns_name", "description": "description",
	"status": "status", "role": "role", "vrf": "vrf", "tags": "tags",
}

// assignment reads what an address is assigned to out of logged data.
func (d *detector) assignment(data map[string]interface{}) ifaceRef {
	id := utils.GetIDFromObject(data["assigned_object_id"])
	if id == 0 {
		return ifaceRef{}
	}
	switch t := data["assigned_object_type"].(type) {
	case string:
		return ifaceRef{t, id}
	case float64, int:
		return ifaceRef{d.objectTypes[utils.GetIDFromObject(t)], id}
	case map[string]interface{}:
		return ifaceRef{d.objectTypes[utils.GetIDFromObject(t["id"])], id}
	}
	return ifaceRef{}
}

// evaluateAddress sorts a changed address to the interfaces it concerns, or
// handles it as an object of its own when it sits on none.
func (d *detector) evaluateAddress(id objectID, h history) {
	cur, orig := h.snapshot()
	was, is := d.assignment(orig), d.assignment(cur)
	if h.deleted != nil {
		is = ifaceRef{}
	}
	touch := addressTouch{id: id.id, h: h, before: text(orig, "address"), now: text(cur, "address")}
	// Every interface the address sat on in the window is looked at, not
	// only the first and the last: the YAML may have recorded any of them.
	refs := []ifaceRef{was}
	known := map[ifaceRef]bool{was: true}
	for _, e := range d.changes[id] {
		for _, data := range []map[string]interface{}{e.Pre, e.Post} {
			if ref := d.assignment(data); ref.id != 0 && !known[ref] {
				known[ref] = true
				refs = append(refs, ref)
			}
		}
	}
	if !known[is] {
		refs = append(refs, is)
	}
	onInterface := false
	for _, ref := range refs {
		onInterface = onInterface || ref.id != 0
	}
	if !onInterface {
		d.evaluateObject(kindOf("ipam.ipaddress"), id, h)
		return
	}
	for _, ref := range refs {
		if ref.id == 0 {
			continue
		}
		if partOf(ref.typ) == nil {
			// On an FHRP group or something else the YAML has no place for.
			d.evaluateOther(id, h)
			return
		}
	}
	for _, ref := range refs {
		if ref.id != 0 {
			d.addressed[ref] = append(d.addressed[ref], touch)
		}
	}
}

// evaluateAddresses compares, per interface, the addresses people touched.
func (d *detector) evaluateAddresses() {
	refs := make([]ifaceRef, 0, len(d.addressed))
	for ref := range d.addressed {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].typ != refs[j].typ {
			return refs[i].typ < refs[j].typ
		}
		return refs[i].id < refs[j].id
	})
	for _, ref := range refs {
		d.evaluateInterfaceAddresses(ref, d.addressed[ref])
	}
}

func (d *detector) evaluateInterfaceAddresses(ref ifaceRef, touches []addressTouch) {
	p := partOf(ref.typ)
	iface := d.raw[p.endpoint][ref.id]
	if iface == nil {
		// The interface is gone, and its addresses with it.
		return
	}
	parentKind := kindOf(p.parent)
	parentID := idOf(iface[p.parentField])
	parentRaw := d.raw[parentKind.endpoint][parentID]
	if parentRaw == nil {
		return
	}
	var user string
	var at time.Time
	for _, t := range touches {
		if u, when := t.h.who(); when.After(at) {
			user, at = u, when
		}
	}
	mine, key := d.declaredFor(parentKind, parentID)
	if mine == nil {
		d.unmanaged(parentKind, parentRaw, user, at)
		return
	}
	name := text(iface, "name")
	declaredName := name
	if entries := d.changes[objectID{p.typ, ref.id}]; len(entries) > 0 {
		// Renamed by hand: the YAML still has it under the old name.
		if _, orig := d.read(entries).snapshot(); findEntry(mine.values[p.list], text(orig, "name")) != nil {
			declaredName = text(orig, "name")
		}
	}
	entry := findEntry(mine.values[p.list], declaredName)
	theirsParent := d.theirs[parentKind.typ][parentKind.key(d, parentRaw)]
	theirs := findEntry(valueOf(theirsParent, p.list), name)

	have := addresses(entry)
	held := addresses(theirs)
	want := cloneAddresses(have)
	var ops []addrOp
	unsupported := false

	for _, t := range touches {
		rawIP := d.raw["ipam/ip-addresses"][t.id]
		here := rawIP != nil && text(rawIP, "assigned_object_type") == ref.typ &&
			utils.GetIDFromObject(rawIP["assigned_object_id"]) == ref.id
		at := findAddress(want, t.before)
		if at < 0 {
			at = findAddress(want, t.now)
		}
		if !here {
			if at >= 0 {
				ops = append(ops, addrOp{op: "remove", address: text(want[at], "address")})
				want = append(want[:at], want[at+1:]...)
			}
			continue
		}
		their := findAddress(held, t.now)
		if their < 0 {
			// NetBox holds it, the export could not write it (see the
			// warnings: a global address inside a VRF prefix, say).
			unsupported = true
			continue
		}
		if at < 0 {
			ops = append(ops, addrOp{op: "add", address: t.now, entry: held[their]})
			want = append(want, held[their])
			continue
		}
		fields := map[string]interface{}{}
		for logged := range t.h.fields {
			key, ok := addressKeys[logged]
			if !ok {
				continue
			}
			if !same(key, want[at][key], held[their][key]) {
				fields[key] = held[their][key]
			}
		}
		if len(fields) == 0 {
			continue
		}
		ops = append(ops, addrOp{op: "set", address: text(want[at], "address"), fields: fields})
		for k, v := range fields {
			if empty(v) {
				delete(want[at], k)
			} else {
				want[at][k] = v
			}
		}
	}

	label := p.label + " " + declaredName
	if unsupported {
		d.add(Finding{
			Class: Unsupported, Kind: parentKind.label, Object: key, Entry: label, Field: "ip",
			User: user, Time: at, File: mine.file, Line: mine.line,
			Note: "an address was changed by hand, but NetBox holds it in a form the YAML cannot carry; see the warnings",
		})
	}
	if len(ops) == 0 {
		if !unsupported {
			d.rep.Recorded++
		}
		return
	}
	f := Finding{
		Class: Changed, Kind: parentKind.label, Object: key, Entry: label, Field: "ip",
		Old: addressList(have), New: addressList(want),
		User: user, Time: at, File: mine.file, Line: mine.line,
	}
	if b := d.base[parentKind.typ][key]; b != nil {
		if was := addresses(findEntry(b.values[p.list], declaredName)); !same("", addressList(was), addressList(have)) {
			f.Class = Conflict
			f.Note = "the YAML changed this interface's addresses too since the last sync; decide which side is right"
			d.stakeAddresses(&f, touches, ops)
			d.add(f)
			return
		}
	}
	f.edit = &edit{list: p.list, entry: declaredName, key: "ip", addresses: ops, wantAddresses: want}
	d.stakeAddresses(&f, touches, ops)
	d.add(f)
}

// addresses returns the addresses an interface entry declares, each as a
// mapping, with the primary mark on the address itself.
func addresses(entry map[string]interface{}) []map[string]interface{} {
	if entry == nil {
		return nil
	}
	one := func(v interface{}) map[string]interface{} {
		switch x := v.(type) {
		case string:
			return map[string]interface{}{"address": x}
		case map[string]interface{}:
			out := make(map[string]interface{}, len(x))
			for k, val := range x {
				out[k] = val
			}
			return out
		}
		return nil
	}
	var out []map[string]interface{}
	if ip := one(entry["ip"]); ip != nil {
		if role := text(entry, "address_role"); role != "" && text(ip, "address_role") == "" {
			ip["address_role"] = role
		}
		out = append(out, ip)
	}
	if list, ok := entry["ips"].([]interface{}); ok {
		for _, v := range list {
			if ip := one(v); ip != nil {
				out = append(out, ip)
			}
		}
	}
	return out
}

func cloneAddresses(list []map[string]interface{}) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(list))
	for _, m := range list {
		c := make(map[string]interface{}, len(m))
		for k, v := range m {
			c[k] = v
		}
		out = append(out, c)
	}
	return out
}

func addressList(list []map[string]interface{}) []interface{} {
	out := make([]interface{}, 0, len(list))
	for _, m := range list {
		out = append(out, m)
	}
	return out
}

// findAddress returns the position of an address in a list. Addresses are
// matched by host and mask, so "10.0.0.5/24" finds " 10.0.0.5/24".
func findAddress(list []map[string]interface{}, address string) int {
	want := canonicalAddress(address)
	if want == "" {
		return -1
	}
	for i, m := range list {
		if canonicalAddress(text(m, "address")) == want {
			return i
		}
	}
	return -1
}

func canonicalAddress(s string) string {
	s = strings.TrimSpace(s)
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.String()
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return a.String()
	}
	return s
}

// stakeAddresses marks a finding about an interface's addresses with the
// addresses it is about and whether a sync would undo the change: it would
// when it changes or deletes one of them, or creates again one that a
// person removed.
func (d *detector) stakeAddresses(f *Finding, touches []addressTouch, ops []addrOp) {
	stake := f.Class == Conflict
	for _, op := range ops {
		stake = stake || op.op == "remove"
	}
	for _, t := range touches {
		id := objectID{"ipam.ipaddress", t.id}
		d.handled[id] = true
		fields, deletes := d.plannedFor(id).changes()
		stake = stake || deletes || len(fields) > 0
		f.refs = append(f.refs, planRef{
			ep: "ipam/ip-addresses", id: t.id, fields: ownedBy(t.h, fields),
			owned: ownedNames(t.h), fresh: d.plannedFor(id) == nil,
		})
	}
	f.staked = boolPtr(stake)
}
