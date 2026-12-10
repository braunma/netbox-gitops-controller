// SPDX-License-Identifier: Apache-2.0

package client

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// Store is the run's one read store (D10): per endpoint and per scope (the
// filter key a listing was made with, "" for every object) the objects each
// value of the key listed. Filter answers from a complete scope that decides
// the lookup, and asks NetBox otherwise:
//
//   - A scope is stored only when its listing returned every page and each
//     object can be placed under a value.
//   - A lookup is answered only when the store decides each of its filters
//     exactly (decide); anything else goes to NetBox.
//   - Every write the client sends keeps the store true (wrote): the object
//     written is read from NetBox again, a scope it may have entered answers
//     only lookups by identifying values (name, slug, model, address) the
//     run did not write, and a write whose effect is unknown drops the kind.
//   - Two objects found are two objects: Apply raises its ambiguity error.
//
// It also holds the slug and name of every object of the global and site
// kinds references resolve to (LoadGlobal, LoadSite, Register).
type Store struct {
	client *NetBoxClient
	mu     sync.Mutex
	kinds  map[string]*storeKind
	// names maps a resource ("sites", "vlans", ...) to identifier → ID;
	// site-scoped ones under "site-{id}:{identifier}".
	names map[string]map[string]int
}

type storeKind struct {
	objs   map[int]Object                   // every object listed, as last listed
	dirty  map[int]bool                     // written to since listed
	in     map[int][]*storePart             // the parts each object is in
	scopes map[string]map[string]*storePart // key → value → part
}

type storePart struct {
	taken []Object // as listed
	ids   []int
	grown bool // an object may have entered it since
	// presence: a listing of a reference kind (LoadGlobal, LoadSite) answers
	// what it holds and leaves a miss to NetBox.
	presence bool
	stale    map[string]bool // identifying values ("name=x") written since
	dirty    map[int]bool    // members written to since
}

// identityFields are the fields that name an object within a scope.
var identityFields = []string{"name", "slug", "model", "address"}

func newStore(c *NetBoxClient) *Store {
	return &Store{client: c, kinds: map[string]*storeKind{}, names: map[string]map[string]int{}}
}

func (s *Store) kind(key string) *storeKind {
	if s.kinds[key] == nil {
		s.kinds[key] = &storeKind{objs: map[int]Object{}, dirty: map[int]bool{}, in: map[int][]*storePart{},
			scopes: map[string]map[string]*storePart{}}
	}
	return s.kinds[key]
}

// filterValues turns a filter value into the strings it is sent as; ok is
// false for a value the store does not reproduce.
func filterValues(v interface{}) ([]string, bool) {
	switch v := v.(type) {
	case string:
		return []string{v}, true
	case int:
		return []string{strconv.Itoa(v)}, true
	case float64:
		return []string{strconv.Itoa(int(v))}, v == float64(int(v))
	case []int:
		out := make([]string, len(v))
		for i, id := range v {
			out[i] = strconv.Itoa(id)
		}
		return out, len(out) > 0
	case []string:
		return v, len(v) > 0
	}
	return nil, false
}

// parentFields are the "<field>_id" filters that compare an object's own
// reference field; site_id only for the kinds in siteFieldKinds.
var parentFields = map[string]bool{"device": true, "virtual_machine": true, "module_bay": true, "module": true,
	"vrf": true, "device_type": true, "module_type": true, "rack": true}

var siteFieldKinds = map[string]bool{"dcim/devices": true, "dcim/racks": true, "ipam/vlans": true,
	"dcim/power-panels": true, "virtualization/virtual-machines": true}

// hostOf returns an address in netip's spelling without its mask, and the
// mask (-1 for none); ok is false for what does not parse.
func hostOf(address string) (host string, mask int, ok bool) {
	if p, err := netip.ParsePrefix(address); err == nil {
		return p.Addr().String(), p.Bits(), true
	}
	if a, err := netip.ParseAddr(address); err == nil {
		return a.String(), -1, true
	}
	return "", 0, false
}

