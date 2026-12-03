// SPDX-License-Identifier: Apache-2.0

package client

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// componentIndex holds snapshots of the components that hang off one parent
// object (the interfaces of a device, the rear port templates of a device
// type, ...), so that reconciling them does not cost one lookup request per
// component.
//
// Without it, Apply asks NetBox "does <parent>/<name> exist?" once for every
// interface, port and template it reconciles. A device with 54 interfaces cost
// 54 sequential GETs before anything was compared; listing the device's
// interfaces once answers all of them.
//
// The snapshot only ever replaces a lookup it can answer exactly as NetBox
// would, and steps aside for everything else:
//
//   - It answers only a lookup of the exact form {<parentKey>: <id>, "name": X}
//     for a loaded scope. Anything else goes to NetBox as before.
//   - It answers only when exactly one object in the snapshot has that exact
//     name. A miss is never taken to mean "does not exist": the lookup falls
//     back to a live request, so a snapshot can never cause a duplicate create.
//   - Any change this client makes to an object (PATCH, PUT, DELETE) removes
//     that object from every snapshot, so a later lookup of it is live again
//     and never diffs against a value the run itself has already changed.
//     Its name is not answered again either, nor is a name the run creates
//     an object with or renames one to: the next lookup of it is live.
//
// Snapshots are scoped to the reconciliation of one parent and released when
// it is done; they are not a cache across the run.
//
// The same holds one level up for the IP addresses of a routing table, which
// are found by "address" within a "vrf_id" (see PreloadAddresses).
type componentIndex struct {
	mu sync.Mutex
	// scopes is keyed by "app/endpoint", then by "parentKey=value".
	scopes map[string]map[string]*componentScope
}

type componentScope struct {
	parentKey string
	// parent is the value of parentKey the snapshot was listed with, as it is
	// written in a filter: an ID, or "null" for objects without that parent.
	parent string
	// field is what identifies an object within the parent: "name" for
	// components, "address" for IP addresses.
	field string
	// all is the list as NetBox returned it when the snapshot was taken.
	all []Object
	// byName holds the objects still safe to answer a lookup with, by their
	// value of field: those the run has not changed since the snapshot.
	byName map[string][]Object
	// global marks a snapshot of every object of the endpoint rather than of
	// one parent's (see PreloadDevices). It answers a lookup by name alone or
	// by name and site.
	global bool
	// stale holds the values of field the snapshot no longer answers for: an
	// object of that name was written or created by this run, or an object
	// was given that name, so the list under it may be incomplete or out of
	// date.
	stale map[string]bool
	// byID marks a snapshot that also answers an {"id": N} lookup of an
	// object it holds and the run has not written to (the IP addresses an
	// address match read; see PreloadAddresses and KeepAddresses).
	byID bool
}

func scopeID(parentKey, parent string) string {
	return parentKey + "=" + parent
}

func (ci *componentIndex) put(app, endpoint, parentKey, parent, field string, objs []Object) {
	scope := &componentScope{
		parentKey: parentKey,
		parent:    parent,
		field:     field,
		all:       objs,
		byName:    make(map[string][]Object, len(objs)),
		stale:     make(map[string]bool),
	}
	for _, obj := range objs {
		if name, ok := obj[field].(string); ok {
			scope.byName[name] = append(scope.byName[name], obj)
		}
	}

	ci.mu.Lock()
	defer ci.mu.Unlock()
	if ci.scopes == nil {
		ci.scopes = make(map[string]map[string]*componentScope)
	}
	key := app + "/" + endpoint
	if ci.scopes[key] == nil {
		ci.scopes[key] = make(map[string]*componentScope)
	}
	ci.scopes[key][scopeID(parentKey, parent)] = scope
}

// answerByID lets a stored snapshot answer {"id": N} lookups as well.
func (ci *componentIndex) answerByID(app, endpoint, parentKey, parent string) {
	ci.mu.Lock()
	defer ci.mu.Unlock()
	if scope, ok := ci.scopes[app+"/"+endpoint][scopeID(parentKey, parent)]; ok {
		scope.byID = true
	}
}

// putGlobal stores a snapshot of every object of an endpoint.
func (ci *componentIndex) putGlobal(app, endpoint, field string, objs []Object) {
	ci.put(app, endpoint, "", "", field, objs)
	ci.mu.Lock()
	defer ci.mu.Unlock()
	ci.scopes[app+"/"+endpoint][scopeID("", "")].global = true
}

