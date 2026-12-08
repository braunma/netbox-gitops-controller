// SPDX-License-Identifier: Apache-2.0

package loader

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// Dataset is a whole data directory, loaded and model-validated: the
// definitions that declare what may be referenced, and the inventory that
// references it.
//
// Any field may be empty. A kind that is not declared at all means "this
// repository does not manage that kind", not "this repository is full of
// broken references" — the checkers rely on that distinction.
type Dataset struct {
	Sites      []*models.Site
	Racks      []*models.Rack
	Roles      []*models.Role
	VRFs       []*models.VRF
	VLANGroups []*models.VLANGroup
	VLANs      []*models.VLAN
	Prefixes   []*models.Prefix
	// IPAddresses are the addresses that sit on no interface (VIPs,
	// gateways, reservations), from definitions/ip_addresses.
	IPAddresses []*models.IPAddress
	// RIRs, Aggregates, ASNs, RouteTargets and IPRanges are the rest of
	// IPAM, each from its own folder under definitions/.
	RIRs          []*models.RIR
	Aggregates    []*models.Aggregate
	ASNs          []*models.ASN
	RouteTargets  []*models.RouteTarget
	IPRanges      []*models.IPRange
	DeviceTypes   []*models.DeviceType
	ModuleTypes   []*models.ModuleType
	Platforms     []*models.Platform
	TenantGroups  []*models.TenantGroup
	Tenants       []*models.Tenant
	ClusterTypes  []*models.ClusterType
	ClusterGroups []*models.ClusterGroup
	Clusters      []*models.Cluster
	Devices       []*models.DeviceConfig
	VMs           []*models.VMConfig
	// CustomFields are the custom field definitions this repository declares.
	// A device may set values into them, so a checker needs the set of names
	// that exist to tell a real field from a typo.
	CustomFields []*models.CustomField
	// Tags are the tag definitions, so a declared `tags:` entry can be told
	// apart from a typo.
	Tags      []*models.Tag
	Deletions []*models.Deletion // the entries of deletions.yaml (D13)
	// CablePaths lists every `link.via` path, expanded, one line per path
	// with every port along it. The cables themselves are already on the
	// devices; this is for the log and the checks.
	CablePaths []string
	// Origins says, for every loaded object (by its pointer), which file and
	// line declared it, so a check can point at the place to fix.
	Origins map[any]Origin
	// Derivations lists what DeriveDefaults filled in, one line each, so a
	// run can say what the YAML left to the rules.
	Derivations []string
}

// Origin is where an object was declared: the file (as the loader saw it)
// and the line its entry starts on.
type Origin struct {
	File string
	Line int
}

// DatasetOptions carries the paths that are resolved outside the loader, and
// which part of the directory to read.
type DatasetOptions struct {
	// DeviceTypeLibrary and ModuleTypeLibrary are the community-format library
	// roots. A root that does not exist is skipped, so the conventional path
	// can always be passed.
	DeviceTypeLibrary string
	ModuleTypeLibrary string
	// Phases limits the load to the folders the sync's selected phases read
	// (see Phases); the kinds of an unselected phase stay empty. Nil loads
	// everything, which is what every checker wants.
	Phases map[string]bool
}

// The sync's phases, as --only names them. Each kind of the data directory
// belongs to exactly one, so a sync restricted to some phases can read, and
// be stopped by, only the files those phases apply.
const (
	PhaseFoundation     = "foundation"
	PhaseNetwork        = "network"
	PhaseDeviceTypes    = "device-types"
	PhaseDevices        = "devices"
	PhaseVirtualization = "virtualization"
)

// phaseRacks is the foundation phase for the racks: the devices phase reads
// them too (see readBy).
const phaseRacks = "racks"

// readBy names, per kind loaded for a phase, the other phase that reads it
// and so loads it as well when only that one is selected. The devices phase
// places a device by its rack's YAML slug, takes a port's type from its device
// or module type, and expands a cable path through a panel from the panel's
// type; with `--only devices` those used to be missing although they exist in
// NetBox, and the run failed on every path or dropped every rack position.
var readBy = map[string]string{
	PhaseDeviceTypes: PhaseDevices,
	phaseRacks:       PhaseDevices,
}

// ownPhase maps a load named by something other than its phase to the phase.
var ownPhase = map[string]string{phaseRacks: PhaseFoundation}

// Phases lists the sync's phases in the order they run.
var Phases = []string{PhaseFoundation, PhaseNetwork, PhaseDeviceTypes, PhaseDevices, PhaseVirtualization}

