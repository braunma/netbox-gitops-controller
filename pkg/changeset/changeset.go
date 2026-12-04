// SPDX-License-Identifier: Apache-2.0

// Package changeset compares two loaded datasets — the data directory as it
// was at the last completed sync and as it is now — and says which objects a
// sync has to look at again.
//
// The comparison is made on what the loader resolved, not on the files: a
// device whose file was not touched still counts as changed when a `defaults`
// block, a derived value or a cable path gave it a different result, and a
// file that was only reformatted changes nothing.
package changeset

import (
	"fmt"
	"net/netip"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// The definition groups a change-based sync runs or skips as a whole. The
// first three are sync phases; GroupClusters is the definitions half of the
// virtualization phase, whose other half (the VMs) is selected one by one.
const (
	GroupFoundation  = loader.PhaseFoundation
	GroupNetwork     = loader.PhaseNetwork
	GroupDeviceTypes = loader.PhaseDeviceTypes
	GroupClusters    = "clusters"
)

// Entry is one object the sync will look at, and why.
type Entry struct {
	// Kind and Name identify the object, e.g. "device" and "ceph-01".
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Why is a sentence fragment: "new", "changed: interfaces, rack_slug",
	// "its device type r650 changed".
	Why string `json:"why"`
	// File is where the object is declared now. Touched says whether that
	// file itself differs from the base; when it does not, the change came
	// from somewhere else (a defaults block, a derived value).
	File    string `json:"file,omitempty"`
	Touched bool   `json:"touched"`
}

// Result is what differs between a base and a head dataset.
type Result struct {
	// Groups names the definition groups in which at least one object was
	// added or changed.
	Groups map[string]bool
	// Devices and VMs name the inventory objects to reconcile.
	Devices map[string]bool
	VMs     map[string]bool
	// Entries explains every selection above, in a stable order.
	Entries []Entry
	// Removed lists what the base declared and the head no longer does. A
	// change-based sync deletes nothing; this is what the next pruning full
	// sync will remove.
	Removed []string
	// Gone is Removed by prune target kind and key, the parts of a removed
	// device or VM included; NetBoxKey gives a NetBox object the same key.
	Gone []Key
}

// Empty reports whether nothing at all was added or changed.
func (r Result) Empty() bool {
	return len(r.Groups) == 0 && len(r.Devices) == 0 && len(r.VMs) == 0
}

// kind describes one list of a dataset for the comparison.
type kind struct {
	label string
	group string
	// objects returns the list as (identity, object) pairs.
	objects func(ds *loader.Dataset, f forward) []object
	// endpoint is the prune target of the kind; "" for kinds a prune never
	// deletes (tags, custom fields), which are not announced as pending
	// deletions.
	endpoint string
}

type object struct {
	key string
	// prune, when set, is the key a prune compares where key leaves out
	// part of the object's identity (a VLAN's group).
	prune string
	// name is what the object is called in the output when its identity is
	// not what a person would call it (a VLAN is identified by its vid).
	name string
	// previous is the identity the object declares it was renamed from.
	previous string
	value    any
}

// display is the name the object goes by in the output.
func (o object) display() string {
	if o.name != "" {
		return o.name
	}
	return o.key
}

// each adapts a typed list to []object.
func each[T any](list []*T, key func(*T) string, previous func(*T) string) []object {
	out := make([]object, 0, len(list))
	for _, item := range list {
		o := object{key: key(item), value: item}
		if previous != nil {
			o.previous = previous(item)
		}
		out = append(out, o)
	}
	return out
}

// scoped joins an identity with what it is unique within (a site, a group, a
// VRF), leaving out whatever is not set.
func scoped(parts ...string) string {
	var set []string
	for _, p := range parts {
		if p != "" {
			set = append(set, p)
		}
	}
	return strings.Join(set, "/")
}

var definitionKinds = []kind{
	{"tag", GroupFoundation, func(ds *loader.Dataset, f forward) []object {
		return each(ds.Tags, func(t *models.Tag) string { return t.Slug }, nil)
	}, ""},
	{"role", GroupFoundation, func(ds *loader.Dataset, f forward) []object {
		return each(ds.Roles, func(r *models.Role) string { return r.Slug },
			func(r *models.Role) string { return r.RenameFrom })
	}, "dcim/device-roles"},
	{"custom field", GroupFoundation, func(ds *loader.Dataset, f forward) []object {
		return each(ds.CustomFields, func(f *models.CustomField) string { return f.Name },
			func(f *models.CustomField) string { return f.RenameFrom })
	}, ""},
	{"platform", GroupFoundation, func(ds *loader.Dataset, f forward) []object {
		return each(ds.Platforms, func(p *models.Platform) string { return p.Slug },
			func(p *models.Platform) string { return p.RenameFrom })
	}, "dcim/platforms"},
	{"tenant group", GroupFoundation, func(ds *loader.Dataset, f forward) []object {
		return each(ds.TenantGroups, func(g *models.TenantGroup) string { return g.Slug },
			func(g *models.TenantGroup) string { return g.RenameFrom })
	}, "tenancy/tenant-groups"},
	{"tenant", GroupFoundation, func(ds *loader.Dataset, f forward) []object {
		return each(ds.Tenants, func(t *models.Tenant) string { return t.Slug },
			func(t *models.Tenant) string { return t.RenameFrom })
	}, "tenancy/tenants"},
	{"site", GroupFoundation, func(ds *loader.Dataset, f forward) []object {
		return each(ds.Sites, func(s *models.Site) string { return s.Slug },
			func(s *models.Site) string { return s.RenameFrom })
	}, "dcim/sites"},
	{"rack", GroupFoundation, func(ds *loader.Dataset, f forward) []object {
		// NetBox identity: the name within a site (a rack has no slug
		// there); rename_from holds the previous name.
		objs := each(ds.Racks, func(r *models.Rack) string { return scoped(f.site(r.SiteSlug), r.Name) },
			func(r *models.Rack) string { return renamed(r.SiteSlug, r.RenameFrom) })
		for i, r := range ds.Racks {
			objs[i].name = scoped(r.SiteSlug, r.Slug)
		}
		return objs
	}, "dcim/racks"},

	{"VRF", GroupNetwork, func(ds *loader.Dataset, f forward) []object {
		return each(ds.VRFs, func(v *models.VRF) string { return v.Name },
			func(v *models.VRF) string { return v.RenameFrom })
	}, "ipam/vrfs"},
	{"VLAN group", GroupNetwork, func(ds *loader.Dataset, f forward) []object {
		return each(ds.VLANGroups, func(g *models.VLANGroup) string { return scoped(f.site(g.SiteSlug), g.Slug) },
			func(g *models.VLANGroup) string { return renamed(g.SiteSlug, g.RenameFrom) })
	}, "ipam/vlan-groups"},
	{"VLAN", GroupNetwork, func(ds *loader.Dataset, f forward) []object {
		// NetBox identity as the reconciler uses it: the vid within a site.
		// rename_from holds the previous vid.
		objs := each(ds.VLANs, func(v *models.VLAN) string { return scoped(f.site(v.SiteSlug), strconv.Itoa(v.VID)) },
			func(v *models.VLAN) string { return renamed(v.SiteSlug, v.RenameFrom) })
		for i, v := range ds.VLANs {
			objs[i].name = scoped(v.SiteSlug, fmt.Sprintf("%s (%d)", v.Name, v.VID))
			// A prune tells VLANs of one vid in two groups apart.
			objs[i].prune = scoped(f.site(v.SiteSlug), v.GroupSlug, strconv.Itoa(v.VID))
		}
		return objs
	}, "ipam/vlans"},
	{"prefix", GroupNetwork, func(ds *loader.Dataset, f forward) []object {
		return each(ds.Prefixes, func(p *models.Prefix) string { return scoped(f.vrf(p.VRFName), p.Prefix) },
			func(p *models.Prefix) string { return renamed(p.VRFName, p.RenameFrom) })
	}, "ipam/prefixes"},
	{"RIR", GroupNetwork, func(ds *loader.Dataset, f forward) []object {
		return each(ds.RIRs, func(r *models.RIR) string { return r.Slug },
			func(r *models.RIR) string { return r.RenameFrom })
	}, "ipam/rirs"},
	{"route target", GroupNetwork, func(ds *loader.Dataset, f forward) []object {
		return each(ds.RouteTargets, func(r *models.RouteTarget) string { return r.Name },
			func(r *models.RouteTarget) string { return "" })
	}, "ipam/route-targets"},
	{"aggregate", GroupNetwork, func(ds *loader.Dataset, f forward) []object {
		return each(ds.Aggregates, func(a *models.Aggregate) string { return a.Prefix },
			func(a *models.Aggregate) string { return "" })
	}, "ipam/aggregates"},
	{"ASN", GroupNetwork, func(ds *loader.Dataset, f forward) []object {
		return each(ds.ASNs, func(a *models.ASN) string { return strconv.FormatInt(a.ASN, 10) },
			func(a *models.ASN) string { return "" })
	}, "ipam/asns"},
	{"IP range", GroupNetwork, func(ds *loader.Dataset, f forward) []object {
		return each(ds.IPRanges, func(r *models.IPRange) string { return scoped(f.vrf(r.VRF), r.StartAddress+"-"+r.EndAddress) },
			func(r *models.IPRange) string { return "" })
	}, "ipam/ip-ranges"},
	{"IP address", GroupNetwork, func(ds *loader.Dataset, f forward) []object {
		// NetBox identity: the address within its VRF. There is no rename.
		return each(ds.IPAddresses, func(a *models.IPAddress) string { return scoped(f.vrf(a.VRF), a.Address) },
			func(a *models.IPAddress) string { return "" })
	}, "ipam/ip-addresses"},

	{"module type", GroupDeviceTypes, func(ds *loader.Dataset, f forward) []object {
		return each(ds.ModuleTypes, moduleTypeKey,
			func(m *models.ModuleType) string { return m.RenameFrom })
	}, "dcim/module-types"},
	{"device type", GroupDeviceTypes, func(ds *loader.Dataset, f forward) []object {
		return each(ds.DeviceTypes, func(d *models.DeviceType) string { return d.Slug },
			func(d *models.DeviceType) string { return d.RenameFrom })
	}, "dcim/device-types"},

	{"cluster type", GroupClusters, func(ds *loader.Dataset, f forward) []object {
		return each(ds.ClusterTypes, func(c *models.ClusterType) string { return c.Slug },
			func(c *models.ClusterType) string { return c.RenameFrom })
	}, "virtualization/cluster-types"},
	{"cluster group", GroupClusters, func(ds *loader.Dataset, f forward) []object {
		return each(ds.ClusterGroups, func(c *models.ClusterGroup) string { return c.Slug },
			func(c *models.ClusterGroup) string { return c.RenameFrom })
	}, "virtualization/cluster-groups"},
	{"cluster", GroupClusters, func(ds *loader.Dataset, f forward) []object {
		return each(ds.Clusters, func(c *models.Cluster) string { return c.Name },
			func(c *models.Cluster) string { return c.RenameFrom })
	}, "virtualization/clusters"},
}

func renamed(scope, from string) string {
	if from == "" {
		return ""
	}
	return scoped(scope, from)
}

// moduleTypeKey is the identity a device's module refers to: the slug, or the
// model for a type that declares none.
func moduleTypeKey(m *models.ModuleType) string {
	if m.Slug != "" {
		return m.Slug
	}
	return m.Model
}

// withoutMovedRanges drops from removed the ranges that a new range of the
// same VRF overlaps: the sync moves such a range to its new addresses (NetBox
// refuses overlapping ranges), so it is not deleted.
func withoutMovedRanges(changed []change, removed []object) []object {
	type span struct {
		scope      string
		start, end netip.Addr
	}
	spanOf := func(key string, r *models.IPRange) (span, bool) {
		s, err1 := netip.ParsePrefix(r.StartAddress)
		e, err2 := netip.ParsePrefix(r.EndAddress)
		if err1 != nil || err2 != nil {
			return span{}, false
		}
		return span{strings.TrimSuffix(key, r.StartAddress+"-"+r.EndAddress), s.Addr(), e.Addr()}, true
	}
	var added []span
	for _, c := range changed {
		if r, ok := c.value.(*models.IPRange); ok && c.why == "new" {
			if sp, ok := spanOf(c.key, r); ok {
				added = append(added, sp)
			}
		}
	}
	var out []object
	for _, o := range removed {
		moved := false
		if r, ok := o.value.(*models.IPRange); ok {
			if old, ok := spanOf(o.key, r); ok {
				for _, a := range added {
					if a.scope == old.scope && a.start.Compare(old.end) <= 0 && old.start.Compare(a.end) <= 0 {
						moved = true
						break
					}
				}
			}
		}
		if !moved {
			out = append(out, o)
		}
	}
	return out
}

// Compare returns what head adds to or changes in base. touched holds the
// files (as the loader names them in Dataset.Origins) that differ between the
// two; it only refines the explanations and may be nil.
func Compare(base, head *loader.Dataset, touched map[string]bool) Result {
	res := Result{
		Groups:  map[string]bool{},
		Devices: map[string]bool{},
		VMs:     map[string]bool{},
	}
	origin := func(obj any) (string, bool) {
		o, ok := head.Origins[obj]
		if !ok {
			return "", false
		}
		return o.File, touched[o.File]
	}
	add := func(kindLabel, name, why string, obj any) {
		file, wasTouched := origin(obj)
		res.Entries = append(res.Entries, Entry{Kind: kindLabel, Name: name, Why: why, File: file, Touched: wasTouched})
	}

	// Definitions: any added or changed object selects its whole group. The
	// device and module types that changed are remembered by identity, for
	// the devices built from them.
	changedTypes := map[string]map[string]bool{}
	for _, k := range definitionKinds {
		changed, removed := diffKind(k, base, head)
		if k.label == "IP range" {
			removed = withoutMovedRanges(changed, removed)
		}
		for _, c := range changed {
			res.Groups[k.group] = true
			add(k.label, c.name, c.why, c.value)
			if changedTypes[k.label] == nil {
				changedTypes[k.label] = map[string]bool{}
			}
			changedTypes[k.label][c.key] = true
		}
		if k.endpoint != "" {
			for _, o := range removed {
				res.Removed = append(res.Removed, k.label+" "+o.display())
				res.Gone = append(res.Gone, Key{k.endpoint, o.key})
				if o.prune != "" {
					res.Gone[len(res.Gone)-1].Key = o.prune
				}
			}
		}
	}

	compareDevices(base, head, changedTypes, &res, add)
	compareVMs(base, head, changedTypes["cluster"], &res, add)

	removedParts(base, head, &res)
	sort.Strings(res.Removed)
	return res
}

type change struct {
	key string
	// name is the key, or the object's display name when it has one.
	name  string
	why   string
	value any
}

// diffKind compares one kind of object between the two datasets.
func diffKind(k kind, base, head *loader.Dataset) (changed []change, removed []object) {
	// base is read with the renames head declares applied to the scopes its
	// identities are built from, so that an object in a renamed site or VRF
	// is the same object and not a removed one plus a new one.
	return diffObjects(k.objects(base, forwardOf(head)), k.objects(head, forward{}))
}

// diffObjects returns the objects of head that are new or differ from base,
// and the identities only base holds. An identity declared more than once is
// compared as the list of its declarations, so a duplicate can never hide a
// change.
func diffObjects(base, head []object) (changed []change, removed []object) {
	index := func(list []object) map[string][]any {
		m := make(map[string][]any, len(list))
		for _, o := range list {
			m[o.key] = append(m[o.key], o.value)
		}
		return m
	}
	baseByKey, headByKey := index(base), index(head)

	renamedFrom := map[string]bool{}
	done := map[string]bool{}
	for _, o := range head {
		if o.previous != "" {
			renamedFrom[o.previous] = true
		}
		if done[o.key] {
			continue
		}
		done[o.key] = true

		was, existed := baseByKey[o.key]
		now := headByKey[o.key]
		switch {
		case !existed && o.previous != "" && len(baseByKey[o.previous]) > 0:
			changed = append(changed, change{key: o.key, name: o.display(), why: "renamed from " + o.previous, value: o.value})
		case !existed:
			changed = append(changed, change{key: o.key, name: o.display(), why: "new", value: o.value})
		case len(was) != len(now):
			changed = append(changed, change{key: o.key, name: o.display(), why: "declared a different number of times", value: o.value})
		default:
			var fields []string
			for i := range now {
				fields = append(fields, differingFields(was[i], now[i])...)
			}
			if len(fields) > 0 {
				changed = append(changed, change{key: o.key, name: o.display(), why: "changed: " + strings.Join(dedupe(fields), ", "), value: o.value})
			}
		}
	}

	for _, o := range base {
		if _, still := headByKey[o.key]; still || renamedFrom[o.key] || done["-"+o.key] {
			continue
		}
		done["-"+o.key] = true
		removed = append(removed, o)
	}
	return changed, removed
}

// differingFields names the top-level fields in which two objects of the same
// type differ, by their YAML names.
func differingFields(a, b any) []string {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	for va.Kind() == reflect.Pointer && vb.Kind() == reflect.Pointer && !va.IsNil() && !vb.IsNil() {
		va, vb = va.Elem(), vb.Elem()
	}
	if va.Kind() != reflect.Struct || va.Type() != vb.Type() {
		if reflect.DeepEqual(a, b) {
			return nil
		}
		return []string{"value"}
	}
	var fields []string
	t := va.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		if !reflect.DeepEqual(va.Field(i).Interface(), vb.Field(i).Interface()) {
			fields = append(fields, yamlName(f))
		}
	}
	return fields
}

