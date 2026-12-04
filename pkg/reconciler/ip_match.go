// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"sort"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// An IP address is written by three phases: the network phase (addresses on
// no interface), the device phase and the virtualization phase (addresses on
// an interface). All three find an address the same way, here.
//
// Its key is its VRF (or the global table) and its host address, without the
// mask: the mask and the assignment are attributes, changed by an update.
// Each phase pairs its declared addresses with NetBox ones (matchObjects)
// before it writes the first one:
//
//  1. by key, among the addresses tagged gitops;
//  2. an address whose VRF changed (in the YAML, or by hand in NetBox) is
//     found as the one address tagged gitops with the same host in another
//     VRF that no declaration of the phase has under its key, on the same
//     device or VM (on no interface, for an address on no interface). More
//     than one is an error before anything is written;
//  3. else an address NetBox holds without the tag under the key is adopted.
//
// An address on an interface that declares no VRF is looked up in every VRF,
// as it always was: the one tagged address with its host is it, whatever its
// VRF; two are an error. An address on no interface without a VRF is in the
// global table.
//
// The addresses are read per host address, one request each, or from the
// routing tables a phase preloads (PreloadAddresses), so a run that changes
// nothing costs what it did before. A declared address whose VRF does not
// resolve is skipped, and its endpoint is not pruned.

// ipDecl is one IP address a phase declares.
type ipDecl struct {
	// address is the declared address, with its mask; vrf the declared
	// VRF's name, "" for none.
	address string
	vrf     string
	// anyVRF says what no VRF means: every VRF for an address on an
	// interface, the global table for one on no interface.
	anyVRF bool
	// parent is the device or VM whose interface the address is on; the
	// zero value for an address on no interface.
	parent ipParent
	// where names the declaration in messages, e.g. "on sw-01 eth0".
	where string
}

// ipParent is a device or VM an address is assigned to, through one of its
// interfaces. field is "device" or "virtual_machine"; id is 0 for a device
// or VM that does not exist yet.
type ipParent struct {
	field string
	id    int
}

func (p ipParent) endpoint() (app, endpoint string) {
	if p.field == "virtual_machine" {
		return "virtualization", "virtual-machines"
	}
	return "dcim", "devices"
}

func (p ipParent) label() string {
	if p.field == "virtual_machine" {
		return "VM"
	}
	return "device"
}

// ipMatch is what the match decided for one declared address.
type ipMatch struct {
	// skip marks an address whose VRF does not resolve; it is not written.
	skip bool
	// hasVRF says the address declares a VRF; vrfID is its ID, 0 for one
	// only planned in this --dry-run.
	hasVRF bool
	vrfID  int
	host   string
	key    string
	// id is the NetBox address it is, 0 for a new one; obj is that address
	// as the match read it.
	id  int
	obj client.Object
}

// setVRF puts the declared VRF into a payload. A VRF only planned in this
// --dry-run has no ID to send yet.
func (m *ipMatch) setVRF(payload map[string]interface{}) {
	if m.hasVRF && m.vrfID != 0 {
		payload["vrf"] = m.vrfID
	}
}

// ipPhase is the match of one phase's addresses and what applying them needs.
type ipPhase struct {
	c       *client.NetBoxClient
	matches []*ipMatch
	// applied holds, by key, the address an earlier declaration of the
	// same key was applied as: an address declared twice is one address.
	applied map[string]int
	release func()
}

// done drops what the match read.
func (p *ipPhase) done() {
	if p != nil && p.release != nil {
		p.release()
	}
}

// ipHost is an address without its mask, written the way netip writes it.
func ipHost(address string) string { return rangeAddr(address) }

func ipObjectHost(obj client.Object) string {
	address, _ := obj["address"].(string)
	return ipHost(address)
}

// ipObjectKey is the key of a NetBox address: its VRF and its host.
func ipObjectKey(obj client.Object) string {
	return rangeObjectVRF(obj) + "/" + ipObjectHost(obj)
}

func ipObjectName(obj client.Object) string {
	address, _ := obj["address"].(string)
	return address
}