func (ci *componentIndex) release(app, endpoint, parentKey, parent string) {
	ci.mu.Lock()
	defer ci.mu.Unlock()
	key := app + "/" + endpoint
	delete(ci.scopes[key], scopeID(parentKey, parent))
	if len(ci.scopes[key]) == 0 {
		delete(ci.scopes, key)
	}
}

// lookup answers a {parentKey: id, <field>: X} lookup from a loaded snapshot.
// ok is false whenever the snapshot cannot answer with certainty; the caller
// then asks NetBox.
func (ci *componentIndex) lookup(app, endpoint string, filters map[string]interface{}) ([]Object, bool) {
	ci.mu.Lock()
	defer ci.mu.Unlock()
	for _, scope := range ci.scopes[app+"/"+endpoint] {
		if scope.global {
			if objs, ok := scope.lookupGlobal(filters); ok {
				return objs, true
			}
			continue
		}
		if scope.byID {
			if objs, ok := scope.lookupID(filters); ok {
				return objs, true
			}
		}
		if len(filters) != 2 {
			continue
		}
		parent, ok := filters[scope.parentKey]
		if !ok || fmt.Sprintf("%v", parent) != scope.parent {
			continue
		}
		name, ok := filters[scope.field].(string)
		if !ok {
			return nil, false
		}
		// NetBox matches an address filter without a mask against the host
		// part alone, whatever the mask; only one with a mask is an exact
		// match the snapshot can reproduce.
		if scope.field == "address" && !strings.Contains(name, "/") {
			return nil, false
		}
		if scope.stale[name] {
			return nil, false
		}
		if matches := scope.byName[name]; len(matches) == 1 {
			return []Object{matches[0]}, true
		}
		return nil, false
	}
	return nil, false
}

// lookupGlobal answers a {"name": X} or {"name": X, "site_id": S} lookup from
// a snapshot of the whole endpoint, and an {"id": N} lookup of an object the
// run has not written to. A name the run has touched, a name the snapshot does
// not hold and any other filter are left to NetBox.
func (scope *componentScope) lookupGlobal(filters map[string]interface{}) ([]Object, bool) {
	if _, ok := filters["id"]; ok {
		return scope.lookupID(filters)
	}
	name, ok := filters[scope.field].(string)
	if !ok || scope.stale[name] {
		return nil, false
	}
	matches := scope.byName[name]
	if len(matches) == 0 {
		return nil, false
	}
	switch len(filters) {
	case 1:
		return append([]Object(nil), matches...), true
	case 2:
		site, ok := filters["site_id"]
		if !ok {
			return nil, false
		}
		var at []Object
		for _, obj := range matches {
			if fmt.Sprintf("%v", utils.GetIDFromObject(obj["site"])) == fmt.Sprintf("%v", site) {
				at = append(at, obj)
			}
		}
		if len(at) == 1 {
			return at, true
		}
	}
	return nil, false
}

// lookupID answers an {"id": N} lookup of an object the snapshot holds and
// the run has not written to; anything else is left to NetBox.
func (scope *componentScope) lookupID(filters map[string]interface{}) ([]Object, bool) {
	id, ok := filters["id"]
	if !ok || len(filters) != 1 {
		return nil, false
	}
	// forget drops an object this run wrote to, so what is still here is
	// what NetBox holds.
	for _, objs := range scope.byName {
		for _, obj := range objs {
			if fmt.Sprintf("%v", utils.GetIDFromObject(obj)) == fmt.Sprintf("%v", id) {
				return []Object{obj}, true
			}
		}
	}
	return nil, false
}

// wrote is called with the payload of every create and update the run sends.
// An object is about to take the name (or address) in it: one this run
// creates, or one it renames. A snapshot taken before does not hold the
// object under that name, so it stops answering for the name, and a lookup
// that would have found two objects in NetBox is never answered with one.
func (ci *componentIndex) wrote(app, endpoint string, payload map[string]interface{}) {
	ci.mu.Lock()
	defer ci.mu.Unlock()
	for _, scope := range ci.scopes[app+"/"+endpoint] {
		if name, ok := payload[scope.field].(string); ok {
			scope.stale[name] = true
		}
	}
}