func yamlName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
	if name == "" || name == "-" {
		return f.Name
	}
	return name
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	out := list[:0]
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// compareDevices selects the devices to reconcile: those whose own resolved
// declaration changed, and those that depend on something that did.
func compareDevices(base, head *loader.Dataset, changedTypes map[string]map[string]bool, res *Result, add func(kind, name, why string, obj any)) {
	devices := func(ds *loader.Dataset) []object {
		return each(ds.Devices, func(d *models.DeviceConfig) string { return d.Name },
			func(d *models.DeviceConfig) string { return d.RenameFrom })
	}
	changed, removed := diffObjects(devices(base), devices(head))
	for _, c := range changed {
		res.Devices[c.key] = true
		add("device", c.key, c.why, c.value)
	}
	for _, o := range removed {
		res.Removed = append(res.Removed, "device "+o.key)
		// NetBox does not cascade every part (an address only loses its
		// interface), so each is removed with the device.
		res.gone(append(deviceParts(o.value.(*models.DeviceConfig), o.key, nil, forwardOf(head)), part{ep: "dcim/devices", key: o.key}))
	}
	// A device whose site changed is selected as changed: the sync finds the
	// managed device at its old site and moves it, so nothing is left behind.

	// Dependencies. A device is built from its device type and its modules'
	// types, sits in a bay its parent provides, and its cables end on ports
	// its peers own: when one of those was changed, what NetBox holds for
	// this device may no longer be what its unchanged YAML asks for. Parents
	// and peers can chain, so repeat until nothing more is selected.
	selectDependent := func(d *models.DeviceConfig) string {
		if changedTypes["device type"][d.DeviceTypeSlug] {
			return "its device type " + d.DeviceTypeSlug + " changed"
		}
		for _, m := range d.Modules {
			if changedTypes["module type"][m.ModuleTypeSlug] {
				return "its module type " + m.ModuleTypeSlug + " changed"
			}
		}
		if d.ParentDevice != "" && res.Devices[d.ParentDevice] {
			return "its parent device " + d.ParentDevice + " is reconciled"
		}
		return ""
	}
	for again := true; again; {
		again = false
		for _, d := range head.Devices {
			if res.Devices[d.Name] {
				continue
			}
			if why := selectDependent(d); why != "" {
				res.Devices[d.Name] = true
				add("device", d.Name, why, d)
				again = true
			}
		}
	}

	// Cable peers are taken from the directly changed devices only (not
	// chained): a cable is re-checked when the device at its far end was
	// rebuilt, not because that device's own neighbour was.
	direct := map[string]bool{}
	for _, c := range changed {
		direct[c.key] = true
	}
	for _, d := range head.Devices {
		if res.Devices[d.Name] {
			continue
		}
		if peer := changedPeer(d, direct); peer != "" {
			res.Devices[d.Name] = true
			add("device", d.Name, "it declares a cable to "+peer+", which changed", d)
		}
	}
}

