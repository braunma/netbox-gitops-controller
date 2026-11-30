// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// powerDefaultsFile is where the power defaults live, below the data
// directory.
const powerDefaultsFile = "definitions/power_defaults.yaml"

// powerDefaults is what `psu`, `rackpower` and `scan` know about hardware
// beyond the YAML and the community library: PSUs the library lacks, the
// usual PSU of a server line, how many PSUs a model has, and the older names
// the library files hardware under. It is data in the repository, read from
// powerDefaultsFile; nothing about a particular model is in the code. Without
// the file every list is empty, and only the YAML and the library are used.
type powerDefaults struct {
	// PSUs are module types for PSUs the library has none for, each with
	// the hardware it ships in. `psu --write` declares one in the data
	// directory when a device installs it, and proposes it for a type it
	// ships in that installs no PSU yet.
	PSUs []defaultPSU `yaml:"psus"`
	// UsualPSUs name the PSU most models of a line ship with, by the start
	// of the model name. The module type must be in the repository or the
	// library.
	UsualPSUs []usualPSU `yaml:"usual_psus"`
	// PSUCounts is the number of PSU bays proposed for a model the library
	// has nothing on, by model name or device type slug, where it is not the
	// usual two.
	PSUCounts map[string]int `yaml:"psu_counts"`
	// ModelAliases rewrite the words of a model name before it is compared
	// with the library's: an older product name to the current one
	// ("isilon": "powerscale"), or a word to drop ("chassis": "").
	ModelAliases map[string]string `yaml:"model_aliases"`
}

// defaultPSU is a PSU module type and the hardware it ships in.
type defaultPSU struct {
	models.ModuleType `yaml:",inline"`
	// ShipsIn are the device types it ships in, by model name or slug.
	ShipsIn []string `yaml:"ships_in"`
}

// usualPSU is the PSU of a server line.
type usualPSU struct {
	ModelPrefix string `yaml:"model_prefix"`
	ModuleType  string `yaml:"module_type"`
}

// defaults is the file of this run; loadPowerDefaults sets it. Its zero
// value knows nothing, which is what a data directory without the file gets.
var defaults powerDefaults

// loadPowerDefaults reads the data directory's power defaults into defaults.
// A missing file is no error: there are no defaults.
func loadPowerDefaults(dataDir string) error {
	defaults = powerDefaults{}
	path := filepath.Join(dataDir, powerDefaultsFile)
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	d, err := parsePowerDefaults(content)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	defaults = d
	return nil
}

// parsePowerDefaults decodes and checks a power defaults file. Unknown keys
// are errors: a misspelt key would otherwise be a default that silently
// does nothing.
func parsePowerDefaults(content []byte) (powerDefaults, error) {
	var d powerDefaults
	dec := yaml.NewDecoder(bytes.NewReader(content))
	dec.KnownFields(true)
	if err := dec.Decode(&d); err != nil && !errors.Is(err, io.EOF) {
		return powerDefaults{}, err
	}
	var errs []error
	for i, p := range d.PSUs {
		switch {
		case p.Model == "":
			errs = append(errs, fmt.Errorf("psus[%d]: model is required", i))
		case p.Manufacturer == "":
			errs = append(errs, fmt.Errorf("psus[%d] %s: manufacturer is required", i, p.Model))
		case len(p.PowerPorts) == 0:
			errs = append(errs, fmt.Errorf("psus[%d] %s: a PSU needs power_ports", i, p.Model))
		}
		for _, port := range p.PowerPorts {
			if port.MaximumDraw > 0 && port.AllocatedDraw > port.MaximumDraw {
				errs = append(errs, fmt.Errorf("psus[%d] %s: allocated_draw %d exceeds maximum_draw %d", i, p.Model, port.AllocatedDraw, port.MaximumDraw))
			}
		}
	}
	for i, u := range d.UsualPSUs {
		if u.ModelPrefix == "" || u.ModuleType == "" {
			errs = append(errs, fmt.Errorf("usual_psus[%d]: model_prefix and module_type are required", i))
		}
	}
	for model, n := range d.PSUCounts {
		if n < 1 {
			errs = append(errs, fmt.Errorf("psu_counts %q: %d is not a number of PSUs", model, n))
		}
	}
	return d, errors.Join(errs...)
}

// sameModel reports whether name, a model name or slug from the defaults,
// names the device type: its slug, its model, or its model under the
// aliases.
func sameModel(name string, dt *models.DeviceType) bool {
	if name == dt.Slug {
		return true
	}
	if squash(name) == squash(dt.Model) {
		return true
	}
	core := modelCore(name)
	return core != "" && core == modelCore(dt.Model)
}

// knownPSUFor returns the PSU the defaults say a device type ships with, nil
// when they name none.
func knownPSUFor(dt *models.DeviceType) *models.ModuleType {
	for i := range defaults.PSUs {
		p := &defaults.PSUs[i]
		if !sameMaker(p.Manufacturer, dt.Manufacturer) {
			continue
		}
		for _, name := range p.ShipsIn {
			if sameModel(name, dt) {
				return &p.ModuleType
			}
		}
	}
	return nil
}

// knownPSU returns the PSU of the defaults of that model name, nil when
// there is none.
func knownPSU(model string) *models.ModuleType {
	for i := range defaults.PSUs {
		if strings.EqualFold(defaults.PSUs[i].Model, model) {
			return &defaults.PSUs[i].ModuleType
		}
	}
	return nil
}

// psuCountFor is the number of PSU bays the defaults give a device type, 0
// when they give none.
func psuCountFor(dt *models.DeviceType) int {
	names := make([]string, 0, len(defaults.PSUCounts))
	for name := range defaults.PSUCounts {
		names = append(names, name)
	}
	sort.Strings(names) // the first match by name, so a run is repeatable
	for _, name := range names {
		if sameModel(name, dt) {
			return defaults.PSUCounts[name]
		}
	}
	return 0
}

// usualPSUFor is the module type the defaults name for a device type's
// line, "" when they name none.
func usualPSUFor(dt *models.DeviceType) string {
	model := squash(dt.Model)
	for _, u := range defaults.UsualPSUs {
		if strings.HasPrefix(model, squash(u.ModelPrefix)) {
			return u.ModuleType
		}
	}
	return ""
}

// modelCore is a model name with the aliases of the defaults applied, word
// by word, squashed.
func modelCore(model string) string {
	var b strings.Builder
	for _, w := range strings.Fields(strings.ToLower(model)) {
		key := squash(w)
		for alias, to := range defaults.ModelAliases {
			if squash(alias) == key {
				key = squash(to)
				break
			}
		}
		b.WriteString(key)
	}
	return b.String()
}
