// SPDX-License-Identifier: Apache-2.0

package ingest

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/discovery"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// KeyIPDNSName is the one key a DNS source may write: `dns_name` on the `ip:`
// of an interface the repository declares. The address, its VRF, its status,
// the interface and the machine it sits on are all decisions a person made;
// a DNS zone knows a name for an address and nothing else.
const KeyIPDNSName = "dns_name"

// writtenIPNameKey is how a dns_name write appears in the change list.
const writtenIPNameKey = "interfaces.ip." + KeyIPDNSName

// ipNameEdit sets dns_name on one address of one interface of an object.
type ipNameEdit struct {
	Interface string
	// Address is the address as the YAML declares it ("10.0.0.5/24"); it
	// picks the entry when the interface has several.
	Address string
	DNSName string
}

// declaredAddress is one address the repository declares on an interface.
type declaredAddress struct {
	label   string
	prov    loader.Provenance
	iface   string // empty for an address on no interface
	address string
	dnsName string
}

func (d declaredAddress) describe() string {
	if d.iface == "" {
		return fmt.Sprintf("%s (%s)", d.label, d.prov.File)
	}
	return fmt.Sprintf("%s interface %q (%s)", d.label, d.iface, d.prov.File)
}

// dnsPlan is what a snapshot's DNS records imply for the inventory.
type dnsPlan struct {
	edits     []objectEdit
	unchanged int
	// unmatched lists the addresses DNS names that no file declares.
	unmatched []string
	// skipped lists addresses that are declared but were left alone, each
	// with the reason.
	skipped []string
}

// planDNSNames matches DNS records to declared addresses and works out the
// dns_name each one should carry.
//
// It never guesses. An address the repository does not declare is reported,
// not created: a name in a zone says nothing about which machine holds the
// address or where it stands. An address with several names and no PTR
// record to pick one is reported, not resolved by taking the first. An
// address declared twice is reported, because the name would have to be
// written onto both and one of the two declarations is a mistake. And an
// address that has no name in DNS keeps whatever dns_name it has: a record
// missing from a file is not evidence that the name is gone.
func planDNSNames(records []discovery.DNSRecord, inv loader.Inventory) dnsPlan {
	var plan dnsPlan
	if len(records) == 0 {
		return plan
	}

	declared := declaredAddresses(inv)

	type names struct {
		forward map[string]bool
		reverse map[string]bool
	}
	byAddr := map[netip.Addr]*names{}
	for _, rec := range records {
		addr, err := netip.ParseAddr(rec.Address)
		if err != nil {
			plan.skipped = append(plan.skipped, fmt.Sprintf("%s (%s): not an IP address", rec.Address, rec.Name))
			continue
		}
		addr = addr.Unmap()
		n := byAddr[addr]
		if n == nil {
			n = &names{forward: map[string]bool{}, reverse: map[string]bool{}}
			byAddr[addr] = n
		}
		name := normalizeDNSName(rec.Name)
		if name == "" {
			continue
		}
		if rec.Type == discovery.DNSTypePTR {
			n.reverse[name] = true
		} else {
			n.forward[name] = true
		}
	}

	addrs := make([]netip.Addr, 0, len(byAddr))
	for addr := range byAddr {
		addrs = append(addrs, addr)
	}
	sort.Slice(addrs, func(i, j int) bool { return addrs[i].Less(addrs[j]) })

	// Edits are collected per object, so an object with several named
	// addresses is one edit and one entry in the change list.
	type objectKey struct {
		file  string
		index int
	}
	editByObject := map[objectKey]*objectEdit{}
	var order []objectKey

	for _, addr := range addrs {
		n := byAddr[addr]
		all := sortedKeys(n.forward, n.reverse)
		sites := declared[addr]

		if len(sites) == 0 {
			plan.unmatched = append(plan.unmatched, fmt.Sprintf("%s (%s)", addr, strings.Join(all, ", ")))
			continue
		}
		if len(sites) > 1 {
			var where []string
			for _, s := range sites {
				where = append(where, s.describe())
			}
			plan.skipped = append(plan.skipped, fmt.Sprintf("%s: declared %d times (%s); fix the duplicate and the name is written on the next run",
				addr, len(sites), strings.Join(where, "; ")))
			continue
		}

		name, why := chooseDNSName(n.forward, n.reverse)
		if name == "" {
			plan.skipped = append(plan.skipped, fmt.Sprintf("%s: %s", addr, why))
			continue
		}

		site := sites[0]
		if normalizeDNSName(site.dnsName) == name {
			plan.unchanged++
			continue
		}
		// An address on no interface is a block of its own, so dns_name is a
		// top-level key of it like any other fact; nothing to locate.
		if site.iface != "" {
			if err := checkIPLocatable(site.prov, site.iface, site.address); err != nil {
				plan.skipped = append(plan.skipped, fmt.Sprintf("%s (%s) on %s: %v", addr, name, site.describe(), err))
				continue
			}
		}

		key := objectKey{site.prov.File, site.prov.Index}
		edit := editByObject[key]
		if edit == nil {
			edit = &objectEdit{Label: site.label, Prov: site.prov}
			editByObject[key] = edit
			order = append(order, key)
		}
		if site.iface == "" {
			edit.Scalars = append(edit.Scalars, keyValue{Key: KeyIPDNSName, Value: name})
		} else {
			edit.IPNames = append(edit.IPNames, ipNameEdit{Interface: site.iface, Address: site.address, DNSName: name})
		}
	}

	for _, key := range order {
		plan.edits = append(plan.edits, *editByObject[key])
	}
	return plan
}