// decide reports whether obj passes the filter field=any of values, as
// NetBox decides it; known is false for a filter the store cannot decide.
func decide(kindKey string, obj Object, field string, values []string) (pass, known bool) {
	switch field {
	case "id":
		return slices.Contains(values, strconv.Itoa(utils.GetIDFromObject(obj))), true
	case "name", "slug", "model":
		v, present := obj[field]
		s, _ := v.(string)
		return v != nil && slices.Contains(values, s), present
	case "address":
		have, _ := obj["address"].(string)
		hHost, hMask, ok := hostOf(have)
		if !ok {
			return false, false
		}
		for _, value := range values {
			host, mask, ok := hostOf(value)
			if !ok {
				return false, false
			}
			// A value with a mask is the whole address, one without the host.
			if host == hHost && (mask < 0 || mask == hMask) {
				return true, true
			}
		}
		return false, true
	case "tag", "tag__n":
		if len(values) != 1 {
			// NetBox wants every tag of several, not any: its to answer.
			return false, false
		}
		tags, ok := obj["tags"].([]interface{})
		has := false
		for _, t := range tags {
			if m, ok := t.(map[string]interface{}); ok && slices.Contains(values, fmt.Sprint(m["slug"])) {
				has = true
			}
		}
		return has == (field == "tag"), ok
	}
	ref, isParent := strings.CutSuffix(field, "_id")
	v, present := obj[ref]
	if !isParent || !present || !(parentFields[ref] || (ref == "site" && siteFieldKinds[kindKey])) {
		return false, false
	}
	if v == nil {
		return slices.Contains(values, "null"), true
	}
	return slices.Contains(values, strconv.Itoa(utils.GetIDFromObject(v))), true
}

// staleKey names an identifying value; addresses by their host.
func staleKey(field, value string) string {
	if host, _, ok := hostOf(value); ok && field == "address" {
		value = host
	}
	return field + "=" + value
}

// answer answers a lookup from the store; ok is false when it cannot.
func (s *Store) answer(app, endpoint string, filters map[string]interface{}) ([]Object, bool) {
	kindKey := app + "/" + endpoint
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.kinds[kindKey]
	if k == nil {
		return nil, false
	}
	norm := make(map[string][]string, len(filters))
	identity := false
	for field, v := range filters {
		values, ok := filterValues(v)
		if !ok {
			return nil, false
		}
		identity = identity || slices.Contains(identityFields, field)
		norm[field] = values
	}
	if ids, ok := norm["id"]; ok && len(norm) == 1 {
		out := make([]Object, 0, len(ids))
		for _, raw := range ids {
			id, _ := strconv.Atoi(raw)
			obj, ok := k.objs[id]
			if !ok || k.dirty[id] {
				return nil, false
			}
			out = append(out, obj)
		}
		return out, true
	}
	keys := make([]string, 0, len(k.scopes))
	for key := range k.scopes {
		keys = append(keys, key)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(keys))) // "" (every object) last
	for _, key := range keys {
		if objs, ok := k.fromScope(kindKey, key, norm, identity); ok {
			return objs, true
		}
	}
	return nil, false
}

// fromScope answers a lookup from the scope listed by key.
func (k *storeKind) fromScope(kindKey, key string, norm map[string][]string, identity bool) ([]Object, bool) {
	values := []string{""}
	if key != "" {
		var ok bool
		if values, ok = norm[key]; !ok {
			return nil, false
		}
	}
	var out []Object
	seen := map[int]bool{}
	presence := false
	for _, value := range values {
		part := k.scopes[key][value]
		if part == nil || (part.grown && !identity) {
			return nil, false
		}
		presence = presence || part.presence
		for field := range norm {
			for _, v := range norm[field] {
				if part.stale[staleKey(field, v)] {
					return nil, false
				}
			}
		}
		for _, id := range part.ids {
			pass := true
			for field, want := range norm {
				if field == key {
					continue
				}
				ok, known := decide(kindKey, k.objs[id], field, want)
				if !known {
					return nil, false
				}
				pass = pass && ok
			}
			// A member written to since is NetBox's to say, where it may
			// pass and where the lookup is not by an identifying value.
			if part.dirty[id] && (pass || !identity) {
				return nil, false
			}
			if pass && !seen[id] {
				seen[id] = true
				out = append(out, k.objs[id])
			}
		}
	}
	return out, len(out) > 0 || !presence
}

