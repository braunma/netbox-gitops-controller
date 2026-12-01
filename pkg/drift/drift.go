// SPDX-License-Identifier: Apache-2.0

// Package drift finds what people changed in NetBox by hand and works out
// the change to the YAML that would record it.
//
// A plain comparison of the YAML with NetBox cannot do that. It sees that the
// two differ, but not which side moved: a field somebody edited in the UI
// looks exactly like a field whose YAML change is merged and not applied yet,
// and proposing to "record" the second kind would revert a colleague's work.
//
// So the direction comes from NetBox's own change log, which says who wrote
// every value. The detector reads the entries that were not written by the
// controller's account, and for each field they touched asks three things:
//
//   - Was a person the last one to write it? If the controller wrote it
//     afterwards, the YAML has spoken since and there is nothing to record.
//   - Is it still different from where the person started? Somebody who
//     changes a value and changes it back has changed nothing.
//   - Does the YAML already say what NetBox now holds? Then it was recorded.
//
// What is left is drift. Its values are read from NetBox the way an export
// reads them — as the names and slugs the YAML uses — so that two sides in
// the same vocabulary are compared and a difference is a difference.
//
// The package only reads NetBox. Writing the result into the data directory
// is Write, in write.go.
package drift

import (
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

// Source is what the detector reads NetBox through. *client.NetBoxClient
// satisfies it.
type Source interface {
	List(path string, filters map[string]interface{}) ([]client.Object, error)
	ObjectChanges(filters map[string]interface{}) ([]client.ObjectChange, error)
}

// Options configure a detection.
type Options struct {
	// Head is what the data directory declares now, and DataDir where it
	// was loaded from.
	Head    *loader.Dataset
	DataDir string
	// Base is what the data directory declared at the commit NetBox was last
	// synced to. A field the YAML itself changed since then is not written
	// over; it is reported as a conflict. Nil means the commit is not known,
	// and every difference is taken at face value.
	Base *loader.Dataset
	// Controllers are the NetBox accounts the controller writes with. Empty
	// means: the accounts that wrote the sync state tag.
	Controllers []string
	// IgnoreUsers are accounts of other automation, whose changes are not a
	// person's.
	IgnoreUsers []string
	// Since limits how far back the change log is read. The zero value reads
	// all of it (NetBox keeps 90 days unless configured otherwise).
	Since time.Time
	// Now is the end of the window; the zero value is the current time.
	Now time.Time
	// IgnorePatterns are the loader's ignore patterns.
	IgnorePatterns []string
	// Progress, when set, is told what is being read.
	Progress func(format string, args ...interface{})
}

// Class says what kind of finding a Finding is.
type Class string

const (
	// Changed is a field of a declared object that a person changed. It can
	// be written into the YAML.
	Changed Class = "changed"
	// Conflict is such a field that the YAML also changed since the last
	// sync. Nothing is written: which side is right is a person's call.
	Conflict Class = "conflict"
	// Deleted is a declared object that a person deleted in NetBox.
	Deleted Class = "deleted"
	// Unmanaged is an object a person created that the YAML does not
	// declare.
	Unmanaged Class = "unmanaged"
	// Untagged is a declared object a person took the gitops tag off.
	Untagged Class = "untagged"
	// Unsupported is a change to something the detector cannot write: a
	// kind it does not handle, or a field the YAML cannot carry in a place
	// where that loses information.
	Unsupported Class = "unsupported"
)

// Finding is one thing a person changed in NetBox.
type Finding struct {
	Class Class
	// Kind and Object name the object ("device", "fra1/srv-01"); Entry
	// names the part of it that changed, e.g. "interface eth0".
	Kind   string
	Object string
	Entry  string
	// Field is the YAML key, Old what the YAML says and New what NetBox
	// holds, both as the YAML writes them.
	Field string
	Old   interface{}
	New   interface{}
	// User and Time are the last change a person made to it.
	User string
	Time time.Time
	// Note explains a finding that is not a plain field change.
	Note string
	// File and Line are where the object is declared.
	File string
	Line int

	// Written is set by Write when the change is in the file; NotWritten
	// says why it is not.
	Written    bool
	NotWritten string

	edit *edit
	// gone is set when the object the finding is about no longer exists.
	gone bool
	// managed is set on an undeclared object that carries the gitops tag:
	// a pruning sync deletes it.
	managed bool
}

// Label is the finding's object as one phrase.
func (f Finding) Label() string {
	label := f.Kind + " " + f.Object
	if f.Entry != "" {
		label += " " + f.Entry
	}
	return label
}

// Report is the result of a detection.
type Report struct {
	Findings []Finding
	// Controllers are the accounts whose changes were taken as the
	// controller's own.
	Controllers []string
	// From and To are the window of the change log that was read.
	From, To time.Time
	// Entries counts the change log entries by people in that window.
	Entries int
	// Recorded counts fields a person changed that the YAML already holds,
	// Reverted the ones changed and changed back, Overwritten the ones the
	// controller has written since.
	Recorded, Reverted, Overwritten int
	// Lost lists the overwritten ones: what a person had set and a sync
	// replaced before anybody recorded it. Nothing can be written for them
	// any more, but the value is here to put back.
	Lost []string
	// NotCarried lists fields a person set that the YAML has no key for
	// ("device fra1/srv-01: comments"). A sync never touches them, so
	// nothing is lost; they are listed so that nothing is hidden.
	NotCarried []string
	// Undeclared counts changes to custom fields the YAML does not declare
	// on that object, which belong to whoever set them.
	Undeclared int
	// Automation counts entries by the accounts in Options.IgnoreUsers.
	Automation int
	// Outside counts entries about objects that are no inventory (users,
	// tokens, saved filters).
	Outside int
	// Warnings are what the export said about objects it could not carry.
	Warnings []string
	// BaseKnown is false when Options.Base was nil.
	BaseKnown bool
}

// Drift reports whether anything is left to act on.
func (r *Report) Drift() bool { return len(r.Findings) > 0 }

// AtStake reports whether a full sync would undo something a person did: a
// changed field, a conflict, a deletion it would create again, a change to
// something the detector cannot write, an undeclared object with the gitops
// tag that a pruning sync deletes. An untagged object nobody declares and a
// removed gitops tag are findings too, but a sync destroys nothing there,
// so they must not hold one up for as long as they exist.
func (r *Report) AtStake() bool {
	for _, f := range r.Findings {
		if f.AtStake() {
			return true
		}
	}
	return false
}

// AtStake reports whether a full sync would undo what the finding is about.
func (f Finding) AtStake() bool {
	switch f.Class {
	case Changed, Conflict, Deleted:
		return true
	case Unsupported:
		return !f.gone
	case Unmanaged:
		return f.managed
	}
	return false
}

// ErrNoController is returned when the controller's account is not known:
// without it the controller's own writes would be read as a person's.
var ErrNoController = fmt.Errorf("cannot tell the controller's changes from a person's: " +
	"no sync has written the tag " + constants.StateTagSlug + " within the change log, and no account was named " +
	"(set NETBOX_GITOPS_USER to the account the sync runs as)")

type objectID struct {
	typ string
	id  int
}

type detector struct {
	src  Source
	opts Options
	rep  *Report

	controllers map[string]bool
	ignored     map[string]bool

	raw    map[string]map[int]client.Object // endpoint -> id -> object
	theirs map[string]map[string]map[string]interface{}
	head   map[string]map[string]*declared
	base   map[string]map[string]*declared
	// objectTypes maps a content type ID to "app.model".
	objectTypes map[int]string

	changes map[objectID][]client.ObjectChange
	// addressed collects, per interface, the addresses a person touched.
	addressed map[ifaceRef][]addressTouch
	// seen keeps one Unmanaged finding per object.
	seen map[string]bool
	// present holds, per kind, the identities NetBox has now.
	present map[string]map[string]bool
}

// declared is one object the YAML declares.
type declared struct {
	values map[string]interface{}
	file   string
	line   int
}

// Detect reads NetBox and returns what people changed there.
func Detect(src Source, opts Options) (*Report, error) {
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	d := &detector{
		src: src, opts: opts,
		rep:         &Report{From: opts.Since, To: opts.Now, BaseKnown: opts.Base != nil},
		controllers: map[string]bool{},
		ignored:     map[string]bool{},
		changes:     map[objectID][]client.ObjectChange{},
		addressed:   map[ifaceRef][]addressTouch{},
		seen:        map[string]bool{},
	}
	for _, u := range opts.IgnoreUsers {
		d.ignored[u] = true
	}
	if err := d.findControllers(); err != nil {
		return nil, err
	}

	people, err := d.readPeople()
	if err != nil {
		return nil, err
	}
	if len(people) == 0 {
		// Nobody changed anything: there is nothing to compare, and the
		// full read of NetBox is not needed.
		return d.rep, nil
	}

	if err := d.readNetBox(); err != nil {
		return nil, err
	}
	if err := d.readHistories(people); err != nil {
		return nil, err
	}
	d.indexDeclared()
	d.evaluate()

	sort.SliceStable(d.rep.Findings, func(i, j int) bool {
		a, b := d.rep.Findings[i], d.rep.Findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Label() != b.Label() {
			return a.Label() < b.Label()
		}
		return a.Field < b.Field
	})
	sort.Strings(d.rep.NotCarried)
	return d.rep, nil
}

func (d *detector) progress(format string, args ...interface{}) {
	if d.opts.Progress != nil {
		d.opts.Progress(format, args...)
	}
}

// findControllers settles which accounts are the controller. The sync state
// tag is written by the sync and by nothing else, so whoever wrote it is the
// controller's account — no configuration needed, and a second account (a
// colleague who ran an apply from a laptop) is found the same way.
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
				// The sync writes the tag's description and nothing else; a
				// person who changed its colour or name is not the sync.
				if e.ObjectType == "extras.tag" && e.User != "" &&
					(e.Action == "create" || contains(changedFields(e), "description")) {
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
	d.head = indexDataset(d.opts.Head)
	if d.opts.Base != nil {
		d.base = indexDataset(d.opts.Base)
	}
}

func indexDataset(ds *loader.Dataset) map[string]map[string]*declared {
	out := map[string]map[string]*declared{}
	for _, k := range kinds {
		byKey := map[string]*declared{}
		for _, model := range k.list(ds) {
			values, err := export.Canonical(model)
			if err != nil {
				continue
			}
			origin := ds.Origins[model]
			byKey[k.mapKey(values)] = &declared{values: values, file: origin.File, line: origin.Line}
		}
		out[k.typ] = byKey
	}
	return out
}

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
				h.deleted = &entries[i]
			}
			// Whatever was before a delete is another object's story.
			break
		}
		if e.Action == "create" && person && h.created == nil {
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
	}
	d.evaluateAddresses()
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