// links returns every cable a device declares, with the port it starts on.
func links(d *models.DeviceConfig) map[string]*models.LinkConfig {
	out := map[string]*models.LinkConfig{}
	for i := range d.Interfaces {
		if l := d.Interfaces[i].Link; l != nil {
			out[d.Interfaces[i].Name] = l
		}
	}
	for i := range d.FrontPorts {
		if l := d.FrontPorts[i].Link; l != nil {
			out["front "+d.FrontPorts[i].Name] = l
		}
	}
	for i := range d.RearPorts {
		if l := d.RearPorts[i].Link; l != nil {
			out["rear "+d.RearPorts[i].Name] = l
		}
	}
	return out
}

// changedPeer returns a device at the far end of one of d's cables (or along
// its path) that is in the changed set, or "".
func changedPeer(d *models.DeviceConfig, changed map[string]bool) string {
	ports := links(d)
	names := make([]string, 0, len(ports))
	for name := range ports {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		l := ports[name]
		if changed[l.PeerDevice] {
			return l.PeerDevice
		}
		for _, hop := range l.Via {
			if changed[hop.Device] {
				return hop.Device
			}
		}
	}
	return ""
}

// compareVMs selects the VMs to reconcile: changed ones, and those in a
// cluster that changed.
func compareVMs(base, head *loader.Dataset, changedClusters map[string]bool, res *Result, add func(kind, name, why string, obj any)) {
	vms := func(ds *loader.Dataset) []object {
		return each(ds.VMs, func(v *models.VMConfig) string { return v.Name },
			func(v *models.VMConfig) string { return v.RenameFrom })
	}
	changed, removed := diffObjects(vms(base), vms(head))
	for _, c := range changed {
		res.VMs[c.key] = true
		add("VM", c.key, c.why, c.value)
	}
	for _, o := range removed {
		res.Removed = append(res.Removed, "VM "+o.key)
		res.gone(append(vmParts(o.value.(*models.VMConfig), o.key, forwardOf(head)), part{ep: "virtualization/virtual-machines", key: o.key}))
	}
	// A VM whose cluster changed is selected as changed: the sync finds the
	// managed VM in its old cluster and moves it, so nothing is left behind.
	for _, vm := range head.VMs {
		if !res.VMs[vm.Name] && vm.Cluster != "" && changedClusters[vm.Cluster] {
			res.VMs[vm.Name] = true
			add("VM", vm.Name, "its cluster "+vm.Cluster+" changed", vm)
		}
	}
}

