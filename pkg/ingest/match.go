// SPDX-License-Identifier: Apache-2.0

package ingest

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/braunma/netbox-gitops-controller/pkg/discovery"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// VMMatch pairs a discovered VM with the declaration it resolved to.
type VMMatch struct {
	Discovered discovery.VM
	Declared   *loader.Declared[*models.VMConfig]
	Rule       string
}

// Matches is the outcome of resolving a whole snapshot.
type Matches struct {
	VMs []VMMatch
	// Superseded lists declarations in a generated file that describe an object
	// a hand-managed file now declares too. They are dropped from the generated
	// file, which is how adopting a discovered object works: put the block
	// where you want it, and the next run takes it out of the machine's file.
	Superseded []loader.Provenance
}

// isGenerated reports whether a declaration lives in a file ingest wrote.
//
// This is the one place the distinction exists, and it is deliberately narrow:
// a generated file is an ordinary declaration in every respect except that a
// hand-managed file outranks it for the same object.
func isGenerated(prov loader.Provenance) bool {
	normalized := filepath.ToSlash(prov.File)
	return strings.Contains(normalized, DiscoveredRoot+"/")
}

// preferHandManaged splits candidates into the hand-managed ones and the
// generated ones.
func preferHandManaged[T any](candidates []loader.Declared[T]) (hand, generated []loader.Declared[T]) {
	for _, c := range candidates {
		if isGenerated(c.Prov) {
			generated = append(generated, c)
		} else {
			hand = append(hand, c)
		}
	}
	return hand, generated
}

// Match resolves every object in a snapshot against the declared inventory.
//
// The rules are tried in order of how much they prove. The management address
// is first because it is not a claim the machine makes about itself: it is how
// the scan reached this machine and not another one. Serial and service tag
// come next, and the name last, because a name is the thing humans most often
// reuse.
//
// A rule that matches more than one declaration is an error listing the
// candidates, never a guess — the same bargain rename_from strikes. Writing a
// discovered serial into the wrong device's block would be a quiet, plausible
// corruption of the inventory, and no heuristic is worth that.
func Match(snap *discovery.Snapshot, inv loader.Inventory) (Matches, error) {
	var out Matches
	var errs []error

	// A declaration may be claimed by at most one discovered object: two
	// machines resolving to one block means the inventory cannot tell them
	// apart, which is the operator's problem to fix, not ours to pick a winner
	// for.
	claimedVM := map[*models.VMConfig]discovery.VM{}

	for _, vm := range snap.VMs {
		declared, rule, superseded, err := matchVM(vm, inv.VMs)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out.Superseded = append(out.Superseded, superseded...)
		if declared != nil {
			if previous, taken := claimedVM[declared.Object]; taken {
				errs = append(errs, fmt.Errorf(
					"discovered VMs %q and %q both resolve to the declared VM %q (%s)",
					previous.Name, vm.Name, declared.Object.Name, declared.Prov.Ref()))
				continue
			}
			claimedVM[declared.Object] = vm
		}
		out.VMs = append(out.VMs, VMMatch{Discovered: vm, Declared: declared, Rule: rule})
	}

	if err := errors.Join(errs...); err != nil {
		return Matches{}, err
	}
	return out, nil
}

// provenancesOf extracts the provenance of each declaration.
func provenancesOf[T any](declared []loader.Declared[T]) []loader.Provenance {
	provs := make([]loader.Provenance, 0, len(declared))
	for _, d := range declared {
		provs = append(provs, d.Prov)
	}
	return provs
}

func matchVM(vm discovery.VM, declared []loader.Declared[*models.VMConfig]) (*loader.Declared[*models.VMConfig], string, []loader.Provenance, error) {
	byName := make([]loader.Declared[*models.VMConfig], 0, 1)
	for _, d := range declared {
		if strings.EqualFold(strings.TrimSpace(d.Object.Name), strings.TrimSpace(vm.Name)) {
			byName = append(byName, d)
		}
	}
	if len(byName) == 0 {
		return nil, "", nil, nil
	}

	// A VM name is only unique within a cluster, so try the pair first.
	if vm.Cluster != "" {
		var inCluster []loader.Declared[*models.VMConfig]
		for _, d := range byName {
			if strings.EqualFold(d.Object.Cluster, vm.Cluster) {
				inCluster = append(inCluster, d)
			}
		}
		switch len(inCluster) {
		case 1:
			return &inCluster[0], "name+cluster", nil, nil
		case 0:
			// Fall through: the VM may be declared without a cluster.
		default:
			if hand, generated := preferHandManaged(inCluster); len(hand) == 1 {
				return &hand[0], "name+cluster", provenancesOf(generated), nil
			}
			return nil, "", nil, fmt.Errorf(
				"discovered VM %q matches %d declared VMs of the same name in cluster %q: %s",
				vm.Name, len(inCluster), vm.Cluster, describeVMCandidates(inCluster))
		}
	}

	if len(byName) > 1 {
		if hand, generated := preferHandManaged(byName); len(hand) == 1 {
			return &hand[0], "name", provenancesOf(generated), nil
		}
		return nil, "", nil, fmt.Errorf(
			"discovered VM %q matches %d declared VMs by name: %s; "+
				"declare the cluster on each so they can be told apart",
			vm.Name, len(byName), describeVMCandidates(byName))
	}
	return &byName[0], "name", nil, nil
}

func describeVMCandidates(candidates []loader.Declared[*models.VMConfig]) string {
	described := make([]string, 0, len(candidates))
	for _, c := range candidates {
		described = append(described, fmt.Sprintf("%q (%s)", c.Object.Name, c.Prov.Ref()))
	}
	sort.Strings(described)
	return strings.Join(described, ", ")
}
