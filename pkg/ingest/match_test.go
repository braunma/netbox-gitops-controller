// SPDX-License-Identifier: Apache-2.0

package ingest

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/discovery"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

func declaredVM(file string, line int, v *models.VMConfig) loader.Declared[*models.VMConfig] {
	return loader.Declared[*models.VMConfig]{Object: v, Prov: provAt(file, line)}
}

// provAt builds provenance pointing at a file and line, without a node: the
// matcher only reads Ref().
func provAt(file string, line int) loader.Provenance {
	return loader.Provenance{File: file, Node: &yaml.Node{Line: line}}
}

func TestMatchVM(t *testing.T) {
	prod := &models.VMConfig{Name: "web-01", Cluster: "berlin-prod-cluster"}
	lab := &models.VMConfig{Name: "web-01", Cluster: "lab-cluster"}
	inv := loader.Inventory{VMs: []loader.Declared[*models.VMConfig]{
		declaredVM("prod/web-01.yaml", 1, prod),
		declaredVM("lab/web-01.yaml", 1, lab),
	}}

	got, err := Match(&discovery.Snapshot{VMs: []discovery.VM{{Name: "web-01", Cluster: "lab-cluster"}}}, inv)
	if err != nil {
		t.Fatalf("Match: %v", err)
	}
	if got.VMs[0].Declared.Object != lab {
		t.Error("a VM name is only unique within its cluster; the cluster was ignored")
	}
	if got.VMs[0].Rule != "name+cluster" {
		t.Errorf("rule = %q, want name+cluster", got.VMs[0].Rule)
	}

	// The same name in two clusters, with no cluster on the discovered side.
	_, err = Match(&discovery.Snapshot{VMs: []discovery.VM{{Name: "web-01"}}}, inv)
	if err == nil {
		t.Fatal("expected an error for a name that is not unique")
	}
	if !strings.Contains(err.Error(), "declare the cluster") {
		t.Errorf("error = %q, want it to say how to resolve the ambiguity", err)
	}
}

// A unique name matches even when the discovered cluster is not declared on
// the VM: a site-only VM has no cluster to compare.
func TestMatchVMFallsBackToUniqueName(t *testing.T) {
	edge := &models.VMConfig{Name: "edge-01", SiteSlug: "test-lab"}
	inv := loader.Inventory{VMs: []loader.Declared[*models.VMConfig]{declaredVM("edge-01.yaml", 1, edge)}}

	got, err := Match(&discovery.Snapshot{VMs: []discovery.VM{{Name: "edge-01", Cluster: "lab-cluster"}}}, inv)
	if err != nil {
		t.Fatalf("Match: %v", err)
	}
	if got.VMs[0].Declared.Object != edge || got.VMs[0].Rule != "name" {
		t.Errorf("match = %+v, want the uniquely named VM matched by name", got.VMs[0])
	}
}

func TestUnknownObjectsAreReportedNotMatched(t *testing.T) {
	got, err := Match(&discovery.Snapshot{
		VMs: []discovery.VM{{Name: "brand-new"}},
	}, loader.Inventory{})
	if err != nil {
		t.Fatalf("Match: %v", err)
	}
	if len(got.VMs) != 1 || got.VMs[0].Declared != nil {
		t.Error("an undeclared VM should come back unmatched, not dropped")
	}
}
