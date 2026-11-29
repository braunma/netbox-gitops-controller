// SPDX-License-Identifier: Apache-2.0

package loader

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// A reference library is a clone of the community device type library that is
// only looked things up in. Nothing in it reaches NetBox: it is not part of
// the dataset, unlike the roots LoadDeviceTypeLibrary and
// LoadModuleTypeLibrary read. It is where a hand-written device type finds
// what the library knows about the same hardware (its PSU bays), and where a
// module type the repository lacks is copied from.

// LibraryDeviceType is one device type of a reference library and the file it
// comes from.
type LibraryDeviceType struct {
	Path string
	*models.DeviceType
}

// LibraryModuleType is one module type of a reference library and the file it
// comes from.
type LibraryModuleType struct {
	Path string
	*models.ModuleType
}

// ReferenceLibrary is what was read from a clone of the community library.
type ReferenceLibrary struct {
	// Root is the clone: the directory holding device-types/ and
	// module-types/.
	Root        string
	DeviceTypes []LibraryDeviceType
	ModuleTypes []LibraryModuleType
	// Unreadable lists the files that did not parse. A reference is read
	// leniently: one file the library got wrong does not hide the rest.
	Unreadable []string
}

// LoadReferenceLibrary reads the manufacturers of a library clone that wanted
// accepts, by the name of their directory ("Dell"). A full clone holds
// thousands of files; only the manufacturers in use are worth reading.
func LoadReferenceLibrary(root string, wanted func(manufacturer string) bool) (*ReferenceLibrary, error) {
	deviceRoot := filepath.Join(root, "device-types")
	moduleRoot := filepath.Join(root, "module-types")
	if !isDir(deviceRoot) && !isDir(moduleRoot) {
		return nil, fmt.Errorf("%s is not a clone of the device type library: it has neither device-types/ nor module-types/", root)
	}

	dl := NewDataLoader(root, utils.NewDiscardLogger())
	lib := &ReferenceLibrary{Root: root}

	for _, dir := range manufacturerDirs(deviceRoot, wanted) {
		files, err := dl.findYAMLFiles(dir)
		if err != nil {
			return nil, fmt.Errorf("failed to find YAML files in %s: %w", dir, err)
		}
		for _, path := range files {
			parsed, err := dl.loadDeviceTypeLibraryFile(path)
			if err != nil {
				lib.Unreadable = append(lib.Unreadable, path)
				continue
			}
			for _, dt := range parsed {
				lib.DeviceTypes = append(lib.DeviceTypes, LibraryDeviceType{Path: path, DeviceType: dt})
			}
		}
	}
	for _, dir := range manufacturerDirs(moduleRoot, wanted) {
		files, err := dl.findYAMLFiles(dir)
		if err != nil {
			return nil, fmt.Errorf("failed to find YAML files in %s: %w", dir, err)
		}
		for _, path := range files {
			parsed, err := dl.loadModuleTypeLibraryFile(path)
			if err != nil {
				lib.Unreadable = append(lib.Unreadable, path)
				continue
			}
			for _, mt := range parsed {
				lib.ModuleTypes = append(lib.ModuleTypes, LibraryModuleType{Path: path, ModuleType: mt})
			}
		}
	}
	return lib, nil
}

// manufacturerDirs returns the wanted manufacturer directories under root,
// sorted. A root that does not exist has none.
func manufacturerDirs(root string, wanted func(string) bool) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() && wanted(e.Name()) {
			dirs = append(dirs, filepath.Join(root, e.Name()))
		}
	}
	sort.Strings(dirs)
	return dirs
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
