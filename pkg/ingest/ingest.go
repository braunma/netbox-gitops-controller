// SPDX-License-Identifier: Apache-2.0

package ingest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/discovery"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
)

// Options configures one ingest run.
type Options struct {
	// DataDir is the repository's data directory; every path in a Plan is
	// relative to the process, already joined with it.
	DataDir string
	// CustomFieldPrefix is the prefix of the custom fields ingest owns.
	// Everything outside it belongs to somebody else and is never touched.
	CustomFieldPrefix string
	// Conflicts, when set, tracks writes across the snapshots of one run so a
	// later source rewriting an earlier source's value is reported rather than
	// silently winning. Configuration order stays the precedence; the tracker
	// only makes the override visible. Nil means no tracking, which is right
	// for a run that processes a single snapshot.
	Conflicts *ConflictTracker
}

// prefix returns the configured custom field prefix, or the default.
func (o Options) prefix() string {
	if o.CustomFieldPrefix == "" {
		return DefaultCustomFieldPrefix
	}
	return o.CustomFieldPrefix
}

// Action says what a Plan would do to one file.
type Action string

const (
	// ActionUpdate rewrites facts inside a file somebody else wrote.
	ActionUpdate Action = "update"
	// ActionCreate writes a file that does not exist yet.
	ActionCreate Action = "create"
	// ActionDelete removes a generated file whose every object is now declared
	// in a file somebody wrote. It is the only way a file is ever removed, and
	// it never loses an object: each one is declared elsewhere by definition.
	ActionDelete Action = "delete"
)

// Change is one file the run would write.
type Change struct {
	Action Action `json:"action"`
	// Path is relative to the repository root, as it would appear in a commit.
	Path string `json:"path"`
	// Objects names the objects whose facts changed, for the summary.
	Objects []string `json:"objects,omitempty"`
	// Keys lists the YAML keys written, so a reviewer can see at a glance that
	// nothing outside the whitelist moved.
	Keys []string `json:"keys,omitempty"`
	// Before and After are the whole file; Diff renders them.
	Before string `json:"-"`
	After  string `json:"-"`
}

// Summary counts what a run found, in the shape of the sync's plan line.
type Summary struct {
	// FactsUpdated counts declared objects whose facts changed.
	FactsUpdated int `json:"facts_updated"`
	// NewVMs counts discovered VMs written into a generated file.
	NewVMs int `json:"new_vms"`
	// ParkedDevices counts scanned machines written as parked skeletons.
	ParkedDevices int `json:"parked_devices"`
	// Adopted counts objects taken out of a generated file because a
	// hand-managed file now declares them.
	Adopted int `json:"adopted"`
	// Unchanged counts discovered objects that already read the way the scan
	// found them.
	Unchanged int `json:"unchanged"`
	// DNSNamesUnmatched counts addresses a DNS source names that no file in
	// this repository declares. Nothing is written for them.
	DNSNamesUnmatched int `json:"dns_names_unmatched"`
	// DNSNamesSkipped counts declared addresses a DNS source names that were
	// left alone: several names and no PTR to choose, an address declared
	// twice, an ip that comes from defaults. Plan.DNSSkipped says why.
	DNSNamesSkipped int `json:"dns_names_skipped"`
	// CrossSourceConflicts counts keys an earlier source of the same run had
	// already written with a different value. The later source's value is the
	// one in the file.
	CrossSourceConflicts int `json:"cross_source_conflicts"`
}

// HasChanges reports whether the repository would change.
func (s Summary) HasChanges() bool {
	return s.FactsUpdated > 0 || s.NewVMs > 0 || s.ParkedDevices > 0 || s.Adopted > 0
}

