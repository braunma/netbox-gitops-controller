// SPDX-License-Identifier: Apache-2.0

package main

import (
	"github.com/braunma/netbox-gitops-controller/pkg/changeset"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/gitrepo"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// pruneGate returns what --prune asks before deleting (D13): what the commit
// of the last pruning run declared and the data on disk no longer does was
// removed by a commit, and goes. advance says whether this run may become
// the next base: not while the base is only missing from this clone or the
// data is not committed, which the operator can fix.
func pruneGate(repo *gitrepo.Repo, paths []string, state client.SyncState, head *loader.Dataset, logger *utils.Logger) (gate *changeset.Gate, advance bool) {
	base, why, retry := pruneBase(repo, paths, state)
	if why != "" {
		logger.Warning("Prune: nothing counts as removed by a commit, so no undeclared object is deleted: %s", why)
		return changeset.NewGate(nil), !retry
	}
	return changeset.NewGate(changeset.Compare(base, head, nil).Gone), true
}

// pruneBase loads the data as the last pruning run's commit had it (the last
// sync's, before any run recorded one), or says why it cannot.
func pruneBase(repo *gitrepo.Repo, paths []string, state client.SyncState) (base *loader.Dataset, why string, retry bool) {
	commit := state.Pruned
	if commit == "" {
		commit = state.Commit
	}
	if repo == nil {
		return nil, "the data directory is not in a git repository this run can read", false
	} else if commit == "" {
		return nil, "NetBox holds no commit of an earlier sync (the first run, or the last one did not finish)", false
	} else if dirty, err := repo.Dirty(paths); err != nil || len(dirty) > 0 {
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
			return nil, "commit " + short(commit) + ", the last pruning run's, is not in the history of the checked-out commit (rewritten history?)", false
		}
	}
	ds, err := loadBase(repo, resolved, paths)
	if err != nil {
		return nil, "the YAML at " + short(resolved) + " does not load with this controller: " + firstLine(err), false
	}
	return &ds, "", false
}
