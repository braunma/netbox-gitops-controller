// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/export"
)

// comparison holds the three versions of one object (or of one entry of an
// object): what the YAML says now, what NetBox holds, and what the YAML said
// at the last sync.
type comparison struct {
	d    *detector
	kind string
	// object names the declared object, entryLabel the part of it.
	object, entryLabel string
	file               string
	line               int
	// list and entry address the part in the file; empty for the object.
	list, entry string

	fields map[string][]string
	keys   map[string]bool

	mine, theirs, base map[string]interface{}
	// absent is true when NetBox holds the object but the export could not
	// put it into YAML terms.
	absent bool
	raw    client.Object
	// id is the NetBox object the comparison is about.
	id objectID

	done map[string]bool
}

// together lists the keys that only make sense as a set: NetBox rejects a
// tagged VLAN on an interface whose mode does not allow one, so a change to
// one of the three is recorded with the other two.
var together = [][]string{{"mode", "untagged_vlan", "tagged_vlans"}}

// unset is what an omitted key means, for the keys where that is not
// "nothing": the value NetBox holds when the YAML does not say.
var unset = map[string]interface{}{"status": "active", "enabled": true, "face": "front"}

func (c *comparison) finding(class Class, field string, o owned) Finding {
	return Finding{
		Class: class, Kind: c.kind, Object: c.object, Entry: c.entryLabel,
		Field: field, User: o.user, Time: o.at, File: c.file, Line: c.line,
	}
}

func (c *comparison) label() string {
	label := c.kind + " " + c.object
	if c.entryLabel != "" {
		label += " " + c.entryLabel
	}
	return label
}

// run evaluates every field a person owns.
func (c *comparison) run(h history) {
	c.done = map[string]bool{}
	fields := make([]string, 0, len(h.fields))
	for f := range h.fields {
		fields = append(fields, f)
	}
	sort.Strings(fields)

	if c.absent {
		// One finding for the object: its fields cannot be compared.
		user, at := h.who()
		f := c.finding(Unsupported, "", owned{user: user, at: at})
		f.Note = "changed by hand (" + strings.Join(fields, ", ") + "), but NetBox holds it in a form the YAML cannot carry; see the warnings"
		c.d.add(f)
		return
	}

	for _, field := range fields {
		o := h.fields[field]
		switch {
		case field == "tags":
			c.tags(o)
		case strings.HasPrefix(field, "custom_fields.") && c.fields[field] == nil:
			c.customField(strings.TrimPrefix(field, "custom_fields."), o)
		default:
			keys := c.yamlKeys(field)
			if len(keys) == 0 {
				c.notCarried(field, o)
				continue
			}
			for _, key := range keys {
				for _, k := range withCompanions(key) {
					if !c.keys[k] {
						continue
					}
					if k == "tagged_vlans" {
						c.vlans(h, o)
						continue
					}
					c.scalar(k, o)
				}
			}
		}
	}
}

// notCarried handles a field a person set that the YAML has no key for. A
// sync leaves most of them alone; one it writes all the same (it derives the
// value from something else the YAML says) is reported, because the person's
// value would be gone after it.
func (c *comparison) notCarried(field string, o owned) {
	planned, _ := c.d.plannedFor(c.id).changes()
	one := history{fields: map[string]owned{field: o}}
	if len(ownedBy(one, planned)) == 0 {
		c.d.rep.NotCarried = append(c.d.rep.NotCarried, c.label()+": "+field)
		return
	}
	f := c.finding(Unsupported, field, o)
	f.Note = "a sync would set " + field + " back, and the YAML has no key to record it under; change what the YAML says, or let the sync revert it"
	c.d.add(f)
}

func withCompanions(key string) []string {
	for _, set := range together {
		if contains(set, key) {
			return set
		}
	}
	return []string{key}
}

// yamlKeys returns the YAML keys a logged field is written as: the ones the
// kind names for it, else the key of the same name if the model has one.
func (c *comparison) yamlKeys(field string) []string {
	if keys, ok := c.fields[field]; ok {
		return keys
	}
	if c.keys[field] {
		return []string{field}
	}
	return nil
}

// scalar compares one key and records the result.
func (c *comparison) scalar(key string, o owned) {
	if c.done[key] {
		return
	}
	c.done[key] = true
	old, now := c.mine[key], c.theirs[key]
	if same(key, old, now) {
		c.d.rep.Recorded++
		return
	}
	f := c.finding(Changed, key, o)
	f.Old, f.New = old, now
	if c.base != nil && !same(key, c.base[key], old) {
		f.Class = Conflict
		f.Note = fmt.Sprintf("the YAML changed this too since the last sync (it was %s then); decide which side is right", show(c.base[key]))
		c.d.add(f)
		return
	}
	value := now
	if empty(value) {
		// Left out would mean "whatever the default is"; say it.
		value = unset[key]
	}
	f.edit = &edit{
		list: c.list, entry: c.entry,
		keys: spellings(key), value: value, key: key,
	}
	if key == "name" && c.list == "" {
		f.Note = "renamed in NetBox; other entries that name it (peer_device, parent_device, node) are not rewritten"
	}
	c.d.add(f)
}