// Plan is what a run would do. Nothing has been written when it is returned.
type Plan struct {
	Summary Summary  `json:"summary"`
	Changes []Change `json:"changes"`
	// Parked lists the skeleton files the run would write, so the summary can
	// name them: a file nobody notices is a file nobody finishes.
	Parked []string `json:"parked,omitempty"`
	// DNSUnmatched lists the addresses counted in Summary.DNSNamesUnmatched,
	// each with the names DNS gives it.
	DNSUnmatched []string `json:"dns_unmatched,omitempty"`
	// DNSSkipped lists the addresses counted in Summary.DNSNamesSkipped, each
	// with the reason.
	DNSSkipped []string `json:"dns_skipped,omitempty"`
	// Conflicts lists the keys this snapshot rewrote after an earlier snapshot
	// of the same run wrote a different value to them (Options.Conflicts).
	Conflicts []Conflict `json:"conflicts,omitempty"`
}

// BuildPlan resolves a snapshot against the declared inventory and works out
// the file changes it implies. It reads files and writes none.
func BuildPlan(snap *discovery.Snapshot, inv loader.Inventory, opts Options) (*Plan, error) {
	matches, err := Match(snap, inv)
	if err != nil {
		return nil, err
	}

	prefix := opts.prefix()
	plan := &Plan{}

	// Edits are grouped by file so a file with several changed objects is
	// rewritten once and reviewed as one diff.
	editsByFile := map[string][]objectEdit{}
	var unchanged int

	for _, m := range matches.Devices {
		if m.Declared == nil {
			continue
		}
		edit, changed := deviceEdit(m, prefix)
		if !changed {
			unchanged++
			continue
		}
		editsByFile[m.Declared.Prov.File] = append(editsByFile[m.Declared.Prov.File], edit)
	}

	for _, m := range matches.VMs {
		if m.Declared == nil {
			continue
		}
		edit, changed := vmEdit(m)
		if !changed {
			unchanged++
			continue
		}
		editsByFile[m.Declared.Prov.File] = append(editsByFile[m.Declared.Prov.File], edit)
	}

	// DNS names are facts about addresses, matched by address rather than by
	// machine, and land in the same per-file edits as everything else.
	dns := planDNSNames(snap.DNSRecords, inv)
	for _, edit := range dns.edits {
		editsByFile[edit.Prov.File] = mergeEdit(editsByFile[edit.Prov.File], edit)
	}
	unchanged += dns.unchanged
	plan.DNSUnmatched, plan.DNSSkipped = dns.unmatched, dns.skipped
	plan.Summary.DNSNamesUnmatched, plan.Summary.DNSNamesSkipped = len(dns.unmatched), len(dns.skipped)

	// Cross-source bookkeeping happens on the planned edits, before any of
	// them can be abandoned: a value another source disagrees with is worth
	// reporting even when the file it lives in refuses the rewrite.
	if opts.Conflicts != nil {
		plan.Conflicts = opts.Conflicts.observeEdits(snap.Source, editsByFile)
		plan.Summary.CrossSourceConflicts = len(plan.Conflicts)
	}

	updates, updatedObjects, err := planUpdates(editsByFile)
	if err != nil {
		return nil, err
	}
	plan.Changes = append(plan.Changes, updates...)
	plan.Summary.FactsUpdated = updatedObjects

	// An object a hand-managed file has adopted is taken out of the generated
	// file that used to declare it, so the repository stops describing it
	// twice. A file being rewritten for its facts in this same run cannot also
	// be rewritten for a removal, so that combination is refused rather than
	// half-applied.
	adopted, adoptedCount, err := planSupersededRemovals(matches.Superseded, editsByFile)
	if err != nil {
		return nil, err
	}
	plan.Changes = append(plan.Changes, adopted...)
	plan.Summary.Adopted = adoptedCount
	// An object whose file turned out not to need rewriting after all (every
	// fact already read that way) counts as unchanged, not as updated.
	unchanged += countPlannedButUnchanged(editsByFile, updates)

	generated, newVMs, err := planGeneratedVMs(snap, matches, opts)
	if err != nil {
		return nil, err
	}
	plan.Changes = append(plan.Changes, generated...)
	plan.Summary.NewVMs = newVMs

	parked, parkedPaths, err := planParkedDevices(snap, matches, opts)
	if err != nil {
		return nil, err
	}
	plan.Changes = append(plan.Changes, parked...)
	plan.Summary.ParkedDevices = len(parkedPaths)
	plan.Parked = parkedPaths

	plan.Summary.Unchanged = unchanged

	sort.SliceStable(plan.Changes, func(i, j int) bool { return plan.Changes[i].Path < plan.Changes[j].Path })
	return plan, nil
}

