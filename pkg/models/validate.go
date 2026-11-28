// SPDX-License-Identifier: Apache-2.0

package models

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Validator is implemented by all YAML models so the loader can reject
// invalid definitions before any API call is made. This turns NetBox 400
// errors that would otherwise appear mid-sync into pre-flight errors that
// are also caught by --dry-run and yamlcheck.
type Validator interface {
	Validate() error
}

// requireFields collects an error for every empty required field. Fields are
// named by the key the YAML is written with, the short form where a model has
// one (see YAMLAliases).
func requireFields(fields map[string]string) []error {
	var errs []error
	for field, value := range fields {
		if value == "" {
			errs = append(errs, fmt.Errorf("%s is required", field))
		}
	}
	return errs
}

// Validate checks required fields of a Site.
func (s *Site) Validate() error {
	errs := requireFields(map[string]string{
		"name": s.Name,
		"slug": s.Slug,
	})
	errs = appendNonNil(errs,
		validateChoice("status", s.Status, SiteStatuses),
		validateLength("name", s.Name, MaxNameLength),
		validateLength("slug", s.Slug, MaxNameLength),
		validateRename("slug", s.RenameFrom, s.Slug),
	)
	return wrap("site", s.Name, errs)
}

// Validate checks required fields of a Rack.
func (r *Rack) Validate() error {
	errs := requireFields(map[string]string{
		"name": r.Name,
		"site": r.SiteSlug,
	})
	errs = appendNonNil(errs,
		validateChoice("status", r.Status, RackStatuses),
		validateLength("name", r.Name, MaxNameLength),
		validateRename("name", r.RenameFrom, r.Name),
	)
	return wrap("rack", r.Name, errs)
}

// Validate checks required fields of a Role.
func (r *Role) Validate() error {
	errs := requireFields(map[string]string{
		"name": r.Name,
		"slug": r.Slug,
	})
	errs = appendNonNil(errs, validateRename("slug", r.RenameFrom, r.Slug))
	return wrap("role", r.Name, errs)
}

// Validate checks required fields of a Tag.
func (t *Tag) Validate() error {
	errs := requireFields(map[string]string{
		"name": t.Name,
		"slug": t.Slug,
	})
	errs = appendNonNil(errs, validateRename("slug", t.RenameFrom, t.Slug))
	return wrap("tag", t.Name, errs)
}

// Validate checks required fields and VID range of a VLAN.
func (v *VLAN) Validate() error {
	errs := requireFields(map[string]string{
		"name": v.Name,
		"site": v.SiteSlug,
	})
	if v.VID < 1 || v.VID > 4094 {
		errs = append(errs, fmt.Errorf("vid must be between 1 and 4094, got %d", v.VID))
	}
	errs = appendNonNil(errs,
		validateChoice("status", v.Status, VLANStatuses),
		validateLength("name", v.Name, MaxVLANNameLength),
		validateRenameVID(v.RenameFrom, v.VID),
	)
	return wrap("vlan", v.Name, errs)
}

// Validate checks required fields and VID bounds of a VLANGroup.
func (g *VLANGroup) Validate() error {
	errs := requireFields(map[string]string{
		"name": g.Name,
		"slug": g.Slug,
	})
	if g.MinVID > 0 && g.MaxVID > 0 && g.MinVID > g.MaxVID {
		errs = append(errs, fmt.Errorf("min_vid (%d) must not exceed max_vid (%d)", g.MinVID, g.MaxVID))
	}
	errs = appendNonNil(errs, validateRename("slug", g.RenameFrom, g.Slug))
	return wrap("vlan group", g.Name, errs)
}

// Validate checks required fields of a VRF.
func (v *VRF) Validate() error {
	errs := requireFields(map[string]string{"name": v.Name})
	errs = appendNonNil(errs, validateRename("name", v.RenameFrom, v.Name))
	return wrap("vrf", v.Name, errs)
}

// Validate checks required fields of a Prefix.
func (p *Prefix) Validate() error {
	errs := requireFields(map[string]string{"prefix": p.Prefix})
	errs = appendNonNil(errs,
		validateChoice("status", p.Status, PrefixStatuses),
		validateRename("prefix", p.RenameFrom, p.Prefix),
	)
	return wrap("prefix", p.Prefix, errs)
}

// Validate checks an address that sits on no interface.
func (a *IPAddress) Validate() error {
	errs := requireFields(map[string]string{"address": a.Address})
	errs = appendNonNil(errs,
		validateChoice("status", a.Status, IPAddressStatuses),
		validateChoice("role", a.Role, IPAddressRoles),
	)
	return wrap("IP address", a.Address, errs)
}

