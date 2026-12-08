// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/models"
)

// baseDataset is a minimal but complete set of definitions: two racks at one
// site, a 2U server type with an iDRAC and two NICs, and a 1U switch type.
func baseDataset() Dataset {
	return Dataset{
		Sites: []*models.Site{{Name: "Berlin", Slug: "berlin"}},
		Racks: []*models.Rack{
			{Name: "Rack A01", Slug: "rack-a01", SiteSlug: "berlin"},
			{Name: "Rack A02", Slug: "rack-a02", SiteSlug: "berlin"},
		},
		Roles: []*models.Role{
			{Name: "Server", Slug: "server", Color: "4caf50"},
			{Name: "Leaf", Slug: "leaf", Color: "2196f3"},
		},
		VRFs:     []*models.VRF{{Name: "Production"}},
		VLANs:    []*models.VLAN{{Name: "Servers", VID: 20, SiteSlug: "berlin"}},
		Prefixes: []*models.Prefix{{Prefix: "10.0.0.0/16"}},
		DeviceTypes: []*models.DeviceType{
			{
				Model: "R740", Slug: "r740", Manufacturer: "Dell", UHeight: 2,
				Interfaces: []models.InterfaceTemplate{
					{Name: "idrac", Type: "1000base-t", MgmtOnly: true},
					{Name: "eth0", Type: "25gbase-x-sfp28"},
					{Name: "eth1", Type: "25gbase-x-sfp28"},
				},
				ModuleBays: []models.ModuleBayTemplate{{Name: "OCP-1"}},
			},
			{
				Model: "Leaf", Slug: "leaf-sw", Manufacturer: "Dell", UHeight: 1,
				Interfaces: []models.InterfaceTemplate{
					{Name: "Eth1/1", Type: "25gbase-x-sfp28"},
					{Name: "Eth1/2", Type: "25gbase-x-sfp28"},
				},
			},
		},
		ModuleTypes: []*models.ModuleType{
			{Model: "OCP 25G", Slug: "ocp-25g", Manufacturer: "Dell"},
		},
	}
}

func server(name string, position int) *models.DeviceConfig {
	return &models.DeviceConfig{
		Name: name, SiteSlug: "berlin", RoleSlug: "server",
		DeviceTypeSlug: "r740", RackSlug: "rack-a01", Position: position, Face: "front",
	}
}

// findingsFor returns the messages of every finding produced by the named check.
func findingsFor(findings []Finding, check string) []Finding {
	var out []Finding
	for _, f := range findings {
		if f.Check == check {
			out = append(out, f)
		}
	}
	return out
}

func assertCheck(t *testing.T, findings []Finding, check string, want int) []Finding {
	t.Helper()
	got := findingsFor(findings, check)
	if len(got) != want {
		t.Errorf("check %q: got %d findings, want %d\nall findings:\n%s",
			check, len(got), want, render(findings))
	}
	return got
}

func render(findings []Finding) string {
	var b strings.Builder
	for _, f := range findings {
		b.WriteString("  " + f.String() + "\n")
	}
	if b.Len() == 0 {
		return "  (none)\n"
	}
	return b.String()
}

func TestCleanDatasetHasNoFindings(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "idrac", IP: &models.IPConfig{Address: "10.0.10.1/24"}},
		{
			Name:        "eth0",
			IP:          &models.IPConfig{Address: "10.0.20.1/24", VRF: "Production"},
			AddressRole: "primary",
			Link:        &models.LinkConfig{PeerDevice: "leaf-01", PeerPort: "Eth1/1"},
		},
	}
	leaf := &models.DeviceConfig{
		Name: "leaf-01", SiteSlug: "berlin", RoleSlug: "leaf",
		DeviceTypeSlug: "leaf-sw", RackSlug: "rack-a01", Position: 40, Face: "front",
		Interfaces: []models.InterfaceConfig{
			{Name: "Eth1/1", Mode: "access", UntaggedVLAN: "Servers"},
		},
	}
	ds.Devices = []*models.DeviceConfig{srv, leaf}

	if findings := Check(ds, Options{}); len(findings) != 0 {
		t.Errorf("expected a clean dataset to produce no findings, got:\n%s", render(findings))
	}
}

func TestDuplicateDeviceName(t *testing.T) {
	ds := baseDataset()
	ds.Devices = []*models.DeviceConfig{server("srv-01", 10), server("srv-01", 20)}

	assertCheck(t, Check(ds, Options{}), "duplicate-device", 1)
}

func TestUnknownReferences(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.SiteSlug = "berln"
	srv.RoleSlug = "srvr"
	srv.RackSlug = "rack-z99"
	srv.DeviceTypeSlug = "r470"
	ds.Devices = []*models.DeviceConfig{srv}

	findings := Check(ds, Options{})
	for _, check := range []string{"unknown-site", "unknown-role", "unknown-rack", "unknown-device-type"} {
		got := assertCheck(t, findings, check, 1)
		if len(got) == 1 && got[0].Severity != Error {
			t.Errorf("check %q: got severity %v, want error", check, got[0].Severity)
		}
	}
}

func TestUnknownReferencesDemotedByOption(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.SiteSlug = "berln"
	ds.Devices = []*models.DeviceConfig{srv}

	got := assertCheck(t, Check(ds, Options{AllowUndeclaredRefs: true}), "unknown-site", 1)
	if len(got) == 1 && got[0].Severity != Warning {
		t.Errorf("got severity %v, want warning with AllowUndeclaredRefs", got[0].Severity)
	}
}

// A repository that declares no sites at all does not manage sites, so a
// site reference points at an object created elsewhere and is not a finding.
func TestUndeclaredKindIsNotReported(t *testing.T) {
	ds := baseDataset()
	ds.Sites = nil
	srv := server("srv-01", 10)
	srv.SiteSlug = "somewhere-else"
	ds.Devices = []*models.DeviceConfig{srv}

	assertCheck(t, Check(ds, Options{}), "unknown-site", 0)
}

func TestRackCollision(t *testing.T) {
	ds := baseDataset()
	// The R740 is 2U: a device at U10 fills U10 and U11.
	ds.Devices = []*models.DeviceConfig{server("srv-01", 10), server("srv-02", 11)}

	got := assertCheck(t, Check(ds, Options{}), "rack-collision", 1)
	if len(got) == 1 && !strings.Contains(got[0].Message, "srv-01") {
		t.Errorf("collision message should name the other device, got %q", got[0].Message)
	}
}

func TestRackCollisionIgnoresOppositeFaceAndOtherRacks(t *testing.T) {
	ds := baseDataset()
	rear := server("srv-02", 10)
	rear.Face = "rear"
	other := server("srv-03", 10)
	other.RackSlug = "rack-a02"
	ds.Devices = []*models.DeviceConfig{server("srv-01", 10), rear, other}

	assertCheck(t, Check(ds, Options{}), "rack-collision", 0)
}

func TestRackCollisionSkipsChildDevices(t *testing.T) {
	ds := baseDataset()
	ds.DeviceTypes = append(ds.DeviceTypes, &models.DeviceType{
		Model: "Node", Slug: "node", Manufacturer: "Dell", UHeight: 0, SubdeviceRole: "child",
	})
	chassis := server("chassis-01", 10)
	node := server("node-01", 10)
	node.DeviceTypeSlug = "node"
	ds.Devices = []*models.DeviceConfig{chassis, node}

	assertCheck(t, Check(ds, Options{}), "rack-collision", 0)
}

