// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// allPhases returns a phase set with every phase selected, matching a default
// (no --only) run.
func allPhases() map[string]bool {
	phases := map[string]bool{}
	for _, p := range validPhases {
		phases[p] = true
	}
	return phases
}

// indexOf returns the position of an app/endpoint in the target list, or -1.
func indexOf(targets []pruneTargetKey, app, endpoint string) int {
	for i, k := range targets {
		if k.app == app && k.endpoint == endpoint {
			return i
		}
	}
	return -1
}

type pruneTargetKey struct{ app, endpoint string }

func keys(phases map[string]bool) []pruneTargetKey {
	var out []pruneTargetKey
	for _, t := range pruneTargets(phases) {
		out = append(out, pruneTargetKey{t.App, t.Endpoint})
	}
	return out
}

// TestValidPhasesCreationOrder pins the forward dependency order of the sync
// phases, the mirror image of the prune order asserted below. runSync executes
// the phases in this sequence and pruneTargets derives its scoping from it, so
// a reordering here silently changes both. The order is documented in the
// "Phase order" table in docs/CONCEPTS.md; keep the two in step.
func TestValidPhasesCreationOrder(t *testing.T) {
	want := []string{"foundation", "network", "device-types", "devices", "virtualization"}

	if len(validPhases) != len(want) {
		t.Fatalf("validPhases = %v, want %v", validPhases, want)
	}
	for i := range want {
		if validPhases[i] != want[i] {
			t.Fatalf("validPhases = %v, want %v", validPhases, want)
		}
	}
}

// TestPruneTargetsReverseDependencyOrder is the safety net for the deletion
// order: every object must be pruned before the object it references, or
// NetBox would reject the delete with a foreign-key error. These failures
// only surface against a real NetBox, so the invariant is asserted here as
// data.
func TestPruneTargetsReverseDependencyOrder(t *testing.T) {
	targets := keys(allPhases())

	// child must be deleted before parent (child references parent).
	deps := []struct{ child, childEP, parent, parentEP string }{
		{"ipam", "ip-addresses", "dcim", "interfaces"},
		{"dcim", "front-ports", "dcim", "rear-ports"},
		{"dcim", "interfaces", "dcim", "devices"},
		{"dcim", "rear-ports", "dcim", "devices"},
		{"dcim", "modules", "dcim", "devices"},
		{"dcim", "modules", "dcim", "module-types"},
		{"dcim", "devices", "dcim", "device-types"},
		{"dcim", "devices", "dcim", "racks"},
		{"dcim", "devices", "dcim", "device-roles"},
		{"dcim", "devices", "dcim", "sites"},
		{"ipam", "prefixes", "ipam", "vlans"},
		{"ipam", "prefixes", "ipam", "vrfs"},
		{"ipam", "prefixes", "dcim", "sites"},
		{"ipam", "vlans", "ipam", "vlan-groups"},
		{"ipam", "vlans", "dcim", "sites"},
		{"ipam", "vlan-groups", "dcim", "sites"},
		{"dcim", "racks", "dcim", "sites"},
	}

	for _, d := range deps {
		ci := indexOf(targets, d.child, d.childEP)
		pi := indexOf(targets, d.parent, d.parentEP)
		if ci == -1 {
			t.Errorf("missing prune target %s/%s", d.child, d.childEP)
			continue
		}
		if pi == -1 {
			t.Errorf("missing prune target %s/%s", d.parent, d.parentEP)
			continue
		}
		if ci > pi {
			t.Errorf("%s/%s (idx %d) must be pruned before %s/%s (idx %d)",
				d.child, d.childEP, ci, d.parent, d.parentEP, pi)
		}
	}
}

// IP addresses are pruned only when every phase that declares them ran.
func TestPruneTargetsIPAddressesNeedEveryOwningPhase(t *testing.T) {
	for _, phases := range []map[string]bool{
		{"devices": true},
		{"network": true},
		{"devices": true, "virtualization": true},
		{"devices": true, "network": true},
	} {
		if i := indexOf(keys(phases), "ipam", "ip-addresses"); i != -1 {
			t.Errorf("phases %v prune ip-addresses; they must not", phases)
		}
	}
	if i := indexOf(keys(map[string]bool{"devices": true, "virtualization": true, "network": true}), "ipam", "ip-addresses"); i != 0 {
		t.Errorf("devices+virtualization+network: ip-addresses index = %d, want 0", i)
	}
}

