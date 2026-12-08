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
// Who changed a value is the change log's to say. Which declaration an
// object belongs to, and whether a sync would undo the change, is the
// sync's: the detector is handed the plan of a full dry-run sync and reads
// both from it (plan.go), instead of keeping rules of its own that could
// disagree with the sync's. Whatever that plan would set back and no
// finding covers is reported, for any kind of object.
//
// The files: read.go reads NetBox and the change log, history.go works out
// who owns which field, evaluate.go, compare.go and addresses.go turn that
// into findings, plan.go holds what the sync's plan is used for, kinds.go
// the kinds of object that can be written, write.go and yamledit.go the
// writing.
//
// The package only reads NetBox. Writing the result into the data directory
// is Write, in write.go.
package drift

import (
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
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
	// Plan returns the records of a full dry-run sync with pruning, the
	// unchanged objects included. With it the detector takes from the sync
	// which declaration an object belongs to and what a sync would undo,
	// and reports whatever a sync would undo that it cannot write. It is
	// only called when people changed something, and it is required: the
	// detector has no rules of its own for what a sync would do.
	Plan func() ([]client.ChangeRecord, error)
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
	// staked says whether the sync that was planned would undo what the
	// finding is about.
	staked *bool
	// refs are the NetBox objects the finding is about.
	refs []planRef
}

// MarkWritten records as written the findings about the given NetBox
// objects ("app/endpoint#ID"): drift --write proposed them into the YAML in a
// step of its own (the objects a prune keeps).
func (r *Report) MarkWritten(objects map[string]bool) {
	for i := range r.Findings {
		f := &r.Findings[i]
		for _, ref := range f.refs {
			if objects[ref.ep+"#"+strconv.Itoa(ref.id)] {
				f.Written, f.NotWritten = true, ""
			}
		}
	}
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
	return f.staked != nil && *f.staked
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

	// What the plan of a full sync says (see plan.go).
	plan    map[string]map[int]*planned
	creates map[string][]client.ChangeRecord
	// endpoints maps "dcim.interface" to "dcim/interfaces", learned from
	// the change log.
	endpoints map[string]string
	// subjects maps a loaded model to its declaration.
	subjects map[interface{}]*declared
	// handled are the objects a finding was made for.
	handled map[objectID]bool
}

// declared is one object the YAML declares.
type declared struct {
	values map[string]interface{}
	file   string
	line   int
	// kind and key are what it is and its identity among its kind.
	kind *kind
	key  string
}

// Detect reads NetBox and returns what people changed there.
func Detect(src Source, opts Options) (*Report, error) {
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.Plan == nil {
		return nil, fmt.Errorf("drift: Options.Plan is required")
	}
	d := &detector{
		src: src, opts: opts,
		rep:         &Report{From: opts.Since, To: opts.Now, BaseKnown: opts.Base != nil},
		controllers: map[string]bool{},
		ignored:     map[string]bool{},
		changes:     map[objectID][]client.ObjectChange{},
		addressed:   map[ifaceRef][]addressTouch{},
		seen:        map[string]bool{},
		endpoints:   map[string]string{},
		subjects:    map[interface{}]*declared{},
		handled:     map[objectID]bool{},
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
	d.progress("Planning a full sync, to see what it would undo...")
	records, err := opts.Plan()
	if err != nil {
		return nil, fmt.Errorf("planning a full sync: %w", err)
	}
	d.indexPlan(records)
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
