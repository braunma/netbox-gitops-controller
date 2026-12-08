// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// TestDryRunFindsParentPlannedBack covers b-05: both a tenant group's and a
// tenant's slug were changed by hand, and another group has a tenant of the
// same name. The dry run plans the group's slug back and must then find the
// tenant within that group, as the apply does, instead of failing on the
// two tenants of that name.
func TestDryRunFindsParentPlannedBack(t *testing.T) {
	f, c := newFakeNetBox(t)
	tags := managedTags(c)
	f.seed("tenancy", "tenant-groups", client.Object{"id": 3, "name": "customers", "slug": "customers-gui", "tags": tags})
	f.seed("tenancy", "tenant-groups", client.Object{"id": 9, "name": "research-orgs", "slug": "research-orgs", "tags": tags})
	f.seed("tenancy", "tenants", client.Object{"id": 1, "name": "ACME Corp", "slug": "acme-gui", "group": map[string]interface{}{"id": 3}, "tags": tags})
	f.seed("tenancy", "tenants", client.Object{"id": 8, "name": "ACME Corp", "slug": "acme-research", "group": map[string]interface{}{"id": 9}, "tags": tags})
	c.SetDryRun(true)

	fr := NewFoundationReconciler(c)
	if err := fr.ReconcileTenantGroups([]*models.TenantGroup{
		{Name: "customers", Slug: "customers"},
		{Name: "research-orgs", Slug: "research-orgs"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := fr.ReconcileTenants([]*models.Tenant{
		{Name: "ACME Corp", Slug: "acme-corp", GroupSlug: "customers"},
		{Name: "ACME Corp", Slug: "acme-research", GroupSlug: "research-orgs"},
	}); err != nil {
		t.Fatalf("dry run: %v", err)
	}
}
