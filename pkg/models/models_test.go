// SPDX-License-Identifier: Apache-2.0

package models

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestVRFSlug(t *testing.T) {
	tests := []struct {
		name     string
		vrfName  string
		expected string
	}{
		{
			name:     "simple name",
			vrfName:  "production",
			expected: "production",
		},
		{
			name:     "name with spaces",
			vrfName:  "Production VRF",
			expected: "production-vrf",
		},
		{
			name:     "uppercase",
			vrfName:  "MANAGEMENT",
			expected: "management",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vrf := &VRF{Name: tt.vrfName}
			result := vrf.Slug()
			if result != tt.expected {
				t.Errorf("VRF.Slug() = %q, expected %q", result, tt.expected)
			}
		})
	}
}

func TestDeviceConfigSlug(t *testing.T) {
	tests := []struct {
		name       string
		deviceName string
		expected   string
	}{
		{
			name:       "simple name",
			deviceName: "server01",
			expected:   "server01",
		},
		{
			name:       "name with hyphens",
			deviceName: "web-server-01",
			expected:   "web-server-01",
		},
		{
			name:       "name with spaces",
			deviceName: "Web Server 01",
			expected:   "web-server-01",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			device := &DeviceConfig{Name: tt.deviceName}
			result := device.Slug()
			if result != tt.expected {
				t.Errorf("DeviceConfig.Slug() = %q, expected %q", result, tt.expected)
			}
		})
	}
}

func TestSiteModel(t *testing.T) {
	site := Site{
		Name:     "Berlin DC",
		Slug:     "berlin-dc",
		Status:   "active",
		TimeZone: "Europe/Berlin",
	}

	if site.Name != "Berlin DC" {
		t.Errorf("Site.Name = %q, expected %q", site.Name, "Berlin DC")
	}

	if site.Slug != "berlin-dc" {
		t.Errorf("Site.Slug = %q, expected %q", site.Slug, "berlin-dc")
	}
}

func TestVLANModel(t *testing.T) {
	vlan := VLAN{
		Name:     "Management",
		VID:      100,
		SiteSlug: "berlin-dc",
		Status:   "active",
	}

	if vlan.VID != 100 {
		t.Errorf("VLAN.VID = %d, expected %d", vlan.VID, 100)
	}
}

func TestDeviceTypeModel(t *testing.T) {
	dt := DeviceType{
		Model:        "PowerEdge R740",
		Slug:         "poweredge-r740",
		Manufacturer: "Dell",
		UHeight:      2,
		IsFullDepth:  true,
	}

	if dt.UHeight != 2 {
		t.Errorf("DeviceType.UHeight = %v, expected %v", dt.UHeight, 2.0)
	}

	if !dt.IsFullDepth {
		t.Errorf("DeviceType.IsFullDepth = %v, expected %v", dt.IsFullDepth, true)
	}
}

func TestLinkConfig(t *testing.T) {
	link := LinkConfig{
		PeerDevice: "switch-01",
		PeerPort:   "Eth1/1",
		CableType:  "cat6a",
		Length:     2.5,
		LengthUnit: "m",
	}

	if link.PeerDevice != "switch-01" {
		t.Errorf("LinkConfig.PeerDevice = %q, expected %q", link.PeerDevice, "switch-01")
	}

	if link.Length != 2.5 {
		t.Errorf("LinkConfig.Length = %f, expected %f", link.Length, 2.5)
	}
}

// TestDeviceTypeRequiresParentRoleForDeviceBays covers a constraint NetBox
// enforces only at the API: it refuses device bay templates unless the device
// type is a parent, and it does so after the device type itself has been
// written. Catching it in validation keeps the failure in the YAML.
func TestDeviceTypeRequiresParentRoleForDeviceBays(t *testing.T) {
	base := DeviceType{Model: "Chassis", Slug: "chassis", Manufacturer: "Acme"}

	withBays := base
	withBays.DeviceBays = []DeviceBayTemplate{{Name: "Blade-1"}}
	err := withBays.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want device_bays without subdevice_role rejected")
	}
	if !strings.Contains(err.Error(), "subdevice_role") {
		t.Errorf("error = %q, want it to name subdevice_role", err)
	}

	parent := withBays
	parent.SubdeviceRole = "parent"
	if err := parent.Validate(); err != nil {
		t.Errorf("Validate() error = %v, want a parent device type with bays accepted", err)
	}

	// A device type without bays is unaffected by the rule.
	if err := base.Validate(); err != nil {
		t.Errorf("Validate() error = %v, want a device type without bays accepted", err)
	}
}

