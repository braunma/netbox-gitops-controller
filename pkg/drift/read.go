// SPDX-License-Identifier: Apache-2.0

package drift

// Reading: who the controller is, what people changed, what NetBox holds
// and what the YAML declares.

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/export"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// findControllers settles which accounts are the controller. The sync
// writes its state into the description of the sync state tag, in a form of
// its own, so whoever wrote such a description is the controller's account —
// no configuration needed, and a second account (a colleague who ran an
// apply from a laptop) is found the same way.
func (d *detector) findControllers() error {
	for _, u := range d.opts.Controllers {
		if u = strings.TrimSpace(u); u != "" {
			d.controllers[u] = true
		}
	}
	if len(d.controllers) == 0 {
		tags, err := d.src.List("/api/extras/tags/", map[string]interface{}{"slug": constants.StateTagSlug})
		if err != nil {
			return fmt.Errorf("reading the sync state tag: %w", err)
		}
		if len(tags) > 0 {
			entries, err := d.src.ObjectChanges(map[string]interface{}{
				"changed_object_type": "extras.tag",
				"changed_object_id":   utils.GetIDFromObject(tags[0]["id"]),
			})
			if err != nil {
				return err
			}
			for _, e := range entries {
				// A person who changed the tag's colour or name, or typed
				// something of their own into the description, is not the
				// sync: their other changes are still a person's.
				if e.ObjectType != "extras.tag" || e.User == "" || e.Action == "delete" {
					continue
				}
				note, _ := e.Post["description"].(string)
				if (e.Action == "create" || contains(changedFields(e), "description")) && client.IsSyncStateNote(note) {
					d.controllers[e.User] = true
				}
			}
		}
	}
	if len(d.controllers) == 0 {
		return ErrNoController
	}
	for u := range d.controllers {
		d.rep.Controllers = append(d.rep.Controllers, u)
	}
	sort.Strings(d.rep.Controllers)
	return nil
}

// window returns the change log filters for the detection's time window.
// The upper bound keeps the read stable while NetBox goes on logging.
func (d *detector) window() map[string]interface{} {
	f := map[string]interface{}{"time_before": d.opts.Now.Format(time.RFC3339)}
	if !d.opts.Since.IsZero() {
		f["time_after"] = d.opts.Since.Format(time.RFC3339)
	}
	return f
}

// readPeople reads the entries that were not written by the controller.
func (d *detector) readPeople() ([]client.ObjectChange, error) {
	d.progress("Reading the change log...")
	filters := d.window()
	filters["user__n"] = d.rep.Controllers
	entries, err := d.src.ObjectChanges(filters)
	var rejected *client.APIError
	if err != nil && !(errors.As(err, &rejected) && rejected.Status == 400) {
		// A timeout or a server error is not answered with a larger read.
		return nil, err
	}
	if err != nil {
		// NetBox rejects a user filter that names an account it no longer
		// has (the log keeps the names of deleted accounts). The filter is
		// only a convenience: read without it and apply the rule below.
		delete(filters, "user__n")
		if entries, err = d.src.ObjectChanges(filters); err != nil {
			return nil, err
		}
	}
	var people []client.ObjectChange
	for _, e := range entries {
		switch {
		case d.controllers[e.User]:
			// The server-side filter is a convenience; this is the rule.
		case d.ignored[e.User]:
			d.rep.Automation++
		case !inventoryType(e.ObjectType) || isStateTag(e):
			// The sync state tag is the controller's own and is never
			// declared; a person's edit of it is not inventory drift.
			d.rep.Outside++
		default:
			people = append(people, e)
		}
	}
	d.rep.Entries = len(people)
	return people, nil
}

// isStateTag reports whether an entry is about the sync state tag.
func isStateTag(e client.ObjectChange) bool {
	if e.ObjectType != "extras.tag" {
		return false
	}
	return e.Post["slug"] == constants.StateTagSlug || e.Pre["slug"] == constants.StateTagSlug
}

// inventoryType reports whether a changed object is part of what the YAML
// describes at all.
func inventoryType(typ string) bool {
	app, _, _ := strings.Cut(typ, ".")
	switch app {
	case "dcim", "ipam", "virtualization", "tenancy":
		return true
	}
	return typ == "extras.tag" || typ == "extras.customfield"
}