// removedParts lists the parts of devices and VMs that base declared and head
// no longer does, for objects that still exist: ports, modules, addresses and
// cables. (A removed device or VM is listed as a whole.)
func removedParts(base, head *loader.Dataset, res *Result) {
	headDevices := map[string]*models.DeviceConfig{}
	for _, d := range head.Devices {
		headDevices[d.Name] = d
		if d.RenameFrom != "" {
			headDevices[d.RenameFrom] = d
		}
	}
	earlier := earlierNames(head)
	fwd := forwardOf(head)
	for _, was := range base.Devices {
		now, ok := headDevices[was.Name]
		if !ok {
			continue
		}
		res.missing(deviceParts(was, now.Name, nil, fwd), deviceParts(now, now.Name, earlier, forward{}), now.Name)
	}

	headVMs := map[string]*models.VMConfig{}
	for _, vm := range head.VMs {
		headVMs[vm.Name] = vm
		if vm.RenameFrom != "" {
			headVMs[vm.RenameFrom] = vm
		}
	}
	for _, was := range base.VMs {
		now, ok := headVMs[was.Name]
		if !ok {
			continue
		}
		res.missing(vmParts(was, now.Name, fwd), vmParts(now, now.Name, forward{}), now.Name)
	}
}

// part is one prunable piece of a device or VM. kept lists the identities
// under which a later declaration still claims it (its name, and the name it
// says it was renamed from). ep and key are its prune target and key (see
// Gone); a part without ep (a cable) has no key a prune compares.
type part struct {
	label   string
	keys    []string
	ep, key string
}