func TestDuplicateIP(t *testing.T) {
	ds := baseDataset()
	a := server("srv-01", 10)
	a.Interfaces = []models.InterfaceConfig{{Name: "idrac", IP: &models.IPConfig{Address: "10.0.10.1/24"}}}
	b := server("srv-02", 20)
	b.Interfaces = []models.InterfaceConfig{{Name: "idrac", IP: &models.IPConfig{Address: "10.0.10.1/24"}}}
	ds.Devices = []*models.DeviceConfig{a, b}

	got := assertCheck(t, Check(ds, Options{}), "duplicate-ip", 1)
	if len(got) == 1 && !strings.Contains(got[0].Message, "srv-01") {
		t.Errorf("duplicate message should name the first owner, got %q", got[0].Message)
	}
}

// NetBox scopes address uniqueness per VRF, so the same address in two VRFs is
// legitimate.
func TestDuplicateIPAcrossVRFsIsAllowed(t *testing.T) {
	ds := baseDataset()
	ds.VRFs = append(ds.VRFs, &models.VRF{Name: "Lab"})
	a := server("srv-01", 10)
	a.Interfaces = []models.InterfaceConfig{{Name: "eth0", IP: &models.IPConfig{Address: "10.0.10.1/24", VRF: "Production"}}}
	b := server("srv-02", 20)
	b.Interfaces = []models.InterfaceConfig{{Name: "eth0", IP: &models.IPConfig{Address: "10.0.10.1/24", VRF: "Lab"}}}
	ds.Devices = []*models.DeviceConfig{a, b}

	assertCheck(t, Check(ds, Options{}), "duplicate-ip", 0)
}

func TestIPShapeFindings(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "idrac", IP: &models.IPConfig{Address: "10.0.10.0/24"}},
		{Name: "eth0", IP: &models.IPConfig{Address: "10.0.10.255/24"}},
		{Name: "eth1", IP: &models.IPConfig{Address: "not-an-ip"}},
	}
	ds.Devices = []*models.DeviceConfig{srv}

	findings := Check(ds, Options{})
	assertCheck(t, findings, "network-address", 1)
	assertCheck(t, findings, "broadcast-address", 1)
	assertCheck(t, findings, "invalid-ip", 1)
}

// A /31 point-to-point link (RFC 3021) uses both of its addresses.
func TestPointToPointAddressesAreNotNetworkOrBroadcast(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", IP: &models.IPConfig{Address: "10.0.0.0/31"}},
		{Name: "eth1", IP: &models.IPConfig{Address: "10.0.0.1/31"}},
	}
	ds.Devices = []*models.DeviceConfig{srv}

	findings := Check(ds, Options{})
	assertCheck(t, findings, "network-address", 0)
	assertCheck(t, findings, "broadcast-address", 0)
}

func TestIPOutsideDeclaredPrefix(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{{Name: "idrac", IP: &models.IPConfig{Address: "192.168.5.1/24"}}}
	ds.Devices = []*models.DeviceConfig{srv}

	got := assertCheck(t, Check(ds, Options{}), "ip-outside-prefix", 1)
	if len(got) == 1 && got[0].Severity != Warning {
		t.Errorf("got severity %v, want warning", got[0].Severity)
	}
}

func TestDuplicatePrimaryIP(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", IP: &models.IPConfig{Address: "10.0.20.1/24"}, AddressRole: "primary"},
		{Name: "eth1", IP: &models.IPConfig{Address: "10.0.20.2/24", AddressRole: "primary"}},
	}
	ds.Devices = []*models.DeviceConfig{srv}

	assertCheck(t, Check(ds, Options{}), "duplicate-primary-ip", 1)
}

func TestUntypedInterfaceNotInTemplate(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth9"},               // not a template, no type -> error
		{Name: "bond0", Type: "lag"}, // not a template, typed -> fine
		{Name: "eth0", Type: "25gbase-x-sfp28", Members: []string{"eth1"}},
	}
	ds.Devices = []*models.DeviceConfig{srv}

	findings := Check(ds, Options{})
	got := assertCheck(t, findings, "untyped-interface", 1)
	if len(got) == 1 && !strings.Contains(got[0].Object, "eth9") {
		t.Errorf("expected the finding on eth9, got %q", got[0].Object)
	}
	assertCheck(t, findings, "redundant-interface-type", 1)
	assertCheck(t, findings, "unknown-lag-member", 0)
}

func TestRedundantInterfaceFields(t *testing.T) {
	ds := baseDataset()
	enabled := true
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", Type: "25gbase-x-sfp28", Enabled: &enabled},
	}
	ds.Devices = []*models.DeviceConfig{srv}

	findings := Check(ds, Options{})
	assertCheck(t, findings, "redundant-interface-type", 1)
	assertCheck(t, findings, "redundant-enabled", 1)
}

func TestInterfaceTypeOverrideIsReported(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{{Name: "eth0", Type: "1000base-t"}}
	ds.Devices = []*models.DeviceConfig{srv}

	assertCheck(t, Check(ds, Options{}), "interface-type-override", 1)
}

func TestDuplicateInterfaceName(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{{Name: "eth0"}, {Name: "eth0"}}
	ds.Devices = []*models.DeviceConfig{srv}

	assertCheck(t, Check(ds, Options{}), "duplicate-interface", 1)
}

func TestUnknownVLANIsSiteScoped(t *testing.T) {
	ds := baseDataset()
	ds.Sites = append(ds.Sites, &models.Site{Name: "Munich", Slug: "munich"})
	ds.VLANs = append(ds.VLANs, &models.VLAN{Name: "Lab", VID: 100, SiteSlug: "munich"})
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", UntaggedVLAN: "Servers"}, // declared at berlin
		{Name: "eth1", UntaggedVLAN: "Lab"},     // declared at munich only
		{Name: "bond0", Type: "lag", TaggedVLANs: []string{"Nope"}},
	}
	ds.Devices = []*models.DeviceConfig{srv}

	assertCheck(t, Check(ds, Options{}), "unknown-vlan", 2)
}

func TestUnknownVRF(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", IP: &models.IPConfig{Address: "10.0.20.1/24", VRF: "Prodction"}},
	}
	ds.Devices = []*models.DeviceConfig{srv}

	assertCheck(t, Check(ds, Options{}), "unknown-vrf", 1)
}

func TestModuleChecks(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Modules = []models.ModuleConfig{
		{Name: "OCP-1", ModuleTypeSlug: "ocp-25g"},  // valid
		{Name: "OCP-2", ModuleTypeSlug: "ocp-25g"},  // no such bay
		{Name: "OCP-1", ModuleTypeSlug: "ocp-100g"}, // no such module type
	}
	ds.Devices = []*models.DeviceConfig{srv}

	findings := Check(ds, Options{})
	assertCheck(t, findings, "unknown-module-bay", 1)
	assertCheck(t, findings, "unknown-module-type", 1)
}

// Two manufacturers claiming one slug means the bare slug does not resolve;
// the qualified form does.
func TestAmbiguousModuleTypeSlug(t *testing.T) {
	ds := baseDataset()
	ds.ModuleTypes = []*models.ModuleType{
		{Model: "SFP-10G-SR", Slug: "sfp-10g-sr", Manufacturer: "Dell"},
		{Model: "SFP-10G-SR", Slug: "sfp-10g-sr", Manufacturer: "Cisco"},
	}
	bare := server("srv-01", 10)
	bare.Modules = []models.ModuleConfig{{Name: "OCP-1", ModuleTypeSlug: "sfp-10g-sr"}}
	qualified := server("srv-02", 20)
	qualified.Modules = []models.ModuleConfig{{Name: "OCP-1", ModuleTypeSlug: "dell/sfp-10g-sr"}}
	ds.Devices = []*models.DeviceConfig{bare, qualified}

	got := assertCheck(t, Check(ds, Options{}), "unknown-module-type", 1)
	if len(got) == 1 && !strings.Contains(got[0].Object, "srv-01") {
		t.Errorf("expected the ambiguous bare reference to be reported, got %q", got[0].Object)
	}
}

