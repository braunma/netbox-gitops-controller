// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/changeset"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/gitrepo"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// pruneGate returns what --prune asks before deleting (D13); deletions.yaml
// counts only with a base. advance says whether this run may become the next
// base: only when what the commits removed since the base is known (or no base
// is on record). Not while the base is missing from the clone or does not
// load, the data is not committed, the checked-out commit does not descend
// from the base, or the ignored files do not load: moving the base then would
// lose what was removed in between for good.
func pruneGate(repo *gitrepo.Repo, paths []string, state client.SyncState, head *loader.Dataset, logger *utils.Logger) (gate *changeset.Gate, advance bool) {
	base, why, retry := pruneBase(repo, paths, state)
	if why != "" {
		logger.Warning("Prune: nothing counts as removed by a commit and deletions.yaml is not read, so no undeclared object is deleted: %s", why)
		return changeset.NewGate(nil, &loader.Dataset{}), !retry
	}
	gone := changeset.Compare(base, head, nil).Gone
	parked, err := loadParked()
	if err != nil {
		logger.Warning("Prune: the ignored files do not load (%s), so what they declare is not known; nothing counts as removed by a commit"+
			" and the base stays at %s until they load", firstLine(err), short(cmp.Or(state.Pruned, state.Commit)))
		return changeset.NewGate(nil, head), false
	}
	gate = changeset.NewGate(gone, head, parked)
	gate.SetBase(base)
	return gate, true
}

// loadParked loads, for the gate only, the data with the files this run ignores,
// if any: what they declare (a file renamed to an ignored name) is not removed.
func loadParked() (*loader.Dataset, error) {
	patterns, err := resolveIgnorePatterns()
	if err != nil {
		return nil, err
	}
	found := false
	_ = filepath.WalkDir(dataDir, func(_ string, d fs.DirEntry, err error) error {
		found = found || err == nil && !d.IsDir() && slices.ContainsFunc(patterns, func(p string) bool { ok, _ := filepath.Match(p, d.Name()); return ok })
		return nil
	})
	if !found {
		return nil, nil
	}
	dl := loader.NewDataLoader(dataDir, utils.NewDiscardLogger())
	dl.SetIgnorePatterns(nil)
	ds, err := dl.LoadDataset(loader.DatasetOptions{DeviceTypeLibrary: resolveDeviceTypeLibrary(), ModuleTypeLibrary: resolveModuleTypeLibrary()})
	return &ds, err
}

// pruneBase loads the data of the last pruning run's commit, or says why not.
func pruneBase(repo *gitrepo.Repo, paths []string, state client.SyncState) (base *loader.Dataset, why string, retry bool) {
	commit := cmp.Or(state.Pruned, state.Commit)
	if repo == nil {
		return nil, "the data directory is not in a git repository this run can read", false
	}
	rel, _ := repo.Rel(dataDir)
	if commit == "" {
		return nil, "NetBox holds no commit of an earlier sync (the first run, or the last one did not finish)", false
	} else if dirty, err := repo.Dirty(append(paths[:len(paths):len(paths)], rel+"/deletions.yaml")); err != nil || len(dirty) > 0 {
		return nil, "the data directory has uncommitted changes; a removal counts once it is committed", true
	}
	resolved, err := repo.Resolve(commit)
	if err != nil {
		return nil, "commit " + short(commit) + ", the last pruning run's, is not in this clone (a shallow clone? fetch the full history, e.g. GIT_DEPTH: 0)", true
	}
	if !repo.IsAncestor(resolved, repo.Head) {
		// A plan for a branch that left the main line before that commit
		// plans what the branch removes, from where it left (as decideScope).
		if resolved, err = repo.MergeBase(resolved, repo.Head); !dryRun || err != nil {
			// The base only moves forward: a run from a side branch must not
			// make what the branch never declared "removed" for the main line.
			return nil, "commit " + short(commit) + ", the last pruning run's, is not in the history of the checked-out commit (a side branch, or rewritten history); the base stays at it." +
				" To recover: on a side branch, run --full --prune once from a commit that descends from " + short(commit) +
				"; after rewritten history, delete pruned= and commit= from the description of the NetBox tag " + constants.StateTagSlug +
				", and the next --full --prune records a new base (it deletes nothing as removed by a commit)", true
		}
	}
	ds, err := loadBase(repo, resolved, paths)
	if err != nil {
		// Keep the base: moving it would drop what was removed since without a
		// trace. Say how to give it up deliberately.
		return nil, "the YAML at " + short(resolved) + ", the last pruning run's commit, does not load with this controller: " + firstLine(err) +
			"; the base stays at it. To recover: delete pruned= and commit= from the description of the NetBox tag " + constants.StateTagSlug +
			", and the next --full --prune records a new base (list in deletions.yaml what was removed since " + short(resolved) + ")", true
	}
	return &ds, "", false
}