// put stores one complete listing of app/endpoint with key set to each of
// values ("" key: every object). It returns false, storing nothing, when an
// object cannot be placed under one value.
func (s *Store) put(app, endpoint, key string, values []string, objs []Object, presence bool) bool {
	kindKey := app + "/" + endpoint
	parts := make(map[string]*storePart, len(values))
	for _, v := range values {
		parts[v] = &storePart{stale: map[string]bool{}, dirty: map[int]bool{}, presence: presence}
	}
	for _, obj := range objs {
		id, placed := utils.GetIDFromObject(obj), false
		for _, v := range values {
			ok, known := decide(kindKey, obj, key, []string{v})
			if len(values) > 1 && !known {
				return false
			}
			if ok || len(values) == 1 {
				parts[v].taken, parts[v].ids, placed = append(parts[v].taken, obj), append(parts[v].ids, id), true
			}
		}
		if id == 0 || !placed {
			return false
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.kind(kindKey)
	for _, obj := range objs {
		id := utils.GetIDFromObject(obj)
		k.objs[id] = obj
		delete(k.dirty, id)
	}
	if k.scopes[key] == nil {
		k.scopes[key] = map[string]*storePart{}
	}
	for v, part := range parts {
		k.scopes[key][v] = part
		for _, id := range part.ids {
			k.in[id] = append(k.in[id], part)
		}
	}
	return true
}

// covered reports whether a value of a scope is stored as listed.
func (s *Store) covered(app, endpoint, key, value string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.part(app, endpoint, key, value) != nil
}

// part is the covered part of a scope value, nil for none; s.mu is held.
func (s *Store) part(app, endpoint, key, value string) *storePart {
	k := s.kinds[app+"/"+endpoint]
	if k == nil {
		return nil
	}
	if part := k.scopes[key][value]; part != nil && !part.grown && len(part.stale) == 0 && len(part.dirty) == 0 {
		return part
	}
	return nil
}

// keep adds objects a live lookup returned to the objects answered by ID.
func (s *Store) keep(app, endpoint string, objs []Object) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.kind(app + "/" + endpoint)
	for _, obj := range objs {
		if id := utils.GetIDFromObject(obj); id != 0 {
			k.objs[id] = obj
			delete(k.dirty, id)
		}
	}
}

// touch marks an object the run writes to: a lookup that finds it goes to
// NetBox until a listing returns it again. Called with s.mu held.
func (k *storeKind) touch(id int) {
	if _, ok := k.objs[id]; ok {
		k.dirty[id] = true
		for _, part := range k.in[id] {
			part.dirty[id] = true
		}
	}
}

// enter marks the parts an object holding obj's values may be in from now
// on: they answer only lookups by an identifying value, and none by one in
// names. Called with s.mu held.
func (k *storeKind) enter(kindKey string, obj Object, names ...map[string]interface{}) {
	for key, scope := range k.scopes {
		for value, part := range scope {
			if in, known := decide(kindKey, obj, key, []string{value}); key != "" && known && !in {
				continue
			}
			part.grown = true
			for _, n := range names {
				for _, field := range identityFields {
					if v, ok := n[field].(string); ok {
						part.stale[staleKey(field, v)] = true
					}
				}
			}
		}
	}
}

// refValue is what a field holds, for telling whether a write changes it.
func refValue(v interface{}) string {
	switch v.(type) {
	case map[string]interface{}, int, float64:
		return strconv.Itoa(utils.GetIDFromObject(v))
	}
	return fmt.Sprint(v)
}

// componentKinds are what installing a module adds to its device.
var componentKinds = []string{"dcim/interfaces", "dcim/front-ports", "dcim/rear-ports", "dcim/console-ports",
	"dcim/console-server-ports", "dcim/power-ports", "dcim/power-outlets", "dcim/module-bays"}

// wrote keeps the store true across a write the client is about to send:
// method and path as sent, body its payload.
func (s *Store) wrote(method, path string, body interface{}) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 3 || parts[0] != "api" {
		return
	}
	kindKey := parts[1] + "/" + parts[2]
	id := 0
	if len(parts) == 4 {
		id, _ = strconv.Atoi(parts[3])
	}
	payload, _ := body.(map[string]interface{})
	s.mu.Lock()
	defer s.mu.Unlock()
	var old Object
	if k := s.kinds[kindKey]; k != nil {
		old = k.objs[id]
		named := false
		for _, field := range identityFields {
			_, has := payload[field]
			named = named || has
		}
		switch {
		case (payload == nil && body != nil) || (id == 0 && method != "POST"):
			delete(s.kinds, kindKey) // a bulk write: nothing of it is known
		case method == "POST" || (old == nil && method != "DELETE" && named):
			k.enter(kindKey, payload, payload)
		case old == nil && method != "DELETE":
			// An object no listing returned, and nothing says where it goes.
			delete(s.kinds, kindKey)
		case old != nil:
			k.touch(id)
			merged := Object{}
			for f, v := range old {
				merged[f] = v
			}
			changed := false
			for f, v := range payload {
				// Any field decide answers: a lookup by it must not be
				// answered "none" from the object as it was.
				placing := slices.Contains(identityFields, f) || f == "tags" || parentFields[f] || (f == "site" && siteFieldKinds[kindKey])
				for key := range k.scopes {
					placing = placing || f == strings.TrimSuffix(key, "_id") || (key == "tag" && f == "tags")
				}
				changed = changed || (placing && refValue(v) != refValue(old[f]))
				merged[f] = v
			}
			if changed && method != "DELETE" {
				// Moved, renamed or retagged: it may enter a part under its
				// old names or its new ones.
				k.enter(kindKey, merged, old, payload)
			}
		}
	}
	if method == "DELETE" {
		for _, dependent := range dependentKinds(kindKey) {
			delete(s.kinds, dependent)
		}
	}
	switch kindKey {
	case "dcim/modules":
		// Installing a module adds the components of its type to the device;
		// moving it takes them from the old device to the new one.
		device, was := utils.GetIDFromObject(payload["device"]), utils.GetIDFromObject(old["device"])
		devices := []int{cmp.Or(device, was)}
		if device != 0 && was != 0 && was != device {
			devices = append(devices, was)
		}
		for _, c := range componentKinds {
			for _, d := range devices {
				s.dropParent(c, d)
			}
		}
	case "dcim/cables":
		// Cabling changes the ports at both ends.
		if payload == nil && old == nil {
			for _, target := range contentTypeEndpoints {
				delete(s.kinds, target)
			}
		}
		for _, side := range []string{"a_terminations", "b_terminations"} {
			for _, end := range append(listItems(payload[side]), listItems(old[side])...) {
				typ, _ := end["object_type"].(string)
				if target, ok := contentTypeEndpoints[strings.ToLower(typ)]; ok && s.kinds[target] != nil {
					s.kinds[target].touch(utils.GetIDFromObject(end["object_id"]))
				}
			}
		}
	case "dcim/device-bays":
		// Installing a device into a bay changes the device.
		if d := s.kinds["dcim/devices"]; d != nil {
			d.touch(utils.GetIDFromObject(payload["installed_device"]))
			d.touch(utils.GetIDFromObject(old["installed_device"]))
		}
	}
}