// TestPruneTargetsExcludesCables guards the deliberate decision not to prune
// cables (they are never tagged, and NetBox cascade-deletes them).
// Cables are pruned before the ports they join, and swept once more at the
// very end for the shells the run's own deletions leave behind.
func TestPruneTargetsCablesFirstAndSweptLast(t *testing.T) {
	targets := pruneTargets(allPhases())
	// IP addresses and services come before the device phase's own targets.
	first := targets[0]
	for _, t := range targets {
		if t.Endpoint != "ip-addresses" && t.Endpoint != "services" {
			first = t
			break
		}
	}
	if first.Endpoint != "cables" || first.OnlyAlso || first.Also["unterminated"] != "true" {
		t.Errorf("first device-phase target = %+v, want the managed-cable pass with the unterminated filter", first)
	}
	last := targets[len(targets)-1]
	if last.Endpoint != "cables" || !last.OnlyAlso {
		t.Errorf("last target = %+v, want the OnlyAlso cable sweep", last)
	}
	if indexOf(keys(allPhases()), "dcim", "cables") >= indexOf(keys(allPhases()), "dcim", "front-ports") {
		t.Error("cables must be pruned before front ports")
	}
	// Manufacturers are shared/auto-created and excluded.
	if indexOf(keys(allPhases()), "dcim", "manufacturers") != -1 {
		t.Error("manufacturers must not be a prune target")
	}
}

// TestPruneTargetsNoDuplicates ensures each endpoint's tag-based pass appears
// at most once, so the same object is never visited (and deleted) twice. The
// final cable sweep is OnlyAlso and does not count.
func TestPruneTargetsNoDuplicates(t *testing.T) {
	seen := map[pruneTargetKey]bool{}
	for _, tg := range pruneTargets(allPhases()) {
		if tg.OnlyAlso {
			continue
		}
		k := pruneTargetKey{tg.App, tg.Endpoint}
		if seen[k] {
			t.Errorf("duplicate prune target %s/%s", k.app, k.endpoint)
		}
		seen[k] = true
	}
}

// TestPruneTargetsPhaseScoped verifies --only keeps prune in scope: a phase's
// endpoints appear only when that phase is selected.
func TestPruneTargetsPhaseScoped(t *testing.T) {
	foundationOnly := keys(map[string]bool{"foundation": true})
	if indexOf(foundationOnly, "dcim", "sites") == -1 {
		t.Error("foundation-only prune must include sites")
	}
	if indexOf(foundationOnly, "dcim", "devices") != -1 {
		t.Error("foundation-only prune must not include devices")
	}
	if indexOf(foundationOnly, "ipam", "vlans") != -1 {
		t.Error("foundation-only prune must not include vlans")
	}

	devicesOnly := keys(map[string]bool{"devices": true})
	if indexOf(devicesOnly, "dcim", "interfaces") == -1 {
		t.Error("devices-only prune must include interfaces")
	}
	if indexOf(devicesOnly, "dcim", "sites") != -1 {
		t.Error("devices-only prune must not include sites")
	}

	if len(keys(map[string]bool{})) != 0 {
		t.Error("no phases selected must yield no prune targets")
	}
}

