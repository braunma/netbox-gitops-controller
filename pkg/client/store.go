// SPDX-License-Identifier: Apache-2.0

package client

import (
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// Store is the run's one read store (D10). It holds what a listing returned,
// per endpoint and per scope: the filter key it was listed with ("" for every
// object, "device_id" for the children of a set of devices, ...) and, per
// value of that key, the objects NetBox returned. Filter answers a lookup
// from it when a complete scope decides the lookup, and asks NetBox
// otherwise.
//
// The rules that keep an answer the one NetBox would give:
//
//   - A scope is stored only when its listing returned every page. A listing
//     that failed, or whose objects cannot be told apart by value, is not.
//   - A lookup is answered only from a scope whose key it filters on (or the
//     scope of every object), with values the scope covers, and only when
//     each of its other filters is one the store can decide exactly (see
//     decide). Anything else goes to NetBox.
//   - Every write the client sends (create, update, rename, delete) drops the
//     object it touched, so the next lookup of it reads NetBox; the
//     identifying values it held or is given (name, slug, model, address)
//     are answered by NetBox from then on, and a scope an object may have
//     entered answers only lookups by such a value. Writes with known side
//     effects (installing a module, cabling a port, deleting an object other
//     objects hang off) drop what they change. See wrote.
//   - Two objects found are two objects: Apply raises its ambiguity error as
//     for a live lookup.
//
// It also holds the slug and name of every object of the global and site
// kinds the run resolves references by (LoadGlobal, LoadSite, Register).
type Store struct {
	client *NetBoxClient
	mu     sync.Mutex
	kinds  map[string]*storeKind
	// names maps a resource ("sites", "vlans", ...) to identifier → ID.
	// Site-scoped resources use "site-{id}:{identifier}".
	names map[string]map[string]int
}

type storeKind struct {
	// objs holds every object a listing of the run returned and the run has
	// not written to since, by ID.
	objs map[int]Object
	// scopes holds the complete listings, by filter key, then by value.
	scopes map[string]map[string]*storePart
}

type storePart struct {
	taken []Object // as listed
	ids   []int    // members in listing order
	// grown marks a part an object may have entered since it was listed.
	grown bool
	// presence marks a listing of the reference kinds (LoadGlobal,
	// LoadSite): it answers what it holds, and leaves a miss to NetBox.
	presence bool
	// stale holds the identifying values ("name=x") the run wrote since it
	// was listed; a lookup by one goes to NetBox.
	stale map[string]bool
}

// identityFields are the fields that name an object within a scope.
var identityFields = []string{"name", "slug", "model", "address"}

func newStore(c *NetBoxClient) *Store {
	return &Store{client: c, kinds: map[string]*storeKind{}, names: map[string]map[string]int{}}
}

func (s *Store) kind(key string) *storeKind {
	k := s.kinds[key]
	if k == nil {
		k = &storeKind{objs: map[int]Object{}, scopes: map[string]map[string]*storePart{}}
		s.kinds[key] = k
	}
	return k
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
		if v == float64(int(v)) {
			return []string{strconv.Itoa(int(v))}, true
		}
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
// reference field; site_id only where the object has a site of its own.
var parentFields = map[string]bool{
	"device": true, "virtual_machine": true, "module_bay": true, "module": true, "vrf": true,
	"device_type": true, "module_type": true, "rack": true,
}

var siteFieldKinds = map[string]bool{
	"dcim/devices": true, "dcim/racks": true, "ipam/vlans": true, "dcim/power-panels": true,
	"virtualization/virtual-machines": true,
}

// hostOf returns an address in netip's spelling, without its mask; mask is
// its prefix length, -1 for none. ok is false for what does not parse.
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
		id := strconv.Itoa(utils.GetIDFromObject(obj))
		return contains(values, id), true
	case "name", "slug", "model":
		v, present := obj[field]
		if !present {
			return false, false
		}
		s, _ := v.(string)
		return v != nil && contains(values, s), true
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
			// NetBox compares a value with a mask to the whole address,
			// one without to the host alone.
			if host == hHost && (mask < 0 || mask == hMask) {
				return true, true
			}
		}
		return false, true
	case "tag", "tag__n":
		tags, ok := obj["tags"].([]interface{})
		if !ok {
			return false, false
		}
		has := false
		for _, t := range tags {
			if m, ok := t.(map[string]interface{}); ok && contains(values, fmt.Sprint(m["slug"])) {
				has = true
			}
		}
		return has == (field == "tag"), true
	}
	ref, isParent := strings.CutSuffix(field, "_id")
	if !isParent || !(parentFields[ref] || (ref == "site" && siteFieldKinds[kindKey])) {
		return false, false
	}
	v, present := obj[ref]
	if !present {
		return false, false
	}
	if v == nil {
		return contains(values, "null"), true
	}
	return contains(values, strconv.Itoa(utils.GetIDFromObject(v))), true
}

