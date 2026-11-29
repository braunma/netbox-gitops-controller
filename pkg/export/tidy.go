// SPDX-License-Identifier: Apache-2.0

package export

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
)

// Tidy sorts the files an earlier export wrote — `imported*.yaml`, and the
// files under an `imported/` folder — into the layout an export writes now
// (see layout.go). It reads and moves YAML only; NetBox is not involved.
//
// The objects are moved as they are written: a comment on a line, the block
// `psu --write` or `rackpower --write` added, a field corrected by hand all
// stay. What changes is which file an object is in and, where a file's
// objects share a field, that it is stated once in `defaults`.

const tidyHeader = `# Sorted into the repository's layout by "netbox-gitops tidy", from the
# files an earlier export wrote.
`

const tidyNote = "# Moved here by \"netbox-gitops tidy\", from a file an earlier export wrote."

// TidyResult is what a tidy run would write.
type TidyResult struct {
	// Files are the files to write or add to, as an export's.
	Files []File
	// Sources are the files, relative to the data directory, whose objects
	// are all in Files and which are to be removed.
	Sources []string
	// Skipped are the export files left where they are, each with the reason.
	Skipped []string
}

// exportMark is in the header of every file an export wrote.
const exportMark = `from NetBox by "netbox-gitops export`

// IsExportFile reports whether a path, relative to the data directory, is
// named like a file an export wrote under the old naming. The name alone does
// not make it one: a hand-written imported-from-cmdb.yaml is named so too,
// which is why Tidy also asks for the export's header (see exportMark).
func IsExportFile(rel string) bool {
	rel = filepath.ToSlash(rel)
	ext := strings.ToLower(path.Ext(rel))
	if ext != ".yaml" && ext != ".yml" {
		return false
	}
	if strings.HasPrefix(path.Base(rel), "imported") {
		return true
	}
	for _, dir := range strings.Split(path.Dir(rel), "/") {
		if dir == "imported" {
			return true
		}
	}
	return false
}

// tidyKinds maps a folder under definitions/ to the kind it holds.
var tidyKinds = map[string]string{
	"extras": kindTag, "custom_fields": kindCustomField, "roles": kindRole, "platforms": kindPlatform,
	"tenant_groups": kindTenantGroup, "tenants": kindTenant, "sites": kindSite, "racks": kindRack,
	"rirs": kindRIR, "route_targets": kindRouteTarget, "vrfs": kindVRF, "vlan_groups": kindVLANGroup,
	"vlans": kindVLAN, "aggregates": kindAggregate, "prefixes": kindPrefix, "asns": kindASN,
	"ip_ranges": kindIPRange, "ip_addresses": kindIPAddress,
	"module_types": kindModuleType, "device_types": kindDeviceType,
	"virtualization/cluster_types":  kindClusterType,
	"virtualization/cluster_groups": kindClusterGroup,
	"virtualization/clusters":       kindCluster,
}

// perSite are the kinds kept in one file per site.
var perSite = map[string]bool{kindRack: true, kindVLANGroup: true, kindVLAN: true, kindPrefix: true}

