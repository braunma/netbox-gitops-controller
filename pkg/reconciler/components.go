// SPDX-License-Identifier: Apache-2.0

package reconciler

import "github.com/braunma/netbox-gitops-controller/pkg/client"

// loadComponents lists the components of the given parents on each endpoint
// into the read store, a chunk of parents per request, so that reconciling
// them does not cost a lookup request per component (see client.Load for why
// that is safe). A parent that exists only as a plan (id 0) is not listed.
func loadComponents(c *client.NetBoxClient, app, parentKey string, parentIDs []int, endpoints ...string) {
	for _, endpoint := range endpoints {
		c.Load(app, endpoint, parentKey, parentIDs)
	}
}

// loadParents is loadComponents with endpoints per parent.
func loadParents(c *client.NetBoxClient, app, parentKey string, parents []int, endpoints [][]string) {
	byEndpoint := map[string][]int{}
	var order []string
	for i, id := range parents {
		for _, endpoint := range endpoints[i] {
			if byEndpoint[endpoint] == nil {
				order = append(order, endpoint)
			}
			byEndpoint[endpoint] = append(byEndpoint[endpoint], id)
		}
	}
	for _, endpoint := range order {
		loadComponents(c, app, parentKey, byEndpoint[endpoint], endpoint)
	}
}