func contains(values []string, v string) bool {
	for _, x := range values {
		if x == v {
			return true
		}
	}
	return false
}

// staleKey names an identifying value; addresses by their host.
func staleKey(field, value string) string {
	if field == "address" {
		if host, _, ok := hostOf(value); ok {
			value = host
		}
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
		identity = identity || contains(identityFields, field)
		norm[field] = values
	}
	if ids, ok := norm["id"]; ok && len(norm) == 1 {
		out := make([]Object, 0, len(ids))
		for _, raw := range ids {
			id, _ := strconv.Atoi(raw)
			obj, ok := k.objs[id]
			if !ok {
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
		for _, field := range identityFields {
			for _, v := range norm[field] {
				if part.stale[staleKey(field, v)] {
					return nil, false
				}
			}
		}
		for _, id := range part.ids {
			obj, ok := k.objs[id]
			if !ok {
				// Written to since: its identifying values are stale, so
				// only a lookup by another one is still answered.
				if !identity {
					return nil, false
				}
				continue
			}
			pass := true
			for field, want := range norm {
				if field == key {
					continue
				}
				ok, known := decide(kindKey, obj, field, want)
				if !known {
					return nil, false
				}
				pass = pass && ok
			}
			if pass && !seen[id] {
				seen[id] = true
				out = append(out, obj)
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
		parts[v] = &storePart{stale: map[string]bool{}, presence: presence}
	}
	for _, obj := range objs {
		id := utils.GetIDFromObject(obj)
		if id == 0 {
			return false
		}
		placed := false
		for _, v := range values {
			if len(values) > 1 {
				if ok, known := decide(kindKey, obj, key, []string{v}); !known {
					return false
				} else if !ok {
					continue
				}
			}
			parts[v].taken = append(parts[v].taken, obj)
			parts[v].ids = append(parts[v].ids, id)
			placed = true
		}
		if !placed {
			return false
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.kind(kindKey)
	for _, obj := range objs {
		k.objs[utils.GetIDFromObject(obj)] = obj
	}
	if k.scopes[key] == nil {
		k.scopes[key] = map[string]*storePart{}
	}
	for v, part := range parts {
		k.scopes[key][v] = part
	}
	return true
}

// covered reports whether a value of a scope is stored and not grown.
func (s *Store) covered(app, endpoint, key, value string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.kinds[app+"/"+endpoint]
	if k == nil {
		return false
	}
	part := k.scopes[key][value]
	return part != nil && !part.grown
}

// keep adds objects a live lookup returned to the objects answered by ID.
func (s *Store) keep(app, endpoint string, objs []Object) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.kind(app + "/" + endpoint)
	for _, obj := range objs {
		if id := utils.GetIDFromObject(obj); id != 0 {
			k.objs[id] = obj
		}
	}
}

// forget drops one object: lookups of it and of the values it held go to
// NetBox. Called with s.mu held.
func (k *storeKind) forget(id int) {
	if obj, ok := k.objs[id]; ok {
		k.markStale(obj)
		delete(k.objs, id)
	}
}

func (k *storeKind) markStale(payload map[string]interface{}) {
	for _, field := range identityFields {
		if v, ok := payload[field].(string); ok {
			for _, scope := range k.scopes {
				for _, part := range scope {
					part.stale[staleKey(field, v)] = true
				}
			}
		}
	}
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
	k := s.kinds[kindKey]
	var old Object
	if k != nil {
		old = k.objs[id]
		if (payload == nil && body != nil) || (id == 0 && method != "POST") {
			delete(s.kinds, kindKey) // a bulk write: nothing of it is known
			k = nil
		}
	}
	if k != nil {
		k.markStale(payload)
		k.forget(id)
		if method != "DELETE" {
			for _, scope := range k.scopes {
				for _, part := range scope {
					part.grown = true
				}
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
		device := utils.GetIDFromObject(payload["device"])
		if device == 0 {
			device = utils.GetIDFromObject(old["device"])
		}
		for _, c := range componentKinds {
			s.dropParent(c, "device_id", device)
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
					s.kinds[target].forget(utils.GetIDFromObject(end["object_id"]))
				}
			}
		}
	case "dcim/device-bays":
		if d := s.kinds["dcim/devices"]; d != nil {
			d.forget(utils.GetIDFromObject(payload["installed_device"]))
			d.forget(utils.GetIDFromObject(old["installed_device"]))
		}
	}
}

// dropParent drops what the store holds of one parent's children; parent 0
// drops the kind.
func (s *Store) dropParent(kindKey, key string, parent int) {
	k := s.kinds[kindKey]
	if k == nil {
		return
	}
	if parent == 0 {
		delete(s.kinds, kindKey)
		return
	}
	value := strconv.Itoa(parent)
	for _, id := range append([]int(nil), k.scopes[key][value].idsOrNil()...) {
		k.forget(id)
	}
	delete(k.scopes[key], value)
	field := strings.TrimSuffix(key, "_id")
	for id, obj := range k.objs {
		if utils.GetIDFromObject(obj[field]) == parent {
			k.forget(id)
		}
	}
	for _, scope := range k.scopes {
		for _, part := range scope {
			part.grown = true
		}
	}
}

func (p *storePart) idsOrNil() []int {
	if p == nil {
		return nil
	}
	return p.ids
}

// dependentKinds are the kinds whose objects deleting an object of kindKey
// may change or delete in turn, per the reference table: everything that
// refers to it, and on.
func dependentKinds(kindKey string) []string {
	seen := map[string]bool{kindKey: true}
	queue := []string{kindKey}
	var out []string
	for len(queue) > 0 {
		target := queue[0]
		queue = queue[1:]
		for consumer, fields := range referenceTable {
			if seen[consumer] || !refersTo(fields, target) {
				continue
			}
			seen[consumer] = true
			out = append(out, consumer)
			queue = append(queue, consumer)
		}
	}
	return out
}

func refersTo(fields map[string]reference, target string) bool {
	for _, ref := range fields {
		if refTargets(ref, target) {
			return true
		}
	}
	return false
}

func refTargets(ref reference, target string) bool {
	if ref.target == target {
		return true
	}
	if ref.typeField != "" {
		for _, t := range contentTypeEndpoints {
			if t == target {
				return true
			}
		}
	}
	for _, sub := range ref.items {
		if refTargets(sub, target) {
			return true
		}
	}
	return false
}

// Load lists app/endpoint for every value of key, a chunk of values per
// request (ListChunk), and stores each listing that returned every page as
// a complete scope; key "" lists every object. Values already stored are not
// listed again. A failed listing stores nothing: its lookups go to NetBox.
func (c *NetBoxClient) Load(app, endpoint, key string, values ...interface{}) {
	if key == "" {
		if c.reads().covered(app, endpoint, "", "") {
			return
		}
		objs, err := c.List(fmt.Sprintf("/api/%s/%s/", app, endpoint), nil)
		if err == nil && c.reads().put(app, endpoint, "", []string{""}, objs, false) {
			return
		}
		c.logger.Debug("  → could not list every %s, looking them up one by one: %v", endpoint, err)
		return
	}
	var todo []string
	seen := map[string]bool{}
	for _, v := range values {
		strs, ok := filterValues(v)
		if !ok {
			continue
		}
		for _, s := range strs {
			if s != "0" && s != "" && !seen[s] && !c.reads().covered(app, endpoint, key, s) {
				seen[s] = true
				todo = append(todo, s)
			}
		}
	}
	for _, chunk := range Chunks(todo) {
		objs, err := c.List(fmt.Sprintf("/api/%s/%s/", app, endpoint), map[string]interface{}{key: chunk})
		if err != nil || !c.reads().put(app, endpoint, key, chunk, objs, false) {
			c.logger.Debug("  → could not list the %s of %d %s values at once, looking them up one by one: %v", endpoint, len(chunk), key, err)
		}
	}
}

// Listed returns the objects the listing of app/endpoint with key=value
// returned, as NetBox returned them then; ok is false when it is not stored.
func (c *NetBoxClient) Listed(app, endpoint, key string, value interface{}) ([]Object, bool) {
	c.reads().mu.Lock()
	defer c.reads().mu.Unlock()
	k := c.reads().kinds[app+"/"+endpoint]
	if k == nil {
		return nil, false
	}
	part := k.scopes[key][fmt.Sprint(value)]
	if part == nil {
		return nil, false
	}
	return part.taken, true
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

// loadAll fetches every load concurrently, at most cacheLoadConcurrency at a
// time. If any fails, the error returned is that of the first failed load in
// the order given, so a failing run reports the same error every time.
func (s *Store) loadAll(loads []cacheLoad) []error {
	errs := make([]error, len(loads))
	sem := make(chan struct{}, cacheLoadConcurrency)
	var wg sync.WaitGroup
	for i, l := range loads {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, l cacheLoad) {
			defer wg.Done()
			defer func() { <-sem }()
			errs[i] = s.loadResource(l)
		}(i, l)
	}
	wg.Wait()
	return errs
}

// globalResources are the kinds LoadGlobal lists whole.
var globalResources = map[string]string{
	"device_types": "dcim/device-types", "module_types": "dcim/module-types", "roles": "dcim/device-roles",
	"manufacturers": "dcim/manufacturers", "sites": "dcim/sites", "vrfs": "ipam/vrfs", "platforms": "dcim/platforms",
	"tenant_groups": "tenancy/tenant-groups", "tenants": "tenancy/tenants",
	"cluster_types": "virtualization/cluster-types", "cluster_groups": "virtualization/cluster-groups",
	"clusters": "virtualization/clusters", "tags": "extras/tags",
}

// LoadGlobal lists the global kinds whole.
func (s *Store) LoadGlobal() error {
	names := make([]string, 0, len(globalResources))
	for resource := range globalResources {
		names = append(names, resource)
	}
	sort.Strings(names)
	loads := make([]cacheLoad, 0, len(names))
	for _, resource := range names {
		loads = append(loads, cacheLoad{resource: resource, path: globalResources[resource]})
	}
	for i, err := range s.loadAll(loads) {
		if err != nil {
			return fmt.Errorf("failed to load %s: %w", loads[i].resource, err)
		}
	}
	return nil
}

// LoadSite lists the VLANs, racks and VLAN groups of a site, and the VLAN
// groups of no site.
func (s *Store) LoadSite(siteSlug string) error {
	siteID, ok := s.GetGlobalID("sites", siteSlug)
	if !ok {
		if err := s.loadResource(cacheLoad{resource: "sites", path: "dcim/sites"}); err != nil {
			return fmt.Errorf("failed to load sites: %w", err)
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
	loads := []cacheLoad{
		{resource: "racks", path: "dcim/racks", filters: map[string]interface{}{"site_id": siteID}, siteID: siteID},
		{resource: "vlan_groups", path: "ipam/vlan-groups", filters: map[string]interface{}{"site_id": siteID}, siteID: siteID},
		{resource: "vlans", path: "ipam/vlans", filters: map[string]interface{}{"site_id": siteID}, siteID: siteID},
		// Global VLAN groups under plain keys, the site's under composite ones.
		{resource: "vlan_groups", path: "ipam/vlan-groups", filters: map[string]interface{}{"site_id": "null"}},
	}
	errs := s.loadAll(loads)
	for i, err := range errs[:len(errs)-1] {
		if err != nil {
			return fmt.Errorf("failed to load %s: %w", loads[i].resource, err)
		}
	}
	if err := errs[len(errs)-1]; err != nil {
		s.client.logger.Warning("Failed to load global VLAN groups: %v", err)
	}
	return nil
}

// loadResource lists one resource and indexes its objects by slug, name (or
// model, or label) and, for types, "<manufacturer slug>/<slugified model>".
//
// The listing is stored as a complete scope, so a lookup of these kinds by
// slug, name or ID is answered from it.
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
		id := utils.GetIDFromObject(obj)
		if id == 0 {
			continue
		}
		store := func(identifier string) {
			if l.siteID > 0 {
				identifier = fmt.Sprintf("site-%d:%s", l.siteID, identifier)
			}
			s.names[l.resource][identifier] = id
		}
		if slug, ok := obj["slug"].(string); ok {
			store(slug)
		}
		if name, ok := obj["name"].(string); ok {
			store(name)
		} else if model, ok := obj["model"].(string); ok {
			store(model)
		} else if label, ok := obj["label"].(string); ok {
			store(label)
		}
		// A module type has no slug, and two vendors can ship one model name.
		if model, ok := obj["model"].(string); ok {
			if mfg, ok := obj["manufacturer"].(map[string]interface{}); ok {
				if mfgSlug, ok := mfg["slug"].(string); ok && mfgSlug != "" {
					store(mfgSlug + "/" + utils.Slugify(model))
				}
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
	keys := make([]string, 0, len(identifiers))
	for _, identifier := range identifiers {
		if identifier != "" {
			keys = append(keys, fmt.Sprintf("site-%d:%s", siteID, identifier))
		}
	}
	s.Register(resource, id, keys...)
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
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.names[resource][fmt.Sprintf("site-%d:%s", siteID, identifier)]; ok {
		return id, true
	}
	id, ok := s.names[resource][identifier]
	return id, ok
}
