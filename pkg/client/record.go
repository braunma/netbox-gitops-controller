// SPDX-License-Identifier: Apache-2.0

package client

import (
	"sync"

	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// runRecord is the run's one record of what it declared (D9). Per kind
// ("app/endpoint") it holds:
//
//   - declared: the IDs of the objects the run declared. Written by every
//     write path (Apply, ApplyByID, ApplyWith, CreateNew, Create) for the
//     object it wrote or found unchanged, and by the match (RecordMatch) for
//     every declaration it paired with an object, also one skipped later;
//   - incomplete: a declaration of the kind was skipped before it could be
//     matched (MarkReconcileIncomplete), so an object outside declared may
//     still be declared;
//   - referenced: the objects a payload of the run points at (see
//     markReferenced and the reference table);
//   - listed: the managed objects a match was given, in order, which the
//     undeclared report reads.
//
// Prune and the undeclared report read only this record. It lives in memory:
// keeping it costs no request.
type runRecord struct {
	mu    sync.Mutex
	kinds map[string]*kindRecord
}

type kindRecord struct {
	declared   map[int]bool
	incomplete bool
	referenced map[int]bool
	listed     []Object
	listedIDs  map[int]bool
}

// kind returns the record of one kind, creating it; call with mu held.
func (r *runRecord) kind(key string) *kindRecord {
	if r.kinds == nil {
		r.kinds = make(map[string]*kindRecord)
	}
	k := r.kinds[key]
	if k == nil {
		k = &kindRecord{declared: map[int]bool{}, referenced: map[int]bool{}, listedIDs: map[int]bool{}}
		r.kinds[key] = k
	}
	return k
}

// markSeen records that the object with the given ID at app/endpoint was
// declared this run, so Prune will not delete it as an orphan. Zero IDs
// (e.g. dry-run creates) are ignored.
func (c *NetBoxClient) markSeen(app, endpoint string, id int) {
	if id <= 0 {
		return
	}
	c.record.mu.Lock()
	defer c.record.mu.Unlock()
	c.record.kind(app + "/" + endpoint).declared[id] = true
}

// MarkSeen records an object the run declared that no write path of the
// client and no match recorded: a cable the cable reconciler found by its
// terminations, the template ports of a device, the parts of a skipped
// device. Each remaining call is justified in docs/plan/14-prune-record.md.
func (c *NetBoxClient) MarkSeen(app, endpoint string, id int) {
	c.markSeen(app, endpoint, id)
}

// IsSeen reports whether the run has already recorded this object as
// declared.
func (c *NetBoxClient) IsSeen(app, endpoint string, id int) bool {
	c.record.mu.Lock()
	defer c.record.mu.Unlock()
	k := c.record.kinds[app+"/"+endpoint]
	return k != nil && k.declared[id]
}

// seenIDs returns a copy of the set of object IDs declared at app/endpoint
// this run.
func (c *NetBoxClient) seenIDs(app, endpoint string) map[int]bool {
	c.record.mu.Lock()
	defer c.record.mu.Unlock()
	k := c.record.kinds[app+"/"+endpoint]
	if k == nil {
		return nil
	}
	out := make(map[int]bool, len(k.declared))
	for id := range k.declared {
		out[id] = true
	}
	return out
}

// RecordMatch is what a match (reconciler.matchObjects) writes into the
// record: the managed objects it was given, and the ID of every declaration
// it paired with an object, whether or not the declaration is written later
// (one skipped for an unresolved reference is still declared, and must not
// be taken for an orphan). IDs of 0 (new) and below (undecided) are ignored.
func (c *NetBoxClient) RecordMatch(app, endpoint string, managed []Object, matched []int) {
	c.record.mu.Lock()
	defer c.record.mu.Unlock()
	k := c.record.kind(app + "/" + endpoint)
	for _, obj := range managed {
		id := utils.GetIDFromObject(obj)
		if id <= 0 || k.listedIDs[id] {
			continue
		}
		k.listedIDs[id] = true
		k.listed = append(k.listed, obj)
	}
	for _, id := range matched {
		if id > 0 {
			k.declared[id] = true
		}
	}
}

// UndeclaredManaged returns the managed objects the matches of app/endpoint
// were given that the record does not hold as declared, in the order they
// were listed. It is what the undeclared report names; it reads only the
// record, so it costs no request.
func (c *NetBoxClient) UndeclaredManaged(app, endpoint string) []Object {
	c.record.mu.Lock()
	defer c.record.mu.Unlock()
	k := c.record.kinds[app+"/"+endpoint]
	if k == nil {
		return nil
	}
	var out []Object
	for _, obj := range k.listed {
		if !k.declared[utils.GetIDFromObject(obj)] {
			out = append(out, obj)
		}
	}
	return out
}

// MarkReconcileIncomplete records that reconciliation could not fully process
// the given endpoint this run: a declaration was skipped before it could be
// matched (a missing dependency). Prune leaves such endpoints untouched: the
// skipped object is not in the record and would otherwise look like an
// orphan, so pruning it would delete a declared object.
func (c *NetBoxClient) MarkReconcileIncomplete(app, endpoint string) {
	c.record.mu.Lock()
	defer c.record.mu.Unlock()
	c.record.kind(app + "/" + endpoint).incomplete = true
}

// reconcileIncomplete reports whether MarkReconcileIncomplete was called for
// the given endpoint this run.
func (c *NetBoxClient) reconcileIncomplete(app, endpoint string) bool {
	c.record.mu.Lock()
	defer c.record.mu.Unlock()
	k := c.record.kinds[app+"/"+endpoint]
	return k != nil && k.incomplete
}

// ReconcileIncomplete reports whether any declared object was skipped this
// run (a missing reference, a parent only planned): NetBox then does not hold
// everything the YAML declares.
func (c *NetBoxClient) ReconcileIncomplete() bool {
	c.record.mu.Lock()
	defer c.record.mu.Unlock()
	for _, k := range c.record.kinds {
		if k.incomplete {
			return true
		}
	}
	return false
}

// markReferencedID records that a payload of this run points at the object
// with the given ID at endpoint ("app/endpoint").
func (c *NetBoxClient) markReferencedID(endpoint string, id int) {
	if id <= 0 {
		return
	}
	c.record.mu.Lock()
	defer c.record.mu.Unlock()
	c.record.kind(endpoint).referenced[id] = true
}

// isReferenced reports whether something reconciled this run points at the
// given object.
func (c *NetBoxClient) isReferenced(app, endpoint string, id int) bool {
	c.record.mu.Lock()
	defer c.record.mu.Unlock()
	k := c.record.kinds[app+"/"+endpoint]
	return k != nil && k.referenced[id]
}
