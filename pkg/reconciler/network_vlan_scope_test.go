// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// TestVLANInGlobalGroupOnNetBox426 covers e-01: NetBox 4.2.6 refuses a VLAN
// at a site in a group with no scope; the run says so before writing.
func TestVLANInGlobalGroupOnNetBox426(t *testing.T) {
	_, c := newFakeNetBox(t)
	vlans := []*models.VLAN{
		{Name: "transit-a", VID: 900, SiteSlug: "fra1", GroupSlug: "wan-transit"},
		{Name: "servers", VID: 20, SiteSlug: "fra1", GroupSlug: "fra1-vlans"},
	}
	groups := []*models.VLANGroup{{Name: "WAN Transit", Slug: "wan-transit"}, {Name: "FRA1", Slug: "fra1-vlans", SiteSlug: "fra1"}}

	for _, tc := range []struct {
		version string
		fails   bool
	}{{"4.2.6", true}, {"4.2.9", false}, {"4.6.10", false}} {
		v, _ := client.ParseNetBoxVersion(tc.version)
		c.SetVersionForTesting(v)
		err := CheckVLANGroupSites(c, vlans, groups)
		if tc.fails != (err != nil) {
			t.Fatalf("%s: err = %v", tc.version, err)
		}
		if err != nil && (!strings.Contains(err.Error(), "transit-a") || strings.Contains(err.Error(), "servers")) {
			t.Fatalf("%s: want only transit-a named, got %v", tc.version, err)
		}
	}
}