// Validate checks required fields of a ModuleType. Slug is optional:
// existing data identifies module types by model name.
func (m *ModuleType) Validate() error {
	errs := requireFields(map[string]string{
		"model":        m.Model,
		"manufacturer": m.Manufacturer,
	})
	errs = appendNonNil(errs,
		validateChoice("airflow", m.Airflow, DeviceTypeAirflows),
		validateChoice("weight_unit", m.WeightUnit, WeightUnits),
		validateRename("model", m.RenameFrom, m.Model),
		validateLength("model", m.Model, MaxNameLength),
		validateLength("part_number", m.PartNumber, MaxPartNumberLength),
	)

	// Component names may contain the "{module}" placeholder, which NetBox
	// expands to the bay position on installation, so they are not checked
	// against a length limit here: the expanded name is what NetBox measures.
	for i, iface := range m.Interfaces {
		if iface.Name == "" {
			errs = append(errs, fmt.Errorf("interface %d: name is required", i+1))
		}
		if iface.Type == "" {
			errs = append(errs, fmt.Errorf("interface %q: type is required", iface.Name))
		}
	}
	for i, rp := range m.RearPorts {
		if rp.Name == "" {
			errs = append(errs, fmt.Errorf("rear port %d: name is required", i+1))
		}
		if rp.Type == "" {
			errs = append(errs, fmt.Errorf("rear port %q: type is required", rp.Name))
		}
	}
	for i, fp := range m.FrontPorts {
		if fp.Name == "" {
			errs = append(errs, fmt.Errorf("front port %d: name is required", i+1))
		}
		if fp.Type == "" {
			errs = append(errs, fmt.Errorf("front port %q: type is required", fp.Name))
		}
		if fp.RearPort == "" {
			errs = append(errs, fmt.Errorf("front port %q: rear_port is required", fp.Name))
		}
	}
	for i, cp := range m.ConsolePorts {
		if cp.Name == "" {
			errs = append(errs, fmt.Errorf("console port %d: name is required", i+1))
		}
	}
	for i, cp := range m.ConsoleServerPorts {
		if cp.Name == "" {
			errs = append(errs, fmt.Errorf("console server port %d: name is required", i+1))
		}
	}
	for i, pp := range m.PowerPorts {
		if pp.Name == "" {
			errs = append(errs, fmt.Errorf("power port %d: name is required", i+1))
		}
	}
	for i, po := range m.PowerOutlets {
		if po.Name == "" {
			errs = append(errs, fmt.Errorf("power outlet %d: name is required", i+1))
		}
	}

	return wrap("module type", m.Model, errs)
}

// Validate checks required fields of a DeviceType and all its templates.
// Interface templates without a type are the most common cause of
// "400 Bad Request: type may not be blank" errors (see docs/CONCEPTS.md).
func (d *DeviceType) Validate() error {
	errs := requireFields(map[string]string{
		"model":        d.Model,
		"slug":         d.Slug,
		"manufacturer": d.Manufacturer,
	})
	errs = appendNonNil(errs,
		validateChoice("subdevice_role", d.SubdeviceRole, SubdeviceRoles),
		validateChoice("airflow", d.Airflow, DeviceTypeAirflows),
		validateChoice("weight_unit", d.WeightUnit, WeightUnits),
		validateRename("slug", d.RenameFrom, d.Slug),
		validateLength("model", d.Model, MaxNameLength),
		validateLength("slug", d.Slug, MaxNameLength),
		validateLength("part_number", d.PartNumber, MaxPartNumberLength),
	)

	for i, iface := range d.Interfaces {
		if iface.Name == "" {
			errs = append(errs, fmt.Errorf("interface %d: name is required", i+1))
		}
		if iface.Type == "" {
			errs = append(errs, fmt.Errorf("interface %q: type is required (e.g. 1000base-t, virtual, lag)", iface.Name))
		}
	}
	for i, fp := range d.FrontPorts {
		if fp.Name == "" {
			errs = append(errs, fmt.Errorf("front port %d: name is required", i+1))
		}
		if fp.Type == "" {
			errs = append(errs, fmt.Errorf("front port %q: type is required", fp.Name))
		}
		if fp.RearPort == "" {
			errs = append(errs, fmt.Errorf("front port %q: rear_port is required", fp.Name))
		}
	}
	for i, rp := range d.RearPorts {
		if rp.Name == "" {
			errs = append(errs, fmt.Errorf("rear port %d: name is required", i+1))
		}
		if rp.Type == "" {
			errs = append(errs, fmt.Errorf("rear port %q: type is required", rp.Name))
		}
	}
	for i, cp := range d.ConsolePorts {
		if cp.Name == "" {
			errs = append(errs, fmt.Errorf("console port %d: name is required", i+1))
		}
	}
	for i, cp := range d.ConsoleServerPorts {
		if cp.Name == "" {
			errs = append(errs, fmt.Errorf("console server port %d: name is required", i+1))
		}
	}
	for i, pp := range d.PowerPorts {
		if pp.Name == "" {
			errs = append(errs, fmt.Errorf("power port %d: name is required", i+1))
		}
	}
	for i, po := range d.PowerOutlets {
		if po.Name == "" {
			errs = append(errs, fmt.Errorf("power outlet %d: name is required", i+1))
		}
	}

	// NetBox refuses device bay templates unless the device type is declared a
	// parent, rejecting the bay with a message that names the constraint but
	// not the fix. Catching it here keeps the failure in the YAML, before any
	// part of the device type has been written.
	if len(d.DeviceBays) > 0 && d.SubdeviceRole != "parent" {
		errs = append(errs, fmt.Errorf(
			"subdevice_role must be \"parent\" to declare device_bays (found %q)", d.SubdeviceRole))
	}

	return wrap("device type", d.Model, errs)
}