// ipKind names IP addresses in what the match tells the operator.
var ipKind = matchKind{
	label: "IP address", app: "ipam", endpoint: "ip-addresses",
	placement: rangeKind.placement,
	keyNoun:   "host address",
	keyText: func(obj client.Object) string {
		return ipObjectHost(obj) + " in the " + rangeKind.placement(obj)
	},
	name: ipObjectName,
}

// matchIPAddresses pairs each declared address of a phase with the NetBox
// address it is, before any of them is written, and returns the result
// aligned with decls. Call done on it when the phase is over.
func matchIPAddresses(c *client.NetBoxClient, decls []*ipDecl) (*ipPhase, error) {
	logger := c.Logger()
	p := &ipPhase{c: c, matches: make([]*ipMatch, len(decls)), applied: make(map[string]int)}

	// The VRFs first: the VRF is part of the key.
	for i, d := range decls {
		m := &ipMatch{host: ipHost(d.address)}
		p.matches[i] = m
		table := "global"
		switch {
		case d.vrf != "":
			id, ok := c.Cache().GetGlobalID("vrfs", d.vrf)
			if !ok {
				logger.Warning("VRF %s not found for IP address %s %s, skipping", d.vrf, d.address, d.where)
				c.MarkReconcileIncomplete("ipam", "ip-addresses")
				m.skip = true
				continue
			}
			m.hasVRF, m.vrfID = true, id
			table = fmt.Sprintf("vrf:%d", id)
		case d.anyVRF:
			table = "any"
		}
		m.key = table + "/" + m.host
	}

	// Read: the routing table when it is preloaded, else the host address
	// in every VRF, once per host.
	byHost := make(map[string][]client.Object)
	lookupHost := func(host string) ([]client.Object, error) {
		if objs, ok := byHost[host]; ok {
			return objs, nil
		}
		objs, err := c.Filter("ipam", "ip-addresses", map[string]interface{}{"address": host})
		if err != nil {
			return nil, fmt.Errorf("failed to look up IP address %s: %w", host, err)
		}
		byHost[host] = objs
		return objs, nil
	}
	found := make([][]client.Object, len(decls))
	// everyVRF marks the addresses whose found holds the host in every VRF.
	everyVRF := make([]bool, len(decls))
	read := make(map[int]client.Object)
	keep := func(objs []client.Object) {
		for _, obj := range objs {
			if id := utils.GetIDFromObject(obj); id != 0 {
				read[id] = obj
			}
		}
	}
	for i, d := range decls {
		m := p.matches[i]
		if m.skip || (m.hasVRF && m.vrfID == 0) {
			// A VRF only planned in this --dry-run holds nothing yet.
			continue
		}
		var table interface{}
		switch {
		case m.hasVRF:
			table = m.vrfID
		case !d.anyVRF:
			table = "null"
		}
		if table != nil {
			if objs, ok := c.PreloadedAddresses(table); ok {
				for _, obj := range objs {
					if ipObjectHost(obj) == m.host {
						found[i] = append(found[i], obj)
					}
				}
				keep(found[i])
				continue
			}
		}
		objs, err := lookupHost(m.host)
		if err != nil {
			return nil, err
		}
		found[i], everyVRF[i] = objs, true
		keep(objs)
	}
	// An address its table does not hold under its key may have moved from
	// another VRF: read its host in every VRF.
	for i := range decls {
		m := p.matches[i]
		if m.skip || everyVRF[i] {
			continue
		}
		hit := false
		for _, obj := range found[i] {
			if c.HasManagedTag(obj) && ipObjectKey(obj) == m.key {
				hit = true
			}
		}
		if hit {
			continue
		}
		objs, err := lookupHost(m.host)
		if err != nil {
			return nil, err
		}
		found[i], everyVRF[i] = objs, true
		keep(objs)
	}

	ids := make([]int, 0, len(read))
	for id := range read {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	var managed, all []client.Object
	for _, id := range ids {
		all = append(all, read[id])
		if c.HasManagedTag(read[id]) {
			managed = append(managed, read[id])
		}
	}

	// An address on an interface without a VRF is the one tagged address
	// with its host, in whatever VRF.
	for i, d := range decls {
		m := p.matches[i]
		if m.skip || m.hasVRF || !d.anyVRF {
			continue
		}
		var tagged []client.Object
		for _, obj := range found[i] {
			if c.HasManagedTag(obj) {
				tagged = append(tagged, obj)
			}
		}
		switch len(tagged) {
		case 0:
		case 1:
			m.key = ipObjectKey(tagged[0])
		default:
			return nil, fmt.Errorf("IP address %s %s declares no VRF, and %d IP addresses tagged %s have its host address"+
				" (%s), so it is not clear which of them it is; nothing was changed in the IP address phase. Declare"+
				" the VRF of the one meant", d.address, d.where, len(tagged), constants.ManagedTagSlug, ipKind.describe(tagged))
		}
	}

	// An address whose key missed is the one managed address with its host
	// in another VRF on the same device or VM that no declaration has under
	// its key; else one NetBox holds without the tag under the key.
	res, err := matchInput[int]{
		record: c, kind: ipKind, declared: seq(len(decls)), managed: managed,
		key:       func(i int) string { return p.matches[i].key },
		objectKey: ipObjectKey,
		name:      func(i int) string { return decls[i].address + " " + decls[i].where },
		skipped:   func(i int) bool { return p.matches[i].skip },
		identities: []identity[int]{func(i int) (string, objectTest) {
			d, m := decls[i], p.matches[i]
			if d.anyVRF && !m.hasVRF {
				return "", nil
			}
			return "host address in another VRF", func(obj client.Object) (bool, error) {
				if ipObjectHost(obj) != m.host {
					return false, nil
				}
				return sameParent(c, obj, d.parent)
			}
		}},
		adopt: func(i int) []adoptLookup {
			d, m := decls[i], p.matches[i]
			var free []client.Object
			for _, obj := range found[i] {
				if !c.HasManagedTag(obj) && ((d.anyVRF && !m.hasVRF) || ipObjectKey(obj) == m.key) {
					free = append(free, obj)
				}
			}
			where := "in the global table"
			switch {
			case m.hasVRF:
				where = "in VRF " + d.vrf
			case d.anyVRF:
				where = "in NetBox"
			}
			return []adoptLookup{{objs: free, where: where}}
		},
		moved: func(i int, old client.Object, id int) string {
			return ipKind.movedText(old, id, "the "+placementOfVRF(decls[i].vrf)+" "+decls[i].where)
		},
	}.decide()
	if err != nil {
		return nil, err
	}

	// Two declarations are one address only when they have one key.
	keyOf := make(map[int]int)
	for i, d := range decls {
		id := res.ids[i]
		if id <= 0 {
			continue
		}
		if j, ok := keyOf[id]; ok && p.matches[j].key != p.matches[i].key {
			return nil, fmt.Errorf("IP addresses %s %s and %s %s are both the IP address %s, so it is not clear which"+
				" declaration it is; nothing was changed in the IP address phase. Declare the VRF of both",
				decls[j].address, decls[j].where, d.address, d.where, ipKind.describe([]client.Object{read[id]}))
		}
		keyOf[id] = i
		p.matches[i].id, p.matches[i].obj = id, read[id]
	}
	p.release = c.KeepAddresses(all)
	return p, nil
}

// ReportUndeclaredAddresses lists the managed IP addresses that the address
// matches of the run were given and that no phase declared. An address is
// declared in three phases (network, devices, virtualization), so call it
// only after all three ran, in a run that reconciles every declaration. The
// matches read the addresses of the declared hosts only (by host, or from a
// preloaded routing table), so a managed address whose host nothing declares
// is not named here; --prune lists and deletes it.
func ReportUndeclaredAddresses(c *client.NetBoxClient) {
	ipKind.reportUndeclared(c)
}

func placementOfVRF(vrf string) string {
	if vrf == "" {
		return "global table"
	}
	return "VRF " + vrf
}

// assignedParent returns the device or VM a NetBox address is assigned to
// through one of its interfaces, or the zero value for one on no interface.
// NetBox nests the parent in assigned_object; a response without it costs a
// read of the interface.
func assignedParent(c *client.NetBoxClient, obj client.Object) (ipParent, error) {
	ifaceID := utils.GetIDFromObject(obj["assigned_object_id"])
	typ, _ := obj["assigned_object_type"].(string)
	if ifaceID == 0 || typ == "" {
		return ipParent{}, nil
	}
	field, app := "device", "dcim"
	if typ == constants.AssignedObjectVMInterface {
		field, app = "virtual_machine", "virtualization"
	}
	if nested, ok := obj["assigned_object"].(map[string]interface{}); ok {
		if id := utils.GetIDFromObject(nested[field]); id != 0 {
			return ipParent{field: field, id: id}, nil
		}
	}
	iface, err := c.Get(app, "interfaces", ifaceID)
	if err != nil {
		return ipParent{}, fmt.Errorf("failed to read the interface %d IP address %s is on: %w", ifaceID, ipObjectName(obj), err)
	}
	return ipParent{field: field, id: utils.GetIDFromObject(iface[field])}, nil
}

// sameParent reports whether a NetBox address sits where a declared one
// goes: on an interface of the same device or VM, or, for an address on no
// interface, on none. A device or VM that does not exist yet has no address.
func sameParent(c *client.NetBoxClient, obj client.Object, want ipParent) (bool, error) {
	if want.field != "" && want.id == 0 {
		return false, nil
	}
	got, err := assignedParent(c, obj)
	if err != nil {
		return false, err
	}
	return got == want, nil
}

// ipTarget is the interface an address on an interface is assigned to.
type ipTarget struct {
	ifaceType string
	ifaceID   int
	parent    ipParent
}

// apply writes one declared address: by its ID when the match found it (or
// an earlier declaration of the same key applied it), else as a new one,
// named in the plan by lookup. target is the interface it goes on, nil for
// an address on no interface. It returns the address's ID, 0 for one only
// planned in --dry-run.
func (p *ipPhase) apply(m *ipMatch, address string, subject interface{}, lookup, payload map[string]interface{},
	tags []string, target *ipTarget) (int, error) {
	id := m.id
	if prev := p.applied[m.key]; id == 0 && prev > 0 {
		id = prev
	}
	if target != nil && id > 0 && id == m.id && m.obj != nil {
		if err := p.releasePrimary(m.obj, id, *target); err != nil {
			return 0, err
		}
	}
	applied, err := ensure(p.c, "ipam", "ip-addresses", ensureSpec{
		subject: subject,
		kind:    "IP address", name: address, lookup: lookup, payload: payload, tags: tags,
		matched: true, id: id, label: address,
	})
	if err != nil {
		return 0, err
	}
	if applied > 0 && p.applied[m.key] == 0 {
		p.applied[m.key] = applied
	}
	return applied, nil
}

// releasePrimary clears the primary IP of the device or VM an address is on
// when the address moves to another one: NetBox refuses to reassign an
// address that is its parent's primary IP. The new parent's primary IP is
// set after the address has moved, as for any address.
func (p *ipPhase) releasePrimary(obj client.Object, ipID int, target ipTarget) error {
	typ, _ := obj["assigned_object_type"].(string)
	if typ == target.ifaceType && utils.GetIDFromObject(obj["assigned_object_id"]) == target.ifaceID {
		return nil
	}
	old, err := assignedParent(p.c, obj)
	if err != nil {
		return err
	}
	if old.id == 0 || old == target.parent {
		return nil
	}
	app, endpoint := old.endpoint()
	parent, err := p.c.Get(app, endpoint, old.id)
	if err != nil {
		return fmt.Errorf("failed to read the %s IP address %s is on: %w", old.label(), ipObjectName(obj), err)
	}
	clear := make(map[string]interface{})
	for _, field := range []string{"primary_ip4", "primary_ip6"} {
		if utils.GetIDFromObject(parent[field]) == ipID {
			clear[field] = nil
		}
	}
	if len(clear) == 0 {
		return nil
	}
	name, _ := parent["name"].(string)
	p.c.Logger().Info("  ⟳ IP address %s moves from %s %s; it stops being its primary IP first", ipObjectName(obj), old.label(), name)
	if err := p.c.Update(app, endpoint, old.id, clear); err != nil {
		return fmt.Errorf("failed to release IP address %s as primary IP of %s %s: %w", ipObjectName(obj), old.label(), name, err)
	}
	return nil
}
