// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/discovery"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// psuBayPattern is the name of a PSU module bay: "PSU-1", "PSU-2", ... as in
// the community library's Dell device types. The number is the slot the BMC
// reports the supply in.
var psuBayPattern = regexp.MustCompile(`^PSU-(\d+)$`)

// dellPartCore reduces a Dell part number to its five-character core, which is
// what a PSU's part number and a library module type's model have in common:
// the BMC reports "07DWXYA02" (a leading zero, the part, a revision), the
// library names the file "7DWXY" or "0CMPGMA03". Anything that is not shaped
// like a Dell part number gives "".
func dellPartCore(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	p := b.String()
	switch {
	case len(p) == 9 && p[0] == '0' && p[6] == 'A' && isDigit(p[7]) && isDigit(p[8]):
		return p[1:6]
	case len(p) == 6 && p[0] == '0':
		return p[1:]
	case len(p) == 5:
		return p
	}
	return ""
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// psuCatalog finds the module type for a reported PSU among the module types
// this repository declares, by Dell part number.
type psuCatalog struct {
	// byCore maps a part core to the module types carrying it, an exact
	// part-number match first.
	byCore map[string][]*models.ModuleType
	// byRef maps every name a device may use for a module type to it.
	byRef map[string]*models.ModuleType
}

func newPSUCatalog(types []*models.ModuleType) *psuCatalog {
	c := &psuCatalog{byCore: map[string][]*models.ModuleType{}, byRef: map[string]*models.ModuleType{}}
	for _, mt := range types {
		c.byRef[mt.Slug] = mt
		c.byRef[mt.Model] = mt
		c.byRef[utils.Slugify(mt.Manufacturer)+"/"+mt.Slug] = mt
		if utils.Slugify(mt.Manufacturer) != "dell" {
			continue
		}
		seen := map[string]bool{}
		for _, s := range []string{mt.Model, mt.PartNumber} {
			if core := dellPartCore(s); core != "" && !seen[core] {
				seen[core] = true
				c.byCore[core] = append(c.byCore[core], mt)
			}
		}
	}
	return c
}

// match returns the module types for a reported part number: the one whose
// model or part number is that exact part first, then other revisions.
func (c *psuCatalog) match(part string) []*models.ModuleType {
	core := dellPartCore(part)
	if core == "" {
		return nil
	}
	candidates := c.byCore[core]
	exact := strings.ToUpper(part)
	out := make([]*models.ModuleType, 0, len(candidates))
	for _, mt := range candidates {
		if strings.EqualFold(mt.Model, exact) || strings.EqualFold(mt.PartNumber, exact) {
			out = append([]*models.ModuleType{mt}, out...)
		} else {
			out = append(out, mt)
		}
	}
	return out
}

// sameDellPart reports whether a module type is the part the BMC reported.
// ok is false when the module type carries no Dell part number to compare.
func sameDellPart(mt *models.ModuleType, part string) (same, ok bool) {
	want := dellPartCore(part)
	if want == "" {
		return false, false
	}
	for _, s := range []string{mt.Model, mt.PartNumber} {
		if core := dellPartCore(s); core != "" {
			ok = true
			if core == want {
				return true, true
			}
		}
	}
	return false, ok
}

// psuBays returns the device type's PSU module bays by slot number.
func psuBays(dt *models.DeviceType) map[int]string {
	if dt == nil {
		return nil
	}
	bays := map[int]string{}
	for _, b := range dt.ModuleBays {
		if m := psuBayPattern.FindStringSubmatch(b.Name); m != nil {
			n, _ := strconv.Atoi(m[1])
			bays[n] = b.Name
		}
	}
	return bays
}

// psuFinding is one line of the PSU report.
type psuFinding struct {
	warning bool
	text    string
}

// reportPSUs compares the PSUs a BMC reported with the PSU modules the YAML
// installs in the device type's PSU-<n> bays. It changes nothing: which PSU a
// server holds is the YAML's to say, so a scan only says what it found.
//
//   - a bay with a PSU and no module declared gets a suggested modules: line,
//     naming the module type when this repository has one for that part;
//   - a declared module whose part differs from the reported one is a
//     mismatch, and so is a module in a bay the BMC reports empty.
//
// A device type without PSU-<n> bays is not looked at: its PSUs are power
// ports of the type itself, and there is nothing to declare.
func reportPSUs(dev *models.DeviceConfig, dt *models.DeviceType, psus []discovery.PowerSupply, catalog *psuCatalog) []psuFinding {
	bays := psuBays(dt)
	if len(bays) == 0 || len(psus) == 0 {
		return nil
	}
	declared := map[string]models.ModuleConfig{}
	for _, m := range dev.Modules {
		declared[m.Name] = m
	}

	var findings []psuFinding
	var suggest []string
	for _, psu := range psus {
		bay, ok := bays[psu.Slot]
		if !ok {
			if psu.Present {
				findings = append(findings, psuFinding{true, fmt.Sprintf(
					"the BMC reports a PSU in slot %d, but device type %s has no bay PSU-%d", psu.Slot, dev.DeviceTypeSlug, psu.Slot)})
			}
			continue
		}
		mod, isDeclared := declared[bay]
		switch {
		case !psu.Present && isDeclared:
			findings = append(findings, psuFinding{true, fmt.Sprintf(
				"%s MISMATCH — the YAML installs %s, the BMC reports the bay empty", bay, mod.ModuleTypeSlug)})
		case !psu.Present:
		case isDeclared:
			mt := catalog.byRef[mod.ModuleTypeSlug]
			if mt == nil {
				continue // an unknown module type is yamlcheck's to report
			}
			if same, comparable := sameDellPart(mt, psu.PartNumber); comparable && !same {
				findings = append(findings, psuFinding{true, fmt.Sprintf(
					"%s MISMATCH — the YAML installs %s, the BMC reports part %s (%s). Nothing was changed; correct the YAML or check the machine.",
					bay, mod.ModuleTypeSlug, psu.PartNumber, psu.Model)})
			}
		default:
			suggest = append(suggest, suggestPSU(bay, psu, catalog))
		}
	}
	if len(suggest) > 0 {
		findings = append(findings, psuFinding{false, fmt.Sprintf(
			"the BMC reports PSUs the YAML does not install. Add to the device's modules:\n%s", strings.Join(suggest, "\n"))})
	}
	return findings
}

// suggestPSU renders one modules: entry for a PSU nobody declared.
func suggestPSU(bay string, psu discovery.PowerSupply, catalog *psuCatalog) string {
	desc := psu.PartNumber
	if psu.Model != "" {
		desc += ", " + psu.Model
	}
	serial := ""
	if psu.Serial != "" {
		serial = fmt.Sprintf(", serial: %q", psu.Serial)
	}
	matches := catalog.match(psu.PartNumber)
	if len(matches) == 0 {
		core := dellPartCore(psu.PartNumber)
		hint := "no module type for it in this repository"
		if core != "" {
			hint += fmt.Sprintf("; copy the file for %s from devicetype-library module-types/Dell/ into definitions/module_type_library/Dell/", core)
		}
		return fmt.Sprintf("    - { name: %q, module_type: \"TODO\"%s } # %s — %s", bay, serial, desc, hint)
	}
	line := fmt.Sprintf("    - { name: %q, module_type: %q%s } # %s", bay, matches[0].Model, serial, desc)
	if len(matches) > 1 {
		others := make([]string, 0, len(matches)-1)
		for _, mt := range matches[1:] {
			others = append(others, mt.Model)
		}
		line += " (other revisions: " + strings.Join(others, ", ") + ")"
	}
	return line
}