// chooseDNSName picks the one name an address gets. A PTR record is the zone
// owner's own statement of what an address is called, so it decides when
// there is exactly one; otherwise there must be exactly one forward name.
//
// A wildcard name ("*.apps.example.com") says that a whole family of names
// resolves to the address, not what the address is called. So it stands back
// for a name that names a host, and counts only where it is all DNS says
// about the address — an ingress address, say, which is then documented by
// its wildcard.
func chooseDNSName(forward, reverse map[string]bool) (string, string) {
	forward = withoutWildcardsBesideHostNames(forward)
	switch {
	case len(reverse) == 1:
		return sortedKeys(reverse)[0], ""
	case len(reverse) > 1:
		return "", fmt.Sprintf("%d PTR records (%s); NetBox holds one name per address",
			len(reverse), strings.Join(sortedKeys(reverse), ", "))
	case len(forward) == 1:
		return sortedKeys(forward)[0], ""
	default:
		return "", fmt.Sprintf("%d names (%s) and no PTR record to choose between them; add one to the zone",
			len(forward), strings.Join(sortedKeys(forward), ", "))
	}
}

// withoutWildcardsBesideHostNames drops the wildcard names of a set that also
// holds a host name. A set of wildcards only is returned as it is.
func withoutWildcardsBesideHostNames(names map[string]bool) map[string]bool {
	hosts := map[string]bool{}
	for name := range names {
		if !strings.HasPrefix(name, "*.") {
			hosts[name] = true
		}
	}
	if len(hosts) == 0 {
		return names
	}
	return hosts
}

// declaredAddresses indexes every interface address the inventory declares by
// its host address. The prefix length and the VRF are not part of the key:
// a DNS record has neither, so two declarations of one address in different
// VRFs are, from DNS's point of view, the same address declared twice.
func declaredAddresses(inv loader.Inventory) map[netip.Addr][]declaredAddress {
	out := map[netip.Addr][]declaredAddress{}
	add := func(label string, prov loader.Provenance, iface string, addrs []*models.IPConfig) {
		for _, ip := range addrs {
			addr, ok := hostAddress(ip.Address)
			if !ok {
				continue
			}
			out[addr] = append(out[addr], declaredAddress{
				label: label, prov: prov, iface: iface, address: ip.Address, dnsName: ip.DNSName,
			})
		}
	}
	for _, d := range inv.Devices {
		for _, iface := range d.Object.Interfaces {
			add(fmt.Sprintf("device %q", d.Object.Name), d.Prov, iface.Name, iface.Addresses())
		}
	}
	for _, v := range inv.VMs {
		for _, iface := range v.Object.Interfaces {
			add(fmt.Sprintf("virtual machine %q", v.Object.Name), v.Prov, iface.Name, iface.Addresses())
		}
	}
	for _, a := range inv.IPAddresses {
		add(fmt.Sprintf("IP address %q", a.Object.Address), a.Prov, "", []*models.IPConfig{a.Object.AsIPConfig()})
	}
	return out
}

// hostAddress reads the address out of "10.0.0.5/24" or "10.0.0.5".
func hostAddress(value string) (netip.Addr, bool) {
	value = strings.TrimSpace(value)
	if prefix, err := netip.ParsePrefix(value); err == nil {
		return prefix.Addr().Unmap(), true
	}
	if addr, err := netip.ParseAddr(value); err == nil {
		return addr.Unmap(), true
	}
	return netip.Addr{}, false
}

// normalizeDNSName spells a name the way it is compared: lower case, no
// surrounding space, no trailing dot.
func normalizeDNSName(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

// sortedKeys returns the union of the sets' keys, sorted.
func sortedKeys(sets ...map[string]bool) []string {
	seen := map[string]bool{}
	var keys []string
	for _, set := range sets {
		for key := range set {
			if !seen[key] {
				seen[key] = true
				keys = append(keys, key)
			}
		}
	}
	sort.Strings(keys)
	return keys
}