func TestCableConflict(t *testing.T) {
	ds := baseDataset()
	a := server("srv-01", 10)
	a.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", Link: &models.LinkConfig{PeerDevice: "leaf-01", PeerPort: "Eth1/1"}},
	}
	b := server("srv-02", 20)
	b.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", Link: &models.LinkConfig{PeerDevice: "leaf-01", PeerPort: "Eth1/1"}},
	}
	leaf := &models.DeviceConfig{
		Name: "leaf-01", SiteSlug: "berlin", RoleSlug: "leaf",
		DeviceTypeSlug: "leaf-sw", RackSlug: "rack-a02", Position: 40,
	}
	ds.Devices = []*models.DeviceConfig{a, b, leaf}

	got := assertCheck(t, Check(ds, Options{}), "cable-conflict", 1)
	if len(got) == 1 && !strings.Contains(got[0].Object, "Eth1/1") {
		t.Errorf("expected the conflict on the shared port, got %q", got[0].Object)
	}
}

func TestCableDeclaredFromBothEndsIsOneCable(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", Link: &models.LinkConfig{PeerDevice: "leaf-01", PeerPort: "Eth1/1"}},
	}
	leaf := &models.DeviceConfig{
		Name: "leaf-01", SiteSlug: "berlin", RoleSlug: "leaf",
		DeviceTypeSlug: "leaf-sw", RackSlug: "rack-a02", Position: 40,
		Interfaces: []models.InterfaceConfig{
			{Name: "Eth1/1", Link: &models.LinkConfig{PeerDevice: "srv-01", PeerPort: "eth0"}},
		},
	}
	ds.Devices = []*models.DeviceConfig{srv, leaf}

	findings := Check(ds, Options{})
	assertCheck(t, findings, "cable-conflict", 0)
	got := assertCheck(t, findings, "cable-declared-twice", 1)
	if len(got) == 1 && got[0].Severity != Warning {
		t.Errorf("got severity %v, want warning", got[0].Severity)
	}
}

func TestUnknownPeerPort(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", Link: &models.LinkConfig{PeerDevice: "leaf-01", PeerPort: "Eth1/99"}},
	}
	leaf := &models.DeviceConfig{
		Name: "leaf-01", SiteSlug: "berlin", RoleSlug: "leaf",
		DeviceTypeSlug: "leaf-sw", RackSlug: "rack-a02", Position: 40,
	}
	ds.Devices = []*models.DeviceConfig{srv, leaf}

	assertCheck(t, Check(ds, Options{}), "unknown-peer-port", 1)
}

func TestUndeclaredPeerDeviceIsAWarning(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", Link: &models.LinkConfig{PeerDevice: "core-01", PeerPort: "Eth1/1"}},
	}
	ds.Devices = []*models.DeviceConfig{srv}

	got := assertCheck(t, Check(ds, Options{}), "undeclared-peer-device", 1)
	if len(got) == 1 && got[0].Severity != Warning {
		t.Errorf("got severity %v, want warning", got[0].Severity)
	}
}

func TestPatchPanelPortsAreValidCableEnds(t *testing.T) {
	ds := baseDataset()
	ds.DeviceTypes = append(ds.DeviceTypes, &models.DeviceType{
		Model: "Panel", Slug: "panel", Manufacturer: "Generic", UHeight: 1,
		FrontPorts: []models.PortTemplate{{Name: "1", Type: "lc", RearPort: "1"}},
		RearPorts:  []models.PortTemplate{{Name: "1", Type: "lc"}},
	})
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", Link: &models.LinkConfig{PeerDevice: "pp-01", PeerPort: "1"}},
	}
	panel := &models.DeviceConfig{
		Name: "pp-01", SiteSlug: "berlin", RoleSlug: "server",
		DeviceTypeSlug: "panel", RackSlug: "rack-a02", Position: 42,
	}
	ds.Devices = []*models.DeviceConfig{srv, panel}

	findings := Check(ds, Options{})
	assertCheck(t, findings, "unknown-peer-port", 0)
	assertCheck(t, findings, "undeclared-peer-device", 0)
}

// patchPanelDataset extends baseDataset with the patch-panel role and a
// 12-port LC panel type, the pieces a fibre backbone through two racks needs.
func patchPanelDataset() Dataset {
	ds := baseDataset()
	ds.Roles = append(ds.Roles, &models.Role{Name: "Patch Panel", Slug: "patch-panel", Color: "9e9e9e"})
	ds.DeviceTypes = append(ds.DeviceTypes, &models.DeviceType{
		Model: "PP-12-SM-LC", Slug: "pp-12-sm-lc", Manufacturer: "Generic", UHeight: 1,
		FrontPorts: []models.PortTemplate{{Name: "2", Type: "lc", RearPort: "2"}},
		RearPorts:  []models.PortTemplate{{Name: "2", Type: "lc", Positions: 1}},
	})
	return ds
}

func patchPanel(name, rack string, opts ...func(*models.DeviceConfig)) *models.DeviceConfig {
	d := &models.DeviceConfig{
		Name: name, SiteSlug: "berlin", RoleSlug: "patch-panel",
		DeviceTypeSlug: "pp-12-sm-lc", RackSlug: rack, Position: 38, Face: "front",
		FrontPorts: []models.FrontPortConfig{{Name: "2", Type: "lc", RearPort: "2", RearPortPosition: 1}},
		RearPorts:  []models.RearPortConfig{{Name: "2", Positions: 1}},
	}
	for _, opt := range opts {
		opt(d)
	}
	return d
}

func TestFrontAndRearPortOfOneNameAreTwoCableEnds(t *testing.T) {
	// A patch through two panels: server -> front 2 on panel A, the backbone
	// rear 2 <-> rear 2 between the panels, front 2 on panel B -> switch. Port
	// "2" is named three times per panel side but is two distinct NetBox
	// objects per panel, which is what the reconciler resolves it to.
	ds := patchPanelDataset()
	panelA := patchPanel("pp-a01", "rack-a01", func(d *models.DeviceConfig) {
		d.RearPorts[0].Link = &models.LinkConfig{PeerDevice: "pp-b02", PeerPort: "2", CableType: "smf"}
	})
	panelB := patchPanel("pp-b02", "rack-a02")
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", Link: &models.LinkConfig{PeerDevice: "pp-a01", PeerPort: "2", CableType: "smf"}},
	}
	leaf := &models.DeviceConfig{
		Name: "leaf-01", SiteSlug: "berlin", RoleSlug: "leaf",
		DeviceTypeSlug: "leaf-sw", RackSlug: "rack-a02", Position: 42,
		Interfaces: []models.InterfaceConfig{
			{Name: "Eth1/1", Link: &models.LinkConfig{PeerDevice: "pp-b02", PeerPort: "2", CableType: "smf"}},
		},
	}
	ds.Devices = []*models.DeviceConfig{panelA, panelB, srv, leaf}

	findings := Check(ds, Options{})
	assertCheck(t, findings, "cable-conflict", 0)
	assertCheck(t, findings, "unknown-peer-port", 0)
}