// LoadDataset reads every definition and inventory folder of a data directory
// through the typed loader, which model-validates each object as it goes.
// Missing folders are skipped, so a partial layout loads fine.
//
// The device and module types are merged with their community-format libraries
// exactly as the reconciler merges them, so a reference to a vendored type
// resolves against the same set the sync will see.
func (dl *DataLoader) LoadDataset(opts DatasetOptions) (Dataset, error) {
	var ds Dataset

	// Every kind is loaded even after one fails, so a single run reports the
	// problems of all of them. Each load names its phase, so a sync that
	// runs only some phases reads only their files.
	var errs []error
	load := func(phase string, fn func() error) {
		if opts.Phases != nil && !opts.Phases[phase] && !opts.Phases[readBy[phase]] && !opts.Phases[ownPhase[phase]] {
			return
		}
		if e := fn(); e != nil {
			errs = append(errs, e)
		}
	}

	// In the order the foundation phase applies them.
	load(PhaseFoundation, func() (e error) { ds.Tags, e = dl.LoadTags("definitions/extras"); return })
	load(PhaseFoundation, func() (e error) { ds.Roles, e = dl.LoadRoles("definitions/roles"); return })
	load(PhaseFoundation, func() (e error) { ds.CustomFields, e = dl.LoadCustomFields("definitions/custom_fields"); return })
	load(PhaseFoundation, func() (e error) { ds.Platforms, e = dl.LoadPlatforms("definitions/platforms"); return })
	load(PhaseFoundation, func() (e error) { ds.TenantGroups, e = dl.LoadTenantGroups("definitions/tenant_groups"); return })
	load(PhaseFoundation, func() (e error) { ds.Tenants, e = dl.LoadTenants("definitions/tenants"); return })
	load(PhaseFoundation, func() (e error) { ds.Sites, e = dl.LoadSites("definitions/sites"); return })
	load(phaseRacks, func() (e error) { ds.Racks, e = dl.LoadRacks("definitions/racks"); return })

	load(PhaseNetwork, func() (e error) { ds.VRFs, e = dl.LoadVRFs("definitions/vrfs"); return })
	load(PhaseNetwork, func() (e error) { ds.VLANGroups, e = dl.LoadVLANGroups("definitions/vlan_groups"); return })
	load(PhaseNetwork, func() (e error) { ds.VLANs, e = dl.LoadVLANs("definitions/vlans"); return })
	load(PhaseNetwork, func() (e error) { ds.Prefixes, e = dl.LoadPrefixes("definitions/prefixes"); return })
	load(PhaseNetwork, func() (e error) { ds.IPAddresses, e = dl.LoadIPAddresses(IPAddressFolder); return })
	load(PhaseNetwork, func() (e error) { ds.RIRs, e = loadDefinitions[*models.RIR](dl, "definitions/rirs"); return })
	load(PhaseNetwork, func() (e error) {
		ds.Aggregates, e = loadDefinitions[*models.Aggregate](dl, "definitions/aggregates")
		return
	})
	load(PhaseNetwork, func() (e error) { ds.ASNs, e = loadDefinitions[*models.ASN](dl, "definitions/asns"); return })
	load(PhaseNetwork, func() (e error) {
		ds.RouteTargets, e = loadDefinitions[*models.RouteTarget](dl, "definitions/route_targets")
		return
	})
	load(PhaseNetwork, func() (e error) {
		ds.IPRanges, e = loadDefinitions[*models.IPRange](dl, "definitions/ip_ranges")
		return
	})

	var nativeModuleTypes, libraryModuleTypes []*models.ModuleType
	load(PhaseDeviceTypes, func() (e error) { nativeModuleTypes, e = dl.LoadModuleTypes("definitions/module_types"); return })
	load(PhaseDeviceTypes, func() (e error) { libraryModuleTypes, e = dl.LoadModuleTypeLibrary(opts.ModuleTypeLibrary); return })

	var nativeDeviceTypes, libraryDeviceTypes []*models.DeviceType
	load(PhaseDeviceTypes, func() (e error) { nativeDeviceTypes, e = dl.LoadDeviceTypes("definitions/device_types"); return })
	load(PhaseDeviceTypes, func() (e error) { libraryDeviceTypes, e = dl.LoadDeviceTypeLibrary(opts.DeviceTypeLibrary); return })

	// The reconciler's device folders, named explicitly so VM definitions are
	// not mis-parsed as devices by a recursive scan.
	var devices []*models.DeviceConfig
	for _, folder := range DeviceFolders {
		load(PhaseDevices, func() error {
			found, e := dl.LoadDevices(folder)
			devices = append(devices, found...)
			return e
		})
	}

	load(PhaseDevices, dl.retiredDeviceFolder)

	load(PhaseVirtualization, func() (e error) {
		ds.ClusterTypes, e = dl.LoadClusterTypes("definitions/virtualization/cluster_types")
		return
	})
	load(PhaseVirtualization, func() (e error) {
		ds.ClusterGroups, e = dl.LoadClusterGroups("definitions/virtualization/cluster_groups")
		return
	})
	load(PhaseVirtualization, func() (e error) { ds.Clusters, e = dl.LoadClusters("definitions/virtualization/clusters"); return })
	for _, folder := range VMFolders {
		load(PhaseVirtualization, func() error {
			found, e := dl.LoadVMs(folder)
			ds.VMs = append(ds.VMs, found...)
			return e
		})
	}

	// deletions.yaml, at the root, lists what a merge request deletes (D13).
	if list, e := declaredFromFile[*models.Deletion](filepath.Join(dl.basePath, "deletions.yaml"), false); !errors.Is(e, fs.ErrNotExist) {
		errs = append(errs, e)
		listed := map[string]string{}
		for _, d := range list {
			id := fmt.Sprintf("%s ID %d", d.Object.Kind, d.Object.ID)
			if first, twice := listed[id]; twice {
				// The prune finds an entry by kind and ID: of two, one would
				// never be compared.
				errs = append(errs, fmt.Errorf("deletions.yaml lists %s twice (as %s and as %s); remove one", id, first, d.Object.Key))
			}
			listed[id] = d.Object.Key
			ds.Deletions = append(ds.Deletions, d.Object)
		}
	}

	if err := errors.Join(errs...); err != nil {
		return Dataset{}, err
	}

	ds.ModuleTypes = MergeModuleTypes(nativeModuleTypes, libraryModuleTypes, dl.logger)
	ds.DeviceTypes = MergeDeviceTypes(nativeDeviceTypes, libraryDeviceTypes, dl.logger)
	ds.Devices = devices
	ds.Origins = dl.origins

	// Paths through patch panels become their cables here, once everything
	// they refer to (the panels, their device types) is loaded.
	paths, err := ExpandCablePaths(&ds)
	if err != nil {
		return Dataset{}, err
	}
	ds.CablePaths = paths
	for _, p := range paths {
		dl.logger.Debug("Cable path: %s", p)
	}

	// What the YAML leaves out and another object determines is filled in
	// here, and said out loud: validate prints every line, a sync prints
	// them with --verbose.
	derived, err := DeriveDefaults(&ds)
	if err != nil {
		return Dataset{}, err
	}
	ds.Derivations = derived
	for _, line := range derived {
		dl.logger.Debug("%s", line)
	}
	return ds, nil
}

