// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"sort"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// The network, device and virtualization phases find an IP address the same
// way, here, on decide. Its key is its VRF (or the global table) and its host
// address; mask and assignment are attributes. An address whose VRF changed
// is the managed one of its host in another VRF on the same device or VM (on
// no interface for one on none). On an interface without a VRF it is the one
// managed address of its host in any VRF. Addresses are read by host, in
// every VRF. One whose VRF does not resolve is skipped and its endpoint not
// pruned.

// ifaceAddresses is the addresses of one interface of a device or VM.
type ifaceAddresses struct {
	parent ipParent
	where  string
	ips    []*models.IPConfig
}

// matchInterfaceAddresses matches the addresses on a phase's interfaces.
func matchInterfaceAddresses(c *client.NetBoxClient, ifaces []ifaceAddresses) (*ipPhase, map[*models.IPConfig]*ipMatch, error) {
	var decls []*ipDecl
	var ips []*models.IPConfig
	for _, f := range ifaces {
		for _, ip := range f.ips {
			ips = append(ips, ip)
			decls = append(decls, &ipDecl{address: ip.Address, vrf: ip.VRF, anyVRF: true, parent: f.parent, where: f.where})
		}
	}
	p, err := matchIPAddresses(c, decls)
	if err != nil {
		return nil, nil, err
	}
	of := make(map[*models.IPConfig]*ipMatch, len(ips))
	for i, ip := range ips {
		of[ip] = p.matches[i]
	}
	return p, of, nil
}

// ipDecl is one IP address a phase declares: address with its mask, VRF
// name ("" for none: every VRF with anyVRF, else the global table), the
// device or VM it is on (zero for none), where ("on sw-01 eth0").
type ipDecl struct {
	address, vrf string
	anyVRF       bool
	parent       ipParent
	where        string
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

// ipMatch is what the match decided for one declared address: skip for an
// unresolved VRF; the VRF's ID (0 when only planned in --dry-run); the
// NetBox address it is (0 new) as the match read it.
type ipMatch struct {
	skip, hasVRF bool
	vrfID, id    int
	host, key    string
	obj          client.Object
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

	// Read every host in every VRF, once per host: one by one for a few
	// hosts, listed in chunks of hosts (client.Load) from
	// addressPreloadMinimum hosts on.
	byHost := make(map[string][]client.Object)
	var hosts []string
	for _, m := range p.matches {
		if _, dup := byHost[m.host]; !m.skip && !dup {
			byHost[m.host], hosts = nil, append(hosts, m.host)
		}
	}
	if len(hosts) >= addressPreloadMinimum {
		c.Load("ipam", "ip-addresses", "address", hosts)
	}
	clear(byHost)
	found := make([][]client.Object, len(decls))
	read := make(map[int]client.Object)
	for i, m := range p.matches {
		if m.skip {
			continue
		}
		if objs, ok := byHost[m.host]; ok {
			found[i] = objs
		} else {
			objs, err := c.Filter("ipam", "ip-addresses", map[string]interface{}{"address": m.host})
			if err != nil {
				return nil, fmt.Errorf("failed to look up IP address %s: %w", m.host, err)
			}
			found[i], byHost[m.host] = objs, objs
		}
		for _, obj := range found[i] {
			if id := utils.GetIDFromObject(obj); id != 0 {
				read[id] = obj
			}
		}
	}

	ids := make([]int, 0, len(read))
	for id := range read {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	var managed []client.Object
	for _, id := range ids {
		if c.HasManagedTag(read[id]) {
			managed = append(managed, read[id])
		}
	}

	// An address on an interface without a VRF is the one tagged address
	// with its host, in whatever VRF, on its own device or VM or on none. One
	// on another device or VM is not this declaration's, however many there
	// are: it keeps the global-table key. Only an untagged address there is
	// adopted (free).
	free := make([][]client.Object, len(decls))
	for i, d := range decls {
		m := p.matches[i]
		if m.skip || m.hasVRF || !d.anyVRF {
			continue
		}
		var tagged, own []client.Object
		for _, obj := range found[i] {
			ok, err := ownOrFree(c, obj, d.parent)
			switch {
			case err != nil:
				return nil, err
			case !c.HasManagedTag(obj):
				if ok {
					free[i] = append(free[i], obj)
				}
				continue
			case ok:
				own = append(own, obj)
			}
			tagged = append(tagged, obj)
		}
		switch {
		case len(own) == 1:
			m.key = ipObjectKey(own[0])
		case len(own) > 1:
			return nil, fmt.Errorf("IP address %s %s declares no VRF, and %d IP addresses tagged %s on its own parent or on"+
				" none have its host address (%s), so it is not clear which of them it is; nothing was changed in the IP"+
				" address phase. Declare the VRF of the one meant", d.address, d.where, len(own), constants.ManagedTagSlug, ipKind.describe(own))
		case len(tagged) > 0:
			m.key = "global/" + m.host
		}
	}

	res, err := matchInput[int]{
		record: c, kind: ipKind, declared: seq(len(decls)), managed: managed, oneObject: true,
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
			free := free[i]
			for _, obj := range found[i] {
				if !c.HasManagedTag(obj) && !(d.anyVRF && !m.hasVRF) && ipObjectKey(obj) == m.key {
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

// ownOrFree reports whether a NetBox address may be the one an address
// without a VRF declares: on its own device or VM, or on no interface.
func ownOrFree(c *client.NetBoxClient, obj client.Object, want ipParent) (bool, error) {
	got, err := assignedParent(c, obj)
	return got == ipParent{} || (got == want && want.id != 0), err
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