// dropParent drops the listing of one device's children of a kind, and every
// listing of the kind not by device; device 0 drops the kind. Called with
// s.mu held.
func (s *Store) dropParent(kindKey string, device int) {
	k := s.kinds[kindKey]
	if k != nil && device == 0 {
		delete(s.kinds, kindKey)
	} else if k != nil {
		for key := range k.scopes {
			if key != "device_id" {
				delete(k.scopes, key)
			}
		}
		delete(k.scopes["device_id"], strconv.Itoa(device))
	}
}

// dependentKinds are the kinds whose objects deleting an object of kindKey
// may change or delete in turn, per the reference table: everything that
// refers to it, and on.
func dependentKinds(kindKey string) []string {
	var targets func(ref reference, target string) bool
	targets = func(ref reference, target string) bool {
		hit := ref.target == target
		for _, t := range contentTypeEndpoints {
			hit = hit || (ref.typeField != "" && t == target)
		}
		for _, sub := range ref.items {
			hit = hit || targets(sub, target)
		}
		return hit
	}
	seen := map[string]bool{kindKey: true}
	queue := []string{kindKey}
	for i := 0; i < len(queue); i++ {
		for consumer, fields := range referenceTable {
			for _, ref := range fields {
				if !seen[consumer] && targets(ref, queue[i]) {
					seen[consumer] = true
					queue = append(queue, consumer)
				}
			}
		}
	}
	return queue[1:]
}