func TestTwoCablesOnOnePatchPanelFrontPortConflict(t *testing.T) {
	// The front port really can hold only one cable, and two servers patched
	// into it is the mistake the check exists for.
	ds := patchPanelDataset()
	panel := patchPanel("pp-a01", "rack-a01")
	a := server("srv-01", 10)
	a.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", Link: &models.LinkConfig{PeerDevice: "pp-a01", PeerPort: "2", CableType: "smf"}},
	}
	b := server("srv-02", 20)
	b.Interfaces = []models.InterfaceConfig{
		{Name: "eth0", Link: &models.LinkConfig{PeerDevice: "pp-a01", PeerPort: "2", CableType: "smf"}},
	}
	ds.Devices = []*models.DeviceConfig{panel, a, b}

	got := assertCheck(t, Check(ds, Options{}), "cable-conflict", 1)
	if len(got) == 1 && !strings.Contains(got[0].Object, "front 2") {
		t.Errorf("expected the conflict to name the front port, got %q", got[0].Object)
	}
}

func TestDeviceBayChecks(t *testing.T) {
	ds := baseDataset()
	ds.DeviceTypes = append(ds.DeviceTypes,
		&models.DeviceType{
			Model: "Chassis", Slug: "chassis", Manufacturer: "Dell", UHeight: 4,
			SubdeviceRole: "parent",
			DeviceBays:    []models.DeviceBayTemplate{{Name: "Node 1"}},
		},
		&models.DeviceType{Model: "Node", Slug: "node", Manufacturer: "Dell", UHeight: 0, SubdeviceRole: "child"},
	)
	chassis := server("chassis-01", 20)
	chassis.DeviceTypeSlug = "chassis"

	good := server("node-01", 0)
	good.DeviceTypeSlug = "node"
	good.RackSlug = ""
	good.ParentDevice = "chassis-01"
	good.DeviceBay = "Node 1"

	badBay := server("node-02", 0)
	badBay.DeviceTypeSlug = "node"
	badBay.RackSlug = ""
	badBay.ParentDevice = "chassis-01"
	badBay.DeviceBay = "Node 9"

	noBay := server("node-03", 0)
	noBay.DeviceTypeSlug = "node"
	noBay.RackSlug = ""
	noBay.ParentDevice = "chassis-01"

	missingParent := server("node-04", 0)
	missingParent.DeviceTypeSlug = "node"
	missingParent.RackSlug = ""
	missingParent.ParentDevice = "chassis-99"
	missingParent.DeviceBay = "Node 1"

	ds.Devices = []*models.DeviceConfig{chassis, good, badBay, noBay, missingParent}

	findings := Check(ds, Options{})
	assertCheck(t, findings, "unknown-device-bay", 1)
	assertCheck(t, findings, "missing-device-bay", 1)
	assertCheck(t, findings, "unknown-parent-device", 1)
}

func TestUnrackedDeviceWarning(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 0)
	ds.Devices = []*models.DeviceConfig{srv}

	got := assertCheck(t, Check(ds, Options{}), "unracked-device", 1)
	if len(got) == 1 && got[0].Severity != Warning {
		t.Errorf("got severity %v, want warning", got[0].Severity)
	}
}

func TestVMChecks(t *testing.T) {
	ds := baseDataset()
	ds.Clusters = []*models.Cluster{{Name: "pve-cluster", TypeSlug: "proxmox"}}
	ds.Platforms = []*models.Platform{{Name: "Debian 12", Slug: "debian-12"}}
	ds.Tenants = []*models.Tenant{{Name: "Platform", Slug: "platform"}}
	ds.VMs = []*models.VMConfig{
		{
			Name: "web-01", Cluster: "pve-cluster", Platform: "debian-12", Tenant: "platform",
			RoleSlug: "server", SiteSlug: "berlin",
			Interfaces: []models.VMInterfaceConfig{
				{Name: "eth0", IP: &models.IPConfig{Address: "10.0.30.1/24", VRF: "Production"}},
			},
		},
		{
			Name: "web-01", Cluster: "pve-clstr", Platform: "debian-11", Tenant: "platfrm",
			RoleSlug: "srvr", SiteSlug: "berln",
			Interfaces: []models.VMInterfaceConfig{
				{Name: "eth0", IP: &models.IPConfig{Address: "10.0.30.1/24", VRF: "Production"}},
				{Name: "eth0"},
			},
		},
	}

	findings := Check(ds, Options{})
	assertCheck(t, findings, "duplicate-vm", 1)
	assertCheck(t, findings, "unknown-cluster", 1)
	assertCheck(t, findings, "unknown-platform", 1)
	assertCheck(t, findings, "unknown-tenant", 1)
	assertCheck(t, findings, "unknown-role", 1)
	assertCheck(t, findings, "unknown-site", 1)
	assertCheck(t, findings, "duplicate-interface", 1)
	assertCheck(t, findings, "duplicate-ip", 1)
}

func TestDevicePlatformAndClusterChecks(t *testing.T) {
	ds := baseDataset()
	ds.Sites = append(ds.Sites, &models.Site{Name: "Hamburg", Slug: "hamburg"})
	ds.Platforms = []*models.Platform{
		{Name: "OS10", Slug: "os10", Manufacturer: "Dell"},
		{Name: "EOS", Slug: "eos", Manufacturer: "Arista"},
		{Name: "Linux", Slug: "linux"},
	}
	ds.Clusters = []*models.Cluster{
		{Name: "isi", TypeSlug: "isilon", SiteSlug: "berlin"},
		{Name: "isi-hh", TypeSlug: "isilon", SiteSlug: "hamburg"},
		{Name: "anywhere", TypeSlug: "isilon"},
	}
	ok1 := server("srv-01", 10)
	ok1.Platform, ok1.Cluster = "os10", "isi"
	ok2 := server("srv-02", 12)
	ok2.Platform, ok2.Cluster = "linux", "anywhere" // no manufacturer, no site: fits any device
	wrongMfg := server("srv-03", 14)
	wrongMfg.Platform = "eos"
	wrongSite := server("srv-04", 16)
	wrongSite.Cluster = "isi-hh"
	unknown := server("srv-05", 18)
	unknown.Platform, unknown.Cluster = "os9", "isilon"
	ds.Devices = []*models.DeviceConfig{ok1, ok2, wrongMfg, wrongSite, unknown}

	findings := Check(ds, Options{})
	assertCheck(t, findings, "platform-manufacturer", 1)
	assertCheck(t, findings, "cluster-site", 1)
	assertCheck(t, findings, "unknown-platform", 1)
	assertCheck(t, findings, "unknown-cluster", 1)
}

func TestFindingsAreOrderedErrorsFirst(t *testing.T) {
	ds := baseDataset()
	enabled := true
	a := server("srv-01", 10)
	a.Interfaces = []models.InterfaceConfig{{Name: "eth0", Enabled: &enabled}}
	b := server("srv-01", 20)
	ds.Devices = []*models.DeviceConfig{a, b}

	findings := Check(ds, Options{})
	if len(findings) < 2 {
		t.Fatalf("expected at least two findings, got:\n%s", render(findings))
	}
	if findings[0].Severity != Error {
		t.Errorf("expected errors to sort first, got:\n%s", render(findings))
	}
}

func TestHasErrors(t *testing.T) {
	warnOnly := []Finding{{Severity: Warning, Check: "redundant-enabled"}}
	if HasErrors(warnOnly, false) {
		t.Error("warnings alone must not fail a non-strict run")
	}
	if !HasErrors(warnOnly, true) {
		t.Error("warnings must fail a strict run")
	}
	if HasErrors(nil, true) {
		t.Error("no findings must never fail")
	}
	if !HasErrors([]Finding{{Severity: Error}}, false) {
		t.Error("an error must fail any run")
	}
}

