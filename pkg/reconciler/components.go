// SPDX-License-Identifier: Apache-2.0

package reconciler

import "github.com/braunma/netbox-gitops-controller/pkg/client"

// loadComponents lists the components of the given parents on each endpoint
// into the read store, a chunk of parents per request, so that reconciling
// them does not cost a lookup request per component (see client.Load for why
// that is safe). A parent that exists only as a plan (id 0) is not listed.
func loadComponents(c *client.NetBoxClient, app, parentKey string, parentIDs []int, endpoints ...string) {
	ids := make([]interface{}, 0, len(parentIDs))
	for _, id := range parentIDs {
		if id > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}
	for _, endpoint := range endpoints {
		c.Load(app, endpoint, parentKey, ids...)
	}
}