// ownedPart is a part known by its label alone, keyed within its owner.
func ownedPart(label, ep string, key ...string) part {
	return part{label, []string{label}, ep, strings.Join(key, "\x00")}
}

// deviceParts lists the prunable parts of a device, keyed within owner (its
// name in head). earlier, when given, holds the names things had before a
// rename_from, so that a cable is still recognised after one of its ends
// was renamed.
func deviceParts(d *models.DeviceConfig, owner string, earlier *renames, f forward) []part {
	var parts []part
	for _, m := range d.Modules {
		parts = append(parts, ownedPart("module "+m.Name, "dcim/modules", owner, m.Name))
	}
	for _, i := range d.Interfaces {
		p := ownedPart("interface "+i.Name, "dcim/interfaces", owner, i.Name)
		if i.RenameFrom != "" {
			p.keys = append(p.keys, "interface "+i.RenameFrom)
		}
		parts = append(parts, p)
		for _, ip := range i.Addresses() {
			if ip.Address != "" {
				parts = append(parts, ipPart(ip, f))
			}
		}
		if i.Link != nil {
			parts = append(parts, cablePart(i.Name, i.RenameFrom, i.Link, earlier))
		}
	}
	for _, p := range d.FrontPorts {
		parts = append(parts, ownedPart("front port "+p.Name, "dcim/front-ports", owner, p.Name))
		if p.Link != nil {
			parts = append(parts, cablePart(p.Name, "", p.Link, earlier))
		}
	}
	for _, p := range d.RearPorts {
		parts = append(parts, ownedPart("rear port "+p.Name, "dcim/rear-ports", owner, p.Name))
		if p.Link != nil {
			parts = append(parts, cablePart(p.Name, "", p.Link, earlier))
		}
	}
	for _, s := range d.Services {
		parts = append(parts, ownedPart("service "+s.Name, "ipam/services", "device", owner, s.Name))
	}
	return parts
}

