// SPDX-License-Identifier: Apache-2.0

// Package lint checks a loaded YAML dataset for the mistakes that the typed
// model validation cannot see: a reference that resolves to nothing, two
// devices claiming the same rack unit, an IP used twice, a switch port cabled
// twice. Everything here is decided from the repository alone — no NetBox
// connection — so it runs in CI on a merge request, before an apply has a
// chance to do the wrong thing.
package lint

import (
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/changeset"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// Severity distinguishes a finding that is provably wrong from the repository
// alone (Error) from one that depends on state this tool cannot see (Warning).
type Severity int

const (
	// Warning marks a finding that may be legitimate: a reference to an object
	// this repository does not manage, or a redundancy that costs nothing but
	// noise.
	Warning Severity = iota
	// Error marks a finding that is wrong no matter what NetBox contains.
	Error
)

func (s Severity) String() string {
	if s == Error {
		return "error"
	}
	return "warning"
}

// Finding is a single lint result. Object names what the finding is about, in
// the terms the YAML uses ("device berlin-srv-web-01 interface eth0"), because
// the loader flattens files into typed objects and no longer knows which file a
// device came from.
type Finding struct {
	Severity Severity
	// Check is the stable identifier of the rule that produced the finding,
	// e.g. "duplicate-ip". Suitable for grepping and for suppression tooling.
	Check   string
	Object  string
	Message string
	// File and Line say where the object the finding is about was declared,
	// when the dataset knows (Dataset.Origins); empty otherwise.
	File string
	Line int
}

func (f Finding) String() string {
	return fmt.Sprintf("[%s] %s: %s — %s", f.Check, f.Severity, f.Object, f.Message)
}

// Dataset is everything the linter reasons over. It is the loader's type: the
// data is loaded once and checked by whoever cares — this package from the
// repository alone, pkg/validate against a live NetBox.
type Dataset = loader.Dataset

// Origin is where an object was declared, as the loader recorded it.
type Origin = loader.Origin

// Options tunes how strictly references are judged.
type Options struct {
	// AllowUndeclaredRefs demotes "referenced but not declared here" from an
	// error to a warning. Set it when the repository deliberately manages only
	// part of NetBox and references objects created elsewhere.
	AllowUndeclaredRefs bool
}

// checker carries the indexes built once from the dataset.
type checker struct {
	ds   Dataset
	opts Options

	sites       map[string]bool
	racks       map[string]bool
	roles       map[string]bool
	vrfs        map[string]bool
	deviceTypes map[string]*models.DeviceType
	moduleTypes map[string]bool
	platforms   map[string]bool
	tenants     map[string]bool
	clusters    map[string]bool
	// tags holds every declared tag by slug and by name, plus the managed tag,
	// which the controller creates itself.
	tags map[string]bool
	// customFields maps a declared custom field name to the object types it
	// applies to, so a device setting one can be checked for both.
	customFields map[string][]string
	devices      map[string]*models.DeviceConfig
	// vlansBySite maps a site slug to the VLAN names declared at that site;
	// NetBox resolves an interface's VLAN within the device's site, so the same
	// name at another site is not a match.
	vlansBySite map[string]map[string]bool
	prefixes    []netip.Prefix
	// prefixVRFs is the VRFs each declared prefix is in, by prefix, so an
	// address can be checked against the VRF of the network it falls into.
	// NetBox allows the same network in several VRFs, so it is a list.
	prefixVRFs map[netip.Prefix][]string

	findings []Finding
}

// Check runs every rule over the dataset and returns the findings in a stable
// order: errors first, then by object, then by check.
func Check(ds Dataset, opts Options) []Finding {
	c := &checker{ds: ds, opts: opts}
	c.index()

	c.checkDefinitions()
	c.checkDuplicateDeviceNames()
	c.checkDeviceReferences()
	c.checkDeviceCustomFields()
	c.checkDevicePower()
	c.checkFeedNames()
	c.checkInterfaces()
	c.checkPorts()
	c.checkModules()
	c.checkRackPositions()
	c.checkIPAddresses()
	c.checkIPAM()
	c.checkCables()
	c.checkVMs()
	c.checkTenants()
	c.checkTags()
	c.checkDeletions()

	c.locate()

	sort.SliceStable(c.findings, func(i, j int) bool {
		a, b := c.findings[i], c.findings[j]
		if a.Severity != b.Severity {
			return a.Severity > b.Severity
		}
		if a.Object != b.Object {
			return a.Object < b.Object
		}
		return a.Check < b.Check
	})
	return c.findings
}

func (c *checker) index() {
	c.sites = make(map[string]bool, len(c.ds.Sites))
	for _, s := range c.ds.Sites {
		c.sites[s.Slug] = true
	}
	c.racks = make(map[string]bool, len(c.ds.Racks))
	for _, r := range c.ds.Racks {
		c.racks[r.Slug] = true
	}
	c.roles = make(map[string]bool, len(c.ds.Roles))
	for _, r := range c.ds.Roles {
		c.roles[r.Slug] = true
	}
	c.vrfs = make(map[string]bool, len(c.ds.VRFs))
	for _, v := range c.ds.VRFs {
		c.vrfs[v.Name] = true
	}
	c.deviceTypes = make(map[string]*models.DeviceType, len(c.ds.DeviceTypes))
	for _, dt := range c.ds.DeviceTypes {
		c.deviceTypes[dt.Slug] = dt
	}
	c.platforms = make(map[string]bool, len(c.ds.Platforms))
	for _, p := range c.ds.Platforms {
		c.platforms[p.Slug] = true
		c.platforms[p.Name] = true
	}
	c.tenants = make(map[string]bool, len(c.ds.Tenants))
	for _, t := range c.ds.Tenants {
		c.tenants[t.Slug] = true
		c.tenants[t.Name] = true
	}
	c.clusters = make(map[string]bool, len(c.ds.Clusters))
	for _, cl := range c.ds.Clusters {
		c.clusters[cl.Name] = true
	}
	c.tags = map[string]bool{constants.ManagedTagSlug: true}
	for _, t := range c.ds.Tags {
		c.tags[t.Slug] = true
		c.tags[t.Name] = true
	}
	c.customFields = make(map[string][]string, len(c.ds.CustomFields))
	for _, cf := range c.ds.CustomFields {
		c.customFields[cf.Name] = cf.ObjectTypes
	}
	c.devices = make(map[string]*models.DeviceConfig, len(c.ds.Devices))
	for _, d := range c.ds.Devices {
		if _, seen := c.devices[d.Name]; !seen {
			c.devices[d.Name] = d
		}
	}
	c.vlansBySite = make(map[string]map[string]bool)
	for _, v := range c.ds.VLANs {
		if c.vlansBySite[v.SiteSlug] == nil {
			c.vlansBySite[v.SiteSlug] = make(map[string]bool)
		}
		c.vlansBySite[v.SiteSlug][v.Name] = true
	}
	c.indexModuleTypes()
	c.prefixVRFs = make(map[netip.Prefix][]string, len(c.ds.Prefixes))
	for _, p := range c.ds.Prefixes {
		if parsed, err := netip.ParsePrefix(p.Prefix); err == nil {
			parsed = parsed.Masked()
			if _, seen := c.prefixVRFs[parsed]; !seen {
				c.prefixes = append(c.prefixes, parsed)
			}
			c.prefixVRFs[parsed] = append(c.prefixVRFs[parsed], p.VRFName)
		}
	}
}

// indexModuleTypes mirrors the reconciler's key registration: a module type is
// referable by its slug, its model and its manufacturer-qualified slug — except
// that the unqualified keys are withheld when two manufacturers claim the same
// name, so an ambiguous reference is reported rather than silently resolved.
func (c *checker) indexModuleTypes() {
	owners := make(map[string]map[string]bool)
	for _, mt := range c.ds.ModuleTypes {
		if owners[mt.Slug] == nil {
			owners[mt.Slug] = make(map[string]bool, 1)
		}
		owners[mt.Slug][mt.Manufacturer] = true
	}

	c.moduleTypes = make(map[string]bool, len(c.ds.ModuleTypes)*2)
	for _, mt := range c.ds.ModuleTypes {
		c.moduleTypes[utils.Slugify(mt.Manufacturer)+"/"+mt.Slug] = true
		if len(owners[mt.Slug]) < 2 {
			c.moduleTypes[mt.Slug] = true
			c.moduleTypes[mt.Model] = true
		}
	}
}

// locate fills File and Line of every finding from the dataset's origins, by
// the object the finding names: the labels the checks use all start with the
// kind and the name ("device srv-01 interface eth0", "port srv-01[eth0]",
// "cable srv-01[eth0] <-> ..."), so the longest label that is a prefix of the
// finding's object names the declaration.
func (c *checker) locate() {
	if len(c.ds.Origins) == 0 {
		return
	}
	labels := map[string]any{}
	for _, d := range c.ds.Devices {
		labels[deviceRef(d.Name)] = d
		labels["port "+d.Name+"["] = d
		labels["cable "+d.Name+"["] = d
	}
	for _, vm := range c.ds.VMs {
		labels["virtual machine "+vm.Name] = vm
	}
	for _, s := range c.ds.Sites {
		labels["site "+s.Slug] = s
	}
	for _, r := range c.ds.Racks {
		labels["rack "+r.Name] = r
	}
	for _, v := range c.ds.VRFs {
		labels["VRF "+v.Name] = v
	}
	for _, g := range c.ds.VLANGroups {
		labels["VLAN group "+g.Slug] = g
	}
	for _, v := range c.ds.VLANs {
		labels[fmt.Sprintf("VLAN %s (%d)", v.Name, v.VID)] = v
	}
	for _, p := range c.ds.Prefixes {
		labels["prefix "+p.Prefix] = p
	}
	for _, a := range c.ds.IPAddresses {
		labels["IP address "+a.Address] = a
	}
	for _, r := range c.ds.RIRs {
		labels["RIR "+r.Slug] = r
	}
	for _, a := range c.ds.Aggregates {
		labels["aggregate "+a.Prefix] = a
	}
	for _, a := range c.ds.ASNs {
		labels["ASN "+strconv.FormatInt(a.ASN, 10)] = a
	}
	for _, rt := range c.ds.RouteTargets {
		labels["route target "+rt.Name] = rt
	}
	for _, r := range c.ds.IPRanges {
		labels["IP range "+r.StartAddress+"-"+r.EndAddress] = r
	}
	for _, dt := range c.ds.DeviceTypes {
		labels["device type "+dt.Slug] = dt
	}
	for _, mt := range c.ds.ModuleTypes {
		labels["module type "+mt.Model] = mt
	}
	for _, p := range c.ds.Platforms {
		labels["platform "+p.Slug] = p
	}
	for _, g := range c.ds.TenantGroups {
		labels["tenant group "+g.Slug] = g
	}
	for _, t := range c.ds.Tenants {
		labels["tenant "+t.Slug] = t
	}
	for _, ct := range c.ds.ClusterTypes {
		labels["cluster type "+ct.Slug] = ct
	}
	for _, cg := range c.ds.ClusterGroups {
		labels["cluster group "+cg.Slug] = cg
	}
	for _, cl := range c.ds.Clusters {
		labels["cluster "+cl.Name] = cl
	}
	for i := range c.findings {
		f := &c.findings[i]
		best := ""
		var obj any
		for label, o := range labels {
			if len(label) <= len(best) || !strings.HasPrefix(f.Object, label) {
				continue
			}
			rest := f.Object[len(label):]
			// The label must end the object or be followed by a word break,
			// so "device srv-1" does not claim "device srv-10".
			if rest != "" && rest[0] != ' ' && !strings.HasSuffix(label, "[") {
				continue
			}
			best, obj = label, o
		}
		if origin, ok := c.ds.Origins[obj]; ok && best != "" {
			f.File, f.Line = origin.File, origin.Line
		}
	}
}

func (c *checker) add(sev Severity, check, object, format string, args ...interface{}) {
	c.findings = append(c.findings, Finding{
		Severity: sev,
		Check:    check,
		Object:   object,
		Message:  fmt.Sprintf(format, args...),
	})
}

// reference reports a reference that resolves to nothing declared here. It is
// silent when the repository declares no objects of that kind at all: such a
// repository manages only part of NetBox, and every reference of that kind
// points at an object created elsewhere.
func (c *checker) reference(object, check, kind, value string, declared int, candidates ...string) {
	if declared == 0 {
		return
	}
	sev := Error
	if c.opts.AllowUndeclaredRefs {
		sev = Warning
	}
	c.add(sev, check, object, "%s %q is not declared in this repository%s", kind, value, choices("declared", candidates))
}

// choices renders the values a reference could have named, so the message
// is the lookup the author would otherwise have to do by hand. Sorted,
// capped, and empty when there is nothing to offer.
func choices(label string, values []string) string {
	if len(values) == 0 {
		return ""
	}
	sorted := append([]string(nil), values...)
	sort.Strings(sorted)
	const max = 12
	more := ""
	if len(sorted) > max {
		more = fmt.Sprintf(", … %d more", len(sorted)-max)
		sorted = sorted[:max]
	}
	return fmt.Sprintf("; %s: %s%s", label, strings.Join(sorted, ", "), more)
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// racksAtSite lists the rack slugs declared at a site (all racks when the
// site is unknown or empty).
func (c *checker) racksAtSite(site string) []string {
	var out []string
	for _, r := range c.ds.Racks {
		if site == "" || r.SiteSlug == site {
			out = append(out, r.Slug)
		}
	}
	if len(out) == 0 {
		return keys(c.racks)
	}
	return out
}

func deviceRef(name string) string { return "device " + name }

func ifaceRef(device, iface string) string {
	return fmt.Sprintf("device %s interface %s", device, iface)
}

// checkDefinitions reports definitions that cannot be referenced as written.
func (c *checker) checkDefinitions() {
	for _, mt := range c.ds.ModuleTypes {
		if mt.Slug != "" {
			continue
		}
		c.add(Warning, "module-type-without-slug",
			fmt.Sprintf("module type %s %s", mt.Manufacturer, mt.Model),
			"declares no slug, so a module's module_type can only reference it by its model (%q); give it a slug to reference it by a short key",
			mt.Model)
	}
}

// checkDevicePlatform reports a device whose platform is limited to another
// manufacturer than its device type's: NetBox rejects such a device.
func (c *checker) checkDevicePlatform(d *models.DeviceConfig) {
	dt := c.deviceTypes[d.DeviceTypeSlug]
	if d.Platform == "" || dt == nil {
		return
	}
	for _, p := range c.ds.Platforms {
		if p.Slug != d.Platform && p.Name != d.Platform {
			continue
		}
		if p.Manufacturer != "" && utils.Slugify(p.Manufacturer) != utils.Slugify(dt.Manufacturer) {
			c.add(Error, "platform-manufacturer", deviceRef(d.Name),
				"has platform %q, which is limited to %s device types, but its device type %s is made by %s; NetBox rejects the device",
				d.Platform, p.Manufacturer, dt.Slug, dt.Manufacturer)
		}
		return
	}
}

// checkDeviceCluster reports a device in a cluster at another site: NetBox
// only puts a device into a cluster of its own site (or one at no site).
func (c *checker) checkDeviceCluster(d *models.DeviceConfig) {
	if d.Cluster == "" || d.SiteSlug == "" {
		return
	}
	for _, cl := range c.ds.Clusters {
		if cl.Name != d.Cluster {
			continue
		}
		if cl.SiteSlug != "" && cl.SiteSlug != d.SiteSlug {
			c.add(Error, "cluster-site", deviceRef(d.Name),
				"is at site %s, but its cluster %s is at site %s; NetBox rejects the device",
				d.SiteSlug, cl.Name, cl.SiteSlug)
		}
		return
	}
}

func (c *checker) checkDuplicateDeviceNames() {
	seen := make(map[string]bool, len(c.ds.Devices))
	for _, d := range c.ds.Devices {
		if seen[d.Name] {
			c.add(Error, "duplicate-device", deviceRef(d.Name),
				"declared more than once; NetBox identifies a device by name, so the second declaration overwrites the first")
			continue
		}
		seen[d.Name] = true
	}
}

func (c *checker) checkDeviceReferences() {
	for _, d := range c.ds.Devices {
		ref := deviceRef(d.Name)
		if d.SiteSlug != "" && !c.sites[d.SiteSlug] {
			c.reference(ref, "unknown-site", "site", d.SiteSlug, len(c.ds.Sites), keys(c.sites)...)
		}
		if d.RoleSlug != "" && !c.roles[d.RoleSlug] {
			c.reference(ref, "unknown-role", "device role", d.RoleSlug, len(c.ds.Roles), keys(c.roles)...)
		}
		if d.RackSlug != "" && !c.racks[d.RackSlug] {
			c.reference(ref, "unknown-rack", "rack", d.RackSlug, len(c.ds.Racks), c.racksAtSite(d.SiteSlug)...)
		}
		if d.DeviceTypeSlug != "" && c.deviceTypes[d.DeviceTypeSlug] == nil {
			c.reference(ref, "unknown-device-type", "device type", d.DeviceTypeSlug, len(c.ds.DeviceTypes), keys(c.deviceTypes)...)
		}
		if d.Platform != "" && !c.platforms[d.Platform] {
			c.reference(ref, "unknown-platform", "platform", d.Platform, len(c.ds.Platforms), keys(c.platforms)...)
		}
		if d.Cluster != "" && !c.clusters[d.Cluster] {
			c.reference(ref, "unknown-cluster", "cluster", d.Cluster, len(c.ds.Clusters), keys(c.clusters)...)
		}
		c.checkDevicePlatform(d)
		c.checkDeviceCluster(d)
		if d.CableDefaults != nil && d.RoleSlug != patchPanelRole {
			c.add(Warning, "cable-defaults-off-panel", ref,
				"declares cable_defaults but has role %q; they only apply to paths through a device with role %q, so this block does nothing",
				d.RoleSlug, patchPanelRole)
		}
		if d.RackSlug != "" && d.Position == 0 && d.ParentDevice == "" {
			c.add(Warning, "unracked-device", ref,
				"names a rack but no position, so NetBox files it as non-racked equipment in %s", d.RackSlug)
		}
		c.checkDeviceBay(d)
	}
}

// checkDeviceBay validates a child device's installation into its parent.
// checkDeviceCustomFields reports a device setting a custom field this
// repository does not declare, or declares for a different content type.
//
// It matters more since facts are ingested than it did before: `hw_cpu_count`
// is written into a device's YAML by a machine, and if the definitions were
// never copied into definitions/custom_fields/ the mistake surfaces as a 400
// partway through an apply, after earlier objects are already written. This is
// the same class of error the unknown-site and unknown-role checks catch, and
// it costs no NetBox to find.
func (c *checker) checkDeviceCustomFields() {
	const deviceType = "dcim.device"

	for _, d := range c.ds.Devices {
		if len(d.CustomFields) == 0 {
			continue
		}
		ref := deviceRef(d.Name)

		// Sorted, so a device with several unknown fields reports them in a
		// stable order rather than the map's.
		names := make([]string, 0, len(d.CustomFields))
		for name := range d.CustomFields {
			names = append(names, name)
		}
		sort.Strings(names)

		for _, name := range names {
			objectTypes, declared := c.customFields[name]
			if !declared {
				c.reference(ref, "unknown-custom-field", "custom field", name, len(c.ds.CustomFields))
				continue
			}
			// Declared, but for something else: NetBox rejects the value rather
			// than storing it somewhere unexpected.
			if len(objectTypes) > 0 && !slices.Contains(objectTypes, deviceType) {
				c.add(Error, "custom-field-wrong-type", ref,
					"custom field %q applies to %s, not to %s", name,
					strings.Join(objectTypes, ", "), deviceType)
			}
		}
	}
}

// checkDevicePower reports a device that declares `power:` on a device type
// without power ports. The values go onto the device's power ports, so with
// none there is nothing to set them on, and the block would do nothing. A
// device with modules is left alone: a PSU may be a module with its own port.
func (c *checker) checkDevicePower() {
	for _, d := range c.ds.Devices {
		c.checkDeviceFeeds(d)
		c.checkDevicePDUs(d)
		if d.Power == nil || len(d.Modules) > 0 {
			continue
		}
		dt := c.deviceTypes[d.DeviceTypeSlug]
		if dt == nil || len(dt.PowerPorts) > 0 {
			continue
		}
		what := "declares power but has no power ports to set it on"
		if !d.Power.DeclaresDraw() {
			what = "declares power.feeds or power.pdus but has no power ports to cable"
		}
		c.add(Warning, "power-without-ports", deviceRef(d.Name),
			"%s: install its PSUs as modules (modules: [{ name: \"PSU-1\", module_type: ... }]) or give device type %s power_ports",
			what, d.DeviceTypeSlug)
	}
	c.checkPDUCapacity()
}

// checkPDUCapacity reports a PDU that is given more power ports than its
// device type has outlets. The sync cables the ports in turn over
// power.pdus and leaves the ones that find no outlet uncabled, with a
// warning on every run; this says so before anything is applied. A PDU or a
// device whose ports come from modules of an unknown type is not counted.
func (c *checker) checkPDUCapacity() {
	demand := map[string]int{}
	for _, d := range c.ds.Devices {
		if d.Power == nil || len(d.Power.PDUs) == 0 {
			continue
		}
		ports := 0
		if dt := c.deviceTypes[d.DeviceTypeSlug]; dt != nil {
			ports = len(dt.PowerPorts)
		}
		for _, m := range d.Modules {
			if mt := c.moduleTypeOf(m.ModuleTypeSlug); mt != nil {
				ports += len(mt.PowerPorts)
			}
		}
		for i := 0; i < ports; i++ {
			demand[d.Power.PDUs[i%len(d.Power.PDUs)]]++
		}
	}
	names := make([]string, 0, len(demand))
	for name := range demand {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		pdu, ok := c.devices[name]
		if !ok || len(pdu.Modules) > 0 {
			continue
		}
		dt := c.deviceTypes[pdu.DeviceTypeSlug]
		if dt == nil || len(dt.PowerOutlets) == 0 || demand[name] <= len(dt.PowerOutlets) {
			continue
		}
		c.add(Warning, "pdu-over-capacity", deviceRef(name),
			"power.pdus puts %d power ports on this PDU, and device type %s has %d power_outlets: %d ports will not be cabled",
			demand[name], pdu.DeviceTypeSlug, len(dt.PowerOutlets), demand[name]-len(dt.PowerOutlets))
	}
}

// checkDevicePDUs reports a device whose power.pdus names a device that is
// not declared, or one with no power outlets to cable it to. A PDU in another
// rack is a warning: a cable across racks is possible, rarely meant.
func (c *checker) checkDevicePDUs(d *models.DeviceConfig) {
	if d.Power == nil {
		return
	}
	for _, name := range d.Power.PDUs {
		pdu, ok := c.devices[name]
		if !ok {
			c.reference(deviceRef(d.Name), "unknown-pdu", "PDU", name, len(c.ds.Devices), keys(c.devices)...)
			continue
		}
		if dt := c.deviceTypes[pdu.DeviceTypeSlug]; dt != nil && len(dt.PowerOutlets) == 0 && len(pdu.Modules) == 0 {
			c.add(Error, "pdu-without-outlets", deviceRef(d.Name),
				"power.pdus names %s, whose device type %s has no power_outlets to cable to", name, pdu.DeviceTypeSlug)
			continue
		}
		if pdu.RackSlug != "" && d.RackSlug != "" && pdu.RackSlug != d.RackSlug {
			c.add(Warning, "pdu-in-another-rack", deviceRef(d.Name),
				"power.pdus names %s, which is in rack %s, not in the device's rack %s", name, pdu.RackSlug, d.RackSlug)
		}
	}
}

// checkFeedNames reports two racks whose feeds would get the same NetBox
// name. A feed is called "<rack>-<feed>" and is unique within its panel, which
// the racks of a site share: rack R01 with feed A-1 and rack R01-A with feed 1
// are both R01-A-1, and the sync would hand that one feed from rack to rack.
func (c *checker) checkFeedNames() {
	type key struct{ site, panel, feed string }
	owner := map[key]string{}
	for _, r := range c.ds.Racks {
		if r.Power == nil {
			continue
		}
		for _, f := range r.Power.Feeds {
			k := key{r.SiteSlug, r.Power.Panel, models.FeedName(r.Name, f)}
			if other, ok := owner[k]; ok && other != r.Name {
				c.add(Error, "power-feed-name-clash", "rack "+r.Name,
					"feed %q is named %s in NetBox, like a feed of rack %s on the same panel %s: rename a feed",
					f, k.feed, other, r.Power.Panel)
				continue
			}
			owner[k] = r.Name
		}
	}
}

// checkDeviceFeeds reports a device whose power.feeds names a feed its rack
// does not declare: the sync would find no feed to cable the port to.
func (c *checker) checkDeviceFeeds(d *models.DeviceConfig) {
	if d.Power == nil || len(d.Power.Feeds) == 0 || d.RackSlug == "" {
		return
	}
	var rack *models.Rack
	for _, r := range c.ds.Racks {
		if (r.Slug == d.RackSlug || r.Name == d.RackSlug) && (d.SiteSlug == "" || r.SiteSlug == d.SiteSlug) {
			rack = r
			break
		}
	}
	if rack == nil {
		return // an unknown rack is reported by the reference check
	}
	if rack.Power == nil {
		c.add(Error, "unknown-power-feed", deviceRef(d.Name),
			"power.feeds names %s, but rack %s declares no power: give the rack (or its file's defaults) a power block with panel, feeds, voltage and watts",
			strings.Join(d.Power.Feeds, ", "), d.RackSlug)
		return
	}
	for _, f := range d.Power.Feeds {
		if !slices.Contains(rack.Power.Feeds, f) {
			c.add(Error, "unknown-power-feed", deviceRef(d.Name),
				"power.feeds names %q, but rack %s has the feeds %s",
				f, d.RackSlug, strings.Join(rack.Power.Feeds, ", "))
		}
	}
}

func (c *checker) checkDeviceBay(d *models.DeviceConfig) {
	if d.ParentDevice == "" {
		return
	}
	ref := deviceRef(d.Name)
	parent, ok := c.devices[d.ParentDevice]
	if !ok {
		c.reference(ref, "unknown-parent-device", "parent device", d.ParentDevice, len(c.ds.Devices), keys(c.devices)...)
		return
	}
	if d.DeviceBay == "" {
		c.add(Error, "missing-device-bay", ref,
			"names parent device %s but no device_bay to install into", d.ParentDevice)
		return
	}
	parentType := c.deviceTypes[parent.DeviceTypeSlug]
	if parentType == nil {
		return
	}
	for _, bay := range parentType.DeviceBays {
		if bay.Name == d.DeviceBay {
			return
		}
	}
	c.add(Error, "unknown-device-bay", ref,
		"device bay %q does not exist on device type %s (parent %s)",
		d.DeviceBay, parent.DeviceTypeSlug, d.ParentDevice)
}

func (c *checker) checkInterfaces() {
	for _, d := range c.ds.Devices {
		dt := c.deviceTypes[d.DeviceTypeSlug]
		templates := interfaceTemplates(dt)
		// The ports an installed module brings are templates too, named as
		// NetBox names them: {module} becomes the bay's position.
		for _, m := range d.Modules {
			mt := c.moduleTypeOf(m.ModuleTypeSlug)
			if mt == nil {
				continue
			}
			position := m.Name
			if dt != nil {
				for _, bay := range dt.ModuleBays {
					if bay.Name == m.Name && bay.Position != "" {
						position = bay.Position
					}
				}
			}
			for _, t := range mt.Interfaces {
				t.Name = strings.ReplaceAll(t.Name, "{module}", position)
				templates[t.Name] = t
			}
		}

		seen := make(map[string]bool, len(d.Interfaces))
		for _, iface := range d.Interfaces {
			ref := ifaceRef(d.Name, iface.Name)
			if seen[iface.Name] {
				c.add(Error, "duplicate-interface", ref,
					"declared more than once on this device")
			}
			seen[iface.Name] = true

			tmpl, inTemplate := templates[iface.Name]
			if !inTemplate && iface.RenameFrom != "" {
				// A template port renamed in place keeps its type: it is
				// not created, the existing port gets the new name.
				tmpl, inTemplate = templates[iface.RenameFrom]
			}
			switch {
			case !inTemplate && iface.Type == "" && dt != nil:
				c.add(Error, "untyped-interface", ref,
					"is not an interface template on device type %s and declares no type, so NetBox has nothing to create it from%s",
					d.DeviceTypeSlug, choices("the template's interfaces", keys(templates)))
			case !inTemplate && dt != nil && isPhysicalType(iface.Type) && len(d.Modules) == 0 && !isBreakoutOf(iface.Name, templates):
				// A physical port that the hardware model does not have is
				// usually a name that drifted from the template. Interfaces a
				// module contributes are not in the device type, so a device
				// with modules is left alone, and so is a breakout of a
				// template port.
				c.add(Warning, "interface-not-in-template", ref,
					"is not an interface template on device type %s, so it is created in addition to the hardware's ports",
					d.DeviceTypeSlug)
			case inTemplate && iface.Type != "" && iface.Type == tmpl.Type:
				c.add(Warning, "redundant-interface-type", ref,
					"repeats type %q from the device type template; it can be deleted", iface.Type)
			case inTemplate && iface.Type != "" && iface.Type != tmpl.Type:
				c.add(Warning, "interface-type-override", ref,
					"declares type %q but the device type template says %q", iface.Type, tmpl.Type)
			}

			if iface.Enabled != nil && *iface.Enabled {
				c.add(Warning, "redundant-enabled", ref,
					"sets enabled: true, which is already the default; it can be deleted")
			}

			c.checkInterfaceVLANs(d, iface, ref)

			for _, member := range iface.Members {
				if !seen[member] && !hasInterface(d, member) && templates[member].Name == "" {
					c.add(Error, "unknown-lag-member", ref,
						"LAG member %q is neither declared on this device nor an interface template on %s",
						member, d.DeviceTypeSlug)
				}
			}
		}
	}
}

// checkPorts is checkInterfaces for a device's front and rear ports. A port
// the device type has no template for needs a type of its own or NetBox has
// nothing to create it from (`400 {"type": ["This field may not be blank."]}`
// mid-sync); a type that repeats the template's is noise; and a front port
// has to map onto a rear port that exists, on the template or on the device.
func (c *checker) checkPorts() {
	for _, d := range c.ds.Devices {
		dt := c.deviceTypes[d.DeviceTypeSlug]
		if dt == nil {
			continue
		}
		front := portTemplates(dt.FrontPorts)
		rear := portTemplates(dt.RearPorts)
		for _, p := range d.FrontPorts {
			if tmpl, ok := front[p.Name]; ok && frontPortRepeatsTemplate(p, tmpl) {
				c.add(Warning, "redundant-port", portRef(d.Name, "front port", p.Name),
					"repeats only what the device type template defines (type, rear port, position); the entry can be deleted")
				continue
			}
			c.checkPortType(d, "front port", p.Name, p.Type, front)
			if _, inTemplate := rear[p.RearPort]; !inTemplate && !hasRearPort(d, p.RearPort) {
				c.add(Error, "unknown-rear-port", portRef(d.Name, "front port", p.Name),
					"maps to rear port %q, which is neither a rear port template on device type %s nor declared on this device",
					p.RearPort, d.DeviceTypeSlug)
			}
		}
		for _, p := range d.RearPorts {
			if tmpl, ok := rear[p.Name]; ok && rearPortRepeatsTemplate(p, tmpl) {
				c.add(Warning, "redundant-port", portRef(d.Name, "rear port", p.Name),
					"repeats only what the device type template defines (type, positions); the entry can be deleted")
				continue
			}
			c.checkPortType(d, "rear port", p.Name, p.Type, rear)
		}
	}
}

// checkPortType applies the template-versus-declaration rules of an interface
// type to one front or rear port.
func (c *checker) checkPortType(d *models.DeviceConfig, kind, name, declared string, templates map[string]models.PortTemplate) {
	ref := portRef(d.Name, kind, name)
	tmpl, inTemplate := templates[name]
	switch {
	case !inTemplate && declared == "":
		c.add(Error, "untyped-port", ref,
			"is not a %s template on device type %s and declares no type, so NetBox has nothing to create it from",
			kind, d.DeviceTypeSlug)
	case inTemplate && declared != "" && declared == tmpl.Type:
		c.add(Warning, "redundant-port-type", ref,
			"repeats type %q from the device type template; it can be deleted", declared)
	case inTemplate && declared != "" && declared != tmpl.Type:
		c.add(Warning, "port-type-override", ref,
			"declares type %q but the device type template says %q", declared, tmpl.Type)
	}
}

// frontPortRepeatsTemplate reports a front port entry that carries nothing
// the device type template does not already define: no label, description,
// cable or tags, and a type, rear port and position that are empty or equal
// to the template's. A rear port position of 1 is NetBox's default and counts
// as unset.
func frontPortRepeatsTemplate(p models.FrontPortConfig, tmpl models.PortTemplate) bool {
	if p.Label != "" || p.Description != "" || p.Link != nil || len(p.Tags) > 0 {
		return false
	}
	if p.Type != "" && p.Type != tmpl.Type {
		return false
	}
	if p.RearPort != "" && p.RearPort != tmpl.RearPort {
		return false
	}
	pos, tmplPos := p.RearPortPosition, tmpl.RearPortPosition
	if pos == 0 {
		pos = 1
	}
	if tmplPos == 0 {
		tmplPos = 1
	}
	return pos == tmplPos
}

// rearPortRepeatsTemplate is frontPortRepeatsTemplate for a rear port.
func rearPortRepeatsTemplate(p models.RearPortConfig, tmpl models.PortTemplate) bool {
	if p.Label != "" || p.Description != "" || p.Link != nil || len(p.Tags) > 0 {
		return false
	}
	if p.Type != "" && p.Type != tmpl.Type {
		return false
	}
	return p.Positions == 0 || p.Positions == tmpl.Positions
}

func portRef(device, kind, name string) string {
	return fmt.Sprintf("device %s %s %s", device, kind, name)
}

func portTemplates(list []models.PortTemplate) map[string]models.PortTemplate {
	out := make(map[string]models.PortTemplate, len(list))
	for _, p := range list {
		out[p.Name] = p
	}
	return out
}

func hasRearPort(d *models.DeviceConfig, name string) bool {
	for _, p := range d.RearPorts {
		if p.Name == name {
			return true
		}
	}
	return false
}

func (c *checker) checkInterfaceVLANs(d *models.DeviceConfig, iface models.InterfaceConfig, ref string) {
	siteVLANs := c.vlansBySite[d.SiteSlug]
	declared := len(siteVLANs)
	if iface.UntaggedVLAN != "" && !siteVLANs[iface.UntaggedVLAN] {
		c.reference(ref, "unknown-vlan", "VLAN", iface.UntaggedVLAN+" (at site "+d.SiteSlug+")", declared, keys(siteVLANs)...)
	}
	for _, vlan := range iface.TaggedVLANs {
		if !siteVLANs[vlan] {
			c.reference(ref, "unknown-vlan", "VLAN", vlan+" (at site "+d.SiteSlug+")", declared, keys(siteVLANs)...)
		}
	}
	c.checkAddressVRFs(ref, iface.Addresses())
}

// checkAddressVRFs reports a VRF an interface address names that is not
// declared.
func (c *checker) checkAddressVRFs(ref string, addrs []*models.IPConfig) {
	for _, ip := range addrs {
		if ip.VRF != "" && !c.vrfs[ip.VRF] {
			c.reference(ref, "unknown-vrf", "VRF", ip.VRF, len(c.ds.VRFs), keys(c.vrfs)...)
		}
	}
}

func (c *checker) checkModules() {
	for _, d := range c.ds.Devices {
		dt := c.deviceTypes[d.DeviceTypeSlug]
		bays := make(map[string]bool)
		if dt != nil {
			for _, bay := range dt.ModuleBays {
				bays[bay.Name] = true
			}
		}
		for _, mod := range d.Modules {
			ref := fmt.Sprintf("device %s module %s", d.Name, mod.Name)
			if dt != nil && !bays[mod.Name] {
				c.add(Error, "unknown-module-bay", ref,
					"is not a module bay on device type %s", d.DeviceTypeSlug)
			}
			if mod.ModuleTypeSlug != "" && !c.moduleTypes[mod.ModuleTypeSlug] {
				c.reference(ref, "unknown-module-type", "module type", mod.ModuleTypeSlug, len(c.ds.ModuleTypes), keys(c.moduleTypes)...)
			}
		}
	}
}

// rackSlot is a device's occupancy of a rack: the lowest unit it sits in and
// how many units it takes.
type rackSlot struct {
	device string
	from   float64
	to     float64
}

// checkRackPositions reports two devices occupying the same rack unit. NetBox
// rejects the overlap at apply time, one device at a time and only once the
// first has been created — cheaper to hear about here, for every collision at
// once.
func (c *checker) checkRackPositions() {
	occupancy := make(map[string][]rackSlot)
	for _, d := range c.ds.Devices {
		if d.RackSlug == "" || d.Position == 0 {
			continue
		}
		dt := c.deviceTypes[d.DeviceTypeSlug]
		height := 1.0
		if dt != nil {
			if dt.UHeight == 0 {
				// A child device consumes no rack units of its own.
				continue
			}
			height = dt.UHeight
		}
		// Rack units are numbered upwards from the device's position. A
		// device that names no face is mounted at the front, so it still
		// collides with a front-mounted neighbour.
		face := strings.ToLower(d.Face)
		if face == "" {
			face = "front"
		}
		key := d.RackSlug + "\x00" + face
		occupancy[key] = append(occupancy[key], rackSlot{
			device: d.Name,
			from:   float64(d.Position),
			to:     float64(d.Position) + height,
		})
	}

	keys := make([]string, 0, len(occupancy))
	for key := range occupancy {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		slots := occupancy[key]
		sort.SliceStable(slots, func(i, j int) bool { return slots[i].from < slots[j].from })
		rack := strings.SplitN(key, "\x00", 2)[0]
		for i := 1; i < len(slots); i++ {
			prev, cur := slots[i-1], slots[i]
			if cur.from < prev.to {
				c.add(Error, "rack-collision", deviceRef(cur.device),
					"occupies U%g in rack %s, which %s already fills (U%g–U%g)%s",
					cur.from, rack, prev.device, prev.from, prev.to-1, c.freeUnits(rack, slots))
			}
		}
	}
}

// freeUnits renders the rack units no listed device occupies, so a collision
// message also says where the device could go. The rack's height comes from
// its declaration; 42 when it says none.
func (c *checker) freeUnits(rack string, slots []rackSlot) string {
	height := 42
	for _, r := range c.ds.Racks {
		if r.Slug == rack && r.UHeight > 0 {
			height = r.UHeight
		}
	}
	used := make([]bool, height+2)
	for _, s := range slots {
		for u := int(s.from); u < int(s.to) && u <= height; u++ {
			if u >= 1 {
				used[u] = true
			}
		}
	}
	var ranges []string
	for u := 1; u <= height; u++ {
		if used[u] {
			continue
		}
		start := u
		for u+1 <= height && !used[u+1] {
			u++
		}
		if start == u {
			ranges = append(ranges, fmt.Sprintf("U%d", start))
		} else {
			ranges = append(ranges, fmt.Sprintf("U%d–U%d", start, u))
		}
	}
	if len(ranges) == 0 {
		return "; the rack is full"
	}
	return "; free in " + rack + ": " + strings.Join(ranges, ", ")
}

// ipOwner records where an address was declared, so a duplicate can name both
// ends of the collision.
type ipOwner struct {
	object string
}

func (c *checker) checkIPAddresses() {
	owners := make(map[string]ipOwner)

	record := func(object string, ip *models.IPConfig) {
		if ip == nil || ip.Address == "" {
			return
		}
		addr, err := netip.ParsePrefix(ip.Address)
		if err != nil {
			c.add(Error, "invalid-ip", object,
				"IP %q is not a valid address with prefix length (expected e.g. 10.0.0.1/24)", ip.Address)
			return
		}
		if addr.Bits() < addr.Addr().BitLen() && addr.Addr().Is4() {
			if isNetworkAddress(addr) {
				c.add(Error, "network-address", object,
					"IP %s is the network address of its own subnet, not a host address", ip.Address)
			} else if isBroadcastAddress(addr) {
				c.add(Error, "broadcast-address", object,
					"IP %s is the broadcast address of its own subnet, not a host address", ip.Address)
			}
		}

		// NetBox scopes uniqueness per VRF; the global table is a VRF of its own.
		key := ip.VRF + "\x00" + addr.Addr().String()
		if prev, dup := owners[key]; dup {
			where := "the global table"
			if ip.VRF != "" {
				where = "VRF " + ip.VRF
			}
			c.add(Error, "duplicate-ip", object,
				"IP %s is already declared on %s in %s%s", addr.Addr(), prev.object, where, c.freeAddress(addr, ip.VRF, owners))
			return
		}
		owners[key] = ipOwner{object: object}

		if len(c.prefixes) > 0 && !c.withinDeclaredPrefix(addr.Addr()) {
			c.add(Warning, "ip-outside-prefix", object,
				"IP %s falls outside every prefix declared in definitions/prefixes", addr.Addr())
		}
		// The prefix an address falls into says which VRF it belongs to; an
		// address declared in another VRF, or in none, lands somewhere else
		// in NetBox than its network and is almost always a slip.
		// The same network may be declared in several VRFs; the address
		// fits when it is in any of them.
		if prefix, ok := c.enclosingPrefix(addr.Addr()); ok {
			vrfs := c.prefixVRFs[prefix]
			if !slices.Contains(vrfs, "") && !slices.Contains(vrfs, ip.VRF) {
				in := "VRF " + vrfs[0]
				if len(vrfs) > 1 {
					sorted := slices.Clone(vrfs)
					slices.Sort(sorted)
					in = "VRFs " + strings.Join(sorted, ", ")
				}
				if ip.VRF == "" {
					c.add(Warning, "ip-vrf-mismatch", object,
						"IP %s declares no VRF, but its prefix %s is in %s; NetBox files the address in the global table, apart from its network",
						addr.Addr(), prefix, in)
				} else {
					c.add(Error, "ip-vrf-mismatch", object,
						"IP %s is in VRF %s, but its prefix %s is in %s",
						addr.Addr(), ip.VRF, prefix, in)
				}
			}
		}
	}

	for _, d := range c.ds.Devices {
		primaries := primaryTracker{c: c, object: deviceRef(d.Name), seen: map[int]string{}}
		for _, iface := range d.Interfaces {
			ref := ifaceRef(d.Name, iface.Name)
			for _, ip := range iface.Addresses() {
				record(ref, ip)
			}
			primaries.observe(ref, iface.Name, iface.AddressRole, iface.Addresses(), iface.PrimaryAddresses())
		}
	}

	// Addresses on no interface share the uniqueness, prefix and VRF rules:
	// one declared both here and on an interface is a duplicate-ip.
	for _, a := range c.ds.IPAddresses {
		ref := "IP address " + a.Address
		record(ref, a.AsIPConfig())
		c.checkAddressVRFs(ref, []*models.IPConfig{a.AsIPConfig()})
	}

	for _, vm := range c.ds.VMs {
		primaries := primaryTracker{c: c, object: "virtual machine " + vm.Name, seen: map[int]string{}}
		for _, iface := range vm.Interfaces {
			ref := fmt.Sprintf("virtual machine %s interface %s", vm.Name, iface.Name)
			for _, ip := range iface.Addresses() {
				record(ref, ip)
			}
			primaries.observe(ref, iface.Name, iface.AddressRole, iface.Addresses(), iface.PrimaryAddresses())
		}
	}
}

// primaryTracker checks the primary IP claims of one device or VM: NetBox
// holds one primary IP per address family, so two claims in one family mean
// one of them is silently lost.
type primaryTracker struct {
	c      *checker
	object string
	// seen maps an address family to the interface (and address) that
	// claimed it.
	seen map[int]string
}

func (p *primaryTracker) observe(ref, iface, ifaceRole string, addrs, primary []*models.IPConfig) {
	// Two addresses of one interface marked primary in the same family.
	marked := map[int]int{}
	for _, ip := range addrs {
		if strings.EqualFold(ip.AddressRole, "primary") && ip.Family() != 0 {
			marked[ip.Family()]++
		}
	}
	for family, n := range marked {
		if n > 1 {
			p.c.add(Error, "duplicate-primary-ip", ref,
				"%d IPv%d addresses are marked primary; NetBox holds one primary IP per family", n, family)
		}
	}

	// An interface marked primary with several addresses of one family and
	// none of them marked: which one becomes primary is not written down.
	if strings.EqualFold(ifaceRole, "primary") {
		count := map[int]int{}
		for _, ip := range addrs {
			count[ip.Family()]++
		}
		for family, n := range count {
			if family != 0 && n > 1 && marked[family] == 0 {
				p.c.add(Error, "ambiguous-primary-ip", ref,
					"the interface is marked primary and has %d IPv%d addresses; put address_role: primary on the one that is", n, family)
			}
		}
	}

	for _, ip := range primary {
		family := ip.Family()
		claim := iface + " (" + ip.Address + ")"
		if prev, dup := p.seen[family]; dup {
			p.c.add(Error, "duplicate-primary-ip", p.object,
				"interfaces %s and %s are both marked primary for IPv%d; NetBox holds one primary IP per family",
				prev, claim, family)
			continue
		}
		p.seen[family] = claim
	}
}

// freeAddress names the next host address after a taken one that no listed
// interface uses, within the declared prefix the address falls into, so a
// duplicate-ip message also offers a way out. Empty when no prefix encloses
// the address.
func (c *checker) freeAddress(taken netip.Prefix, vrf string, owners map[string]ipOwner) string {
	prefix, ok := c.enclosingPrefix(taken.Addr())
	if !ok {
		return ""
	}
	for a := taken.Addr().Next(); prefix.Contains(a); a = a.Next() {
		if _, used := owners[vrf+"\x00"+a.String()]; used {
			continue
		}
		if a.Is4() && isBroadcastAddress(netip.PrefixFrom(a, prefix.Bits())) {
			break
		}
		return fmt.Sprintf("; free in %s: %s", prefix, a)
	}
	return fmt.Sprintf("; no free address left in %s after it", prefix)
}

// enclosingPrefix returns the most specific declared prefix containing addr.
func (c *checker) enclosingPrefix(addr netip.Addr) (netip.Prefix, bool) {
	var best netip.Prefix
	found := false
	for _, p := range c.prefixes {
		if p.Contains(addr) && (!found || p.Bits() > best.Bits()) {
			best, found = p, true
		}
	}
	return best, found
}

func (c *checker) withinDeclaredPrefix(addr netip.Addr) bool {
	for _, p := range c.prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// portKind is which of a device's port collections a cable end refers to. A
// patch panel routinely has a front port and a rear port of the same name --
// NetBox keeps them apart as separate objects, and so must this check.
type portKind uint8

const (
	kindInterface portKind = iota
	kindFrontPort
	kindRearPort
)

// patchPanelRole is the role slug the reconciler keys its front/rear port
// selection on. A panel under any other role has its cables resolved as
// interfaces, so the checks here mirror that rather than guess.
const patchPanelRole = models.PatchPanelRole

// cableEnd is one end of a declared cable. The kind is part of its identity:
// pp-01[front 2] and pp-01[rear 2] are two ports, not one.
type cableEnd struct {
	device string
	port   string
	kind   portKind
}

func (e cableEnd) String() string {
	switch e.kind {
	case kindFrontPort:
		return e.device + "[front " + e.port + "]"
	case kindRearPort:
		return e.device + "[rear " + e.port + "]"
	}
	return e.device + "[" + e.port + "]"
}

// peerPortKind reports which port collection the far end of a cable resolves
// to, mirroring the reconciler's role-based selection: patch panel to patch
// panel is the rear-to-rear backbone, anything else into a patch panel lands
// on its front port, and everything else is an interface.
func peerPortKind(sourceRole, peerRole string) portKind {
	switch {
	case sourceRole == patchPanelRole && peerRole == patchPanelRole:
		return kindRearPort
	case peerRole == patchPanelRole:
		return kindFrontPort
	default:
		return kindInterface
	}
}

// checkCables reports a port that two different cables claim, and notes the
// cables declared from both ends — legal, but it makes every re-patch a
// two-file edit.
func (c *checker) checkCables() {
	type declaration struct {
		local cableEnd
		peer  cableEnd
	}
	var declarations []declaration

	collect := func(d *models.DeviceConfig, port string, kind portKind, link *models.LinkConfig) {
		if link == nil {
			return
		}
		peerRole := ""
		if peer, ok := c.devices[link.PeerDevice]; ok {
			peerRole = peer.RoleSlug
		}
		declarations = append(declarations, declaration{
			local: cableEnd{device: d.Name, port: port, kind: kind},
			peer: cableEnd{
				device: link.PeerDevice,
				port:   link.PeerPort,
				kind:   peerPortKind(d.RoleSlug, peerRole),
			},
		})
	}

	for _, d := range c.ds.Devices {
		for _, iface := range d.Interfaces {
			collect(d, iface.Name, kindInterface, iface.Link)
		}
		for _, port := range d.FrontPorts {
			collect(d, port.Name, kindFrontPort, port.Link)
		}
		for _, port := range d.RearPorts {
			collect(d, port.Name, kindRearPort, port.Link)
		}
	}

	// A cable is the unordered pair of its ends; declaring it from both sides
	// describes one cable, not two.
	pairs := make(map[string][]declaration)
	for _, decl := range declarations {
		ends := []string{decl.local.String(), decl.peer.String()}
		sort.Strings(ends)
		key := ends[0] + " <-> " + ends[1]
		pairs[key] = append(pairs[key], decl)
	}

	// Each end may belong to exactly one cable.
	endToPairs := make(map[string]map[string]bool)
	for key, decls := range pairs {
		for _, decl := range decls {
			for _, end := range []cableEnd{decl.local, decl.peer} {
				if endToPairs[end.String()] == nil {
					endToPairs[end.String()] = make(map[string]bool)
				}
				endToPairs[end.String()][key] = true
			}
		}
	}

	reported := make(map[string]bool)
	ends := make([]string, 0, len(endToPairs))
	for end := range endToPairs {
		ends = append(ends, end)
	}
	sort.Strings(ends)
	for _, end := range ends {
		if len(endToPairs[end]) < 2 {
			continue
		}
		cables := make([]string, 0, len(endToPairs[end]))
		for key := range endToPairs[end] {
			cables = append(cables, key)
		}
		sort.Strings(cables)
		if reported[strings.Join(cables, "|")] {
			continue
		}
		reported[strings.Join(cables, "|")] = true
		c.add(Error, "cable-conflict", "port "+end,
			"is claimed by %d different cables (%s); a port holds one cable",
			len(cables), strings.Join(cables, ", "))
	}

	keys := make([]string, 0, len(pairs))
	for key := range pairs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		decls := pairs[key]
		if len(decls) > 1 {
			c.add(Warning, "cable-declared-twice", "cable "+key,
				"is declared from both ends; one declaration wires both sides, and two means every re-patch is a two-place edit")
		}
		c.checkCablePeer(decls[0].peer, decls[0].local)
	}
}

// checkCablePeer validates the far end of a cable when this repository
// declares the peer device: a port that exists neither as a template nor as a
// declaration will not be found at apply time and the cable is silently skipped.
func (c *checker) checkCablePeer(peer, local cableEnd) {
	device, declared := c.devices[peer.device]
	if !declared {
		c.add(Warning, "undeclared-peer-device", "port "+local.String(),
			"is cabled to %s, which this repository does not declare; it must already exist in NetBox", peer.device)
		return
	}
	if hasPort(device, peer.port) {
		return
	}
	if dt := c.deviceTypes[device.DeviceTypeSlug]; dt != nil {
		if _, ok := interfaceTemplates(dt)[peer.port]; ok {
			return
		}
		for _, p := range dt.FrontPorts {
			if p.Name == peer.port {
				return
			}
		}
		for _, p := range dt.RearPorts {
			if p.Name == peer.port {
				return
			}
		}
	} else {
		// Without the device type there is no template to check against, and
		// the port may well be one of its components.
		return
	}
	var ports []string
	if dt := c.deviceTypes[device.DeviceTypeSlug]; dt != nil {
		for _, t := range dt.Interfaces {
			ports = append(ports, t.Name)
		}
		for _, p := range dt.FrontPorts {
			ports = append(ports, "front "+p.Name)
		}
		for _, p := range dt.RearPorts {
			ports = append(ports, "rear "+p.Name)
		}
	}
	c.add(Error, "unknown-peer-port", "port "+local.String(),
		"is cabled to %s, but %s has no such port on device type %s%s",
		peer, peer.device, device.DeviceTypeSlug, choices("its ports", ports))
}

func (c *checker) checkVMs() {
	seen := make(map[string]bool, len(c.ds.VMs))
	for _, vm := range c.ds.VMs {
		ref := "virtual machine " + vm.Name
		if seen[vm.Name] {
			c.add(Error, "duplicate-vm", ref, "declared more than once")
		}
		seen[vm.Name] = true

		if vm.SiteSlug != "" && !c.sites[vm.SiteSlug] {
			c.reference(ref, "unknown-site", "site", vm.SiteSlug, len(c.ds.Sites))
		}
		if vm.RoleSlug != "" && !c.roles[vm.RoleSlug] {
			c.reference(ref, "unknown-role", "device role", vm.RoleSlug, len(c.ds.Roles))
		}
		if vm.Cluster != "" && !c.clusters[vm.Cluster] {
			c.reference(ref, "unknown-cluster", "cluster", vm.Cluster, len(c.ds.Clusters), keys(c.clusters)...)
		}
		if vm.Platform != "" && !c.platforms[vm.Platform] {
			c.reference(ref, "unknown-platform", "platform", vm.Platform, len(c.ds.Platforms), keys(c.platforms)...)
		}

		ifaces := make(map[string]bool, len(vm.Interfaces))
		for _, iface := range vm.Interfaces {
			iref := fmt.Sprintf("virtual machine %s interface %s", vm.Name, iface.Name)
			if ifaces[iface.Name] {
				c.add(Error, "duplicate-interface", iref, "declared more than once on this virtual machine")
			}
			ifaces[iface.Name] = true
			c.checkAddressVRFs(iref, iface.Addresses())
		}
	}
}

// checkTenants reports a `tenant:` that names no declared tenant, on every
// kind the sync sends a tenant for. The sync leaves such a tenant off with a
// warning, so the object silently belongs to nobody.
func (c *checker) checkTenants() {
	check := func(ref, tenant string) {
		if tenant != "" && !c.tenants[tenant] {
			c.reference(ref, "unknown-tenant", "tenant", tenant, len(c.ds.Tenants), keys(c.tenants)...)
		}
	}
	for _, s := range c.ds.Sites {
		check("site "+s.Slug, s.Tenant)
	}
	for _, r := range c.ds.Racks {
		check("rack "+r.Name, r.Tenant)
	}
	for _, v := range c.ds.VRFs {
		check("VRF "+v.Name, v.Tenant)
	}
	for _, v := range c.ds.VLANs {
		check(fmt.Sprintf("VLAN %s (%d)", v.Name, v.VID), v.Tenant)
	}
	for _, p := range c.ds.Prefixes {
		check("prefix "+p.Prefix, p.Tenant)
	}
	for _, a := range c.ds.IPAddresses {
		check("IP address "+a.Address, a.Tenant)
	}
	for _, a := range c.ds.Aggregates {
		check("aggregate "+a.Prefix, a.Tenant)
	}
	for _, a := range c.ds.ASNs {
		check("ASN "+strconv.FormatInt(a.ASN, 10), a.Tenant)
	}
	for _, rt := range c.ds.RouteTargets {
		check("route target "+rt.Name, rt.Tenant)
	}
	for _, r := range c.ds.IPRanges {
		check("IP range "+r.StartAddress+"-"+r.EndAddress, r.Tenant)
	}
	for _, d := range c.ds.Devices {
		check(deviceRef(d.Name), d.Tenant)
	}
	for _, cl := range c.ds.Clusters {
		check("cluster "+cl.Name, cl.Tenant)
	}
	for _, vm := range c.ds.VMs {
		check("virtual machine "+vm.Name, vm.Tenant)
	}
}

// checkDeletions warns about a deletions.yaml entry the data declares: the
// sync never deletes a declared object, so the entry does nothing (D13).
func (c *checker) checkDeletions() {
	declared := changeset.Declared(&c.ds)
	for _, d := range c.ds.Deletions {
		if declared[changeset.Key{Kind: d.Kind, Key: d.Key}] {
			c.add(Warning, "deletion-declared", d.Kind+" "+d.Key, "deletions.yaml lists it, but the YAML declares it; it is not deleted")
		}
	}
}

// checkTags reports a `tags:` entry that names no declared tag, on every
// kind the sync sends tags for. The sync leaves such a tag off with a
// warning, so the object silently lacks it.
func (c *checker) checkTags() {
	check := func(ref string, tags []string) {
		for _, tag := range tags {
			if !c.tags[tag] {
				c.reference(ref, "unknown-tag", "tag", tag, len(c.ds.Tags), keys(c.tags)...)
			}
		}
	}
	for _, s := range c.ds.Sites {
		check("site "+s.Slug, s.Tags)
	}
	for _, r := range c.ds.Racks {
		check("rack "+r.Name, r.Tags)
	}
	for _, v := range c.ds.VRFs {
		check("VRF "+v.Name, v.Tags)
	}
	for _, g := range c.ds.VLANGroups {
		check("VLAN group "+g.Slug, g.Tags)
	}
	for _, v := range c.ds.VLANs {
		check(fmt.Sprintf("VLAN %s (%d)", v.Name, v.VID), v.Tags)
	}
	for _, p := range c.ds.Prefixes {
		check("prefix "+p.Prefix, p.Tags)
	}
	for _, a := range c.ds.IPAddresses {
		check("IP address "+a.Address, a.Tags)
	}
	for _, r := range c.ds.RIRs {
		check("RIR "+r.Slug, r.Tags)
	}
	for _, a := range c.ds.Aggregates {
		check("aggregate "+a.Prefix, a.Tags)
	}
	for _, a := range c.ds.ASNs {
		check("ASN "+strconv.FormatInt(a.ASN, 10), a.Tags)
	}
	for _, rt := range c.ds.RouteTargets {
		check("route target "+rt.Name, rt.Tags)
	}
	for _, r := range c.ds.IPRanges {
		check("IP range "+r.StartAddress+"-"+r.EndAddress, r.Tags)
	}
	for _, d := range c.ds.Devices {
		for _, s := range d.Services {
			check(fmt.Sprintf("%s service %s", deviceRef(d.Name), s.Name), s.Tags)
		}
	}
	for _, vm := range c.ds.VMs {
		for _, s := range vm.Services {
			check(fmt.Sprintf("virtual machine %s service %s", vm.Name, s.Name), s.Tags)
		}
	}
	for _, dt := range c.ds.DeviceTypes {
		check("device type "+dt.Slug, dt.Tags)
	}
	for _, mt := range c.ds.ModuleTypes {
		check("module type "+mt.Model, mt.Tags)
	}
	for _, p := range c.ds.Platforms {
		check("platform "+p.Slug, p.Tags)
	}
	for _, g := range c.ds.TenantGroups {
		check("tenant group "+g.Slug, g.Tags)
	}
	for _, t := range c.ds.Tenants {
		check("tenant "+t.Slug, t.Tags)
	}
	for _, ct := range c.ds.ClusterTypes {
		check("cluster type "+ct.Slug, ct.Tags)
	}
	for _, cg := range c.ds.ClusterGroups {
		check("cluster group "+cg.Slug, cg.Tags)
	}
	for _, cl := range c.ds.Clusters {
		check("cluster "+cl.Name, cl.Tags)
	}
	for _, d := range c.ds.Devices {
		check(deviceRef(d.Name), d.Tags)
		for _, iface := range d.Interfaces {
			check(ifaceRef(d.Name, iface.Name), iface.Tags)
			for _, ip := range iface.Addresses() {
				check("IP address "+ip.Address, ip.Tags)
			}
		}
		for _, mod := range d.Modules {
			check(fmt.Sprintf("device %s module %s", d.Name, mod.Name), mod.Tags)
		}
		for _, port := range d.FrontPorts {
			check(fmt.Sprintf("device %s front port %s", d.Name, port.Name), port.Tags)
		}
		for _, port := range d.RearPorts {
			check(fmt.Sprintf("device %s rear port %s", d.Name, port.Name), port.Tags)
		}
	}
	for _, vm := range c.ds.VMs {
		check("virtual machine "+vm.Name, vm.Tags)
		for _, iface := range vm.Interfaces {
			check(fmt.Sprintf("virtual machine %s interface %s", vm.Name, iface.Name), iface.Tags)
			for _, ip := range iface.Addresses() {
				check("IP address "+ip.Address, ip.Tags)
			}
		}
	}
}

// interfaceTemplates indexes a device type's interface templates by name.
// moduleTypeOf finds a module type the way a device's module names it: by
// slug, by model, or as manufacturer/slug.
func (c *checker) moduleTypeOf(ref string) *models.ModuleType {
	for _, mt := range c.ds.ModuleTypes {
		if (mt.Slug != "" && mt.Slug == ref) || (mt.Model != "" && mt.Model == ref) || utils.Slugify(mt.Manufacturer)+"/"+mt.Slug == ref {
			return mt
		}
	}
	return nil
}

func interfaceTemplates(dt *models.DeviceType) map[string]models.InterfaceTemplate {
	templates := make(map[string]models.InterfaceTemplate)
	if dt == nil {
		return templates
	}
	for _, tmpl := range dt.Interfaces {
		templates[tmpl.Name] = tmpl
	}
	return templates
}

// isBreakoutOf reports whether name is a breakout of a template port: the
// port's name, a colon and a lane number, as switches name the sub-ports of a
// port split into several links (ethernet1/1/25:1). Which ports are broken
// out differs from switch to switch, so they cannot be in the device type.
func isBreakoutOf(name string, templates map[string]models.InterfaceTemplate) bool {
	i := strings.LastIndex(name, ":")
	if i <= 0 || i == len(name)-1 {
		return false
	}
	for _, r := range name[i+1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	_, ok := templates[name[:i]]
	return ok
}

func hasInterface(d *models.DeviceConfig, name string) bool {
	for _, iface := range d.Interfaces {
		if iface.Name == name {
			return true
		}
	}
	return false
}

func hasPort(d *models.DeviceConfig, name string) bool {
	if hasInterface(d, name) {
		return true
	}
	for _, p := range d.FrontPorts {
		if p.Name == name {
			return true
		}
	}
	for _, p := range d.RearPorts {
		if p.Name == name {
			return true
		}
	}
	return false
}

// isPhysicalType reports whether an interface type describes a physical port,
// as opposed to one NetBox creates without hardware behind it.
func isPhysicalType(ifaceType string) bool {
	switch ifaceType {
	case "", "virtual", "bridge", "lag":
		return false
	}
	return true
}

// isNetworkAddress reports whether the address is the all-zero host of its own
// prefix. A /31 (RFC 3021 point-to-point link) and a /32 have no such address.
func isNetworkAddress(p netip.Prefix) bool {
	if p.Bits() >= p.Addr().BitLen()-1 {
		return false
	}
	return p.Masked().Addr() == p.Addr()
}

// isBroadcastAddress reports whether the address is the all-ones host of its
// own IPv4 prefix.
func isBroadcastAddress(p netip.Prefix) bool {
	if p.Bits() >= p.Addr().BitLen()-1 {
		return false
	}
	bytes := p.Masked().Addr().As4()
	hostBits := 32 - p.Bits()
	value := uint32(bytes[0])<<24 | uint32(bytes[1])<<16 | uint32(bytes[2])<<8 | uint32(bytes[3])
	value |= (uint32(1) << hostBits) - 1
	broadcast := netip.AddrFrom4([4]byte{
		byte(value >> 24), byte(value >> 16), byte(value >> 8), byte(value),
	})
	return broadcast == p.Addr()
}

// HasErrors reports whether any finding is fatal at the given strictness.
func HasErrors(findings []Finding, strict bool) bool {
	for _, f := range findings {
		if f.Severity == Error || strict {
			return true
		}
	}
	return false
}