// Load lists app/endpoint for every value of key, a chunk of values per
// request (ListChunk), and stores each listing that returned every page as
// a complete scope; key "" lists every object. Values already stored, and IDs
// below 1 (planned or new objects), are not listed. A failed listing stores
// nothing: its lookups go to NetBox.
func (c *NetBoxClient) Load(app, endpoint, key string, values ...interface{}) {
	todo, seen := []string{}, map[string]bool{}
	if key == "" {
		values = []interface{}{""}
	}
	for _, v := range values {
		strs, _ := filterValues(v)
		for _, s := range strs {
			id, err := strconv.Atoi(s)
			if (key == "" || (s != "" && (err != nil || id > 0))) && !seen[s] && !c.reads().covered(app, endpoint, key, s) {
				seen[s] = true
				todo = append(todo, s)
			}
		}
	}
	for _, chunk := range Chunks(todo) {
		var filters map[string]interface{}
		if key != "" {
			filters = map[string]interface{}{key: chunk}
		}
		objs, err := c.List(fmt.Sprintf("/api/%s/%s/", app, endpoint), filters)
		if err != nil || !c.reads().put(app, endpoint, key, chunk, objs, false) {
			c.logger.Debug("  → could not list the %s of %d %q values at once, looking them up one by one: %v", endpoint, len(chunk), key, err)
		}
	}
}

// Listed returns the objects the listing of app/endpoint with key=value
// returned, as NetBox returned them then; ok is false when it is not stored,
// or a write has touched it since (covered).
func (c *NetBoxClient) Listed(app, endpoint, key string, value interface{}) ([]Object, bool) {
	s := c.reads()
	s.mu.Lock()
	defer s.mu.Unlock()
	if part := s.part(app, endpoint, key, fmt.Sprint(value)); part != nil {
		return part.taken, true
	}
	return nil, false
}

// ListChunk is how many values one listing names: they go into the URL.
const ListChunk = 50

// Chunks splits values into slices of at most ListChunk.
func Chunks[T any](values []T) [][]T {
	var out [][]T
	for start := 0; start < len(values); start += ListChunk {
		out = append(out, values[start:min(start+ListChunk, len(values))])
	}
	return out
}

// cacheLoadConcurrency is how many listings LoadGlobal and LoadSite fetch from
// NetBox at once. It is kept small so a run never presents NetBox with more
// than a handful of concurrent requests.
const cacheLoadConcurrency = 4

// cacheLoad is one listing that fills (part of) the names of a resource.
type cacheLoad struct {
	resource, path string
	filters        map[string]interface{}
	siteID         int
}

// loadAll fetches every load, at most cacheLoadConcurrency at a time, and
// returns the error of the first failed load in the order given, so a
// failing run reports the same error every time.
func (s *Store) loadAll(loads []cacheLoad) error {
	errs := make([]error, len(loads))
	sem := make(chan struct{}, cacheLoadConcurrency)
	var wg sync.WaitGroup
	for i, l := range loads {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, l cacheLoad) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := s.loadResource(l); err != nil {
				errs[i] = fmt.Errorf("failed to load %s: %w", l.resource, err)
			}
		}(i, l)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// globalResources are the kinds LoadGlobal lists whole, in the order their
// errors are reported.
var globalResources = []cacheLoad{
	{resource: "cluster_groups", path: "virtualization/cluster-groups"},
	{resource: "cluster_types", path: "virtualization/cluster-types"},
	{resource: "clusters", path: "virtualization/clusters"},
	{resource: "device_types", path: "dcim/device-types"}, {resource: "manufacturers", path: "dcim/manufacturers"},
	{resource: "module_types", path: "dcim/module-types"}, {resource: "platforms", path: "dcim/platforms"},
	{resource: "roles", path: "dcim/device-roles"}, {resource: "sites", path: "dcim/sites"},
	{resource: "tags", path: "extras/tags"}, {resource: "tenant_groups", path: "tenancy/tenant-groups"},
	{resource: "tenants", path: "tenancy/tenants"}, {resource: "vrfs", path: "ipam/vrfs"},
}

// LoadGlobal lists the global kinds whole.
func (s *Store) LoadGlobal() error {
	return s.loadAll(globalResources)
}