// TestPruneTargetsVirtualizationOrder extends the reverse-dependency invariant
// to the virtualization endpoints: VM children before VMs, VMs/clusters before
// the VLANs/sites/tenants/types they reference, and IPs pruned first of all.
func TestPruneTargetsVirtualizationOrder(t *testing.T) {
	targets := keys(allPhases())

	if i := indexOf(targets, "ipam", "ip-addresses"); i != 0 {
		t.Errorf("ip-addresses index = %d, expected 0 (pruned before any interface)", i)
	}

	deps := []struct{ child, childEP, parent, parentEP string }{
		{"ipam", "ip-addresses", "virtualization", "interfaces"},
		{"virtualization", "interfaces", "virtualization", "virtual-machines"},
		{"virtualization", "interfaces", "ipam", "vlans"},
		{"virtualization", "virtual-machines", "virtualization", "clusters"},
		{"virtualization", "clusters", "virtualization", "cluster-groups"},
		{"virtualization", "clusters", "virtualization", "cluster-types"},
		{"virtualization", "clusters", "dcim", "sites"},
		{"virtualization", "clusters", "tenancy", "tenants"},
		{"virtualization", "virtual-machines", "dcim", "device-roles"},
		{"virtualization", "virtual-machines", "dcim", "platforms"},
		{"tenancy", "tenants", "tenancy", "tenant-groups"},
	}
	for _, d := range deps {
		ci, pi := indexOf(targets, d.child, d.childEP), indexOf(targets, d.parent, d.parentEP)
		if ci == -1 || pi == -1 {
			t.Errorf("missing target: %s/%s=%d %s/%s=%d", d.child, d.childEP, ci, d.parent, d.parentEP, pi)
			continue
		}
		if ci > pi {
			t.Errorf("%s/%s (idx %d) must be pruned before %s/%s (idx %d)",
				d.child, d.childEP, ci, d.parent, d.parentEP, pi)
		}
	}
}

// TestPruneTargetsVirtualizationOnly verifies a virtualization-only prune
// removes VM orphans without touching foundation/network endpoints — and
// without touching IP addresses, which devices and the network phase declare
// too: a run that did not reconcile those cannot tell their addresses from
// orphans.
func TestPruneTargetsVirtualizationOnly(t *testing.T) {
	only := keys(map[string]bool{"virtualization": true})

	if indexOf(only, "ipam", "ip-addresses") != -1 {
		t.Errorf("--only virtualization must not prune ip-addresses (device and standalone addresses were not reconciled), got %v", only)
	}
	if indexOf(only, "virtualization", "virtual-machines") == -1 {
		t.Errorf("--only virtualization must prune virtual-machines, got %v", only)
	}
	if indexOf(only, "dcim", "sites") != -1 {
		t.Errorf("--only virtualization must not prune foundation endpoints, got %v", only)
	}
	if indexOf(only, "ipam", "vlans") != -1 {
		t.Errorf("--only virtualization must not prune network endpoints, got %v", only)
	}
}

// TestFilterVMs covers the --site/--vm filtering, including that --site does
// not match a clustered VM (whose site is inherited from its cluster).
func TestFilterVMs(t *testing.T) {
	vms := []*models.VMConfig{
		{Name: "web-01", SiteSlug: "berlin-dc"},
		{Name: "web-02", SiteSlug: "berlin-dc"},
		{Name: "edge-01", SiteSlug: "test-lab"},
		{Name: "clustered", Cluster: "c1"}, // no site_slug
	}

	tests := []struct {
		name      string
		site, vm  string
		wantNames []string
	}{
		{"no filter", "", "", []string{"web-01", "web-02", "edge-01", "clustered"}},
		{"by site", "berlin-dc", "", []string{"web-01", "web-02"}},
		{"by vm name", "", "edge-01", []string{"edge-01"}},
		{"by site and vm", "berlin-dc", "web-01", []string{"web-01"}},
		{"site does not match clustered vm", "berlin-dc", "clustered", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filterVMs(vms, tt.site, tt.vm)
			if len(got) != len(tt.wantNames) {
				t.Fatalf("filterVMs(%q,%q) = %d VMs, want %d", tt.site, tt.vm, len(got), len(tt.wantNames))
			}
			for i, name := range tt.wantNames {
				if got[i].Name != name {
					t.Errorf("result[%d] = %q, want %q", i, got[i].Name, name)
				}
			}
		})
	}
}