func TestModuleTypeWithoutSlug(t *testing.T) {
	ds := baseDataset()
	ds.ModuleTypes = []*models.ModuleType{{Model: "OCP 25G", Manufacturer: "Dell"}}

	got := assertCheck(t, Check(ds, Options{}), "module-type-without-slug", 1)
	if len(got) == 1 && got[0].Severity != Warning {
		t.Errorf("got severity %v, want warning", got[0].Severity)
	}
}

func TestInterfaceNotInTemplate(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth9", Type: "25gbase-x-sfp28"}, // physical port the model lacks
		{Name: "bond0", Type: "lag"},            // not physical, expected to be extra
	}
	ds.Devices = []*models.DeviceConfig{srv}

	got := assertCheck(t, Check(ds, Options{}), "interface-not-in-template", 1)
	if len(got) == 1 && !strings.Contains(got[0].Object, "eth9") {
		t.Errorf("expected the finding on eth9, got %q", got[0].Object)
	}
}

// A switch names the sub-ports of a port in breakout mode after the port, with
// a colon and a lane number. Those belong to a template port, so they are not
// reported; a colon name with no such template port still is.
func TestInterfaceNotInTemplateSkipsBreakouts(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{
		{Name: "eth0:1", Type: "10gbase-x-sfpp"}, // breakout of template port eth0
		{Name: "eth0:4", Type: "10gbase-x-sfpp"},
		{Name: "eth9:1", Type: "10gbase-x-sfpp"}, // no template port eth9
		{Name: "eth0:a", Type: "10gbase-x-sfpp"}, // not a lane number
	}
	ds.Devices = []*models.DeviceConfig{srv}

	got := assertCheck(t, Check(ds, Options{}), "interface-not-in-template", 2)
	for _, f := range got {
		if strings.Contains(f.Object, "eth0:1") || strings.Contains(f.Object, "eth0:4") {
			t.Errorf("a breakout of a template port should not be reported, got %q", f.Object)
		}
	}
}

// Interfaces a module contributes are not in the device type template, so a
// device with modules installed is exempt from that check.
func TestInterfaceNotInTemplateSkippedWithModules(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Modules = []models.ModuleConfig{{Name: "OCP-1", ModuleTypeSlug: "ocp-25g"}}
	srv.Interfaces = []models.InterfaceConfig{{Name: "1-25G-1", Type: "25gbase-x-sfp28"}}
	ds.Devices = []*models.DeviceConfig{srv}

	assertCheck(t, Check(ds, Options{}), "interface-not-in-template", 0)
}

// A device with no face is front-mounted as far as NetBox is concerned, so it
// still collides with a device that says so explicitly.
func TestRackCollisionTreatsAnUnsetFaceAsFront(t *testing.T) {
	ds := baseDataset()
	explicit := server("srv-01", 10)
	implicit := server("srv-02", 11)
	implicit.Face = ""
	ds.Devices = []*models.DeviceConfig{explicit, implicit}

	assertCheck(t, Check(ds, Options{}), "rack-collision", 1)
}

// Facts are written into a device's custom_fields by a machine now, so a
// repository that never copied the hw_* definitions in produces YAML that
// yamlcheck used to pass and the apply used to fail on — after earlier objects
// were already written. This is the same class of error as unknown-site, and
// it costs no NetBox to find.
func TestCheckDeviceCustomFields(t *testing.T) {
	base := func() Dataset {
		ds := baseDataset()
		ds.Devices = []*models.DeviceConfig{server("srv-01", 1)}
		ds.CustomFields = []*models.CustomField{
			{Name: "hw_cpu_count", Type: "integer", ObjectTypes: []string{"dcim.device"}},
			{Name: "vmid", Type: "integer", ObjectTypes: []string{"virtualization.virtualmachine"}},
		}
		return ds
	}

	t.Run("a declared field on the right type is accepted", func(t *testing.T) {
		ds := base()
		ds.Devices[0].CustomFields = map[string]interface{}{"hw_cpu_count": 2}
		findings := append(
			findingsFor(Check(ds, Options{}), "unknown-custom-field"),
			findingsFor(Check(ds, Options{}), "custom-field-wrong-type")...)
		if len(findings) != 0 {
			t.Errorf("a correctly declared custom field was reported: %s", render(findings))
		}
	})

	t.Run("a field nothing declares is an error naming it", func(t *testing.T) {
		ds := base()
		ds.Devices[0].CustomFields = map[string]interface{}{"hw_cpu_cuont": 2}
		findings := findingsFor(Check(ds, Options{}), "unknown-custom-field")
		if len(findings) != 1 {
			t.Fatalf("findings = %s, want the typo reported once", render(findings))
		}
		if findings[0].Severity != Error {
			t.Errorf("severity = %v, want Error", findings[0].Severity)
		}
		if !strings.Contains(findings[0].Message, "hw_cpu_cuont") {
			t.Errorf("message = %q, want it to name the field", findings[0].Message)
		}
	})

	t.Run("a field declared for another content type is an error", func(t *testing.T) {
		ds := base()
		ds.Devices[0].CustomFields = map[string]interface{}{"vmid": 101}
		findings := findingsFor(Check(ds, Options{}), "custom-field-wrong-type")
		if len(findings) != 1 {
			t.Fatalf("findings = %s, want the content-type mismatch reported", render(findings))
		}
		if !strings.Contains(findings[0].Message, "virtualization.virtualmachine") {
			t.Errorf("message = %q, want it to say what the field does apply to", findings[0].Message)
		}
	})

	t.Run("a repository declaring no custom fields at all is left alone", func(t *testing.T) {
		// Same rule as every other reference check: a repository that manages
		// only part of NetBox references objects created elsewhere.
		ds := baseDataset()
		ds.Devices = []*models.DeviceConfig{server("srv-01", 1)}
		ds.CustomFields = nil
		ds.Devices[0].CustomFields = map[string]interface{}{"owner_team": "platform"}
		if findings := findingsFor(Check(ds, Options{}), "unknown-custom-field"); len(findings) != 0 {
			t.Errorf("findings = %s, want silence when nothing is declared", render(findings))
		}
	})

	t.Run("--allow-undeclared-refs demotes it to a warning", func(t *testing.T) {
		ds := base()
		ds.Devices[0].CustomFields = map[string]interface{}{"somebody_elses_field": "x"}
		findings := findingsFor(Check(ds, Options{AllowUndeclaredRefs: true}), "unknown-custom-field")
		if len(findings) != 1 || findings[0].Severity != Warning {
			t.Errorf("findings = %s, want a single warning", render(findings))
		}
	})
}

