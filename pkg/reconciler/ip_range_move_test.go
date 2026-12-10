// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

func seedRange(f *fakeNetBox, c *client.NetBoxClient, start, end string, managed bool) client.Object {
	tags := []interface{}{}
	if managed {
		tags = append(tags, map[string]interface{}{"id": c.ManagedTagID(), "slug": constants.ManagedTagSlug})
	}
	return f.seed("ipam", "ip-ranges", client.Object{"start_address": start, "end_address": end, "status": "reserved", "tags": tags})
}

// A managed range whose start moved is moved in place: creating the new range
// next to it fails in NetBox ("Defined addresses overlap") and aborts the sync.
func TestReconcileIPRangesMovesOverlappingManagedRange(t *testing.T) {
	f, c := newFakeNetBox(t)
	old := seedRange(f, c, "194.94.4.87/24", "194.94.4.140/24", true)
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatal(err)
	}
	err := NewNetworkReconciler(c).ReconcileIPRanges([]*models.IPRange{
		{StartAddress: "194.94.4.21/24", EndAddress: "194.94.4.140/24", Description: "open"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ranges := f.objects("ipam", "ip-ranges")
	if len(ranges) != 1 {
		t.Fatalf("got %d ranges, want the existing one moved: %v", len(ranges), ranges)
	}
	r := ranges[0]
	if utils.GetIDFromObject(r) != utils.GetIDFromObject(old) || r["start_address"] != "194.94.4.21/24" || r["description"] != "open" {
		t.Errorf("range = %v, want ID %v moved to start at .21", r, old["id"])
	}
}

// Only an unambiguous, managed, undeclared range is moved: an unmanaged one
// or one another declaration keeps leaves the lookup alone, and two
// candidates stop the run before anything is written.
func TestReconcileIPRangesDoesNotMoveOtherRanges(t *testing.T) {
	cases := map[string]struct {
		seed     [][2]string
		managed  bool
		declared []*models.IPRange
		want     int
		// wantErr: the run stops with an error naming every candidate, and
		// nothing is written.
		wantErr bool
	}{
		"unmanaged": {
			seed: [][2]string{{"10.0.0.10/24", "10.0.0.50/24"}}, managed: false,
			declared: []*models.IPRange{{StartAddress: "10.0.0.20/24", EndAddress: "10.0.0.60/24"}}, want: 2,
		},
		"two candidates": {
			seed: [][2]string{{"10.0.0.10/24", "10.0.0.20/24"}, {"10.0.0.30/24", "10.0.0.40/24"}}, managed: true,
			declared: []*models.IPRange{{StartAddress: "10.0.0.15/24", EndAddress: "10.0.0.35/24"}}, want: 2, wantErr: true,
		},
		"kept by another declaration": {
			seed: [][2]string{{"10.0.0.10/24", "10.0.0.50/24"}}, managed: true,
			declared: []*models.IPRange{
				{StartAddress: "10.0.0.10/24", EndAddress: "10.0.0.50/24"},
				{StartAddress: "10.0.0.40/24", EndAddress: "10.0.0.60/24"},
			}, want: 2,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, c := newFakeNetBox(t)
			var ids []interface{}
			for _, s := range tc.seed {
				ids = append(ids, seedRange(f, c, s[0], s[1], tc.managed)["id"])
			}
			if err := c.Cache().LoadGlobal(); err != nil {
				t.Fatal(err)
			}
			err := NewNetworkReconciler(c).ReconcileIPRanges(tc.declared)
			switch {
			case tc.wantErr && err == nil:
				t.Fatal("ReconcileIPRanges() succeeded, want an error")
			case tc.wantErr:
				f.requireMutationCount(t, 0)
				for _, id := range ids {
					if want := fmt.Sprintf("(ID %v,", id); !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not name candidate %v", err, id)
					}
				}
			case err != nil:
				t.Fatal(err)
			}
			if n := len(f.objects("ipam", "ip-ranges")); n != tc.want {
				t.Errorf("got %d ranges, want %d: %v", n, tc.want, f.objects("ipam", "ip-ranges"))
			}
		})
	}
}