// TestPruneTargetsNeverIncludeTags pins that tags are out of the prune logic
// for every phase selection: a tag removed from the YAML stays in NetBox, and
// so does every object's use of it.
func TestPruneTargetsNeverIncludeTags(t *testing.T) {
	selections := []map[string]bool{allPhases()}
	for phase := range allPhases() {
		selections = append(selections, map[string]bool{phase: true})
	}
	for _, phases := range selections {
		for _, target := range pruneTargets(phases) {
			if target.App == "extras" && target.Endpoint == "tags" {
				t.Errorf("pruneTargets(%v) includes extras/tags; tags must never be pruned", phases)
			}
		}
	}
}

// The README has always told people to put their credentials in a .env file.
// These cover the promise it makes: the file is read, an exported value still
// wins, and a path the user typed is not silently ignored when it is wrong.
func TestLoadConfigFile(t *testing.T) {
	logger := utils.NewLogger(true)

	t.Run("reads the file into the environment", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ".env")
		if err := os.WriteFile(path, []byte("NETBOX_URL=https://netbox.example.com\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		os.Unsetenv("NETBOX_URL")
		t.Cleanup(func() { os.Unsetenv("NETBOX_URL") })

		if err := loadConfigFile(path, true, logger); err != nil {
			t.Fatalf("loadConfigFile: %v", err)
		}
		if got := os.Getenv("NETBOX_URL"); got != "https://netbox.example.com" {
			t.Errorf("NETBOX_URL=%q", got)
		}
	})

	t.Run("a missing default file is not an error", func(t *testing.T) {
		if err := loadConfigFile(filepath.Join(t.TempDir(), ".env"), false, logger); err != nil {
			t.Errorf("a missing .env must be ignored on a machine that uses the environment: %v", err)
		}
	})

	t.Run("a missing explicit file is an error", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "prod.env")
		err := loadConfigFile(path, true, logger)
		if err == nil {
			t.Fatal("--config naming a file that does not exist must fail rather than run against the wrong NetBox")
		}
		if !strings.Contains(err.Error(), path) {
			t.Errorf("error %q should name the file", err)
		}
	})

	t.Run("a malformed file is an error", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ".env")
		if err := os.WriteFile(path, []byte("NETBOX_URL https://netbox.example.com\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := loadConfigFile(path, false, logger); err == nil {
			t.Error("a line that declares nothing must be reported, not skipped")
		}
	})
}

// The default is the documented one; a colleague following the README writes
// .env and nothing else.
func TestDefaultConfigFile(t *testing.T) {
	if defaultConfigFile != ".env" {
		t.Errorf("got %q, want .env — the README, the .gitignore entry and .env.example all name it", defaultConfigFile)
	}
}

// An explicit --data-dir must never fall back to example/: applying the
// example dataset to a real NetBox because of a typo would create its objects
// and, with --prune, delete every managed object it does not declare.
func TestResolveDataDirExplicitNeverFallsBack(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "example", "definitions"), 0o755); err != nil {
		t.Fatal(err)
	}
	restore := chdir(t, base)
	defer restore()

	logger := utils.NewLogger(true)

	if _, err := resolveDataDir("typo-dir", true, logger); err == nil {
		t.Error("an explicit --data-dir without definitions/ must fail, not fall back")
	} else if !strings.Contains(err.Error(), "typo-dir") {
		t.Errorf("the error must name the directory, got %v", err)
	}

	// Without the flag, the fallback is the convenience it was meant to be.
	got, err := resolveDataDir(".", false, logger)
	if err != nil {
		t.Fatalf("default resolution: %v", err)
	}
	if got != "example" {
		t.Errorf("got %q, want the example fallback", got)
	}
}

func TestResolveDataDirUsesADirectoryThatHasDefinitions(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "data", "definitions"), 0o755); err != nil {
		t.Fatal(err)
	}
	restore := chdir(t, base)
	defer restore()

	got, err := resolveDataDir("data", true, utils.NewLogger(true))
	if err != nil {
		t.Fatalf("resolveDataDir: %v", err)
	}
	if got != "data" {
		t.Errorf("got %q, want %q", got, "data")
	}
}

// chdir moves into dir for the duration of a test and returns the undo.
func chdir(t *testing.T, dir string) func() {
	t.Helper()
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Chdir(previous); err != nil {
			t.Fatal(err)
		}
	}
}
