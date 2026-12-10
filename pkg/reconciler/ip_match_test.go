// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"strconv"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

const addressesPath = "/api/ipam/ip-addresses/"

// ipFixture is a NetBox with a site, a device role and type, and the VRFs
// Prod, Lab and Third.
type ipFixture struct {
	f                *fakeNetBox
	c                *client.NetBoxClient
	prod, lab, third int
}

func newIPFixture(t *testing.T) *ipFixture {
	t.Helper()
	f, c := newFakeNetBox(t)
	prod := f.seed("ipam", "vrfs", client.Object{"name": "Prod"})
	lab := f.seed("ipam", "vrfs", client.Object{"name": "Lab"})
	third := f.seed("ipam", "vrfs", client.Object{"name": "Third"})
	seedDeviceFoundation(t, f, c)
	return &ipFixture{f: f, c: c, prod: utils.GetIDFromObject(prod), lab: utils.GetIDFromObject(lab), third: utils.GetIDFromObject(third)}
}

// devices reconciles the devices and fails the test on an error.
func (x *ipFixture) devices(t *testing.T, devices ...*models.DeviceConfig) {
	t.Helper()
	if err := NewDeviceReconciler(x.c).ReconcileDevices(devices); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
}

// converged runs the devices again and requires that nothing changes.
func (x *ipFixture) converged(t *testing.T, devices ...*models.DeviceConfig) {
	t.Helper()
	x.f.resetMutations()
	x.devices(t, devices...)
	x.f.requireMutationCount(t, 0)
}

func (x *ipFixture) addresses() []client.Object { return x.f.objects("ipam", "ip-addresses") }

// address returns the one NetBox address with that host, failing otherwise.
func (x *ipFixture) address(t *testing.T, host string) client.Object {
	t.Helper()
	var found []client.Object
	for _, obj := range x.addresses() {
		if ipObjectHost(obj) == host {
			found = append(found, obj)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d addresses with host %s, want 1: %v", len(found), host, x.addresses())
	}
	return found[0]
}

func (x *ipFixture) device(t *testing.T, name string) client.Object {
	t.Helper()
	for _, obj := range x.f.objects("dcim", "devices") {
		if obj["name"] == name {
			return obj
		}
	}
	t.Fatalf("no device %s", name)
	return nil
}

// edit changes an object in the fake as a person in the GUI would.
func (f *fakeNetBox) edit(app, endpoint string, id int, change func(client.Object)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.findLocked(app+"/"+endpoint, id))
}

// ipOn declares addresses on an interface.
func ipOn(name string, ips ...models.IPConfig) models.InterfaceConfig {
	return models.InterfaceConfig{Name: name, Type: "1000base-t", IPs: ips}
}

// noPost fails the test if an address was created.
func noAddressCreated(t *testing.T, f *fakeNetBox) {
	t.Helper()
	for _, m := range f.mutationLog() {
		if m.method == "POST" && m.path == addressesPath {
			t.Errorf("an address was created: %v", m.body)
		}
	}
}

// addressPatches returns the PATCHes of addresses.
func addressPatches(f *fakeNetBox) []recordedRequest {
	var out []recordedRequest
	for _, m := range f.mutationLog() {
		if m.method == "PATCH" && strings.HasPrefix(m.path, addressesPath) {
			out = append(out, m)
		}
	}
	return out
}