// Validate checks required fields and cross-field constraints of a
// DeviceConfig, including its nested interface, port, and module configs.
func (d *DeviceConfig) Validate() error {
	errs := requireFields(map[string]string{
		"name":        d.Name,
		"device_type": d.DeviceTypeSlug,
		"role":        d.RoleSlug,
	})
	// The site may be left to the rack or the parent device, which the
	// loader fills in once everything is loaded (see loader.DeriveDefaults);
	// a device with neither has nothing to take it from.
	if d.SiteSlug == "" && d.RackSlug == "" && d.ParentDevice == "" {
		errs = append(errs, errors.New("site is required (or a rack or parent_device the site can be taken from)"))
	}

	if d.ParentDevice != "" && d.DeviceBay == "" {
		errs = append(errs, errors.New("device_bay is required when parent_device is set"))
	}
	if d.DeviceBay != "" && d.ParentDevice == "" {
		errs = append(errs, errors.New("parent_device is required when device_bay is set"))
	}
	errs = appendNonNil(errs,
		validateChoice("status", d.Status, DeviceStatuses),
		validateChoice("face", d.Face, DeviceFaces),
		validateRename("name", d.RenameFrom, d.Name),
		validateLength("name", d.Name, MaxDeviceNameLength),
		validateLength("serial", d.Serial, MaxSerialLength),
		validateLength("asset_tag", d.AssetTag, MaxAssetTagLength),
	)

	for i, iface := range d.Interfaces {
		if iface.Name == "" {
			errs = append(errs, fmt.Errorf("interface %d: name is required", i+1))
			continue
		}
		if err := validateLink(iface.Link); err != nil {
			errs = append(errs, fmt.Errorf("interface %q: %w", iface.Name, err))
		}
		errs = append(errs, validateInterfaceAddresses(iface.Name, iface.IP, iface.IPs)...)
		if err := validateRename("name", iface.RenameFrom, iface.Name); err != nil {
			errs = append(errs, fmt.Errorf("interface %q: %w", iface.Name, err))
		}
	}
	for i, fp := range d.FrontPorts {
		if fp.Name == "" {
			errs = append(errs, fmt.Errorf("front port %d: name is required", i+1))
			continue
		}
		if fp.RearPort == "" {
			errs = append(errs, fmt.Errorf("front port %q: rear_port is required", fp.Name))
		}
		if err := validatePortLink(fp.Link); err != nil {
			errs = append(errs, fmt.Errorf("front port %q: %w", fp.Name, err))
		}
	}
	for i, rp := range d.RearPorts {
		if rp.Name == "" {
			errs = append(errs, fmt.Errorf("rear port %d: name is required", i+1))
			continue
		}
		if err := validatePortLink(rp.Link); err != nil {
			errs = append(errs, fmt.Errorf("rear port %q: %w", rp.Name, err))
		}
	}
	for i, mod := range d.Modules {
		if mod.Name == "" {
			errs = append(errs, fmt.Errorf("module %d: name is required", i+1))
			continue
		}
		if mod.ModuleTypeSlug == "" {
			errs = append(errs, fmt.Errorf("module %q: module_type is required", mod.Name))
		}
	}

	return wrap("device", d.Name, errs)
}

// Validate checks required fields of a Platform.
func (p *Platform) Validate() error {
	errs := requireFields(map[string]string{
		"name": p.Name,
		"slug": p.Slug,
	})
	errs = appendNonNil(errs, validateRename("slug", p.RenameFrom, p.Slug))
	return wrap("platform", p.Name, errs)
}