func vmParts(vm *models.VMConfig, owner string, f forward) []part {
	var parts []part
	for _, i := range vm.Interfaces {
		p := ownedPart("interface "+i.Name, "virtualization/interfaces", owner, i.Name)
		if i.RenameFrom != "" {
			p.keys = append(p.keys, "interface "+i.RenameFrom)
		}
		parts = append(parts, p)
		for _, ip := range i.Addresses() {
			if ip.Address != "" {
				parts = append(parts, ipPart(ip, f))
			}
		}
		if i.MACAddress != "" {
			// A MAC address is an object of its own in NetBox; one that is
			// no longer declared is what a pruning sync removes.
			mac := utils.CanonicalMAC(i.MACAddress)
			parts = append(parts, ownedPart("MAC address "+mac, "dcim/mac-addresses", owner, i.Name, mac))
		}
	}
	for _, s := range vm.Services {
		parts = append(parts, ownedPart("service "+s.Name, "ipam/services", "VM", owner, s.Name))
	}
	return parts
}

func ipPart(ip *models.IPConfig, f forward) part {
	label := "address " + ip.Address
	if ip.VRF != "" {
		label += " (VRF " + f.vrf(ip.VRF) + ")"
	}
	return part{label, []string{label}, "ipam/ip-addresses", scoped(f.vrf(ip.VRF), ip.Address)}
}