// RetiredDeviceFolder held the server skeletons of the removed `ingest`
// command and was loaded as a device folder. It no longer is.
const RetiredDeviceFolder = "inventory/discovered/hardware"

// retiredDeviceFolder fails the load while RetiredDeviceFolder still holds a
// file that is not parked. Its devices were declared before and are not any
// more; loading on in silence would let a --prune sync delete them from
// NetBox. A parked file there (a skeleton nobody finished) declares nothing
// the sync ever applied, and is left alone.
func (dl *DataLoader) retiredDeviceFolder() error {
	root := filepath.Join(dl.basePath, RetiredDeviceFolder)
	var left []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && p == root {
				return fs.SkipAll
			}
			return err
		}
		ext := strings.ToLower(filepath.Ext(p))
		if d.IsDir() || (ext != ".yaml" && ext != ".yml") {
			return nil
		}
		for _, pattern := range append(append([]string{}, DefaultIgnorePatterns...), dl.ignorePatterns...) {
			if ok, err := filepath.Match(pattern, filepath.Base(p)); err == nil && ok {
				return nil
			}
		}
		left = append(left, p)
		return nil
	})
	if err != nil {
		return err
	}
	if len(left) == 0 {
		return nil
	}
	sort.Strings(left)
	return fmt.Errorf("%s is no longer loaded, and it still holds %d file(s) (%s): move the devices into inventory/hardware/, or a --prune sync would delete them from NetBox",
		RetiredDeviceFolder, len(left), strings.Join(left, ", "))
}