// all returns the snapshot of a scope as it was taken.
func (ci *componentIndex) all(app, endpoint, parentKey string, parentID int) ([]Object, bool) {
	ci.mu.Lock()
	defer ci.mu.Unlock()
	scope, ok := ci.scopes[app+"/"+endpoint][scopeID(parentKey, strconv.Itoa(parentID))]
	if !ok {
		return nil, false
	}
	return scope.all, true
}

// forget removes an object from every snapshot of its endpoint, so the next
// lookup of it goes to NetBox.
func (ci *componentIndex) forget(app, endpoint string, id int) {
	ci.mu.Lock()
	defer ci.mu.Unlock()
	for _, scope := range ci.scopes[app+"/"+endpoint] {
		for name, objs := range scope.byName {
			kept := objs[:0:0]
			for _, obj := range objs {
				if utils.GetIDFromObject(obj) != id {
					kept = append(kept, obj)
				} else {
					// Not only this object: if another one shares the
					// name, answering with the survivor alone would not be
					// what NetBox answers.
					scope.stale[name] = true
				}
			}
			if len(kept) == 0 {
				delete(scope.byName, name)
			} else {
				scope.byName[name] = kept
			}
		}
	}
}

// forgetPath is called after a successful write to an object's detail path
// (/api/{app}/{endpoint}/{id}/).
func (ci *componentIndex) forgetPath(path string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 4 || parts[0] != "api" {
		return
	}
	id, err := strconv.Atoi(parts[3])
	if err != nil {
		return
	}
	ci.forget(parts[1], parts[2], id)
}

// PreloadComponents lists every object of app/endpoint that belongs to one
// parent (parentKey is the filter that selects it, e.g. "device_id") in a
// single request, and lets Apply and FindComponent answer the per-component
// lookups of that parent from the result. Call ReleaseComponents when the
// parent is done.
//
// It is an optimisation only. If the listing fails, nothing is loaded and
// every lookup goes to NetBox exactly as it would without it; the failure is
// not an error for the run. A parent that exists only as a plan (id 0) is
// never loaded.
func (c *NetBoxClient) PreloadComponents(app, endpoint, parentKey string, parentID int) {
	if parentID <= 0 {
		return
	}
	objs, err := c.Filter(app, endpoint, map[string]interface{}{parentKey: parentID})
	if err != nil {
		c.logger.Debug("  → could not preload %s for %s=%d, looking them up one by one: %v",
			endpoint, parentKey, parentID, err)
		return
	}
	c.components.put(app, endpoint, parentKey, strconv.Itoa(parentID), "name", objs)
}

// ReleaseComponents drops a snapshot taken by PreloadComponents.
func (c *NetBoxClient) ReleaseComponents(app, endpoint, parentKey string, parentID int) {
	c.components.release(app, endpoint, parentKey, strconv.Itoa(parentID))
}

// PreloadAddresses lists every IP address of one routing table in a single
// paginated request, and lets Apply answer the {"address": X, "vrf_id": vrf}
// lookups of that table from the result, and the {"id": N} lookups of applying
// an address of it by its ID. vrf is the lookup's own vrf_id: a VRF ID, or
// "null" for the global table. The returned function drops the snapshot; call
// it when the addresses are reconciled.
//
// It follows the rules of the component snapshots: an address is answered only
// when exactly one object in the table has that exact address, mask included,
// and anything else — a miss, a second object with the same address, another
// spelling of an IPv6 address — is asked of NetBox as before. A failed listing
// loads nothing, and a VRF that exists only as a plan (id 0) is never loaded.
func (c *NetBoxClient) PreloadAddresses(vrf interface{}) (release func()) {
	parent := fmt.Sprintf("%v", vrf)
	if id, err := strconv.Atoi(parent); (err != nil && parent != "null") || (err == nil && id <= 0) {
		return func() {}
	}
	objs, err := c.Filter("ipam", "ip-addresses", map[string]interface{}{"vrf_id": vrf})
	if err != nil {
		c.logger.Debug("  → could not preload the IP addresses of vrf_id=%s, looking them up one by one: %v", parent, err)
		return func() {}
	}
	c.components.put("ipam", "ip-addresses", "vrf_id", parent, "address", objs)
	c.components.answerByID("ipam", "ip-addresses", "vrf_id", parent)
	return func() { c.components.release("ipam", "ip-addresses", "vrf_id", parent) }
}