// Tidy plans the move. declared is the data directory as loaded (with the
// export files in it); nothing is written. ignore are the loader's ignore
// patterns: a parked file is neither sorted nor sorted into, because either
// would change what the sync applies.
func Tidy(dataDir string, declared *loader.Dataset, ignore []string) (*TidyResult, error) {
	var sources []string
	for _, top := range []string{"definitions", "inventory"} {
		root := filepath.Join(dataDir, top)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) && p == root {
					return fs.SkipAll
				}
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(dataDir, p)
			if err != nil {
				return err
			}
			if IsExportFile(rel) {
				sources = append(sources, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(sources)

	skip := make(map[string]bool, len(sources))
	for _, s := range sources {
		skip[s] = true
	}
	e := &exporter{
		declared: indexDeclared(declared, false, dataDir, skip, ignore),
		files:    map[string]*pendingFile{},
		res:      &Result{Exported: map[string]int{}},
		header:   tidyHeader,
		note:     tidyNote,
	}
	// The roles of the devices of each type decide a device type's folder.
	roles := map[string]map[string]bool{}
	if declared != nil {
		for _, d := range declared.Devices {
			if roles[d.DeviceTypeSlug] == nil {
				roles[d.DeviceTypeSlug] = map[string]bool{}
			}
			roles[d.DeviceTypeSlug][d.RoleSlug] = true
		}
	}

	out := &TidyResult{}
	for _, src := range sources {
		if e.declared.parked(src) {
			out.Skipped = append(out.Skipped, fmt.Sprintf("%s: it matches an ignore pattern, so the sync does not apply it and sorting it would; left where it is", src))
			continue
		}
		moves, err := e.tidyFile(dataDir, src, roles)
		if err != nil {
			out.Skipped = append(out.Skipped, fmt.Sprintf("%s: %v", src, err))
			continue
		}
		for _, m := range moves {
			e.addNodes(m.path, m.kind, []*yaml.Node{m.entry})
		}
		out.Sources = append(out.Sources, src)
	}
	e.finish()
	out.Files = e.res.Files
	return out, nil
}

type tidyMove struct {
	path, kind string
	entry      *yaml.Node
}

// tidyFile decides where every object of one export file goes. A file is
// moved whole or not at all, so an error leaves it where it is.
func (e *exporter) tidyFile(dataDir, src string, roles map[string]map[string]bool) ([]tidyMove, error) {
	content, err := os.ReadFile(filepath.Join(dataDir, filepath.FromSlash(src))) // #nosec G304 -- a file found under the data directory
	if err != nil {
		return nil, err
	}
	if !strings.Contains(string(content), exportMark) {
		return nil, fmt.Errorf("it is named like an export file but does not carry the export's header, so it may be written by hand; left where it is")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, fmt.Errorf("it is not valid YAML, left where it is")
	}
	if len(doc.Content) == 0 {
		return nil, nil // nothing but comments: it declares nothing
	}
	items, defaults, err := loader.ItemNodes(src, doc.Content[0])
	if err != nil {
		return nil, fmt.Errorf("%s, left where it is", strings.TrimPrefix(err.Error(), src+": "))
	}
	if defaults != nil {
		return nil, fmt.Errorf("it has a defaults block, so it was arranged by hand; left where it is")
	}

	kind, folder, dir := tidyKind(src)
	if kind == "" {
		return nil, fmt.Errorf("its folder is not one an export writes into, left where it is")
	}
	var moves []tidyMove
	for i, item := range items {
		if item.Kind != yaml.MappingNode || len(item.Content) == 0 {
			return nil, fmt.Errorf("entry %d is not a mapping of fields, left where it is", i+1)
		}
		entry := cloneNode(item)
		// The export's own file header is not the first object's comment.
		for _, n := range []*yaml.Node{entry, entry.Content[0]} {
			if strings.Contains(n.HeadComment, "Exported from NetBox by") {
				n.HeadComment = ""
			}
		}
		// A flow mapping would end up as one long line under a block list.
		entry.Style &^= yaml.FlowStyle
		shortKeys(entry)

		field := func(key string) string {
			if v := mapValue(entry, key); v != nil && v.Kind == yaml.ScalarNode {
				return v.Value
			}
			return ""
		}
		var target string
		switch kind {
		case kindDevice:
			site, dt := field("site"), field("device_type")
			if site == "" || dt == "" {
				return nil, fmt.Errorf("entry %d (%s) has no site or no device_type, left where it is", i+1, entryName(entry))
			}
			target = path.Join(dir, fileName(site)+"-"+fileName(dt)+".yaml")
		case kindVM:
			// An export wrote one file per cluster already.
			target = path.Join("inventory/virtual", path.Base(src))
		case kindDeviceType:
			slug := field("slug")
			if slug == "" {
				return nil, fmt.Errorf("entry %d has no slug, left where it is", i+1)
			}
			target = path.Join(e.declared.deviceTypeDir(roles[slug]), fileName(slug)+".yaml")
		case kindModuleType:
			if target = e.declared.home(kindModuleType, ""); target == "" {
				target = path.Join("definitions/module_types", path.Base(src))
			}
		default:
			site := ""
			if perSite[kind] {
				site = field("site")
			}
			target = e.defsFile(kind, folder, site)
		}
		if IsExportFile(target) {
			return nil, fmt.Errorf("entry %d (%s) would go to %s, which is an export file itself; left where it is", i+1, entryName(entry), target)
		}
		if e.declared.parked(target) {
			return nil, fmt.Errorf("entry %d (%s) would go to %s, which matches an ignore pattern and would not be applied; left where it is", i+1, entryName(entry), target)
		}
		moves = append(moves, tidyMove{path: target, kind: kind, entry: entry})
	}
	return moves, nil
}

// tidyKind returns the kind an export file holds, the definitions folder it
// is in, and — for the inventory — the directory its objects stay in.
func tidyKind(src string) (kind, folder, dir string) {
	// The directory without the export's own `imported` folder.
	var parts []string
	for _, p := range strings.Split(path.Dir(src), "/") {
		if p != "imported" {
			parts = append(parts, p)
		}
	}
	dir = path.Join(parts...)
	switch {
	case strings.HasPrefix(dir+"/", "inventory/hardware/"):
		return kindDevice, "", dir
	case strings.HasPrefix(dir+"/", "inventory/virtual/"):
		return kindVM, "", dir
	case strings.HasPrefix(dir, "definitions/"):
		folder = strings.TrimPrefix(dir, "definitions/")
		if k, ok := tidyKinds[folder]; ok {
			return k, folder, dir
		}
		// A subfolder of a kind's folder (device_types/servers).
		if k, ok := tidyKinds[strings.SplitN(folder, "/", 2)[0]]; ok {
			return k, strings.SplitN(folder, "/", 2)[0], dir
		}
	}
	return "", "", ""
}