// A changed mask is the same address: it is updated, not created again.
func TestIPAddressMaskChangeIsAnUpdate(t *testing.T) {
	x := newIPFixture(t)
	dev := testDevice("sw-01", withInterfaces(ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24", VRF: "Prod"})))
	x.devices(t, dev)
	id := utils.GetIDFromObject(x.address(t, "10.0.0.1"))

	dev.Interfaces[0].IPs[0].Address = "10.0.0.1/25"
	x.f.resetMutations()
	x.devices(t, dev)
	noAddressCreated(t, x.f)
	if p := addressPatches(x.f); len(p) != 1 || p[0].body["address"] != "10.0.0.1/25" {
		t.Fatalf("want one PATCH of the mask, got %v", p)
	}
	if got := x.address(t, "10.0.0.1"); utils.GetIDFromObject(got) != id || got["address"] != "10.0.0.1/25" {
		t.Errorf("address = %v, want ID %d with the new mask", got, id)
	}
	x.converged(t, dev)

	// The same for an address on no interface.
	nr := NewNetworkReconciler(x.c)
	vip := []*models.IPAddress{{Address: "10.0.200.10/24", VRF: "Prod"}}
	if err := nr.ReconcileIPAddresses(vip); err != nil {
		t.Fatal(err)
	}
	vip[0].Address = "10.0.200.10/32"
	x.f.resetMutations()
	if err := nr.ReconcileIPAddresses(vip); err != nil {
		t.Fatal(err)
	}
	if muts := x.f.requireMutationCount(t, 1); muts[0].method != "PATCH" || muts[0].body["address"] != "10.0.200.10/32" {
		t.Errorf("want one PATCH of the mask, got %v", muts)
	}
}

// A VRF changed in the YAML moves the address to it.
func TestIPAddressVRFChangeInTheYAMLIsAnUpdate(t *testing.T) {
	x := newIPFixture(t)
	dev := testDevice("sw-01", withInterfaces(ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24", VRF: "Prod"})))
	x.devices(t, dev)
	id := utils.GetIDFromObject(x.address(t, "10.0.0.1"))

	dev.Interfaces[0].IPs[0].VRF = "Lab"
	x.f.resetMutations()
	x.devices(t, dev)
	noAddressCreated(t, x.f)
	p := addressPatches(x.f)
	if len(p) != 1 || utils.GetIDFromObject(p[0].body["vrf"]) != x.lab {
		t.Fatalf("want one PATCH to VRF Lab, got %v", p)
	}
	if got := x.address(t, "10.0.0.1"); utils.GetIDFromObject(got) != id {
		t.Errorf("address = %v, want ID %d", got, id)
	}
	x.converged(t, dev)

	// An address on no interface moves from the global table into a VRF.
	nr := NewNetworkReconciler(x.c)
	vip := []*models.IPAddress{{Address: "10.0.200.10/24"}}
	if err := nr.ReconcileIPAddresses(vip); err != nil {
		t.Fatal(err)
	}
	vip[0].VRF = "Prod"
	x.f.resetMutations()
	if err := nr.ReconcileIPAddresses(vip); err != nil {
		t.Fatal(err)
	}
	if muts := x.f.requireMutationCount(t, 1); muts[0].method != "PATCH" || utils.GetIDFromObject(muts[0].body["vrf"]) != x.prod {
		t.Errorf("want one PATCH to VRF Prod, got %v", muts)
	}
	x.f.resetMutations()
	if err := nr.ReconcileIPAddresses(vip); err != nil {
		t.Fatal(err)
	}
	x.f.requireMutationCount(t, 0)
}

// A VRF changed by hand in NetBox is changed back, not created again (D12).
func TestIPAddressVRFChangedInTheGUIIsReverted(t *testing.T) {
	x := newIPFixture(t)
	dev := testDevice("sw-01", withInterfaces(ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24", VRF: "Prod"})))
	x.devices(t, dev)
	id := utils.GetIDFromObject(x.address(t, "10.0.0.1"))
	x.f.edit("ipam", "ip-addresses", id, func(obj client.Object) {
		obj["vrf"] = map[string]interface{}{"id": x.lab, "name": "Lab"}
		obj["address"] = "10.0.0.1/16"
	})

	x.f.resetMutations()
	x.devices(t, dev)
	noAddressCreated(t, x.f)
	p := addressPatches(x.f)
	if len(p) != 1 || utils.GetIDFromObject(p[0].body["vrf"]) != x.prod || p[0].body["address"] != "10.0.0.1/24" {
		t.Fatalf("want one PATCH back to VRF Prod and /24, got %v", p)
	}
	x.converged(t, dev)

	// The same for VMs.
	vm := &models.VMConfig{Name: "web-01", SiteSlug: testSiteSlug}
	vm.Interfaces = []models.VMInterfaceConfig{{Name: "eth0", IPs: []models.IPConfig{{Address: "10.1.0.1/24", VRF: "Prod"}}}}
	vr := NewVirtualizationReconciler(x.c)
	if err := vr.ReconcileVMs([]*models.VMConfig{vm}); err != nil {
		t.Fatal(err)
	}
	vmAddr := utils.GetIDFromObject(x.address(t, "10.1.0.1"))
	x.f.edit("ipam", "ip-addresses", vmAddr, func(obj client.Object) { obj["vrf"] = nil })
	x.f.resetMutations()
	if err := vr.ReconcileVMs([]*models.VMConfig{vm}); err != nil {
		t.Fatal(err)
	}
	noAddressCreated(t, x.f)
	if p := addressPatches(x.f); len(p) != 1 || utils.GetIDFromObject(p[0].body["vrf"]) != x.prod {
		t.Fatalf("want one PATCH back to VRF Prod, got %v", p)
	}
	x.f.resetMutations()
	if err := vr.ReconcileVMs([]*models.VMConfig{vm}); err != nil {
		t.Fatal(err)
	}
	x.f.requireMutationCount(t, 0)
}

// A primary IP moved to another device stops being the old device's primary
// IP before it is reassigned (NetBox refuses otherwise), is updated once and
// becomes the new device's primary IP. A --dry-run plans the release.
func TestPrimaryIPMovesToAnotherDevice(t *testing.T) {
	x := newIPFixture(t)
	primary := models.IPConfig{Address: "10.0.0.1/24", VRF: "Prod", AddressRole: "primary"}
	sw1 := testDevice("sw-01", withInterfaces(ipOn("eth0", primary)))
	sw2 := testDevice("sw-02", withInterfaces(ipOn("eth0")))
	x.devices(t, sw1, sw2)
	id := utils.GetIDFromObject(x.address(t, "10.0.0.1"))
	if utils.GetIDFromObject(x.device(t, "sw-01")["primary_ip4"]) != id {
		t.Fatalf("sw-01 primary_ip4 = %v, want %d", x.device(t, "sw-01")["primary_ip4"], id)
	}
	sw1ID := utils.GetIDFromObject(x.device(t, "sw-01"))
	sw2ID := utils.GetIDFromObject(x.device(t, "sw-02"))

	moved1 := testDevice("sw-01", withInterfaces(ipOn("eth0")))
	moved2 := testDevice("sw-02", withInterfaces(ipOn("eth0", primary)))

	x.c.SetDryRun(true)
	before := len(x.c.Recorder().Records())
	x.devices(t, moved1, moved2)
	x.c.SetDryRun(false)
	released := false
	for _, r := range x.c.Recorder().Records()[before:] {
		if r.Endpoint == "devices" && r.ID == sw1ID {
			if v, ok := r.Fields["primary_ip4"]; ok && v == nil {
				released = true
			}
		}
	}
	if !released {
		t.Errorf("the plan does not release the primary IP of sw-01: %+v", x.c.Recorder().Changes())
	}

	x.f.resetMutations()
	x.devices(t, moved1, moved2)
	noAddressCreated(t, x.f)
	releaseAt, moveAt := -1, -1
	moves := 0
	for i, m := range x.f.mutationLog() {
		switch {
		case m.path == "/api/dcim/devices/"+strconv.Itoa(sw1ID)+"/" && m.body["primary_ip4"] == nil:
			if _, ok := m.body["primary_ip4"]; ok {
				releaseAt = i
			}
		case m.path == addressesPath+strconv.Itoa(id)+"/":
			moveAt = i
			moves++
		}
	}
	if moves != 1 || releaseAt < 0 || releaseAt > moveAt {
		t.Fatalf("want the release of sw-01's primary IP before one update of the address, got %v", x.f.mutationLog())
	}
	if got := x.device(t, "sw-02")["primary_ip4"]; utils.GetIDFromObject(got) != id {
		t.Errorf("sw-02 primary_ip4 = %v, want %d", got, id)
	}
	if got := x.device(t, "sw-01")["primary_ip4"]; got != nil {
		t.Errorf("sw-01 primary_ip4 = %v, want none", got)
	}
	addr := x.address(t, "10.0.0.1")
	iface := x.f.findLockedCopy("dcim", "interfaces", utils.GetIDFromObject(addr["assigned_object_id"]))
	if utils.GetIDFromObject(iface["device"]) != sw2ID {
		t.Errorf("address is on %v, want an interface of sw-02", iface)
	}
	x.converged(t, moved1, moved2)
}

// A primary IP moved to another VM is released on the old one first.
func TestPrimaryIPMovesToAnotherVM(t *testing.T) {
	x := newIPFixture(t)
	vm := func(name string, ips ...models.IPConfig) *models.VMConfig {
		v := &models.VMConfig{Name: name, SiteSlug: testSiteSlug}
		v.Interfaces = []models.VMInterfaceConfig{{Name: "eth0", IPs: ips}}
		return v
	}
	primary := models.IPConfig{Address: "10.1.0.1/24", AddressRole: "primary"}
	vr := NewVirtualizationReconciler(x.c)
	if err := vr.ReconcileVMs([]*models.VMConfig{vm("a", primary), vm("b")}); err != nil {
		t.Fatal(err)
	}
	id := utils.GetIDFromObject(x.address(t, "10.1.0.1"))
	after := []*models.VMConfig{vm("b", primary), vm("a")}
	x.f.resetMutations()
	if err := vr.ReconcileVMs(after); err != nil {
		t.Fatal(err)
	}
	noAddressCreated(t, x.f)
	for _, obj := range x.f.objects("virtualization", "virtual-machines") {
		want := 0
		if obj["name"] == "b" {
			want = id
		}
		if utils.GetIDFromObject(obj["primary_ip4"]) != want {
			t.Errorf("VM %v primary_ip4 = %v, want %d", obj["name"], obj["primary_ip4"], want)
		}
	}
	x.f.resetMutations()
	if err := vr.ReconcileVMs(after); err != nil {
		t.Fatal(err)
	}
	x.f.requireMutationCount(t, 0)
}

// Two addresses with the host of a declared one in other VRFs, both
// undeclared: it is not clear which one moved, so nothing is written.
func TestIPAddressTwoCandidatesInOtherVRFsIsAnError(t *testing.T) {
	x := newIPFixture(t)
	x.devices(t, testDevice("sw-01", withInterfaces(
		ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24", VRF: "Prod"}),
		ipOn("eth1", models.IPConfig{Address: "10.0.0.1/24", VRF: "Lab"}))))

	x.f.resetMutations()
	err := NewDeviceReconciler(x.c).ReconcileDevices([]*models.DeviceConfig{testDevice("sw-01", withInterfaces(
		ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24", VRF: "Third"}),
		ipOn("eth1")))})
	if err == nil || !strings.Contains(err.Error(), "not clear which") {
		t.Fatalf("error = %v, want one naming both candidates", err)
	}
	x.f.requireMutationCount(t, 0)
}

// An address of another device with the same host in another VRF is not
// taken: it is that device's.
func TestIPAddressOfAnotherDeviceIsNotTaken(t *testing.T) {
	x := newIPFixture(t)
	sw2 := testDevice("sw-02", withInterfaces(ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24", VRF: "Lab"})))
	x.devices(t, sw2)
	theirs := utils.GetIDFromObject(x.address(t, "10.0.0.1"))

	// sw-02 is outside this run (as with --device sw-01).
	sw1 := testDevice("sw-01", withInterfaces(ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24", VRF: "Prod"})))
	x.devices(t, sw1)
	if n := len(x.addresses()); n != 2 {
		t.Fatalf("%d addresses, want sw-02's and a new one: %v", n, x.addresses())
	}
	for _, obj := range x.addresses() {
		if utils.GetIDFromObject(obj) == theirs && utils.GetIDFromObject(obj["vrf"]) != x.lab {
			t.Errorf("sw-02's address was moved: %v", obj)
		}
	}
	x.converged(t, sw1, sw2)
}

// An address NetBox holds without the tag is adopted, whatever its mask.
func TestUntaggedIPAddressIsAdopted(t *testing.T) {
	x := newIPFixture(t)
	untagged := x.f.seed("ipam", "ip-addresses", client.Object{
		"address": "10.0.0.5/32", "vrf": map[string]interface{}{"id": x.prod, "name": "Prod"}, "status": "active"})
	// The same host in another VRF is another address.
	x.f.seed("ipam", "ip-addresses", client.Object{
		"address": "10.0.0.5/24", "vrf": map[string]interface{}{"id": x.lab, "name": "Lab"}, "status": "active"})
	dev := testDevice("sw-01", withInterfaces(ipOn("eth0", models.IPConfig{Address: "10.0.0.5/24", VRF: "Prod"})))
	x.f.resetMutations()
	x.devices(t, dev)
	noAddressCreated(t, x.f)
	p := addressPatches(x.f)
	if len(p) != 1 || p[0].path != addressesPath+strconv.Itoa(utils.GetIDFromObject(untagged))+"/" || p[0].body["address"] != "10.0.0.5/24" {
		t.Fatalf("want one PATCH of the untagged address, got %v", p)
	}
	x.converged(t, dev)

	// An address on an interface without a VRF is found in any VRF.
	x.f.seed("ipam", "ip-addresses", client.Object{
		"address": "10.0.0.6/24", "vrf": map[string]interface{}{"id": x.third, "name": "Third"}, "status": "active"})
	dev.Interfaces[0].IPs = append(dev.Interfaces[0].IPs, models.IPConfig{Address: "10.0.0.6/24"})
	x.f.resetMutations()
	x.devices(t, dev)
	noAddressCreated(t, x.f)
	x.converged(t, dev)
	if got := x.address(t, "10.0.0.6"); utils.GetIDFromObject(got["vrf"]) != x.third {
		t.Errorf("address = %v, want it left in VRF Third", got)
	}
}

// An address on an interface without a VRF whose host two managed addresses
// have, in two VRFs, is not guessed.
func TestIPAddressWithoutVRFHeldInTwoVRFsIsAnError(t *testing.T) {
	x := newIPFixture(t)
	x.devices(t, testDevice("sw-01", withInterfaces(
		ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24", VRF: "Prod"}),
		ipOn("eth1", models.IPConfig{Address: "10.0.0.1/24", VRF: "Lab"}))))
	x.f.resetMutations()
	err := NewDeviceReconciler(x.c).ReconcileDevices([]*models.DeviceConfig{testDevice("sw-01", withInterfaces(
		ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24", VRF: "Prod"}),
		ipOn("eth1", models.IPConfig{Address: "10.0.0.1/24", VRF: "Lab"}),
		ipOn("eth2", models.IPConfig{Address: "10.0.0.1/24"})))})
	if err == nil || !strings.Contains(err.Error(), "declares no VRF") {
		t.Fatalf("error = %v, want the address without a VRF refused", err)
	}
	x.f.requireMutationCount(t, 0)
}

// 15e A1 follow-up: tagged addresses of the host on another device are not
// the declaration's, however many there are: no error, and the declared one
// is created in the global table next to them.
func TestIPAddressWithoutVRFIgnoresTwoOnAnotherDevice(t *testing.T) {
	x := newIPFixture(t)
	sw1 := testDevice("sw-01", withInterfaces(
		ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24", VRF: "Prod"}),
		ipOn("eth1", models.IPConfig{Address: "10.0.0.1/24", VRF: "Lab"})))
	x.devices(t, sw1)
	theirs := x.addresses()
	sw2 := testDevice("sw-02", withInterfaces(ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24"})))
	x.devices(t, sw1, sw2)
	if n := len(x.addresses()); n != 3 {
		t.Fatalf("%d addresses, want sw-01's two and a new one for sw-02: %v", n, x.addresses())
	}
	for _, obj := range x.addresses() {
		mine := true
		for _, was := range theirs {
			if utils.GetIDFromObject(was) == utils.GetIDFromObject(obj) {
				mine = false
				if utils.GetIDFromObject(was["vrf"]) != utils.GetIDFromObject(obj["vrf"]) ||
					utils.GetIDFromObject(was["assigned_object_id"]) != utils.GetIDFromObject(obj["assigned_object_id"]) {
					t.Errorf("sw-01's address was changed: %v, was %v", obj, was)
				}
			}
		}
		if mine && obj["vrf"] != nil {
			t.Errorf("sw-02's address = %v, want it in the global table", obj)
		}
	}
	x.converged(t, sw1, sw2)
}

// An address or a prefix whose VRF does not resolve is skipped, never looked
// up without it, and keeps its endpoint out of pruning.
func TestUnresolvedVRFSkipsAddressesAndPrefixes(t *testing.T) {
	x := newIPFixture(t)
	orphan := x.f.seed("ipam", "ip-addresses", client.Object{"address": "10.9.9.9/24", "tags": managedTags(x.c)})
	orphanPrefix := x.f.seed("ipam", "prefixes", client.Object{"prefix": "10.9.0.0/16", "tags": managedTags(x.c)})
	x.f.resetMutations()

	dev := testDevice("sw-01", withInterfaces(ipOn("eth0", models.IPConfig{Address: "10.0.0.9/24", VRF: "Nowhere"})))
	x.devices(t, dev)
	vm := &models.VMConfig{Name: "web-01", SiteSlug: testSiteSlug}
	vm.Interfaces = []models.VMInterfaceConfig{{Name: "eth0", IPs: []models.IPConfig{{Address: "10.0.1.9/24", VRF: "Nowhere"}}}}
	if err := NewVirtualizationReconciler(x.c).ReconcileVMs([]*models.VMConfig{vm}); err != nil {
		t.Fatal(err)
	}
	if err := NewNetworkReconciler(x.c).ReconcilePrefixes([]*models.Prefix{{Prefix: "10.0.0.0/24", VRFName: "Nowhere"}}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{addressesPath, "/api/ipam/prefixes/"} {
		for _, q := range x.f.listQueries(path) {
			if strings.Contains(q, "10.0.0.9") || strings.Contains(q, "10.0.1.9") || strings.Contains(q, "10.0.0.0") {
				t.Errorf("an object with an unresolved VRF was looked up: %s?%s", path, q)
			}
		}
	}
	if n := len(x.addresses()); n != 1 {
		t.Errorf("%d addresses, want only the seeded one: %v", n, x.addresses())
	}
	if n := len(x.f.objects("ipam", "prefixes")); n != 1 {
		t.Errorf("%d prefixes, want only the seeded one", n)
	}

	if err := x.c.Prune([]client.PruneTarget{{App: "ipam", Endpoint: "ip-addresses"}, {App: "ipam", Endpoint: "prefixes"}}); err != nil {
		t.Fatal(err)
	}
	if x.f.findLockedCopy("ipam", "ip-addresses", utils.GetIDFromObject(orphan)) == nil ||
		x.f.findLockedCopy("ipam", "prefixes", utils.GetIDFromObject(orphanPrefix)) == nil {
		t.Errorf("a prune after a skipped address or prefix deleted managed objects")
	}
}

// A prefix in a VRF only planned in this --dry-run is planned as new, not
// looked up in every VRF.
func TestPrefixInPlannedVRFIsNew(t *testing.T) {
	x := newIPFixture(t)
	x.f.seed("ipam", "prefixes", client.Object{"prefix": "10.0.0.0/24", "vrf": map[string]interface{}{"id": x.lab}})
	x.c.SetDryRun(true)
	x.c.Cache().Register("vrfs", 0, "Planned")
	x.f.resetMutations()
	if err := NewNetworkReconciler(x.c).ReconcilePrefixes([]*models.Prefix{{Prefix: "10.0.0.0/24", VRFName: "Planned"}}); err != nil {
		t.Fatal(err)
	}
	if n := x.f.listCount("/api/ipam/prefixes/"); n != 0 {
		t.Errorf("%d prefix lookups, want none", n)
	}
	creates := 0
	for _, r := range x.c.Recorder().Changes() {
		if r.Endpoint == "prefixes" && r.Action == client.ActionCreate {
			creates++
		}
	}
	if creates != 1 {
		t.Errorf("planned %d prefix creates, want 1", creates)
	}
}

// 15e A1: an address on an interface without a VRF is not the tagged address
// of its host on another device. sw-01 keeps its address in VRF Lab, sw-02
// gets its own in the global table, and the second run changes nothing.
func TestIPAddressWithoutVRFDoesNotTakeAnotherDevicesAddress(t *testing.T) {
	x := newIPFixture(t)
	sw1 := testDevice("sw-01", withInterfaces(ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24", VRF: "Lab"})))
	x.devices(t, sw1)
	theirs := x.address(t, "10.0.0.1")
	theirIface := utils.GetIDFromObject(theirs["assigned_object_id"])

	sw2 := testDevice("sw-02", withInterfaces(ipOn("eth0", models.IPConfig{Address: "10.0.0.1/24"})))
	x.devices(t, sw1, sw2)
	if n := len(x.addresses()); n != 2 {
		t.Fatalf("%d addresses, want sw-01's and a new one for sw-02: %v", n, x.addresses())
	}
	for _, obj := range x.addresses() {
		if utils.GetIDFromObject(obj) != utils.GetIDFromObject(theirs) {
			if obj["vrf"] != nil {
				t.Errorf("sw-02's address = %v, want it in the global table", obj)
			}
			continue
		}
		if utils.GetIDFromObject(obj["vrf"]) != x.lab || utils.GetIDFromObject(obj["assigned_object_id"]) != theirIface {
			t.Errorf("sw-01's address was taken: %v", obj)
		}
	}
	x.converged(t, sw1, sw2)
}

// 15e A2: an untagged address of the host on another (unmanaged) device is
// never adopted for an address without a VRF: it stays where it is, and the
// declared one is created in the global table.
func TestIPAddressWithoutVRFDoesNotAdoptAnotherDevicesAddress(t *testing.T) {
	x := newIPFixture(t)
	other := x.f.seed("dcim", "devices", client.Object{"name": "hand-made"})
	otherIface := x.f.seed("dcim", "interfaces", client.Object{"name": "eth0", "device": map[string]interface{}{"id": other["id"]}})
	theirs := x.f.seed("ipam", "ip-addresses", client.Object{"address": "10.0.0.7/24", "status": "active",
		"vrf": map[string]interface{}{"id": x.lab, "name": "Lab"}, "assigned_object_type": "dcim.interface", "assigned_object_id": otherIface["id"]})

	sw1 := testDevice("sw-01", withInterfaces(ipOn("eth0", models.IPConfig{Address: "10.0.0.7/24"})))
	x.devices(t, sw1)
	if n := len(x.addresses()); n != 2 {
		t.Fatalf("%d addresses, want the hand-made one and a new one for sw-01: %v", n, x.addresses())
	}
	for _, obj := range x.addresses() {
		if utils.GetIDFromObject(obj) == utils.GetIDFromObject(theirs) {
			if x.c.HasManagedTag(obj) || utils.GetIDFromObject(obj["assigned_object_id"]) != utils.GetIDFromObject(otherIface) {
				t.Errorf("the hand-made device's address was adopted: %v", obj)
			}
		} else if obj["vrf"] != nil {
			t.Errorf("sw-01's address = %v, want it in the global table", obj)
		}
	}
	x.converged(t, sw1)
}

// findLockedCopy returns the stored object with that ID, or nil.
func (f *fakeNetBox) findLockedCopy(app, endpoint string, id int) client.Object {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.findLocked(app+"/"+endpoint, id)
}
