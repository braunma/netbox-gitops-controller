// SPDX-License-Identifier: Apache-2.0

package client

import "testing"

func keptAddr(id int, address string) Object {
	return Object{"id": float64(id), "address": address, "vrf": map[string]interface{}{"id": float64(5)},
		"tags": []interface{}{map[string]interface{}{"id": float64(1), "slug": "gitops"}}}
}

// Addresses an address match read answer the by-ID lookup of applying a
// matched one, until the run writes to it, and nothing else.
func TestKeptAddressesAnswerByIDUntilWritten(t *testing.T) {
	cs, c := newComponentServer(t, keptAddr(1, "10.0.0.1/24"), keptAddr(2, "10.0.0.2/24"))
	release := c.KeepAddresses([]Object{keptAddr(1, "10.0.0.1/24"), keptAddr(2, "10.0.0.2/24")})
	defer release()

	if _, err := c.ApplyByID("ipam", "ip-addresses", 2, "10.0.0.2/24", map[string]interface{}{"address": "10.0.0.2/24"}); err != nil {
		t.Fatalf("ApplyByID error = %v", err)
	}
	if lists, writes := cs.counts(); lists != 0 || writes != 0 {
		t.Fatalf("an unchanged kept address cost %d list(s) and %d write(s), want none", lists, writes)
	}
	if _, ok := c.components.lookup("ipam", "ip-addresses", map[string]interface{}{"address": "10.0.0.1/24", "vrf_id": 5}); ok {
		t.Error("kept addresses answered a lookup by address")
	}
	if err := c.Update("ipam", "ip-addresses", 2, map[string]interface{}{"description": "x"}); err != nil {
		t.Fatalf("Update error = %v", err)
	}
	if _, ok := c.components.lookup("ipam", "ip-addresses", map[string]interface{}{"id": 2}); ok {
		t.Error("a written address was answered from the snapshot")
	}
	if _, ok := c.components.lookup("ipam", "ip-addresses", map[string]interface{}{"id": 1}); !ok {
		t.Error("an address the run did not write was not answered")
	}
	release()
	if _, ok := c.components.lookup("ipam", "ip-addresses", map[string]interface{}{"id": 1}); ok {
		t.Error("a released snapshot still answers")
	}
}

// A preloaded routing table answers by ID too, and hands out its list.
func TestPreloadedAddressesAnswerByID(t *testing.T) {
	_, c := newComponentServer(t, keptAddr(1, "10.0.0.1/24"))
	defer c.PreloadAddresses(5)()
	if got, ok := c.PreloadedAddresses(5); !ok || len(got) != 1 {
		t.Fatalf("PreloadedAddresses(5) = %v, %v; want the table", got, ok)
	}
	if _, ok := c.PreloadedAddresses("null"); ok {
		t.Error("a table that was not loaded was handed out")
	}
	if _, ok := c.components.lookup("ipam", "ip-addresses", map[string]interface{}{"id": 1}); !ok {
		t.Error("the table did not answer by ID")
	}
	if _, ok := c.components.lookup("ipam", "ip-addresses", map[string]interface{}{"id": 1, "vrf_id": 5}); ok {
		t.Error("the table answered an ID lookup with another filter")
	}
}