// TestUnknownTag verifies that a tag no definition declares is reported, by
// slug or name, on objects and on their interfaces and IPs, while the managed
// tag is always accepted.
func TestUnknownTag(t *testing.T) {
	ds := baseDataset()
	ds.Tags = []*models.Tag{{Name: "Production", Slug: "production", Color: "f44336"}}
	ds.Sites[0].Tags = []string{"production", "gitops"}
	srv := server("web-01", 10)
	srv.Tags = []string{"Production"}
	srv.Interfaces = []models.InterfaceConfig{{
		Name: "eth0",
		Tags: []string{"prod"},
		IP:   &models.IPConfig{Address: "10.0.0.5/24", Tags: []string{"dmz"}},
	}}
	ds.Devices = []*models.DeviceConfig{srv}
	// The kinds the reconciler's phases apply but no other check reads.
	ds.VLANGroups = []*models.VLANGroup{{Name: "Berlin", Slug: "berlin-vlans", Tags: []string{"stale"}}}
	ds.TenantGroups = []*models.TenantGroup{{Name: "Infra", Slug: "infra", Tags: []string{"tg-typo"}}}
	ds.ClusterTypes = []*models.ClusterType{{Name: "VMware", Slug: "vmware", Tags: []string{"ct-typo"}}}
	ds.ClusterGroups = []*models.ClusterGroup{{Name: "Prod", Slug: "prod-cg", Tags: []string{"cg-typo"}}}

	findings := Check(ds, Options{})
	got := assertCheck(t, findings, "unknown-tag", 6)
	for _, want := range []string{`"prod"`, `"dmz"`, `"stale"`, `"tg-typo"`, `"ct-typo"`, `"cg-typo"`} {
		if !strings.Contains(render(got), want) {
			t.Errorf("expected a finding naming %s, got:\n%s", want, render(got))
		}
	}
}

// TestUnknownTagSilentWithoutTagDefinitions verifies that a repository that
// defines no tags, and so manages them elsewhere, is not flagged.
func TestUnknownTagSilentWithoutTagDefinitions(t *testing.T) {
	ds := baseDataset()
	ds.Sites[0].Tags = []string{"defined-elsewhere"}
	assertCheck(t, Check(ds, Options{}), "unknown-tag", 0)
}

// panelDataset adds a 1U patch panel type with one front and one rear port
// template to the base dataset, and a panel of that type.
func panelDataset(panel *models.DeviceConfig) Dataset {
	ds := baseDataset()
	ds.Roles = append(ds.Roles, &models.Role{Name: "Patch Panel", Slug: "patch-panel", Color: "607d8b"})
	ds.DeviceTypes = append(ds.DeviceTypes, &models.DeviceType{
		Model: "PP-12", Slug: "pp-12", Manufacturer: "Generic", UHeight: 1,
		FrontPorts: []models.PortTemplate{{Name: "1", Type: "lc", RearPort: "1"}},
		RearPorts:  []models.PortTemplate{{Name: "1", Type: "lc", Positions: 1}},
	})
	panel.SiteSlug, panel.RoleSlug, panel.DeviceTypeSlug = "berlin", "patch-panel", "pp-12"
	panel.RackSlug, panel.Position, panel.Face = "rack-a02", 40, "front"
	ds.Devices = append(ds.Devices, panel)
	return ds
}

func TestPortsFromTemplateAreClean(t *testing.T) {
	ds := panelDataset(&models.DeviceConfig{Name: "pp-01",
		FrontPorts: []models.FrontPortConfig{{Name: "1", RearPort: "1", Label: "to rack B"}},
		RearPorts:  []models.RearPortConfig{{Name: "1", Description: "backbone"}},
	})
	if findings := Check(ds, Options{}); len(findings) != 0 {
		t.Errorf("ports the template has should produce no findings:\n%s", render(findings))
	}
}

// A port entry that only restates the template (its type, its rear port, a
// position of 1) does nothing: the template already creates the port.
func TestRedundantPort(t *testing.T) {
	ds := panelDataset(&models.DeviceConfig{Name: "pp-01",
		FrontPorts: []models.FrontPortConfig{{Name: "1", Type: "lc", RearPort: "1", RearPortPosition: 1}},
		RearPorts:  []models.RearPortConfig{{Name: "1", Positions: 1}},
	})
	findings := Check(ds, Options{})
	assertCheck(t, findings, "redundant-port", 2)
	assertCheck(t, findings, "redundant-port-type", 0)
	// Anything the template cannot know keeps the entry.
	ds = panelDataset(&models.DeviceConfig{Name: "pp-01",
		FrontPorts: []models.FrontPortConfig{{Name: "1", RearPort: "1", Description: "patched to srv-01"}},
		RearPorts:  []models.RearPortConfig{{Name: "1", Link: &models.LinkConfig{PeerDevice: "pp-02", PeerPort: "1"}}},
	})
	assertCheck(t, Check(ds, Options{}), "redundant-port", 0)
}

func TestUntypedPort(t *testing.T) {
	ds := panelDataset(&models.DeviceConfig{Name: "pp-01",
		FrontPorts: []models.FrontPortConfig{{Name: "7", RearPort: "1"}},
		RearPorts:  []models.RearPortConfig{{Name: "9"}},
	})
	findings := Check(ds, Options{})
	got := assertCheck(t, findings, "untyped-port", 2)
	for _, f := range got {
		if f.Severity != Error {
			t.Errorf("untyped-port should be an error, got %s", f.Severity)
		}
	}
	// A type of its own makes the port creatable.
	ds = panelDataset(&models.DeviceConfig{Name: "pp-01",
		FrontPorts: []models.FrontPortConfig{{Name: "7", Type: "lc", RearPort: "1"}},
	})
	assertCheck(t, Check(ds, Options{}), "untyped-port", 0)
}

func TestRedundantAndOverriddenPortType(t *testing.T) {
	ds := panelDataset(&models.DeviceConfig{Name: "pp-01",
		FrontPorts: []models.FrontPortConfig{{Name: "1", Type: "lc", RearPort: "1", Label: "to rack B"}},
		RearPorts:  []models.RearPortConfig{{Name: "1", Type: "sc"}},
	})
	findings := Check(ds, Options{})
	assertCheck(t, findings, "redundant-port-type", 1)
	assertCheck(t, findings, "port-type-override", 1)
	for _, f := range findings {
		if f.Severity != Warning {
			t.Errorf("%s should be a warning, got %s", f.Check, f.Severity)
		}
	}
}

func TestUnknownRearPort(t *testing.T) {
	ds := panelDataset(&models.DeviceConfig{Name: "pp-01",
		FrontPorts: []models.FrontPortConfig{{Name: "1", RearPort: "3"}},
	})
	assertCheck(t, Check(ds, Options{}), "unknown-rear-port", 1)
	// A rear port declared on the device itself counts.
	ds = panelDataset(&models.DeviceConfig{Name: "pp-01",
		FrontPorts: []models.FrontPortConfig{{Name: "1", RearPort: "3"}},
		RearPorts:  []models.RearPortConfig{{Name: "3", Type: "lc"}},
	})
	assertCheck(t, Check(ds, Options{}), "unknown-rear-port", 0)
}

// cable_defaults only act on paths through a patch panel; anywhere else the
// block is dead weight and the author probably meant something that does not
// exist, so it is pointed out.
func TestCableDefaultsOffPanel(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.CableDefaults = &models.CableDefaults{Front: models.CableAttrs{CableType: "cat6"}}
	ds.Devices = []*models.DeviceConfig{srv}
	assertCheck(t, Check(ds, Options{}), "cable-defaults-off-panel", 1)

	ds = panelDataset(&models.DeviceConfig{Name: "pp-01",
		CableDefaults: &models.CableDefaults{Front: models.CableAttrs{CableType: "lc"}}})
	assertCheck(t, Check(ds, Options{}), "cable-defaults-off-panel", 0)
}

