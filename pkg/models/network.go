// SPDX-License-Identifier: Apache-2.0

package models

import "strings"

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

func slugify(s string) string {
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, " ", "-")
	return s
}
