// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// A dual-stack interface marked primary declares both addresses and makes
// each the primary IP of its family.
func TestReconcileDevicesDualStackInterface(t *testing.T) {
	f, c := newFakeNetBox(t)
	seedDeviceFoundation(t, f, c)

	iface := testInterface("eth0", "1000base-t")
	iface.AddressRole = "primary"
	iface.IPs = []models.IPConfig{
		{Address: "10.0.0.1/24"},
		{Address: "2001:db8::1/64", DNSName: "sw-01.example.com"},
		{Address: "10.0.0.2/24", Description: "secondary"},
	}
	devices := []*models.DeviceConfig{testDevice("sw-01", withInterfaces(iface))}

	if err := NewDeviceReconciler(c).ReconcileDevices(devices); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}

	ips := f.objects("ipam", "ip-addresses")
	if len(ips) != 3 {
		t.Fatalf("expected 3 IP addresses, got %d: %v", len(ips), ips)
	}
	byAddress := map[string]int{}
	for _, ip := range ips {
		byAddress[ip["address"].(string)] = utils.GetIDFromObject(ip)
	}
	dev := f.objects("dcim", "devices")[0]
	if got := utils.GetIDFromObject(dev["primary_ip4"]); got != byAddress["10.0.0.1/24"] {
		t.Errorf("primary_ip4 = %v, want the first IPv4 address (%d)", dev["primary_ip4"], byAddress["10.0.0.1/24"])
	}
	if got := utils.GetIDFromObject(dev["primary_ip6"]); got != byAddress["2001:db8::1/64"] {
		t.Errorf("primary_ip6 = %v, want the IPv6 address (%d)", dev["primary_ip6"], byAddress["2001:db8::1/64"])
	}

	// A second run changes nothing.
	f.resetMutations()
	if err := NewDeviceReconciler(c).ReconcileDevices(devices); err != nil {
		t.Fatalf("second ReconcileDevices() error = %v", err)
	}
	f.requireMutationCount(t, 0)
}

// An address marked primary itself wins over the first address of its family.
func TestReconcileVMsPrimaryMarkedOnAddress(t *testing.T) {
	f, c := newFakeNetBox(t)
	f.seed("dcim", "sites", client.Object{"name": "Berlin DC", "slug": "berlin-dc"})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}

	vm := &models.VMConfig{Name: "web-01", SiteSlug: "berlin-dc"}
	vm.Interfaces = []models.VMInterfaceConfig{{
		Name: "eth0",
		IPs: []models.IPConfig{
			{Address: "10.0.100.21/24"},
			{Address: "10.0.100.22/24", AddressRole: "primary"},
		},
	}}
	if err := NewVirtualizationReconciler(c).ReconcileVMs([]*models.VMConfig{vm}); err != nil {
		t.Fatalf("ReconcileVMs() error = %v", err)
	}

	ips := f.objects("ipam", "ip-addresses")
	if len(ips) != 2 {
		t.Fatalf("expected 2 IP addresses, got %d", len(ips))
	}
	var marked int
	for _, ip := range ips {
		if ip["address"] == "10.0.100.22/24" {
			marked = utils.GetIDFromObject(ip)
		}
	}
	stored := f.objects("virtualization", "virtual-machines")[0]
	if got := utils.GetIDFromObject(stored["primary_ip4"]); got != marked {
		t.Errorf("primary_ip4 = %v, want the address marked primary (%d)", stored["primary_ip4"], marked)
	}
	if stored["primary_ip6"] != nil {
		t.Errorf("primary_ip6 = %v, want none", stored["primary_ip6"])
	}
}