// spellings returns the ways a key may be written in a file, the short one
// first.
func spellings(key string) []string {
	return append([]string{key}, export.LongKeys(key)...)
}

// names reads a logged list of names (tags are logged by name).
func names(value interface{}) []string {
	list, _ := value.([]interface{})
	out := make([]string, 0, len(list))
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func stringsOf(value interface{}) []string {
	switch list := value.(type) {
	case []interface{}:
		out := make([]string, 0, len(list))
		for _, v := range list {
			out = append(out, fmt.Sprint(v))
		}
		return out
	case []string:
		return list
	}
	return nil
}

// patch applies what a person added to and removed from a list to the list
// the YAML has. The YAML's own additions since the last sync stay: writing
// NetBox's whole list over them would undo a merged change.
func patch(mine, added, removed []string) []string {
	gone := map[string]bool{}
	for _, r := range removed {
		gone[r] = true
	}
	have := map[string]bool{}
	var out []string
	for _, m := range mine {
		if !gone[m] && !have[m] {
			out = append(out, m)
			have[m] = true
		}
	}
	sort.Strings(added)
	for _, a := range added {
		if !have[a] {
			out = append(out, a)
			have[a] = true
		}
	}
	return out
}

// difference returns what is in a and not in b.
func difference(a, b []string) []string {
	in := map[string]bool{}
	for _, v := range b {
		in[v] = true
	}
	var out []string
	for _, v := range a {
		if !in[v] {
			out = append(out, v)
		}
	}
	return out
}

func sameSet(a, b []string) bool {
	return len(difference(a, b)) == 0 && len(difference(b, a)) == 0
}

// tags records a change to an object's tags.
func (c *comparison) tags(o owned) {
	before, after := names(o.orig), names(o.cur)
	slug := map[string]string{}
	for _, t := range c.d.raw["extras/tags"] {
		slug[text(t, "name")] = text(t, "slug")
	}
	toSlugs := func(list []string) []string {
		var out []string
		for _, name := range list {
			s := slug[name]
			if s == "" || s == constants.ManagedTagSlug || s == constants.StateTagSlug {
				continue
			}
			out = append(out, s)
		}
		return out
	}

	// Without the managed tag the object is out of the controller's hands:
	// it is no longer pruned, and a rename no longer finds it.
	if contains(before, constants.ManagedTagName) && !contains(after, constants.ManagedTagName) && !hasManagedTag(c.raw) {
		f := c.finding(Untagged, "tags", o)
		f.Note = "the gitops tag was removed by hand: the object is declared but no longer counts as managed (it is not pruned, and rename_from does not find it). The next sync puts the tag back"
		c.d.add(f)
	}

	if !c.keys["tags"] {
		return
	}
	added := toSlugs(difference(after, before))
	removed := toSlugs(difference(before, after))
	if len(added) == 0 && len(removed) == 0 {
		return
	}
	mine := stringsOf(c.mine["tags"])
	want := patch(mine, added, removed)
	if sameSet(mine, want) {
		c.d.rep.Recorded++
		return
	}
	f := c.finding(Changed, "tags", o)
	f.Old, f.New = toList(mine), toList(want)
	f.edit = &edit{list: c.list, entry: c.entry, keys: []string{"tags"}, key: "tags", value: toList(want),
		added: difference(want, mine), removed: difference(mine, want)}
	c.d.add(f)
}

func toList(values []string) []interface{} {
	out := make([]interface{}, 0, len(values))
	for _, v := range values {
		out = append(out, v)
	}
	return out
}

// vlans records a change to an interface's tagged VLANs, as names.
func (c *comparison) vlans(h history, o owned) {
	if c.done["tagged_vlans"] {
		return
	}
	c.done["tagged_vlans"] = true
	mine := stringsOf(c.mine["tagged_vlans"])
	logged, ok := h.fields["tagged_vlans"]
	if !ok {
		// Only the mode or the untagged VLAN was changed by hand: nobody
		// touched the tagged VLANs, and the YAML's list stands, with any
		// VLAN it added since the last sync.
		c.d.rep.Recorded++
		return
	}
	// Only what the person added and removed, so a VLAN the YAML added
	// since the last sync stays.
	name := func(list []interface{}) []string {
		var out []string
		for _, v := range list {
			if n := c.d.ref("ipam/vlans", v, "name"); n != "" {
				out = append(out, n)
			}
		}
		return out
	}
	before, _ := logged.orig.([]interface{})
	after, _ := logged.cur.([]interface{})
	b, a := name(before), name(after)
	want := patch(mine, difference(a, b), difference(b, a))
	o = logged
	if sameSet(mine, want) {
		c.d.rep.Recorded++
		return
	}
	f := c.finding(Changed, "tagged_vlans", o)
	f.Old, f.New = toList(mine), toList(want)
	f.edit = &edit{list: c.list, entry: c.entry, keys: []string{"tagged_vlans"}, key: "tagged_vlans", value: toList(want),
		added: difference(want, mine), removed: difference(mine, want)}
	c.d.add(f)
}

// customField records a change to a custom field — if the YAML declares
// that field on this object. One it does not declare belongs to whoever
// set it (a scan, a person) and a sync leaves it alone.
func (c *comparison) customField(name string, o owned) {
	mine, _ := c.mine["custom_fields"].(map[string]interface{})
	old, declared := mine[name]
	if !declared {
		c.d.rep.Undeclared++
		return
	}
	theirs, _ := c.theirs["custom_fields"].(map[string]interface{})
	now := theirs[name]
	if now == nil {
		// The export leaves out what it cannot write as a scalar; the log
		// has the plain value.
		now = o.cur
	}
	if same("", old, now) {
		c.d.rep.Recorded++
		return
	}
	f := c.finding(Changed, "custom_fields."+name, o)
	f.Old, f.New = old, now
	if base, _ := c.base["custom_fields"].(map[string]interface{}); c.base != nil && !same("", base[name], old) {
		f.Class = Conflict
		f.Note = fmt.Sprintf("the YAML changed this too since the last sync (it was %s then); decide which side is right", show(base[name]))
		c.d.add(f)
		return
	}
	f.edit = &edit{list: c.list, entry: c.entry, sub: "custom_fields", keys: []string{name}, key: name, value: now}
	c.d.add(f)
}

// evaluatePart handles an object the YAML declares inside another one.
func (d *detector) evaluatePart(p *part, id objectID, h history) {
	cur, orig := h.snapshot()
	user, at := h.who()
	parentKind := kindOf(p.parent)
	parentID := idOf(orig[p.parentField])
	if parentID == 0 {
		parentID = idOf(cur[p.parentField])
	}
	parentRaw := d.raw[parentKind.endpoint][parentID]
	if parentRaw == nil {
		// The device is gone; its own finding says so.
		return
	}
	mine, key := d.declaredFor(parentKind, parentID)
	if mine == nil {
		d.unmanaged(parentKind, parentRaw, user, at)
		return
	}
	theirsParent := d.theirs[parentKind.typ][parentKind.key(d, parentRaw)]
	origName, curName := text(orig, "name"), text(cur, "name")
	if origName == "" || (findEntry(mine.values[p.list], origName) == nil && findEntry(mine.values[p.list], curName) != nil) {
		// Created by hand (it had no name before), or the YAML has the new
		// name already.
		origName = curName
	}
	label := p.label + " " + origName
	entry := findEntry(mine.values[p.list], origName)
	raw := d.raw[p.endpoint][id.id]

	if h.deleted != nil || raw == nil {
		if entry == nil || h.deleted == nil {
			return
		}
		for _, other := range d.raw[p.endpoint] {
			if idOf(other[p.parentField]) == parentID && text(other, "name") == origName {
				// Deleted, and created again since.
				return
			}
		}
		d.add(Finding{
			Class: Deleted, Kind: parentKind.label, Object: key, Entry: label, User: user, Time: at,
			File: mine.file, Line: mine.line,
			Note: "deleted in NetBox, still declared: the next full sync creates it again. Remove it from the YAML to keep it deleted",
		})
		return
	}

	theirs := findEntry(valueOf(theirsParent, p.list), curName)
	if entry == nil && h.created != nil {
		// A new interface on a declared device: declaring it is all the
		// adoption there is.
		value := map[string]interface{}{"name": curName}
		for k, v := range theirs {
			// Its cable is the cable's finding, and an address is added
			// by the address's.
			if k != "link" && k != "ip" && k != "ips" && k != "address_role" {
				value[k] = v
			}
		}
		d.add(Finding{
			Class: Changed, Kind: parentKind.label, Object: key, Entry: p.label + " " + curName,
			User: user, Time: at, File: mine.file, Line: mine.line, New: value,
			Note: "created by hand on a declared " + parentKind.label,
			edit: &edit{list: p.list, entry: curName, add: value},
		})
		return
	}

	var base map[string]interface{}
	if b := d.base[parentKind.typ][key]; b != nil {
		base = findEntry(b.values[p.list], origName)
		if base == nil {
			base = map[string]interface{}{}
		}
	}
	c := &comparison{
		d: d, kind: parentKind.label, object: key, entryLabel: label,
		file: mine.file, line: mine.line, list: p.list, entry: origName,
		fields: p.fields, keys: p.keys,
		mine: orEmpty(entry), theirs: orEmpty(theirs), base: base,
		absent: theirsParent == nil, raw: raw, id: id,
	}
	c.run(h)
}

func valueOf(m map[string]interface{}, key string) interface{} {
	if m == nil {
		return nil
	}
	return m[key]
}

func orEmpty(m map[string]interface{}) map[string]interface{} {
	if m == nil {
		return map[string]interface{}{}
	}
	return m
}

// declaredFor finds the declaration of an object by its ID: under the
// identity it had before a person renamed or moved it, else under the one it
// has now.
func (d *detector) declaredFor(k *kind, id int) (*declared, string) {
	if dec := d.declaredBy(objectID{k.typ, id}); dec != nil && dec.kind == k {
		return dec, dec.key
	}
	raw := d.raw[k.endpoint][id]
	if entries := d.changes[objectID{k.typ, id}]; len(entries) > 0 {
		_, orig := d.read(entries).snapshot()
		if key := k.key(d, orig); d.head[k.typ][key] != nil {
			return d.head[k.typ][key], key
		}
	}
	if raw == nil {
		return nil, ""
	}
	key := k.key(d, raw)
	return d.head[k.typ][key], key
}

// unmanaged records, once, an object nobody declares.
func (d *detector) unmanaged(k *kind, raw client.Object, user string, at time.Time) {
	key := k.key(d, raw)
	if d.seen[k.typ+"/"+key] {
		return
	}
	d.seen[k.typ+"/"+key] = true
	note := "exists in NetBox and is not declared; the netbox_export job writes it into the YAML"
	managed := hasManagedTag(raw)
	if managed {
		note = "carries the gitops tag but is not declared: a pruning sync keeps it until a merge request declares it or lists it in deletions.yaml"
	}
	f := Finding{Class: Unmanaged, Kind: k.label, Object: key, User: user, Time: at, Note: note}
	if managed && d.base != nil && d.base[k.typ][key] != nil {
		// Declared at the last sync and not any more: taking it out was a
		// change to the YAML, merged and not applied yet. That is the
		// YAML's word, and must not hold up the sync that carries it out.
		f.Note = "was taken out of the YAML since the last sync and changed by hand after that: the next pruning sync deletes it as the YAML says, with what was changed on it"
		f.staked = boolPtr(false)
	}
	d.add(f)
}

// same compares two values of a YAML key the way a sync would: an omitted
// key, an empty string and an empty list are one thing, a list of names is
// a set, surrounding whitespace does not count, and 2 is 2.0.
func same(key string, a, b interface{}) bool {
	return reflect.DeepEqual(normal(key, a), normal(key, b))
}

func normal(key string, v interface{}) interface{} {
	if empty(v) {
		if d, ok := unset[key]; ok {
			return normal("", d)
		}
		return nil
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case uint64:
		return float64(x)
	case []string:
		return normal(key, toList(x))
	case []interface{}:
		out := make([]interface{}, 0, len(x))
		scalars := true
		for _, item := range x {
			n := normal("", item)
			if n == nil {
				continue
			}
			if _, isMap := n.(map[string]interface{}); isMap {
				scalars = false
			}
			out = append(out, n)
		}
		if scalars {
			sort.Slice(out, func(i, j int) bool { return fmt.Sprint(out[i]) < fmt.Sprint(out[j]) })
		}
		return out
	case map[string]interface{}:
		out := map[string]interface{}{}
		for k, item := range x {
			if n := normal(k, item); n != nil {
				out[k] = n
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	return v
}

func empty(v interface{}) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(x) == ""
	case []interface{}:
		return len(x) == 0
	case []string:
		return len(x) == 0
	case map[string]interface{}:
		return len(x) == 0
	}
	return false
}

// sameLogged compares two values of one field of the change log.
func sameLogged(a, b interface{}) bool {
	return reflect.DeepEqual(normal("", a), normal("", b))
}

// show renders a value for a message.
func show(v interface{}) string {
	if empty(v) {
		return "not set"
	}
	switch x := v.(type) {
	case string:
		return fmt.Sprintf("%q", x)
	case []interface{}:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			parts = append(parts, strings.Trim(show(item), `"`))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]interface{}:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+": "+strings.Trim(show(x[k]), `"`))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return fmt.Sprint(v)
}