// mergeEdit adds an edit to a file's list, folding it into the edit already
// planned for the same object so one object is rewritten, and counted, once.
func mergeEdit(edits []objectEdit, edit objectEdit) []objectEdit {
	for i := range edits {
		if edits[i].Prov.Index == edit.Prov.Index {
			edits[i].Scalars = append(edits[i].Scalars, edit.Scalars...)
			edits[i].CustomFields = append(edits[i].CustomFields, edit.CustomFields...)
			edits[i].IPNames = append(edits[i].IPNames, edit.IPNames...)
			return edits
		}
	}
	return append(edits, edit)
}

// countPlannedButUnchanged counts objects whose file needed no rewrite after
// all, because every fact already read the way the scan found it.
func countPlannedButUnchanged(editsByFile map[string][]objectEdit, written []Change) int {
	rewritten := map[string]bool{}
	for _, change := range written {
		rewritten[change.Path] = true
	}
	var unchanged int
	for file, edits := range editsByFile {
		if !rewritten[file] {
			unchanged += len(edits)
		}
	}
	return unchanged
}

// planUpdates rewrites each file whose declared objects have new facts.
func planUpdates(editsByFile map[string][]objectEdit) ([]Change, int, error) {
	files := make([]string, 0, len(editsByFile))
	for file := range editsByFile {
		files = append(files, file)
	}
	sort.Strings(files)

	var changes []Change
	var objects int
	var errs []error

	for _, file := range files {
		content, err := os.ReadFile(file) // #nosec G304 -- the path came from the loader
		if err != nil {
			errs = append(errs, fmt.Errorf("cannot re-read %s: %w", file, err))
			continue
		}

		edits := editsByFile[file]
		change, err := editFile(file, string(content), edits)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if change == nil {
			continue
		}
		if err := verifyFileChange(change, edits); err != nil {
			errs = append(errs, err)
			continue
		}

		changes = append(changes, Change{
			Action:  ActionUpdate,
			Path:    file,
			Objects: change.Objects,
			Keys:    change.Keys,
			Before:  change.Before,
			After:   change.After,
		})
		objects += len(change.Objects)
	}

	return changes, objects, errors.Join(errs...)
}

// planSupersededRemovals drops each adopted object from the generated file that
// still declares it.
func planSupersededRemovals(superseded []loader.Provenance, editsByFile map[string][]objectEdit) ([]Change, int, error) {
	if len(superseded) == 0 {
		return nil, 0, nil
	}

	byFile := map[string][]loader.Provenance{}
	for _, prov := range superseded {
		byFile[prov.File] = append(byFile[prov.File], prov)
	}

	files := make([]string, 0, len(byFile))
	for file := range byFile {
		files = append(files, file)
	}
	sort.Strings(files)

	var changes []Change
	var count int
	var errs []error

	for _, file := range files {
		if _, alsoEdited := editsByFile[file]; alsoEdited {
			// Both rewrites are computed from the same original line numbers, so
			// applying them together would corrupt the file. Saying so and doing
			// neither is the only safe answer; the next run does the removal.
			errs = append(errs, fmt.Errorf(
				"%s has both new facts and an adopted object to remove in one run; "+
					"neither was written — re-run after merging this run's changes", file))
			continue
		}

		content, err := os.ReadFile(file) // #nosec G304 -- the path came from the loader
		if err != nil {
			errs = append(errs, fmt.Errorf("cannot re-read %s: %w", file, err))
			continue
		}

		before, err := rawObjects(string(content))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", file, err))
			continue
		}

		change, err := removeObjects(file, string(content), byFile[file])
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if change == nil {
			continue
		}

		removed := map[int]bool{}
		var names []string
		for _, prov := range byFile[file] {
			removed[prov.Index] = true
			if name, ok := before[prov.Index]["name"].(string); ok {
				names = append(names, name)
			}
		}
		sort.Strings(names)

		if err := verifyRemoval(change, before, removed); err != nil {
			errs = append(errs, err)
			continue
		}

		action := ActionUpdate
		if change.After == "" {
			action = ActionDelete
		}
		changes = append(changes, Change{
			Action: action, Path: file, Objects: names,
			Before: change.Before, After: change.After,
		})
		count += len(removed)
	}

	return changes, count, errors.Join(errs...)
}