// renames holds, for a dataset, what its renamed devices and interfaces were
// called before: device name -> previous name, and device name -> interface
// name -> previous name.
type renames struct {
	devices    map[string]string
	interfaces map[string]map[string]string
}

func earlierNames(ds *loader.Dataset) *renames {
	r := &renames{devices: map[string]string{}, interfaces: map[string]map[string]string{}}
	for _, d := range ds.Devices {
		if d.RenameFrom != "" {
			r.devices[d.Name] = d.RenameFrom
		}
		for _, i := range d.Interfaces {
			if i.RenameFrom == "" {
				continue
			}
			if r.interfaces[d.Name] == nil {
				r.interfaces[d.Name] = map[string]string{}
			}
			r.interfaces[d.Name][i.Name] = i.RenameFrom
		}
	}
	return r
}

// cablePart names a cable by its two ends. A cable is the same cable after
// the port it starts on, the device at its far end or the port there was
// renamed with rename_from, so with earlier it also claims every spelling
// those names had before.
func cablePart(port, portWas string, l *models.LinkConfig, earlier *renames) part {
	label := func(port, peer, peerPort string) string {
		return fmt.Sprintf("cable %s <-> %s[%s]", port, peer, peerPort)
	}
	p := part{label: label(port, l.PeerDevice, l.PeerPort)}
	ports, peers, peerPorts := []string{port}, []string{l.PeerDevice}, []string{l.PeerPort}
	if earlier != nil {
		if portWas != "" {
			ports = append(ports, portWas)
		}
		if was := earlier.devices[l.PeerDevice]; was != "" {
			peers = append(peers, was)
		}
		if was := earlier.interfaces[l.PeerDevice][l.PeerPort]; was != "" {
			peerPorts = append(peerPorts, was)
		}
	}
	for _, a := range ports {
		for _, b := range peers {
			for _, c := range peerPorts {
				p.keys = append(p.keys, label(a, b, c))
			}
		}
	}
	return p
}