// LoadSite lists the VLANs, racks and VLAN groups of a site, and the VLAN
// groups of no site.
func (s *Store) LoadSite(siteSlug string) error {
	siteID, ok := s.GetGlobalID("sites", siteSlug)
	if !ok {
		if err := s.loadAll([]cacheLoad{{resource: "sites", path: "dcim/sites"}}); err != nil {
			return err
		}
		if siteID, ok = s.GetGlobalID("sites", siteSlug); !ok {
			return fmt.Errorf("site %s not found", siteSlug)
		}
	}
	// A site only planned in this --dry-run has id 0: NetBox holds nothing
	// scoped to it and rejects site_id=0.
	if siteID == 0 {
		return nil
	}
	site := map[string]interface{}{"site_id": siteID}
	if err := s.loadAll([]cacheLoad{
		{resource: "racks", path: "dcim/racks", filters: site, siteID: siteID},
		{resource: "vlan_groups", path: "ipam/vlan-groups", filters: site, siteID: siteID},
		{resource: "vlans", path: "ipam/vlans", filters: site, siteID: siteID},
	}); err != nil {
		return err
	}
	// Global VLAN groups under plain keys, the site's under composite ones.
	if err := s.loadResource(cacheLoad{resource: "vlan_groups", path: "ipam/vlan-groups",
		filters: map[string]interface{}{"site_id": "null"}}); err != nil {
		s.client.logger.Warning("Failed to load global VLAN groups: %v", err)
	}
	return nil
}

// loadResource lists one resource into the store, as a complete scope, and
// indexes its objects by slug, name (or model, or label) and, for types,
// "<manufacturer slug>/<slugified model>".
func (s *Store) loadResource(l cacheLoad) error {
	app, endpoint, _ := strings.Cut(l.path, "/")
	key, value := "", ""
	for k, v := range l.filters { // at most one: site_id
		key, value = k, fmt.Sprint(v)
	}
	objects, err := s.client.List("/api/"+l.path+"/", l.filters)
	if err != nil {
		return fmt.Errorf("failed to filter %s: %w", l.resource, err)
	}
	// These kinds resolve references to objects the run did not create, so
	// one NetBox gained since the start of the run is looked up there.
	s.put(app, endpoint, key, []string{value}, objects, true)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.names[l.resource] == nil {
		s.names[l.resource] = make(map[string]int)
	}
	for _, obj := range objects {
		slug, _ := obj["slug"].(string)
		name, _ := obj["name"].(string)
		model, _ := obj["model"].(string)
		label, _ := obj["label"].(string)
		mfg, _ := obj["manufacturer"].(map[string]interface{})
		mfgSlug, _ := mfg["slug"].(string)
		ids := []string{slug, name}
		if name == "" {
			ids[1] = model
		}
		if name == "" && model == "" {
			ids[1] = label
		}
		// A module type has no slug, and two vendors can ship one model name.
		if model != "" && mfgSlug != "" {
			ids = append(ids, mfgSlug+"/"+utils.Slugify(model))
		}
		for _, identifier := range ids {
			if id := utils.GetIDFromObject(obj); id != 0 && identifier != "" && l.siteID > 0 {
				s.names[l.resource][fmt.Sprintf("site-%d:%s", l.siteID, identifier)] = id
			} else if id != 0 && identifier != "" {
				s.names[l.resource][identifier] = id
			}
		}
	}
	return nil
}

// Register makes an object resolvable under each non-empty identifier: the
// reconcilers call it right after they apply an object, so later phases find
// objects created earlier in the run, including those only planned in
// --dry-run (id 0).
func (s *Store) Register(resource string, id int, identifiers ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.names[resource] == nil {
		s.names[resource] = make(map[string]int)
	}
	for _, identifier := range identifiers {
		if identifier != "" {
			s.names[resource][identifier] = id
		}
	}
}

// Unregister drops identifiers that are ambiguous (one name, several
// objects): not resolving is better than resolving to an arbitrary one.
func (s *Store) Unregister(resource string, identifiers ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, identifier := range identifiers {
		delete(s.names[resource], identifier)
	}
}

// RegisterSite is Register for a site-scoped object (GetSiteID). Callers pass
// a real (non-zero) id.
func (s *Store) RegisterSite(resource string, siteID, id int, identifiers ...string) {
	for _, identifier := range identifiers {
		if identifier != "" {
			s.Register(resource, id, fmt.Sprintf("site-%d:%s", siteID, identifier))
		}
	}
}

// GetGlobalID resolves a global resource by an identifier.
func (s *Store) GetGlobalID(resource, identifier string) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.names[resource][identifier]
	return id, ok
}

// GetSiteID resolves a site-scoped resource by an identifier, falling back to
// a plain key.
func (s *Store) GetSiteID(resource string, siteID int, identifier string) (int, bool) {
	if id, ok := s.GetGlobalID(resource, fmt.Sprintf("site-%d:%s", siteID, identifier)); ok {
		return id, true
	}
	return s.GetGlobalID(resource, identifier)
}
