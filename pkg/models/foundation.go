// SPDX-License-Identifier: Apache-2.0

package models

import (
	"fmt"
	"math"
)

// Site represents a NetBox site
type Site struct {
	Name string `yaml:"name" json:"name"`
	Slug string `yaml:"slug" json:"slug"`
	// RenameFrom is this object's previous slug. Set it to correct a typo
	// so the existing object is renamed instead of a second one being
	// created; remove it once the sync has run.
	RenameFrom  string   `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	Status      string   `yaml:"status,omitempty" json:"status,omitempty"`
	Region      string   `yaml:"region,omitempty" json:"region,omitempty"`
	TimeZone    string   `yaml:"time_zone,omitempty" json:"time_zone,omitempty"`
	Tenant      string   `yaml:"tenant,omitempty" json:"tenant,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Comments    string   `yaml:"comments,omitempty" json:"comments,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// Rack represents a NetBox rack
//
// In YAML the references are usually written by their short names (site for
// site_slug); see YAMLAliases.
type Rack struct {
	Name     string `yaml:"name" json:"name"`
	Slug     string `yaml:"slug" json:"slug"`
	SiteSlug string `yaml:"site_slug" json:"site_slug"`
	// RenameFrom is this object's previous name. Set it to correct a typo
	// so the existing object is renamed instead of a second one being
	// created; remove it once the sync has run.
	RenameFrom  string   `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	Status      string   `yaml:"status,omitempty" json:"status,omitempty"`
	Width       int      `yaml:"width,omitempty" json:"width,omitempty"`
	UHeight     int      `yaml:"u_height,omitempty" json:"u_height,omitempty"`
	Tenant      string   `yaml:"tenant,omitempty" json:"tenant,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	// Power is what the rack is supplied with: its power feeds and what each
	// can deliver. See RackPower.
	Power *RackPower `yaml:"power,omitempty" json:"power,omitempty"`
}

// RackPower is the power supply of a rack: the feeds that reach it and what
// each one delivers. The sync creates the power panel at the rack's site and
// one NetBox power feed per name in Feeds, called "<rack name>-<feed>".
//
// The capacity is given per feed, as Watts or as Amperage. With an A and a B
// feed, each one is declared with the whole rack: either carries all of it
// when the other fails, which is also how a device's draw is declared (see
// PowerDraw).
//
// NetBox stores a feed as volts and amperes, so Watts is converted with the
// declared Voltage (and Phase) to whole amperes, and the feed's
// max_utilization is set to 100 so that it delivers what is declared.
type RackPower struct {
	// Panel is the name of the power panel the feeds come from. It is
	// created at the rack's site.
	Panel string `yaml:"panel" json:"panel"`
	// Feeds are the names of the rack's feeds, e.g. ["A", "B"]. A device in
	// the rack names them in its own power.feeds.
	Feeds []string `yaml:"feeds" json:"feeds"`
	// Voltage of each feed in volts, e.g. 230.
	Voltage int `yaml:"voltage" json:"voltage"`
	// Phase is "single-phase" or "three-phase". Left out, NetBox makes the
	// feed single-phase.
	Phase string `yaml:"phase,omitempty" json:"phase,omitempty"`
	// Watts is what each feed delivers. Set this or Amperage.
	Watts int `yaml:"watts,omitempty" json:"watts,omitempty"`
	// Amperage is the rating of each feed in amperes, for a rack whose
	// circuits are known. Set this or Watts.
	Amperage int `yaml:"amperage,omitempty" json:"amperage,omitempty"`
	// MaxUtilization is the share of the circuit that may be drawn, in
	// percent (NetBox max_utilization): 80 for the usual derating of a
	// breaker. Left out, 100: the feed delivers all of it.
	MaxUtilization int `yaml:"max_utilization,omitempty" json:"max_utilization,omitempty"`
	// Supply is "ac" or "dc". Left out, NetBox makes the feed AC.
	Supply string `yaml:"supply,omitempty" json:"supply,omitempty"`
}

// FeedSupplies are the supplies a power feed can have.
var FeedSupplies = []string{"ac", "dc"}

// FeedPhase is the phase a feed is given: the declared one, or single-phase.
func (p *RackPower) FeedPhase() string {
	if p.Phase != "" {
		return p.Phase
	}
	return "single-phase"
}

// FeedSupply is the supply a feed is given: the declared one, or AC.
func (p *RackPower) FeedSupply() string {
	if p.Supply != "" {
		return p.Supply
	}
	return "ac"
}

// Utilization is the max_utilization a feed is created with: the declared
// one, or 100.
func (p *RackPower) Utilization() int {
	if p.MaxUtilization > 0 {
		return p.MaxUtilization
	}
	return 100
}

// PhaseThree is the RackPower phase of a three-phase feed.
const PhaseThree = "three-phase"

// FeedPhases are the phases a power feed can have.
var FeedPhases = []string{"single-phase", PhaseThree}

// phaseFactor is what a three-phase feed delivers over a single-phase one of
// the same voltage and amperage, as NetBox computes it.
const phaseFactor = 1.732

// FeedAmperage is the amperage each feed is created with: the declared one,
// or Watts converted with the voltage, phase and utilisation, rounded to
// whole amperes (at least 1). Watts is what NetBox is to show the feed
// delivering, which is after the utilisation is taken off.
func (p *RackPower) FeedAmperage() int {
	if p.Amperage > 0 || p.Voltage <= 0 {
		return p.Amperage
	}
	a := int(math.Round(float64(p.Watts) / p.perAmpere()))
	if a < 1 && p.Watts > 0 {
		a = 1
	}
	return a
}

// FeedWatts is what NetBox shows each feed to deliver: volts times amperes,
// times 1.732 on three phases, times the utilisation. It differs from Watts
// by the rounding to whole amperes.
func (p *RackPower) FeedWatts() int {
	return int(math.Round(float64(p.FeedAmperage()) * p.perAmpere()))
}

func (p *RackPower) perAmpere() float64 {
	v := float64(p.Voltage)
	if p.Phase == PhaseThree {
		v *= phaseFactor
	}
	return v * float64(p.Utilization()) / 100
}

// FeedName is the NetBox name of a rack's feed: a feed is unique within its
// power panel, and a panel serves every rack of a site.
func FeedName(rackName, feed string) string {
	return rackName + "-" + feed
}

// Role represents a device role
type Role struct {
	Name  string `yaml:"name" json:"name"`
	Slug  string `yaml:"slug" json:"slug"`
	Color string `yaml:"color" json:"color"`
	// RenameFrom is this object's previous slug. Set it to correct a typo
	// so the existing object is renamed instead of a second one being
	// created; remove it once the sync has run.
	RenameFrom  string `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	VMRole      bool   `yaml:"vm_role,omitempty" json:"vm_role,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// Tag represents a NetBox tag
type Tag struct {
	Name  string `yaml:"name" json:"name"`
	Slug  string `yaml:"slug" json:"slug"`
	Color string `yaml:"color" json:"color"`
	// RenameFrom is this object's previous slug. Set it to correct a typo
	// so the existing object is renamed instead of a second one being
	// created; remove it once the sync has run.
	RenameFrom  string `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// Platform represents a NetBox platform (e.g. an OS or firmware family that a
// device or virtual machine runs). Referenced by slug from VMs and devices.
type Platform struct {
	Name         string `yaml:"name" json:"name"`
	Slug         string `yaml:"slug" json:"slug"`
	Manufacturer string `yaml:"manufacturer,omitempty" json:"manufacturer,omitempty"`
	// RenameFrom is this object's previous slug. Set it to correct a typo
	// so the existing object is renamed instead of a second one being
	// created; remove it once the sync has run.
	RenameFrom  string   `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// TenantGroup represents a NetBox tenant group (tenancy app).
//
// In YAML the references are usually written by their short names (parent for
// parent_slug); see YAMLAliases.
type TenantGroup struct {
	Name       string `yaml:"name" json:"name"`
	Slug       string `yaml:"slug" json:"slug"`
	ParentSlug string `yaml:"parent_slug,omitempty" json:"parent_slug,omitempty"`
	// RenameFrom is this object's previous slug. Set it to correct a typo
	// so the existing object is renamed instead of a second one being
	// created; remove it once the sync has run.
	RenameFrom  string   `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// CustomField represents a NetBox custom field definition (extras app). It is
// declared once and attached to one or more object types (e.g. the
// `vmid` field on `virtualization.virtualmachine`); the per-object value is
// then set from the owning object's YAML (e.g. VMConfig.VMID).
//
// NetBox 4.x names the applicable content types `object_types` (older
// releases used `content_types`). This model targets the current name.
type CustomField struct {
	Name        string   `yaml:"name" json:"name"`
	Type        string   `yaml:"type" json:"type"`
	ObjectTypes []string `yaml:"object_types" json:"object_types"`
	// RenameFrom is this object's previous name. Set it to correct a typo
	// so the existing object is renamed instead of a second one being
	// created; remove it once the sync has run.
	RenameFrom  string `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	Label       string `yaml:"label,omitempty" json:"label,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
}

// Tenant represents a NetBox tenant (tenancy app). Referenced by slug, in a
// `tenant:` field, from sites, racks, devices, VRFs, VLANs, prefixes,
// clusters and VMs.
//
// In YAML the references are usually written by their short names (group for
// group_slug); see YAMLAliases.
type Tenant struct {
	Name      string `yaml:"name" json:"name"`
	Slug      string `yaml:"slug" json:"slug"`
	GroupSlug string `yaml:"group_slug,omitempty" json:"group_slug,omitempty"`
	// RenameFrom is this object's previous slug. Set it to correct a typo
	// so the existing object is renamed instead of a second one being
	// created; remove it once the sync has run.
	RenameFrom  string   `yaml:"rename_from,omitempty" json:"rename_from,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// Deletion is an entry of deletions.yaml (D13): a prune target ("dcim/devices"),
// the key the log names, and the ID. It goes while managed, undeclared, of Key.
type Deletion struct {
	Kind string `yaml:"kind" json:"kind"`
	Key  string `yaml:"key" json:"key"`
	ID   int    `yaml:"id" json:"id"`
}

// Validate checks required fields of a Deletion.
func (d *Deletion) Validate() error {
	errs := requireFields(map[string]string{"kind": d.Kind, "key": d.Key})
	if d.ID <= 0 {
		// The prune finds an entry by kind and ID: one without could never
		// match, and would be reported as already gone.
		errs = append(errs, fmt.Errorf("id must be the object's NetBox ID (a positive number), got %d", d.ID))
	}
	return wrap("deletion", d.Key, errs)
}