// Validate checks required fields of a TenantGroup.
func (g *TenantGroup) Validate() error {
	errs := requireFields(map[string]string{
		"name": g.Name,
		"slug": g.Slug,
	})
	errs = appendNonNil(errs, validateRename("slug", g.RenameFrom, g.Slug))
	return wrap("tenant group", g.Name, errs)
}

// Validate checks required fields of a CustomField.
func (c *CustomField) Validate() error {
	errs := requireFields(map[string]string{
		"name": c.Name,
		"type": c.Type,
	})
	if len(c.ObjectTypes) == 0 {
		errs = append(errs, errors.New("object_types must list at least one content type (e.g. virtualization.virtualmachine)"))
	}
	errs = appendNonNil(errs, validateRename("name", c.RenameFrom, c.Name))
	return wrap("custom field", c.Name, errs)
}

// Validate checks required fields of a Tenant.
func (t *Tenant) Validate() error {
	errs := requireFields(map[string]string{
		"name": t.Name,
		"slug": t.Slug,
	})
	errs = appendNonNil(errs, validateRename("slug", t.RenameFrom, t.Slug))
	return wrap("tenant", t.Name, errs)
}

// Validate checks required fields of a ClusterType.
func (c *ClusterType) Validate() error {
	errs := requireFields(map[string]string{
		"name": c.Name,
		"slug": c.Slug,
	})
	errs = appendNonNil(errs, validateRename("slug", c.RenameFrom, c.Slug))
	return wrap("cluster type", c.Name, errs)
}

// Validate checks required fields of a ClusterGroup.
func (c *ClusterGroup) Validate() error {
	errs := requireFields(map[string]string{
		"name": c.Name,
		"slug": c.Slug,
	})
	errs = appendNonNil(errs, validateRename("slug", c.RenameFrom, c.Slug))
	return wrap("cluster group", c.Name, errs)
}

// Validate checks required fields of a Cluster.
func (c *Cluster) Validate() error {
	errs := requireFields(map[string]string{
		"name": c.Name,
		"type": c.TypeSlug,
	})
	errs = appendNonNil(errs, validateRename("name", c.RenameFrom, c.Name))
	return wrap("cluster", c.Name, errs)
}

// Validate checks required fields and cross-field constraints of a VMConfig,
// including its nested interface configs. A VM must belong to a cluster or a
// site (NetBox allows non-clustered, site-scoped VMs); both may be set.
func (v *VMConfig) Validate() error {
	errs := requireFields(map[string]string{"name": v.Name})

	if v.Cluster == "" && v.SiteSlug == "" {
		errs = append(errs, errors.New("one of cluster or site is required"))
	}
	errs = appendNonNil(errs,
		validateChoice("status", v.Status, VMStatuses),
		validateRename("name", v.RenameFrom, v.Name),
		validateLength("name", v.Name, MaxDeviceNameLength),
	)

	// The Proxmox provisioning path was removed, so `provision:` no longer does
	// anything. Silently ignoring it would leave the author believing a VM is
	// still being built somewhere, so the key is rejected outright.
	if v.Provision != nil {
		errs = append(errs, errors.New(
			"provision: the Proxmox provisioning path (cmd/tfgen, terraform/) was removed and this key no longer does anything — delete it; see CHANGELOG.md"))
	}

	for i, iface := range v.Interfaces {
		if iface.Name == "" {
			errs = append(errs, fmt.Errorf("interface %d: name is required", i+1))
			continue
		}
		errs = append(errs, validateInterfaceAddresses(iface.Name, iface.IP, iface.IPs)...)
		if err := validateRename("name", iface.RenameFrom, iface.Name); err != nil {
			errs = append(errs, fmt.Errorf("interface %q: %w", iface.Name, err))
		}
	}

	return wrap("virtual machine", v.Name, errs)
}

// validateInterfaceAddresses checks the ip and ips of one interface.
func validateInterfaceAddresses(name string, ip *IPConfig, ips []IPConfig) []error {
	var errs []error
	if ip != nil && len(ips) > 0 {
		errs = append(errs, fmt.Errorf(
			"interface %q: set ip or ips, not both (move the address under ip into the ips list)", name))
	}
	if ip != nil && ip.Address == "" {
		errs = append(errs, fmt.Errorf("interface %q: ip.address is required", name))
	}
	for k, entry := range ips {
		if entry.Address == "" {
			errs = append(errs, fmt.Errorf("interface %q: ips entry %d: address is required", name, k+1))
		}
	}
	for _, addr := range interfaceAddresses(ip, ips) {
		for _, err := range appendNonNil(nil,
			validateChoice("status", addr.Status, IPAddressStatuses),
			validateChoice("role", addr.Role, IPAddressRoles),
		) {
			errs = append(errs, fmt.Errorf("interface %q: address %s: %w", name, addr.Address, err))
		}
	}
	return errs
}