// missing adds the parts of was that no part of now claims to Removed, as
// "<label> of <owner>", and to Gone.
func (r *Result) missing(was, now []part, owner string) {
	claimed := map[string]bool{}
	for _, p := range now {
		for _, k := range p.keys {
			claimed[k] = true
		}
	}
	for _, p := range was {
		if !claimed[p.keys[0]] {
			r.Removed = append(r.Removed, p.label+" of "+owner)
			r.gone([]part{p})
		}
	}
}

// gone adds the parts that have a prune target to Gone.
func (r *Result) gone(parts []part) {
	for _, p := range parts {
		if p.ep != "" {
			r.Gone = append(r.Gone, Key{p.ep, p.key})
		}
	}
}

// forward maps the names of sites and VRFs a dataset renamed with
// rename_from: previous name -> current name. Identities that are built from
// such a name (a VLAN in a site, a prefix in a VRF) are
// read through it on the base side, so a renamed scope does not make
// everything in it look removed and created again.
type forward struct {
	sites, vrfs map[string]string
}

func forwardOf(ds *loader.Dataset) forward {
	f := forward{sites: map[string]string{}, vrfs: map[string]string{}}
	for _, s := range ds.Sites {
		if s.RenameFrom != "" {
			f.sites[s.RenameFrom] = s.Slug
		}
	}
	for _, v := range ds.VRFs {
		if v.RenameFrom != "" {
			f.vrfs[v.RenameFrom] = v.Name
		}
	}
	return f
}

func (f forward) site(slug string) string { return now(f.sites, slug) }
func (f forward) vrf(name string) string  { return now(f.vrfs, name) }

func now(renamed map[string]string, name string) string {
	if to, ok := renamed[name]; ok {
		return to
	}
	return name
}