// PreloadedAddresses returns the list PreloadAddresses fetched for a routing
// table (vrf as given to it: a VRF ID or "null"), as NetBox returned it at
// that time. ok is false when the table is not loaded.
func (c *NetBoxClient) PreloadedAddresses(vrf interface{}) ([]Object, bool) {
	c.components.mu.Lock()
	defer c.components.mu.Unlock()
	scope, ok := c.components.scopes["ipam/ip-addresses"][scopeID("vrf_id", fmt.Sprintf("%v", vrf))]
	if !ok {
		return nil, false
	}
	return scope.all, true
}

// KeepAddresses lets Apply answer the {"id": N} lookups of IP addresses the
// caller has just read from NetBox (the addresses an address match found)
// from those objects, until the run writes to one, so applying a matched
// address by its ID does not read it a second time. It answers no other
// lookup. The returned function drops them.
func (c *NetBoxClient) KeepAddresses(objs []Object) (release func()) {
	return c.keep("ipam", "ip-addresses", "address", objs)
}

// KeepObjects is KeepAddresses for the named objects of another endpoint
// (the racks and power feeds a rack match read): Apply answers the {"id": N}
// lookups of applying one of them by its ID from these objects, until the
// run writes to it, and no other lookup. The returned function drops them.
func (c *NetBoxClient) KeepObjects(app, endpoint string, objs []Object) (release func()) {
	return c.keep(app, endpoint, "name", objs)
}

// keep stores objs as a snapshot that answers by ID only; field is what the
// objects are indexed by, which no lookup of this snapshot uses.
func (c *NetBoxClient) keep(app, endpoint, field string, objs []Object) (release func()) {
	c.components.put(app, endpoint, "", keptObjects, field, objs)
	c.components.answerByID(app, endpoint, "", keptObjects)
	return func() { c.components.release(app, endpoint, "", keptObjects) }
}

// keptObjects names the snapshot of KeepAddresses and KeepObjects. No lookup
// carries the empty filter key it is stored under, so it answers by ID only.
const keptObjects = "kept"

// PreloadDevices lists every device once and lets Apply and FindComponent
// answer the device lookups of a run from the result: by name alone, as the
// cable, parent and power lookups ask, by name and site, as a device not
// managed yet is looked up, and by ID, as a matched device is applied. The
// returned function drops the snapshot.
//
// Without it a full sync looks every device up by name several times over,
// one request each, which was a third of the time of a run that changes
// nothing.
//
// Unlike the component snapshots this one spans the devices of a whole run,
// so it is stricter about what it still answers: a name stops being answered
// as soon as the run writes to a device of that name or creates one, and a
// name the list does not hold is asked of NetBox. A failed listing loads
// nothing.
func (c *NetBoxClient) PreloadDevices() (release func()) {
	objs, err := c.Filter("dcim", "devices", nil)
	if err != nil {
		c.logger.Debug("  → could not preload the devices, looking them up one by one: %v", err)
		return func() {}
	}
	c.components.putGlobal("dcim", "devices", "name", objs)
	return func() { c.components.release("dcim", "devices", "", "") }
}

// PreloadedDevices returns the list PreloadDevices fetched, as NetBox
// returned it at that time. ok is false when no device snapshot is loaded.
func (c *NetBoxClient) PreloadedDevices() ([]Object, bool) {
	c.components.mu.Lock()
	defer c.components.mu.Unlock()
	scope, ok := c.components.scopes["dcim/devices"][scopeID("", "")]
	if !ok || !scope.global {
		return nil, false
	}
	return scope.all, true
}

// PreloadedComponents returns the list PreloadComponents fetched for a parent,
// as NetBox returned it at that time. ok is false when it is not loaded.
func (c *NetBoxClient) PreloadedComponents(app, endpoint, parentKey string, parentID int) ([]Object, bool) {
	return c.components.all(app, endpoint, parentKey, parentID)
}

// FindComponent is Filter for a {parentKey: id, "name": X} lookup: it is
// answered from a preloaded snapshot when that can be done exactly, and from
// NetBox otherwise.
func (c *NetBoxClient) FindComponent(app, endpoint string, lookup map[string]interface{}) ([]Object, error) {
	if objs, ok := c.components.lookup(app, endpoint, lookup); ok {
		return objs, nil
	}
	return c.Filter(app, endpoint, lookup)
}