// deviceEdit works out which whitelisted keys of a declared device the scan
// disagrees with. A fact equal to what the YAML already says writes nothing,
// which is what makes a re-run on unchanged input produce a zero diff.
func deviceEdit(m DeviceMatch, prefix string) (objectEdit, bool) {
	declared := m.Declared.Object
	edit := objectEdit{
		Label: fmt.Sprintf("device %q", declared.Name),
		Prov:  m.Declared.Prov,
	}

	if serial := strings.TrimSpace(m.Discovered.Serial); serial != "" && serial != declared.Serial {
		edit.Scalars = append(edit.Scalars, keyValue{Key: KeyDeviceSerial, Value: serial})
	}
	if tag := strings.TrimSpace(m.Discovered.ServiceTag); tag != "" && tag != declared.AssetTag {
		edit.Scalars = append(edit.Scalars, keyValue{Key: KeyDeviceAssetTag, Value: tag})
	}

	for _, kv := range hardwareCustomFields(m.Discovered.HW, prefix) {
		// The guard is redundant today — hardwareCustomFields only ever yields
		// prefixed keys — and that is exactly why it is here. It makes the
		// invariant checkable at the point where a key is queued for writing,
		// so a future fact source cannot smuggle one past the whitelist by
		// being added somewhere else.
		if !IsWritableCustomField(kv.Key, prefix) {
			continue
		}
		if !sameValue(declared.CustomFields[kv.Key], kv.Value) {
			edit.CustomFields = append(edit.CustomFields, kv)
		}
	}

	return edit, len(edit.Scalars)+len(edit.CustomFields) > 0
}

// vmEdit works out which whitelisted keys of a declared VM the scan disagrees
// with.
func vmEdit(m VMMatch) (objectEdit, bool) {
	declared := m.Declared.Object
	found := m.Discovered
	edit := objectEdit{
		Label: fmt.Sprintf("virtual machine %q", declared.Name),
		Prov:  m.Declared.Prov,
	}

	if found.VCPUs > 0 && found.VCPUs != declared.VCPUs {
		edit.Scalars = append(edit.Scalars, keyValue{Key: KeyVMVCPUs, Value: found.VCPUs})
	}
	if found.MemoryMB > 0 && found.MemoryMB != declared.Memory {
		edit.Scalars = append(edit.Scalars, keyValue{Key: KeyVMMemory, Value: found.MemoryMB})
	}
	if found.DiskGB > 0 && found.DiskGB != declared.Disk {
		edit.Scalars = append(edit.Scalars, keyValue{Key: KeyVMDisk, Value: found.DiskGB})
	}
	if found.Status != "" && found.Status != declared.Status {
		edit.Scalars = append(edit.Scalars, keyValue{Key: KeyVMStatus, Value: found.Status})
	}
	if found.VMID > 0 && found.VMID != declared.VMID {
		edit.Scalars = append(edit.Scalars, keyValue{Key: KeyVMVMID, Value: found.VMID})
	}

	return edit, len(edit.Scalars) > 0
}

// sameValue compares a declared YAML value with a discovered fact on what they
// mean rather than on their Go type: the decoder may hand back an int, an
// int64 or a float64 for the same number, and a value quoted in YAML is the
// same fact as one that is not.
func sameValue(declared, found interface{}) bool {
	if declared == nil {
		return false
	}
	return fmt.Sprintf("%v", declared) == fmt.Sprintf("%v", found)
}