// readNetBox reads the instance the way a reference export does.
func (d *detector) readNetBox() error {
	res, err := export.Export(d.src, export.Options{
		Declared:       d.opts.Head,
		DataDir:        d.opts.DataDir,
		IgnorePatterns: d.opts.IgnorePatterns,
		All:            true,
		Keep:           true,
		Progress:       d.opts.Progress,
	})
	if err != nil {
		return err
	}
	d.rep.Warnings = res.Warnings
	d.raw = make(map[string]map[int]client.Object, len(res.Raw))
	for ep, objs := range res.Raw {
		byID := make(map[int]client.Object, len(objs))
		for _, o := range objs {
			byID[utils.GetIDFromObject(o["id"])] = o
		}
		d.raw[ep] = byID
	}
	d.theirs = map[string]map[string]map[string]interface{}{}
	for _, k := range kinds {
		byKey := map[string]map[string]interface{}{}
		for _, m := range res.Objects[k.label] {
			byKey[k.mapKey(m)] = m
		}
		d.theirs[k.typ] = byKey
	}

	d.objectTypes = map[int]string{}
	var typesErr error
	for _, path := range []string{"/api/core/object-types/", "/api/extras/object-types/", "/api/extras/content-types/"} {
		types, err := d.src.List(path, nil)
		if err != nil {
			typesErr = err
			continue
		}
		if len(types) == 0 {
			continue
		}
		for _, t := range types {
			app, _ := t["app_label"].(string)
			model, _ := t["model"].(string)
			d.objectTypes[utils.GetIDFromObject(t["id"])] = app + "." + model
		}
		break
	}
	if len(d.objectTypes) == 0 && typesErr != nil {
		// Without them an address's interface cannot be told from the change
		// log, and every address change would be misreported.
		return fmt.Errorf("reading the object types: %w", typesErr)
	}
	return nil
}

// readHistories reads everything the change log holds, from anyone, about
// the objects people touched: the controller's entries among them decide
// who wrote a field last.
func (d *detector) readHistories(people []client.ObjectChange) error {
	d.progress("Reading the history of %d changed object(s)...", countObjects(people))
	byType := map[string]map[int]bool{}
	first := map[string]time.Time{}
	for _, e := range people {
		if byType[e.ObjectType] == nil {
			byType[e.ObjectType] = map[int]bool{}
		}
		byType[e.ObjectType][e.ObjectID] = true
		if t, ok := first[e.ObjectType]; !ok || e.Time.Before(t) {
			first[e.ObjectType] = e.Time
		}
	}
	types := make([]string, 0, len(byType))
	for typ := range byType {
		types = append(types, typ)
	}
	sort.Strings(types)
	const batch = 40
	for _, typ := range types {
		ids := make([]int, 0, len(byType[typ]))
		for id := range byType[typ] {
			ids = append(ids, id)
		}
		sort.Ints(ids)
		for start := 0; start < len(ids); start += batch {
			end := start + batch
			if end > len(ids) {
				end = len(ids)
			}
			entries, err := d.src.ObjectChanges(map[string]interface{}{
				"changed_object_type": typ,
				"changed_object_id":   ids[start:end],
				"time_after":          first[typ].Add(-time.Second).Format(time.RFC3339),
				"time_before":         d.opts.Now.Format(time.RFC3339),
			})
			if err != nil {
				return err
			}
			for _, e := range entries {
				// The filter is trusted for speed, not for correctness.
				if e.ObjectType != typ || !byType[typ][e.ObjectID] {
					continue
				}
				key := objectID{typ, e.ObjectID}
				d.changes[key] = append(d.changes[key], e)
				if e.Endpoint != "" {
					d.endpoints[typ] = e.Endpoint
				}
			}
		}
	}
	// Every entry by a person must be in what was read back; one that is
	// not means the two reads disagree, and a verdict built on that would
	// be a guess.
	for _, e := range people {
		found := false
		for _, h := range d.changes[objectID{e.ObjectType, e.ObjectID}] {
			if h.ID == e.ID {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("the change log returned entry %d (%s %s) in one read and not in the next; nothing was reported", e.ID, e.ObjectType, e.Repr)
		}
	}
	return nil
}

func countObjects(entries []client.ObjectChange) int {
	seen := map[objectID]bool{}
	for _, e := range entries {
		seen[objectID{e.ObjectType, e.ObjectID}] = true
	}
	return len(seen)
}

// indexDeclared puts what the YAML declares into the form the export has.
func (d *detector) indexDeclared() {
	d.head = indexDataset(d.opts.Head, d.subjects)
	if d.opts.Base != nil {
		d.base = indexDataset(d.opts.Base, nil)
	}
}

// indexDataset indexes what a dataset declares by kind and identity, and,
// when subjects is given, by the loaded model as well.
func indexDataset(ds *loader.Dataset, subjects map[interface{}]*declared) map[string]map[string]*declared {
	out := map[string]map[string]*declared{}
	for _, k := range kinds {
		byKey := map[string]*declared{}
		for _, model := range k.list(ds) {
			values, err := export.Canonical(model)
			if err != nil {
				continue
			}
			origin := ds.Origins[model]
			dec := &declared{values: values, file: origin.File, line: origin.Line, kind: k, key: k.mapKey(values)}
			byKey[dec.key] = dec
			if subjects != nil {
				subjects[model] = dec
			}
		}
		out[k.typ] = byKey
	}
	return out
}
