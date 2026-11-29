// SPDX-License-Identifier: Apache-2.0

package models

import (
	"net/netip"
	"strings"
)

// VLAN represents a NetBox VLAN
//
// In YAML the references are usually written by their short names (site and
// group for site_slug and group_slug); see YAMLAliases.
type VLAN struct {
	Name      string `yaml:"name" json:"name"`
	VID       int    `yaml:"vid" json:"vid"`
	SiteSlug  string `yaml:"site_slug" json:"site_slug"`
	GroupSlug string `yaml:"group_slug,omitempty" json:"group_slug,omitempty"`
	// RenameFrom is this object's previous VID, as a string. Set it to correct a typo
	// so the existing object is renamed instead of a second one being
	// created; remove it once the sync has run.
	RenameFrom  string   `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	Status      string   `yaml:"status,omitempty" json:"status,omitempty"`
	Role        string   `yaml:"role,omitempty" json:"role,omitempty"`
	Tenant      string   `yaml:"tenant,omitempty" json:"tenant,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// VLANGroup represents a VLAN group
//
// In YAML the references are usually written by their short names (site for
// site_slug); see YAMLAliases.
type VLANGroup struct {
	Name     string `yaml:"name" json:"name"`
	Slug     string `yaml:"slug" json:"slug"`
	SiteSlug string `yaml:"site_slug,omitempty" json:"site_slug,omitempty"`
	// RenameFrom is this object's previous slug. Set it to correct a typo
	// so the existing object is renamed instead of a second one being
	// created; remove it once the sync has run.
	RenameFrom  string   `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	MinVID      int      `yaml:"min_vid,omitempty" json:"min_vid,omitempty"`
	MaxVID      int      `yaml:"max_vid,omitempty" json:"max_vid,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// VRF represents a NetBox VRF
type VRF struct {
	Name string `yaml:"name" json:"name"`
	RD   string `yaml:"rd,omitempty" json:"rd,omitempty"`
	// ImportTargets and ExportTargets name route targets
	// (definitions/route_targets) by their value, e.g. "65000:100".
	ImportTargets []string `yaml:"import_targets,omitempty" json:"import_targets,omitempty"`
	ExportTargets []string `yaml:"export_targets,omitempty" json:"export_targets,omitempty"`
	// RenameFrom is this object's previous name. Set it to correct a typo
	// so the existing object is renamed instead of a second one being
	// created; remove it once the sync has run.
	RenameFrom    string   `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	Description   string   `yaml:"description,omitempty" json:"description,omitempty"`
	EnforceUnique bool     `yaml:"enforce_unique,omitempty" json:"enforce_unique,omitempty"`
	Tenant        string   `yaml:"tenant,omitempty" json:"tenant,omitempty"`
	Tags          []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// Slug generates a slug from the VRF name
func (v *VRF) Slug() string {
	return slugify(v.Name)
}

// Prefix represents an IP prefix
//
// In YAML the references are usually written by their short names (site, vrf
// and vlan for site_slug, vrf_name and vlan_name); see YAMLAliases.
type Prefix struct {
	Prefix   string `yaml:"prefix" json:"prefix"`
	SiteSlug string `yaml:"site_slug,omitempty" json:"site_slug,omitempty"`
	VRFName  string `yaml:"vrf_name,omitempty" json:"vrf_name,omitempty"`
	VLANName string `yaml:"vlan_name,omitempty" json:"vlan_name,omitempty"`
	// RenameFrom is this object's previous prefix. Set it to correct a typo
	// so the existing object is renamed instead of a second one being
	// created; remove it once the sync has run.
	RenameFrom  string   `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	Status      string   `yaml:"status,omitempty" json:"status,omitempty"`
	Role        string   `yaml:"role,omitempty" json:"role,omitempty"`
	Tenant      string   `yaml:"tenant,omitempty" json:"tenant,omitempty"`
	IsPool      bool     `yaml:"is_pool,omitempty" json:"is_pool,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// slugify converts a string to a slug
// IPAddress is an address that sits on no interface: a virtual IP shared by
// a cluster, a gateway or anycast address, a reservation. Addresses on an
// interface are declared there (ip, ips), not here.
//
// It is identified by its address within its VRF, the way NetBox scopes
// uniqueness.
type IPAddress struct {
	Address string `yaml:"address" json:"address"`
	VRF     string `yaml:"vrf,omitempty" json:"vrf,omitempty"`
	// Status is active when empty.
	Status string `yaml:"status,omitempty" json:"status,omitempty"`
	// Role is NetBox's IP address role: loopback, secondary, anycast, vip,
	// vrrp, hsrp, glbp or carp.
	Role        string   `yaml:"role,omitempty" json:"role,omitempty"`
	DNSName     string   `yaml:"dns_name,omitempty" json:"dns_name,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tenant      string   `yaml:"tenant,omitempty" json:"tenant,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// AsIPConfig views the address as the IPConfig interface addresses use, so
// checks written for those (VRF, prefix, family) apply unchanged.
func (a *IPAddress) AsIPConfig() *IPConfig {
	return &IPConfig{Address: a.Address, DNSName: a.DNSName, Description: a.Description,
		Status: a.Status, Role: a.Role, Tags: a.Tags, VRF: a.VRF}
}

// RIR is a regional Internet registry, or a private registry such as RFC
// 1918 space: what aggregates and ASNs are allocated from.
type RIR struct {
	Name        string   `yaml:"name" json:"name"`
	Slug        string   `yaml:"slug" json:"slug"`
	RenameFrom  string   `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	IsPrivate   bool     `yaml:"is_private,omitempty" json:"is_private,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// Aggregate is a block of address space allocated from an RIR, the root the
// prefixes are carved from. It is identified by its prefix.
type Aggregate struct {
	Prefix string `yaml:"prefix" json:"prefix"`
	// RIR is the slug of the registry it was allocated from.
	RIR    string `yaml:"rir" json:"rir"`
	Tenant string `yaml:"tenant,omitempty" json:"tenant,omitempty"`
	// DateAdded is the allocation date, YYYY-MM-DD.
	DateAdded   string   `yaml:"date_added,omitempty" json:"date_added,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// ASN is an autonomous system number, identified by the number.
type ASN struct {
	ASN    int64  `yaml:"asn" json:"asn"`
	RIR    string `yaml:"rir" json:"rir"`
	Tenant string `yaml:"tenant,omitempty" json:"tenant,omitempty"`
	// Sites are the slugs of the sites that use the ASN.
	Sites       []string `yaml:"sites,omitempty" json:"sites,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// RouteTarget is a BGP extended community a VRF imports or exports routes
// with, identified by its value, e.g. "65000:100".
type RouteTarget struct {
	Name        string   `yaml:"name" json:"name"`
	Tenant      string   `yaml:"tenant,omitempty" json:"tenant,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// IPRange is a run of addresses inside a prefix handed out by something
// else — a DHCP pool, a Kubernetes or Proxmox address pool — identified by
// its two ends within its VRF. Both ends carry the prefix length.
type IPRange struct {
	StartAddress string `yaml:"start_address" json:"start_address"`
	EndAddress   string `yaml:"end_address" json:"end_address"`
	VRF          string `yaml:"vrf,omitempty" json:"vrf,omitempty"`
	// Status is active when empty.
	Status string `yaml:"status,omitempty" json:"status,omitempty"`
	// Role is the slug of an IPAM role (the same roles prefixes and VLANs
	// use), which must exist in NetBox.
	Role         string   `yaml:"role,omitempty" json:"role,omitempty"`
	Tenant       string   `yaml:"tenant,omitempty" json:"tenant,omitempty"`
	MarkUtilized bool     `yaml:"mark_utilized,omitempty" json:"mark_utilized,omitempty"`
	Description  string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags         []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// Bounds returns the range's two ends as prefixes, and false when either
// does not parse.
func (r *IPRange) Bounds() (netip.Prefix, netip.Prefix, bool) {
	start, err1 := netip.ParsePrefix(strings.TrimSpace(r.StartAddress))
	end, err2 := netip.ParsePrefix(strings.TrimSpace(r.EndAddress))
	return start, end, err1 == nil && err2 == nil
}

// ServiceConfig is a network service a device or VM offers: a name, a
// protocol and its ports, optionally bound to some of the object's own
// addresses.
type ServiceConfig struct {
	Name     string `yaml:"name" json:"name"`
	Protocol string `yaml:"protocol" json:"protocol"`
	Ports    []int  `yaml:"ports" json:"ports"`
	// IPAddresses lists addresses the object declares on its interfaces
	// ("10.0.0.5/24"), when the service listens on some and not all.
	IPAddresses []string `yaml:"ip_addresses,omitempty" json:"ip_addresses,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

func slugify(s string) string {
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, " ", "-")
	return s
}