func TestIsPrimaryIPAcceptsBothPlacements(t *testing.T) {
	// address_role reads naturally either on the interface or beside the
	// address it applies to; NetBox gets the same primary IP from both.
	cases := []struct {
		name string
		dev  InterfaceConfig
		vm   VMInterfaceConfig
		want bool
	}{
		{
			name: "on the interface",
			dev:  InterfaceConfig{AddressRole: "primary", IP: &IPConfig{Address: "10.0.0.1/24"}},
			vm:   VMInterfaceConfig{AddressRole: "primary", IP: &IPConfig{Address: "10.0.0.1/24"}},
			want: true,
		},
		{
			name: "inside the ip mapping",
			dev:  InterfaceConfig{IP: &IPConfig{Address: "10.0.0.1/24", AddressRole: "primary"}},
			vm:   VMInterfaceConfig{IP: &IPConfig{Address: "10.0.0.1/24", AddressRole: "primary"}},
			want: true,
		},
		{
			name: "no role at all",
			dev:  InterfaceConfig{IP: &IPConfig{Address: "10.0.0.1/24"}},
			vm:   VMInterfaceConfig{IP: &IPConfig{Address: "10.0.0.1/24"}},
			want: false,
		},
		{
			name: "role set but no ip",
			dev:  InterfaceConfig{AddressRole: "primary"},
			vm:   VMInterfaceConfig{AddressRole: "primary"},
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.dev.IsPrimaryIP(); got != tc.want {
				t.Errorf("InterfaceConfig.IsPrimaryIP() = %v, want %v", got, tc.want)
			}
			if got := tc.vm.IsPrimaryIP(); got != tc.want {
				t.Errorf("VMInterfaceConfig.IsPrimaryIP() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestViaHopShorthand covers the "device:port" shorthand of a cable path hop
// next to the mapping form, and the error a malformed hop produces.
func TestViaHopShorthand(t *testing.T) {
	var link LinkConfig
	err := yaml.Unmarshal([]byte(`
peer_device: leaf
peer_port: Eth1/2
via:
  - "pp-a:2"
  - { device: pp-b, port: "3", color: blue }
`), &link)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	want := []ViaHop{{Device: "pp-a", Port: "2"}, {Device: "pp-b", Port: "3", Color: "blue"}}
	if len(link.Via) != 2 || link.Via[0] != want[0] || link.Via[1] != want[1] {
		t.Errorf("Via = %+v, want %+v", link.Via, want)
	}
	for _, bad := range []string{`via: ["pp-a"]`, `via: [":2"]`, `via: ["pp-a:"]`} {
		var l LinkConfig
		err := yaml.Unmarshal([]byte("peer_device: x\npeer_port: y\n"+bad), &l)
		if err == nil || !strings.Contains(err.Error(), `must be "device:port"`) {
			t.Errorf("%s: error = %v, want the shorthand explained", bad, err)
		}
	}
}

func TestPrimaryAddresses(t *testing.T) {
	addrs := func(list ...IPConfig) []IPConfig { return list }
	cases := []struct {
		name  string
		iface InterfaceConfig
		want  []string
	}{
		{"single ip, role on the interface",
			InterfaceConfig{AddressRole: "primary", IP: &IPConfig{Address: "10.0.0.1/24"}}, []string{"10.0.0.1/24"}},
		{"dual stack, role on the interface: one per family",
			InterfaceConfig{AddressRole: "primary", IPs: addrs(IPConfig{Address: "10.0.0.1/24"}, IPConfig{Address: "2001:db8::1/64"})},
			[]string{"10.0.0.1/24", "2001:db8::1/64"}},
		{"a marked address wins in its family",
			InterfaceConfig{AddressRole: "primary", IPs: addrs(IPConfig{Address: "10.0.0.1/24"}, IPConfig{Address: "10.0.0.2/24", AddressRole: "primary"}, IPConfig{Address: "2001:db8::1/64"})},
			[]string{"10.0.0.2/24", "2001:db8::1/64"}},
		{"only the marked family without an interface role",
			InterfaceConfig{IPs: addrs(IPConfig{Address: "10.0.0.1/24"}, IPConfig{Address: "2001:db8::1/64", AddressRole: "primary"})},
			[]string{"2001:db8::1/64"}},
		{"no role", InterfaceConfig{IPs: addrs(IPConfig{Address: "10.0.0.1/24"})}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, ip := range tc.iface.PrimaryAddresses() {
				got = append(got, ip.Address)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("PrimaryAddresses() = %v, want %v", got, tc.want)
			}
			vm := VMInterfaceConfig{AddressRole: tc.iface.AddressRole, IP: tc.iface.IP, IPs: tc.iface.IPs}
			var vmGot []string
			for _, ip := range vm.PrimaryAddresses() {
				vmGot = append(vmGot, ip.Address)
			}
			if strings.Join(vmGot, ",") != strings.Join(tc.want, ",") {
				t.Errorf("VM PrimaryAddresses() = %v, want %v", vmGot, tc.want)
			}
		})
	}
}

// Addresses points into the declaration, so a default filled in through it
// is the interface's own.
func TestAddressesAliasTheDeclaration(t *testing.T) {
	iface := InterfaceConfig{IPs: []IPConfig{{Address: "10.0.0.1/24"}}}
	iface.Addresses()[0].VRF = "Prod"
	if iface.IPs[0].VRF != "Prod" {
		t.Errorf("VRF set through Addresses() did not reach the interface: %+v", iface.IPs[0])
	}
}

func TestIPFamily(t *testing.T) {
	for address, want := range map[string]int{
		"10.0.0.1/24": 4, "10.0.0.1": 4, "2001:db8::1/64": 6, "::ffff:10.0.0.1/128": 4, "nope": 0,
	} {
		if got := (&IPConfig{Address: address}).Family(); got != want {
			t.Errorf("Family(%q) = %d, want %d", address, got, want)
		}
	}
}

func TestValidateIPAndIPs(t *testing.T) {
	vm := &VMConfig{Name: "vm", SiteSlug: "s", Interfaces: []VMInterfaceConfig{{
		Name: "eth0", IP: &IPConfig{Address: "10.0.0.1/24"}, IPs: []IPConfig{{Address: "10.0.0.2/24"}, {}},
	}}}
	err := vm.Validate()
	if err == nil || !strings.Contains(err.Error(), "set ip or ips, not both") || !strings.Contains(err.Error(), "ips entry 2: address is required") {
		t.Errorf("Validate() = %v, want both problems reported", err)
	}
}

func TestIPRoleAndStatusChoices(t *testing.T) {
	if err := (&IPAddress{Address: "10.0.0.1/24", Role: "vip", Status: "reserved"}).Validate(); err != nil {
		t.Errorf("valid address rejected: %v", err)
	}
	err := (&IPAddress{Role: "primary", Status: "up"}).Validate()
	for _, want := range []string{"address", `role`, `status`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate() = %v, want it to mention %s", err, want)
		}
	}

	vm := &VMConfig{Name: "vm", SiteSlug: "s", Interfaces: []VMInterfaceConfig{{
		Name: "eth0", IPs: []IPConfig{{Address: "10.0.0.1/24", Role: "loopback"}, {Address: "10.0.0.2/24", Role: "primary"}},
	}}}
	if err := vm.Validate(); err == nil || !strings.Contains(err.Error(), "address 10.0.0.2/24") {
		t.Errorf("Validate() = %v, want the bad role on 10.0.0.2/24 named (address_role is the primary flag)", err)
	}
}

func TestIPAMDefinitionValidation(t *testing.T) {
	cases := []struct {
		name string
		v    Validator
		want string // substring of the error; empty means valid
	}{
		{"aggregate", &Aggregate{Prefix: "10.0.0.0/8", RIR: "rfc1918", DateAdded: "2024-01-15"}, ""},
		{"aggregate with host bits", &Aggregate{Prefix: "10.0.0.1/8", RIR: "r"}, "host bits"},
		{"aggregate without RIR", &Aggregate{Prefix: "10.0.0.0/8"}, "rir"},
		{"aggregate with a bad date", &Aggregate{Prefix: "10.0.0.0/8", RIR: "r", DateAdded: "15.01.2024"}, "YYYY-MM-DD"},
		{"ASN", &ASN{ASN: 4200000001, RIR: "r"}, ""},
		{"ASN zero", &ASN{ASN: 0, RIR: "r"}, "outside"},
		{"ASN too large", &ASN{ASN: 4294967295, RIR: "r"}, "outside"},
		{"route target too long", &RouteTarget{Name: "65000:1234567890123456789"}, "name"},
		{"IP range", &IPRange{StartAddress: "10.0.0.100/24", EndAddress: "10.0.0.150/24"}, ""},
		{"IP range backwards", &IPRange{StartAddress: "10.0.0.150/24", EndAddress: "10.0.0.100/24"}, "before"},
		{"IP range of two lengths", &IPRange{StartAddress: "10.0.0.100/24", EndAddress: "10.0.0.150/25"}, "prefix lengths"},
		{"IP range of two families", &IPRange{StartAddress: "10.0.0.100/24", EndAddress: "2001:db8::1/64"}, "families"},
		{"IP range without length", &IPRange{StartAddress: "10.0.0.100", EndAddress: "10.0.0.150"}, "prefix length"},
		{"RIR", &RIR{Name: "RFC 1918", Slug: "rfc1918"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.v.Validate()
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("Validate() = %v, want valid", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("Validate() = %v, want an error about %q", err, tc.want)
			}
		})
	}
}

func TestServiceValidation(t *testing.T) {
	d := &DeviceConfig{Name: "srv", Services: []ServiceConfig{
		{Name: "ssh", Protocol: "tcp", Ports: []int{22}},
		{Name: "ssh", Protocol: "tcp", Ports: []int{2222}},
		{Name: "x", Protocol: "icmp", Ports: []int{0}},
		{Name: "y", Protocol: "udp"},
	}}
	err := d.Validate()
	for _, want := range []string{"declared twice", `"icmp"`, "port 0", `service "y": ports is required`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate() = %v, want it to mention %s", err, want)
		}
	}
}

// The prune finds a deletions.yaml entry by kind and ID: one without an ID
// could never match, and would be reported as already gone.
func TestDeletionNeedsAnID(t *testing.T) {
	if err := (&Deletion{Kind: "dcim/devices", Key: "old-sw"}).Validate(); err == nil || !strings.Contains(err.Error(), "id") {
		t.Errorf("an entry without id: %v", err)
	}
	if err := (&Deletion{Kind: "dcim/devices", Key: "old-sw", ID: 7}).Validate(); err != nil {
		t.Errorf("a full entry: %v", err)
	}
}
