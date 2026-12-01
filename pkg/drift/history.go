// SPDX-License-Identifier: Apache-2.0

package drift

// History: who owns which field of an object, from its change log.

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
)

// owned is a field whose current value a person wrote.
type owned struct {
	// orig is the value before the first of the person's changes in a row,
	// cur the value after the last.
	orig, cur interface{}
	user      string
	at        time.Time
}

// history is what the change log says about one object.
type history struct {
	// fields are the fields a person wrote last, net of what was changed
	// back.
	fields map[string]owned
	// reverted and overwritten count fields that need no action; lost
	// describes the overwritten ones.
	reverted, overwritten int
	lost                  []string
	// created is set when a person created the object, deleted when a
	// person deleted it and nobody has re-created it.
	created, deleted *client.ObjectChange
	// last is the object's newest entry, first its oldest in the window.
	first, last *client.ObjectChange
}

// read works out who owns which field of an object. The entries are walked
// from the newest back: the first one to touch a field decides whose it is,
// and as long as the entries before it are a person's too, the value the
// person started from moves further back.
func (d *detector) read(entries []client.ObjectChange) history {
	h := history{fields: map[string]owned{}}
	if len(entries) == 0 {
		return h
	}
	h.first, h.last = &entries[0], &entries[len(entries)-1]

	closed := map[string]bool{}
	open := map[string]owned{}
	synced := false
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		person := !d.controllers[e.User] && !d.ignored[e.User]
		if e.Action == "delete" {
			if i == len(entries)-1 && person {
				// What people changed on it before they deleted it still
				// says under which identity the YAML declares it (renamed,
				// then deleted), so the walk goes on.
				h.deleted = &entries[i]
				continue
			}
			// Whatever was before any other delete is another object's story.
			break
		}
		if e.Action == "create" && person && h.created == nil && h.deleted == nil {
			h.created = &entries[i]
		}
		if !person {
			// The controller reconciled the object here, so this is where
			// the YAML last matched: what people did before is not where
			// a later change started from.
			synced = true
		}
		for _, field := range changedFields(e) {
			if closed[field] {
				continue
			}
			if !person {
				if _, mine := open[field]; !mine {
					h.overwritten++
				}
				closed[field] = true
				continue
			}
			o, started := open[field]
			if !started {
				o = owned{cur: lookup(e.Post, field), user: e.User, at: e.Time}
			}
			if started && synced {
				continue
			}
			o.orig = lookup(e.Pre, field)
			open[field] = o
		}
	}
	for field, o := range open {
		if sameLogged(o.orig, o.cur) {
			h.reverted++
			continue
		}
		h.fields[field] = o
	}
	if h.deleted != nil {
		// The fields of a deleted object are kept for its identity only;
		// none of them is counted as a change of its own.
		h.reverted = 0
		return h
	}
	// A field the controller wrote last was overwritten if a person had
	// written it before; the walk above closes such a field before it gets
	// to the person's entry, so look from the person's side.
	h.overwritten = 0
	fields := make([]string, 0, len(closed))
	for field := range closed {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	for _, field := range fields {
		if _, mine := open[field]; mine {
			continue
		}
		for i := len(entries) - 1; i >= 0; i-- {
			e := entries[i]
			if d.controllers[e.User] || d.ignored[e.User] || !contains(changedFields(e), field) {
				continue
			}
			h.overwritten++
			h.lost = append(h.lost, fmt.Sprintf("%s: %s set to %s by %s on %s", e.Repr, field,
				show(lookup(e.Post, field)), e.User, e.Time.UTC().Format("2006-01-02")))
			break
		}
	}
	return h
}

// changedFields lists the fields an entry changed. Custom fields are listed
// one by one, as "custom_fields.<name>".
func changedFields(e client.ObjectChange) []string {
	keys := map[string]bool{}
	for k := range e.Pre {
		keys[k] = true
	}
	for k := range e.Post {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		if computed(k) {
			continue
		}
		pre, post := e.Pre[k], e.Post[k]
		if k == "custom_fields" || k == "custom_field_data" {
			a, _ := pre.(map[string]interface{})
			b, _ := post.(map[string]interface{})
			names := map[string]bool{}
			for n := range a {
				names[n] = true
			}
			for n := range b {
				names[n] = true
			}
			for n := range names {
				if !sameLogged(a[n], b[n]) {
					out = append(out, "custom_fields."+n)
				}
			}
			continue
		}
		if !sameLogged(pre, post) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// lookup reads a field of logged data, following "custom_fields.<name>".
func lookup(data map[string]interface{}, field string) interface{} {
	if name, ok := strings.CutPrefix(field, "custom_fields."); ok {
		for _, key := range []string{"custom_fields", "custom_field_data"} {
			if cf, ok := data[key].(map[string]interface{}); ok {
				return cf[name]
			}
		}
		return nil
	}
	return data[field]
}

// computed reports whether a logged field is something NetBox derives
// rather than something anybody sets: timestamps, tree bookkeeping, the
// cable a port got from a change to the cable.
func computed(field string) bool {
	switch field {
	case "created", "last_updated", "cable", "cable_end", "cable_positions", "cable_connector",
		"lft", "rght", "tree_id", "level", "owner", "link_peers", "mark_connected":
		return true
	}
	return strings.HasPrefix(field, "_") || strings.HasSuffix(field, "_count")
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// who returns the newest of a history's changes by a person.
func (h history) who() (string, time.Time) {
	var user string
	var at time.Time
	for _, o := range h.fields {
		if o.at.After(at) {
			user, at = o.user, o.at
		}
	}
	for _, e := range []*client.ObjectChange{h.created, h.deleted} {
		if e != nil && e.Time.After(at) {
			user, at = e.User, e.Time
		}
	}
	return user, at
}

// snapshot returns the object as the change log last saw it, and as it was
// before people changed it: the identity it had when the YAML last matched.
func (h history) snapshot() (cur, orig map[string]interface{}) {
	if h.last == nil {
		return nil, nil
	}
	cur = h.last.Post
	if len(cur) == 0 {
		cur = h.last.Pre
	}
	orig = make(map[string]interface{}, len(cur))
	for k, v := range cur {
		orig[k] = v
	}
	for field, o := range h.fields {
		if !strings.Contains(field, ".") {
			orig[field] = o.orig
		}
	}
	return cur, orig
}