// evaluateObject handles an object the YAML declares on its own: a device,
// a VLAN, a site.
func (d *detector) evaluateObject(k *kind, id objectID, h history) {
	cur, orig := h.snapshot()
	user, at := h.who()
	origKey, curKey := k.key(d, orig), k.key(d, cur)
	mine := d.head[k.typ][origKey]
	key := origKey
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
		absent: theirs == nil, raw: raw, site: siteOf(k, mine.values),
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
	if h.deleted != nil && d.madeByPeople(id) {
		// Made by hand and removed by hand: nothing is left of it.
		d.rep.Reverted++
		return
	}
	user, at := h.who()
	what := "changed"
	switch {
	case h.deleted != nil:
		what = "deleted"
	case h.created != nil:
		what = "created"
	}
	fields := make([]string, 0, len(h.fields))
	for f := range h.fields {
		fields = append(fields, f)
	}
	sort.Strings(fields)
	note := what + " by hand; the detector does not write this kind of object, so check whether the YAML should follow"
	if what == "changed" {
		note = "changed by hand (" + strings.Join(fields, ", ") + "); the detector does not write this kind of object, so check whether the YAML should follow"
	}
	_, model, _ := strings.Cut(id.typ, ".")
	d.add(Finding{
		Class: Unsupported, Kind: model, Object: h.last.Repr, User: user, Time: at, Note: note,
		gone: h.deleted != nil,
	})
}

// madeByPeople reports whether an object was created by a person inside the
// window and never written by the controller.
func (d *detector) madeByPeople(id objectID) bool {
	entries := d.changes[id]
	if len(entries) == 0 || entries[0].Action != "create" {
		return false
	}
	for _, e := range entries {
		if d.controllers[e.User] {
			return false
		}
	}
	return true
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