// The prefix an address falls into says which VRF it belongs to; a different
// VRF on the address is an error, none at all a warning.
func TestIPVRFMismatch(t *testing.T) {
	mk := func(vrf string) Dataset {
		ds := baseDataset()
		ds.Prefixes = []*models.Prefix{{Prefix: "10.0.0.0/16", VRFName: "Production"}, {Prefix: "10.0.5.0/24", VRFName: "Lab"}}
		ds.VRFs = append(ds.VRFs, &models.VRF{Name: "Lab"})
		srv := server("srv-01", 10)
		srv.Interfaces = []models.InterfaceConfig{{Name: "eth0", IP: &models.IPConfig{Address: "10.0.1.5/24", VRF: vrf}}}
		ds.Devices = []*models.DeviceConfig{srv}
		return ds
	}
	assertCheck(t, Check(mk("Production"), Options{}), "ip-vrf-mismatch", 0)
	got := assertCheck(t, Check(mk("Lab"), Options{}), "ip-vrf-mismatch", 1)
	if len(got) == 1 && got[0].Severity != Error {
		t.Errorf("a wrong VRF should be an error, got %s", got[0].Severity)
	}
	got = assertCheck(t, Check(mk(""), Options{}), "ip-vrf-mismatch", 1)
	if len(got) == 1 && got[0].Severity != Warning {
		t.Errorf("a missing VRF should be a warning, got %s", got[0].Severity)
	}
	// The most specific prefix decides: 10.0.5.x is Lab even though /16 is Production.
	ds := mk("Lab")
	ds.Devices[0].Interfaces[0].IP.Address = "10.0.5.9/24"
	assertCheck(t, Check(ds, Options{}), "ip-vrf-mismatch", 0)
}

// NetBox allows the same network in several VRFs. An address in any of them
// fits; one in a third VRF, or in none, does not, and the message names all.
func TestIPVRFMismatchPrefixInSeveralVRFs(t *testing.T) {
	mk := func(vrf string) Dataset {
		ds := baseDataset()
		ds.Prefixes = []*models.Prefix{{Prefix: "10.0.1.0/24", VRFName: "Production"}, {Prefix: "10.0.1.0/24", VRFName: "Lab"}}
		ds.VRFs = append(ds.VRFs, &models.VRF{Name: "Lab"}, &models.VRF{Name: "Other"})
		srv := server("srv-01", 10)
		srv.Interfaces = []models.InterfaceConfig{{Name: "eth0", IP: &models.IPConfig{Address: "10.0.1.5/24", VRF: vrf}}}
		ds.Devices = []*models.DeviceConfig{srv}
		return ds
	}
	assertCheck(t, Check(mk("Production"), Options{}), "ip-vrf-mismatch", 0)
	assertCheck(t, Check(mk("Lab"), Options{}), "ip-vrf-mismatch", 0)
	got := assertCheck(t, Check(mk("Other"), Options{}), "ip-vrf-mismatch", 1)
	if len(got) == 1 && (got[0].Severity != Error || !strings.Contains(got[0].Message, "VRFs Lab, Production")) {
		t.Errorf("want an error naming both VRFs, got %s: %s", got[0].Severity, got[0].Message)
	}
	got = assertCheck(t, Check(mk(""), Options{}), "ip-vrf-mismatch", 1)
	if len(got) == 1 && got[0].Severity != Warning {
		t.Errorf("a missing VRF should be a warning, got %s", got[0].Severity)
	}
}

// A finding points at the file and line of the object it is about when the
// dataset knows where that object was declared.
func TestFindingsCarryOrigins(t *testing.T) {
	ds := baseDataset()
	a, b := server("srv-01", 10), server("srv-02", 10) // same rack unit
	ds.Devices = []*models.DeviceConfig{a, b}
	ds.Origins = map[any]Origin{
		a: {File: "inventory/hardware/active/a.yaml", Line: 12},
		b: {File: "inventory/hardware/active/b.yaml", Line: 30},
	}
	got := assertCheck(t, Check(ds, Options{}), "rack-collision", 1)
	if len(got) == 1 && (got[0].File != "inventory/hardware/active/b.yaml" || got[0].Line != 30) {
		t.Errorf("rack-collision located at %s:%d, want b.yaml:30 (the colliding device)", got[0].File, got[0].Line)
	}
	// "device srv-1" must not claim "device srv-10".
	c := server("srv-1", 20)
	d := server("srv-10", 22)
	d.Interfaces = []models.InterfaceConfig{{Name: "eth0", Type: "25gbase-x-sfp28"}}
	ds.Devices = []*models.DeviceConfig{c, d}
	ds.Origins = map[any]Origin{c: {File: "c.yaml", Line: 1}, d: {File: "d.yaml", Line: 2}}
	got = assertCheck(t, Check(ds, Options{}), "redundant-interface-type", 1)
	if len(got) == 1 && got[0].File != "d.yaml" {
		t.Errorf("finding on srv-10 located in %s, want d.yaml", got[0].File)
	}
}

// Every "not declared" names what is declared, a collision names the free
// units, a duplicate address names a free one.
func TestMessagesNameTheWayOut(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.RackSlug = "rack-a09"
	srv.Interfaces = []models.InterfaceConfig{{Name: "eth0", UntaggedVLAN: "Server", Mode: "access", IP: &models.IPConfig{Address: "10.0.1.5/24", VRF: "Prod"}}}
	other := server("srv-02", 20)
	other.Interfaces = []models.InterfaceConfig{{Name: "eth0", IP: &models.IPConfig{Address: "10.0.1.5/24", VRF: "Prod"}}}
	third := server("srv-03", 21) // collides with srv-02 (2U at U20)
	ds.Devices = []*models.DeviceConfig{srv, other, third}
	findings := Check(ds, Options{})

	expect := map[string]string{
		"unknown-rack":   "declared: rack-a01, rack-a02",
		"unknown-vlan":   "declared: Servers",
		"unknown-vrf":    "declared: Production",
		"rack-collision": "free in rack-a01: U1–U19, U23–U42",
		"duplicate-ip":   "free in 10.0.0.0/16: 10.0.1.6",
	}
	for check, want := range expect {
		got := findingsFor(findings, check)
		if len(got) == 0 {
			t.Errorf("%s: no finding\n%s", check, render(findings))
			continue
		}
		if !strings.Contains(got[0].Message, want) {
			t.Errorf("%s: %q does not contain %q", check, got[0].Message, want)
		}
	}
}

// A `tenant:` that names nothing declared is reported on every kind that can
// carry one, not only on virtual machines.
func TestUnknownTenantIsReportedOnEveryKind(t *testing.T) {
	ds := baseDataset()
	ds.Tenants = []*models.Tenant{{Name: "Platform", Slug: "platform"}}
	ds.Sites = []*models.Site{
		{Name: "Berlin", Slug: "berlin", Tenant: "platform"},
		{Name: "Bonn", Slug: "bonn", Tenant: "Platform"},
		{Name: "Bremen", Slug: "bremen", Tenant: "platfrm"},
	}
	ds.Racks = []*models.Rack{{Name: "R01", Slug: "r01", SiteSlug: "berlin", Tenant: "platfrm"}}
	ds.VRFs = []*models.VRF{{Name: "prod", Tenant: "platfrm"}}
	ds.VLANs = []*models.VLAN{{Name: "mgmt", VID: 100, SiteSlug: "berlin", Tenant: "platfrm"}}
	ds.Prefixes = []*models.Prefix{{Prefix: "10.0.0.0/24", Tenant: "platfrm"}}
	ds.Devices = []*models.DeviceConfig{{Name: "srv-01", SiteSlug: "berlin", Tenant: "platfrm"}}
	ds.Clusters = []*models.Cluster{{Name: "pve", Tenant: "platfrm"}}

	assertCheck(t, Check(ds, Options{}), "unknown-tenant", 7)
}