// planGeneratedVMs renders the guests no file in this repository declares.
//
// Every VM the repository declares anywhere — including in a parked file, and
// including in a file a previous run generated — has already been matched, so
// it never reaches here. That is what keeps one VM from being declared twice.
func planGeneratedVMs(snap *discovery.Snapshot, matches Matches, opts Options) ([]Change, int, error) {
	byCluster := map[string][]discovery.VM{}
	var count int

	for _, m := range matches.VMs {
		if m.Declared != nil {
			continue
		}
		byCluster[m.Discovered.Cluster] = append(byCluster[m.Discovered.Cluster], m.Discovered)
		count++
	}
	if count == 0 {
		return nil, 0, nil
	}

	clusters := make([]string, 0, len(byCluster))
	for cluster := range byCluster {
		clusters = append(clusters, cluster)
	}
	sort.Strings(clusters)

	changes := make([]Change, 0, len(clusters))
	for _, cluster := range clusters {
		rel := generatedVMPath(snap.Source, cluster)
		full := filepath.Join(opts.DataDir, rel)
		content := generatedVMFile(snap.Source, cluster, byCluster[cluster], cluster == "")

		before, err := readIfExists(full)
		if err != nil {
			return nil, 0, err
		}
		if before == content {
			continue
		}

		action := ActionCreate
		if before != "" {
			action = ActionUpdate
		}
		names := make([]string, 0, len(byCluster[cluster]))
		for _, vm := range byCluster[cluster] {
			names = append(names, vm.Name)
		}
		sort.Strings(names)

		changes = append(changes, Change{
			Action: action, Path: full, Objects: names,
			Keys: VMWritableKeys, Before: before, After: content,
		})
	}

	return changes, count, nil
}

// planParkedDevices renders a skeleton for each scanned machine the repository
// does not declare. One file per machine, parked, because a scan cannot know
// where a machine stands.
func planParkedDevices(snap *discovery.Snapshot, matches Matches, opts Options) ([]Change, []string, error) {
	var changes []Change
	var paths []string
	seen := map[string]bool{}

	for _, m := range matches.Devices {
		if m.Declared != nil {
			continue
		}
		rel := parkedDevicePath(snap.Source, m.Discovered)
		if seen[rel] {
			// Two scanned machines whose only identifiers collide would
			// otherwise overwrite each other's skeleton.
			return nil, nil, fmt.Errorf(
				"two discovered devices would both be written to %s: %s; give them distinct serials or service tags",
				rel, describeDevice(m.Discovered))
		}
		seen[rel] = true

		full := filepath.Join(opts.DataDir, rel)
		content := parkedDeviceFile(snap.Source, m.Discovered, opts.prefix())

		before, err := readIfExists(full)
		if err != nil {
			return nil, nil, err
		}
		paths = append(paths, full)
		if before == content {
			continue
		}

		action := ActionCreate
		if before != "" {
			action = ActionUpdate
		}
		changes = append(changes, Change{
			Action: action, Path: full,
			Objects: []string{deviceSkeletonName(m.Discovered)},
			Before:  before, After: content,
		})
	}

	sort.Strings(paths)
	return changes, paths, nil
}

// readIfExists returns a file's content, or "" when it does not exist.
func readIfExists(path string) (string, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- a path this package composed
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return string(data), nil
}

// Apply writes a plan to disk. It creates the directories a generated file
// needs and rewrites each changed file whole, so a file is never left half
// written.
//
// It writes YAML, and nothing else. There is no NetBox client here and no way
// to reach one: the only route from a discovered fact to NetBox runs through a
// commit, a merge request and the reconciler.
func Apply(plan *Plan) error {
	var errs []error
	for _, change := range plan.Changes {
		if change.Action == ActionDelete {
			if err := os.Remove(change.Path); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("cannot remove %s: %w", change.Path, err))
			}
			continue
		}
		if dir := filepath.Dir(change.Path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				errs = append(errs, fmt.Errorf("cannot create %s: %w", dir, err))
				continue
			}
		}
		if err := os.WriteFile(change.Path, []byte(change.After), 0o600); err != nil {
			errs = append(errs, fmt.Errorf("cannot write %s: %w", change.Path, err))
		}
	}
	return errors.Join(errs...)
}

// Diff renders a change as a unified diff, for --dry-run.
func (c Change) Diff() string {
	return unifiedDiff(c.Path, c.Before, c.After)
}
