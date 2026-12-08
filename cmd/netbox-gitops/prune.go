// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"io/fs"
	"os"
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
// load, the data is not committed, or the checked-out commit does not descend
// from the base: moving the base then would lose what was removed in between
// for good. The run moves the base only if, besides, the gate holds no removed
// key once the prune is done (see changeset.Gate.Held).
func pruneGate(repo *gitrepo.Repo, paths []string, state client.SyncState, head *loader.Dataset, logger *utils.Logger) (gate *changeset.Gate, advance bool) {
	base, from, why, retry := pruneBase(repo, paths, state)
	if why != "" {
		logger.Warning("Prune: nothing counts as removed by a commit and deletions.yaml is not read, so no undeclared object is deleted: %s", why)
		gate = changeset.NewGate(nil, &loader.Dataset{})
		gate.NoBase = why
		return gate, !retry
	}
	gone := changeset.Compare(base, head, nil).Gone
	// What a commit after the base added and a later one removed is in
	// neither the base nor head: each commit in between counts too, or a
	// removal a change-based sync announced would never be deleted.
	between, complete := []*loader.Dataset{}, true
	commits, err := repo.Commits(from, repo.Head, paths)
	if err != nil {
		logger.Warning("Prune: the commits since %s cannot be listed (%s); only what the base declared counts as removed, and the base stays", short(from), firstLine(err))
		complete = false
	}
	for _, commit := range commits {
		if commit == repo.Head {
			continue
		}
		ds, err := loadBase(repo, commit, paths)
		if err != nil {
			// The base still moves: holding it would hold it for ever, as the
			// commit stays in every later range. What only this commit
			// declared is kept and reported, never deleted wrongly.
			logger.Warning("Prune: the YAML at %s does not load (%s); what only it declared does not count as removed (kept and reported if it is in NetBox; list it in deletions.yaml to delete it)", short(commit), firstLine(err))
			continue
		}
		gone = append(gone, changeset.Compare(&ds, head, nil).Gone...)
		between = append(between, &ds)
	}
	parked, broken, err := loadParked()
	if err != nil {
		logger.Warning("Prune: the ignored files cannot be listed (%s), so what they declare is not known; nothing counts as removed by a commit"+
			" and the base stays at %s", firstLine(err), short(cmp.Or(state.Pruned, state.Commit)))
		gate = changeset.NewGate(nil, head)
		gate.NoBase = "the ignored files cannot be listed"
		return gate, false
	}
	gate = changeset.NewGate(gone, head, parked...)
	gate.SetBase(base)
	for _, ds := range between {
		gate.SetBase(ds)
	}
	for _, b := range broken {
		logger.Warning("Prune: the ignored file %s does not load (%s); a removed object it names is kept, and the base stays until it loads or no longer names one",
			b.path, firstLine(b.err))
		gate.Mentioned(b.words)
	}
	return gate, complete
}

// brokenFile is an ignored file that does not load, with its words.
type brokenFile struct {
	path  string
	err   error
	words map[string]bool
}

// loadParked loads, for the gate only, the data with the files this run
// ignores, if any: what they declare (a file renamed to an ignored name) is
// not removed. All of them are tried together first; a set that does not
// load is halved until the files that spoil it stand alone. Such a file (work
// in progress, a copy of a file that declares the same objects) is returned
// as broken, with its words, and spoils none of the others.
func loadParked() (parked []*loader.Dataset, broken []brokenFile, err error) {
	patterns, err := resolveIgnorePatterns()
	if err != nil {
		return nil, nil, err
	}
	var files []string
	_ = filepath.WalkDir(dataDir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if err == nil && !d.IsDir() && slices.ContainsFunc(patterns, func(pat string) bool { ok, _ := filepath.Match(pat, d.Name()); return ok }) {
			files = append(files, p)
		}
		return nil
	})
	var split func(set []string) error
	split = func(set []string) error {
		dl := loader.NewDataLoader(dataDir, utils.NewDiscardLogger())
		dl.SetIgnorePatterns(patterns)
		dl.LoadIgnoredFile(set...)
		ds, err := dl.LoadDataset(loader.DatasetOptions{DeviceTypeLibrary: resolveDeviceTypeLibrary(), ModuleTypeLibrary: resolveModuleTypeLibrary()})
		switch {
		case err == nil:
			parked = append(parked, &ds)
			return nil
		case len(set) > 1:
			if err := split(set[:len(set)/2]); err != nil {
				return err
			}
			return split(set[len(set)/2:])
		}
		text, readErr := os.ReadFile(set[0])
		if readErr != nil {
			return readErr
		}
		rel, relErr := filepath.Rel(dataDir, set[0])
		if relErr != nil {
			rel = set[0]
		}
		broken = append(broken, brokenFile{path: rel, err: err, words: changeset.FileWords(string(text))})
		return nil
	}
	if len(files) == 0 {
		return nil, nil, nil
	}
	if err := split(files); err != nil {
		return nil, nil, err
	}
	return parked, broken, nil
}

// pruneBase loads the data of the last pruning run's commit (from: the
// commit it was read at), or says why not.
func pruneBase(repo *gitrepo.Repo, paths []string, state client.SyncState) (base *loader.Dataset, from, why string, retry bool) {
	commit := cmp.Or(state.Pruned, state.Commit)
	if repo == nil {
		return nil, "", "the data directory is not in a git repository this run can read", false
	}
	rel, _ := repo.Rel(dataDir)
	if commit == "" {
		return nil, "", "NetBox holds no commit of an earlier sync (the first run, or the last one did not finish)", false
	} else if dirty, err := repo.Dirty(append(paths[:len(paths):len(paths)], rel+"/deletions.yaml")); err != nil {
		return nil, "", "git could not say whether the data directory has uncommitted changes: " + firstLine(err), true
	} else if len(dirty) > 0 {
		return nil, "", "the data directory has uncommitted changes; a removal counts once it is committed", true
	}
	resolved, err := repo.Resolve(commit)
	if err != nil {
		return nil, "", "commit " + short(commit) + ", the last pruning run's, is not in this clone (a shallow clone? fetch the full history, e.g. GIT_DEPTH: 0)", true
	}
	if !repo.IsAncestor(resolved, repo.Head) {
		// A plan for a branch that left the main line before that commit
		// plans what the branch removes, from where it left (as decideScope).
		if resolved, err = repo.MergeBase(resolved, repo.Head); !dryRun || err != nil {
			// The base only moves forward: a run from a side branch must not
			// make what the branch never declared "removed" for the main line.
			return nil, "", "commit " + short(commit) + ", the last pruning run's, is not in the history of the checked-out commit (a side branch, or rewritten history); the base stays at it." +
				" To recover: on a side branch, run --full --prune once from a commit that descends from " + short(commit) +
				"; after rewritten history, delete pruned= and commit= from the description of the NetBox tag " + constants.StateTagSlug +
				", and the next --full --prune records a new base (it deletes nothing as removed by a commit)", true
		}
	}
	ds, err := loadBase(repo, resolved, paths)
	if err != nil {
		// Keep the base: moving it would drop what was removed since without a
		// trace. Say how to give it up deliberately.
		return nil, "", "the YAML at " + short(resolved) + ", the last pruning run's commit, does not load with this controller: " + firstLine(err) +
			"; the base stays at it. To recover: delete pruned= and commit= from the description of the NetBox tag " + constants.StateTagSlug +
			", and the next --full --prune records a new base (list in deletions.yaml what was removed since " + short(resolved) + ")", true
	}
	return &ds, resolved, "", false
}