func TestPowerWithoutPorts(t *testing.T) {
	ds := baseDataset()
	withPower := server("srv-01", 10)
	withPower.Power = &models.PowerDraw{MaximumDraw: 750}
	ds.Devices = []*models.DeviceConfig{withPower}
	assertCheck(t, Check(ds, Options{}), "power-without-ports", 1)

	// Once the device type has PSUs the block has somewhere to go.
	ds.DeviceTypes[0].PowerPorts = []models.PowerPortTemplate{{Name: "PSU1"}, {Name: "PSU2"}}
	assertCheck(t, Check(ds, Options{}), "power-without-ports", 0)
}

// A block with only feeds is reported for what it lacks: ports to cable, not
// ports to set a draw on.
func TestFeedsWithoutPorts(t *testing.T) {
	ds := baseDataset()
	fed := server("srv-01", 10)
	fed.Power = &models.PowerDraw{Feeds: []string{"A"}}
	ds.Devices = []*models.DeviceConfig{fed}
	got := assertCheck(t, Check(ds, Options{}), "power-without-ports", 1)
	if len(got) == 1 && !strings.Contains(got[0].Message, "no power ports to cable") {
		t.Errorf("message = %q, want it to speak of cabling", got[0].Message)
	}
}

// A device may only name feeds its rack declares.
func TestUnknownPowerFeed(t *testing.T) {
	ds := baseDataset()
	ds.DeviceTypes[0].PowerPorts = []models.PowerPortTemplate{{Name: "PSU1"}, {Name: "PSU2"}}
	fed := server("srv-01", 10)
	fed.Power = &models.PowerDraw{Feeds: []string{"A", "B"}}
	ds.Devices = []*models.DeviceConfig{fed}

	// The rack declares no power at all.
	assertCheck(t, Check(ds, Options{}), "unknown-power-feed", 1)

	// The rack has feed A only: B is unknown.
	ds.Racks[0].Power = &models.RackPower{Panel: "berlin", Feeds: []string{"A"}, Voltage: 230, Watts: 15000}
	assertCheck(t, Check(ds, Options{}), "unknown-power-feed", 1)

	ds.Racks[0].Power.Feeds = []string{"A", "B"}
	assertCheck(t, Check(ds, Options{}), "unknown-power-feed", 0)
}

// Two racks of one panel whose feeds come out with the same NetBox name.
func TestPowerFeedNameClash(t *testing.T) {
	ds := baseDataset()
	power := func(feeds ...string) *models.RackPower {
		return &models.RackPower{Panel: "berlin", Feeds: feeds, Voltage: 230, Watts: 15000}
	}
	ds.Racks = []*models.Rack{
		{Name: "R01", Slug: "r01", SiteSlug: "berlin", Power: power("A-1", "B")},
		{Name: "R01-A", Slug: "r01-a", SiteSlug: "berlin", Power: power("1")},
	}
	assertCheck(t, Check(ds, Options{}), "power-feed-name-clash", 1)

	// On another panel the names do not meet.
	ds.Racks[1].Power.Panel = "east"
	assertCheck(t, Check(ds, Options{}), "power-feed-name-clash", 0)
}

// A device may only name PDUs that are declared and have outlets; one in
// another rack is a warning.
func TestDevicePDUs(t *testing.T) {
	ds := baseDataset()
	ds.DeviceTypes[0].PowerPorts = []models.PowerPortTemplate{{Name: "PSU1"}, {Name: "PSU2"}}
	pduType := &models.DeviceType{Slug: "ap8941", Model: "AP8941", Manufacturer: "APC",
		PowerPorts:   []models.PowerPortTemplate{{Name: "Power Port 1"}},
		PowerOutlets: []models.PowerOutletTemplate{{Name: "1", PowerPort: "Power Port 1"}}}
	ds.DeviceTypes = append(ds.DeviceTypes, pduType)
	srv := server("srv-01", 10)
	pdu := server("pdu-a", 0)
	pdu.DeviceTypeSlug, pdu.Position = "ap8941", 0
	notPDU := server("srv-02", 12)
	srv.Power = &models.PowerDraw{PDUs: []string{"pdu-a"}}
	ds.Devices = []*models.DeviceConfig{srv, pdu, notPDU}

	assertCheck(t, Check(ds, Options{}), "unknown-pdu", 0)
	assertCheck(t, Check(ds, Options{}), "pdu-without-outlets", 0)
	assertCheck(t, Check(ds, Options{}), "pdu-in-another-rack", 0)
	// Two PSUs on a PDU with one outlet: one will not be cabled.
	assertCheck(t, Check(ds, Options{}), "pdu-over-capacity", 1)
	pduType.PowerOutlets = append(pduType.PowerOutlets, models.PowerOutletTemplate{Name: "2", PowerPort: "Power Port 1"})
	assertCheck(t, Check(ds, Options{}), "pdu-over-capacity", 0)

	srv.Power.PDUs = []string{"pdu-zz"}
	assertCheck(t, Check(ds, Options{}), "unknown-pdu", 1)

	srv.Power.PDUs = []string{"srv-02"}
	assertCheck(t, Check(ds, Options{}), "pdu-without-outlets", 1)

	srv.Power.PDUs = []string{"pdu-a"}
	pdu.RackSlug = "other-rack"
	assertCheck(t, Check(ds, Options{}), "pdu-in-another-rack", 1)
}

// A deletions.yaml entry the YAML declares does nothing: the sync never
// deletes a declared object.
func TestDeletionDeclared(t *testing.T) {
	ds := baseDataset()
	ds.Devices = []*models.DeviceConfig{server("web-01", 10)}
	ds.Deletions = []*models.Deletion{{Kind: "dcim/devices", Key: "web-01", ID: 3}, {Kind: "dcim/devices", Key: "old-01", ID: 4}}
	got := assertCheck(t, Check(ds, Options{}), "deletion-declared", 1)
	if !strings.Contains(render(got), "web-01") {
		t.Errorf("finding = %s", render(got))
	}
}

// TestModulePortIsATemplate covers a-01: a port the installed module brings
// is declared without a type and is not untyped, since the module makes it.
func TestModulePortIsATemplate(t *testing.T) {
	ds := baseDataset()
	ds.DeviceTypes[0].ModuleBays = []models.ModuleBayTemplate{{Name: "OCP-1", Position: "1"}}
	ds.ModuleTypes = []*models.ModuleType{{
		Model: "NIC 2p", Slug: "scn-nic-2p", Manufacturer: "Dell",
		Interfaces: []models.InterfaceTemplate{{Name: "scn{module}-p1", Type: "10gbase-x-sfpp"}},
	}}
	srv := server("srv-01", 10)
	srv.Modules = []models.ModuleConfig{{Name: "OCP-1", ModuleTypeSlug: "scn-nic-2p"}}
	srv.Interfaces = []models.InterfaceConfig{{Name: "scn1-p1", Description: "module port"}}
	ds.Devices = []*models.DeviceConfig{srv}
	assertCheck(t, Check(ds, Options{}), "untyped-interface", 0)
}

// TestRenamedTemplatePortIsTyped covers b-01: a template interface renamed in
// place with rename_from keeps the template's type.
func TestRenamedTemplatePortIsTyped(t *testing.T) {
	ds := baseDataset()
	srv := server("srv-01", 10)
	srv.Interfaces = []models.InterfaceConfig{{Name: "eth0-stor", RenameFrom: "eth0"}}
	ds.Devices = []*models.DeviceConfig{srv}
	assertCheck(t, Check(ds, Options{}), "untyped-interface", 0)
}