// validateLink checks that a cable link definition names both ends, and that
// every patch panel on its path names a device and a port.
func validateLink(link *LinkConfig) error {
	if link == nil {
		return nil
	}
	if link.PeerDevice == "" {
		return errors.New("link.peer_device is required")
	}
	if link.PeerPort == "" {
		return errors.New("link.peer_port is required")
	}
	for i, hop := range link.Via {
		if hop.Device == "" || hop.Port == "" {
			return fmt.Errorf("link.via[%d] must name a patch panel and its front port (\"device:port\")", i+1)
		}
	}
	return nil
}

// validatePortLink is validateLink for a front or rear port, where a path
// through further panels makes no sense: a port's cable has exactly one peer.
func validatePortLink(link *LinkConfig) error {
	if err := validateLink(link); err != nil {
		return err
	}
	if link != nil && len(link.Via) > 0 {
		return errors.New("link.via is only for interfaces; a panel port's cable has one peer")
	}
	return nil
}

// wrap aggregates validation errors with the object kind and identifier.
func wrap(kind, name string, errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	if name == "" {
		name = "<unnamed>"
	}
	// Each problem keeps the object in front of it, so a list of them reads
	// line by line without losing which object a line is about.
	wrapped := make([]error, len(errs))
	for i, err := range errs {
		wrapped[i] = fmt.Errorf("%s %q: %w", kind, name, err)
	}
	return errors.Join(wrapped...)
}

// KindOf names a model the way its validation errors do ("device", "virtual
// machine", ...), so an error found before validation can say the same.
func KindOf(v Validator) string {
	switch v.(type) {
	case *Site:
		return "site"
	case *Rack:
		return "rack"
	case *Role:
		return "role"
	case *Tag:
		return "tag"
	case *VLAN:
		return "vlan"
	case *VLANGroup:
		return "vlan group"
	case *VRF:
		return "vrf"
	case *Prefix:
		return "prefix"
	case *IPAddress:
		return "IP address"
	case *ModuleType:
		return "module type"
	case *DeviceType:
		return "device type"
	case *DeviceConfig:
		return "device"
	case *Platform:
		return "platform"
	case *TenantGroup:
		return "tenant group"
	case *CustomField:
		return "custom field"
	case *Tenant:
		return "tenant"
	case *ClusterType:
		return "cluster type"
	case *ClusterGroup:
		return "cluster group"
	case *Cluster:
		return "cluster"
	case *VMConfig:
		return "virtual machine"
	}
	return "object"
}

// validateRename checks a declared rename_from against the identity it is meant
// to replace.
//
// The value must name what the object used to be called, so declaring the
// value it already has is always a mistake: it reads as "rename this to
// itself", does nothing, and usually means the field was filled in after the
// rename had already been applied instead of being deleted. Saying so at
// validation time is better than a silent no-op, because the user is expecting
// a rename to happen.
//
// field names the identifying attribute for this object type, so the message
// can say which one rename_from refers to — they differ per object (slug, name,
// model, prefix, vid).
func validateRename(field, renameFrom, current string) error {
	if renameFrom == "" {
		return nil
	}
	if renameFrom == current {
		return fmt.Errorf(
			"rename_from is the same as the current %s (%q); it must be the previous %s, or be removed",
			field, current, field)
	}
	return nil
}

// validateRenameVID checks a rename_from that carries a VLAN's previous VID.
// VLANs are identified by VID rather than by name, so the declaration is a
// number in string form and has to be a VID NetBox could have held.
func validateRenameVID(renameFrom string, current int) error {
	if renameFrom == "" {
		return nil
	}
	vid, err := strconv.Atoi(strings.TrimSpace(renameFrom))
	if err != nil {
		return fmt.Errorf(
			"rename_from must be the previous vid (a number), got %q; a VLAN is identified by its vid,"+
				" and correcting only its name needs no rename_from", renameFrom)
	}
	if vid < 1 || vid > 4094 {
		return fmt.Errorf("rename_from must be a vid between 1 and 4094, got %d", vid)
	}
	if vid == current {
		return fmt.Errorf("rename_from is the same as the current vid (%d); it must be the previous vid, or be removed", current)
	}
	return nil
}
