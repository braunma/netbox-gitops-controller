// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// pduType is a PDU: one inlet rated 3680 W, which NetBox copies onto the
// device, and outlets fed from it.
var pduType = &models.DeviceType{Slug: "test-pdu", PowerPorts: []models.PowerPortTemplate{
	{Name: "Input", Type: "iec-60309-p-n-e-6h", MaximumDraw: 3680},
}, PowerOutlets: []models.PowerOutletTemplate{
	{Name: "1", PowerPort: "Input"}, {Name: "2", PowerPort: "Input"}, {Name: "10", PowerPort: "Input"},
}}

// seedPDU seeds a PDU in the rack with its inlet (carrying the rating, as
// NetBox instantiates it) and outlets 1, 2 and 10.
func seedPDU(f *fakeNetBox, c *client.NetBoxClient, name string, siteID int, rack client.Object) (pduID, inletID int) {
	pduID = seedRackedServer(f, c, name, siteID, rack)
	dev := f.findLocked("dcim/devices", pduID)
	dev["site"] = map[string]interface{}{"id": float64(siteID), "slug": testSiteSlug, "name": testSiteSlug}
	dev["device_type"] = map[string]interface{}{"slug": pduType.Slug}
	inlet := f.seed("dcim", "power-ports", client.Object{"name": "Input", "device": pduID, "maximum_draw": float64(3680)})
	for _, o := range pduType.PowerOutlets {
		f.seed("dcim", "power-outlets", client.Object{"name": o.Name, "device": map[string]interface{}{"id": float64(pduID), "name": name},
			"power_port": utils.GetIDFromObject(inlet)})
	}
	return pduID, utils.GetIDFromObject(inlet)
}

// outletsOf returns "<port>@<pdu>:<outlet>" for every power port on an outlet.
func outletsOf(f *fakeNetBox) []string {
	pdus := map[int]string{}
	for _, d := range f.objects("dcim", "devices") {
		pdus[utils.GetIDFromObject(d)] = d["name"].(string)
	}
	var out []string
	for _, p := range f.objects("dcim", "power-ports") {
		if p["link_peers_type"] != typePowerOutlet {
			continue
		}
		peer := p["link_peers"].([]interface{})[0].(map[string]interface{})
		out = append(out, p["name"].(string)+"@"+pdus[utils.GetIDFromObject(peer["device"])]+":"+peer["name"].(string))
	}
	return out
}

func pduDevice(name string, pdus ...string) *models.DeviceConfig {
	d := testDevice(name, inRack("R01", 0))
	d.Power = &models.PowerDraw{PDUs: pdus}
	return d
}

func reconcileWithPDUs(t *testing.T, c *client.NetBoxClient, devices ...*models.DeviceConfig) {
	t.Helper()
	dr := NewDeviceReconciler(c)
	dr.SetDeviceTypes([]*models.DeviceType{psuType, pduType})
	if err := dr.ReconcileDevices(devices); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
}

// PSU-1 goes to the first free outlet of the first PDU, PSU-2 to the second
// PDU, outlets in the order of their names; a second server takes the next
// free outlets, and a run with nothing to change writes no cable.
func TestPDUCables(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedPDU(f, c, "pdu-a", siteID, rack)
	seedPDU(f, c, "pdu-b", siteID, rack)
	seedRackedServer(f, c, "srv-01", siteID, rack)
	seedRackedServer(f, c, "srv-02", siteID, rack)

	reconcileWithPDUs(t, c, pduDevice("srv-01", "pdu-a", "pdu-b"))
	if got := strings.Join(outletsOf(f), " "); got != "PSU1@pdu-a:1 PSU2@pdu-b:1" {
		t.Fatalf("after srv-01: %s", got)
	}
	reconcileWithPDUs(t, c, pduDevice("srv-02", "pdu-a", "pdu-b"))
	if got := strings.Join(outletsOf(f), " "); got != "PSU1@pdu-a:1 PSU2@pdu-b:1 PSU1@pdu-a:2 PSU2@pdu-b:2" {
		t.Fatalf("after srv-02: %s", got)
	}
	for _, cable := range f.objects("dcim", "cables") {
		if !cableHasTag(cable, c.ManagedTagID()) {
			t.Errorf("cable %v does not carry the managed tag", cable["id"])
		}
	}

	f.resetMutations()
	reconcileWithPDUs(t, c, pduDevice("srv-01", "pdu-a", "pdu-b"), pduDevice("srv-02", "pdu-a", "pdu-b"))
	for _, m := range f.mutationLog() {
		if strings.Contains(m.path, "cables") {
			t.Errorf("a converged run changed a cable: %s %s", m.method, m.path)
		}
	}
}

// A server that was on the feeds moves to the PDUs: off the feed cables,
// which go once nothing is on them, and onto outlets.
func TestPDUCablesMoveOffFeeds(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedPDU(f, c, "pdu-a", siteID, rack)
	seedPDU(f, c, "pdu-b", siteID, rack)
	seedRackedServer(f, c, "srv-01", siteID, rack)

	reconcileFed(t, c, fedDevice("srv-01", "A", "B"))
	if got := feedPorts(t, f); got["R01-A"] != "PSU1" || got["R01-B"] != "PSU2" {
		t.Fatalf("on the feeds: %v", got)
	}
	reconcileWithPDUs(t, c, pduDevice("srv-01", "pdu-a", "pdu-b"))
	if got := feedPorts(t, f); got["R01-A"] != "" || got["R01-B"] != "" {
		t.Errorf("still on the feeds: %v", got)
	}
	if got := strings.Join(outletsOf(f), " "); got != "PSU1@pdu-a:1 PSU2@pdu-b:1" {
		t.Errorf("outlets: %s", got)
	}
	if n := len(f.objects("dcim", "cables")); n != 2 {
		t.Errorf("expected the two outlet cables only, got %d cables", n)
	}
}

// A port someone cabled to another PDU's outlet by hand is left there.
func TestPDUCablesLeaveHandCabling(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedPDU(f, c, "pdu-a", siteID, rack)
	seedPDU(f, c, "pdu-x", siteID, rack)
	srv := seedRackedServer(f, c, "srv-01", siteID, rack)
	port := f.seed("dcim", "power-ports", client.Object{"name": "PSU1", "device": srv})
	var outlet client.Object
	for _, o := range f.objects("dcim", "power-outlets") {
		if dev, _ := o["device"].(map[string]interface{}); dev["name"] == "pdu-x" && o["name"] == "1" {
			outlet = o
		}
	}
	f.seed("dcim", "cables", client.Object{
		"a_terminations": []interface{}{map[string]interface{}{"object_type": typePowerOutlet, "object_id": float64(utils.GetIDFromObject(outlet))}},
		"b_terminations": []interface{}{map[string]interface{}{"object_type": typePowerPort, "object_id": float64(utils.GetIDFromObject(port))}},
	})
	f.mu.Lock()
	f.refreshPowerPeersLocked()
	f.mu.Unlock()

	reconcileWithPDUs(t, c, pduDevice("srv-01", "pdu-a"))
	got := strings.Join(outletsOf(f), " ")
	if !strings.Contains(got, "PSU1@pdu-x:1") || strings.Contains(got, "PSU1@pdu-a") {
		t.Errorf("hand cabling was moved: %s", got)
	}
	// PSU2 has no cable and goes to pdu-a.
	if !strings.Contains(got, "PSU2@pdu-a:1") {
		t.Errorf("PSU2 not cabled: %s", got)
	}
}

// A server on the feeds whose PDU has no free outlet left stays on the
// feeds: nothing is taken off before there is somewhere to go.
func TestPDUCablesFullPDUKeepsPort(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedPDU(f, c, "pdu-a", siteID, rack)
	for _, name := range []string{"srv-01", "srv-02", "srv-03"} {
		seedRackedServer(f, c, name, siteID, rack)
	}
	reconcileFed(t, c, fedDevice("srv-01", "A", "B"))
	// srv-02 takes outlets 1 and 2, srv-03 the last one.
	reconcileWithPDUs(t, c, fedDevice("srv-01", "A", "B"), pduDevice("srv-02", "pdu-a"), pduDevice("srv-03", "pdu-a"))
	if n := len(outletsOf(f)); n != 3 {
		t.Fatalf("expected the three outlets taken, got %v", outletsOf(f))
	}

	reconcileWithPDUs(t, c, pduDevice("srv-01", "pdu-a"), pduDevice("srv-02", "pdu-a"), pduDevice("srv-03", "pdu-a"))
	if got := feedPorts(t, f); got["R01-A"] != "PSU1" || got["R01-B"] != "PSU2" {
		t.Errorf("srv-01 was taken off its feeds with no outlet to go to: %v", got)
	}
	if n := len(outletsOf(f)); n != 3 {
		t.Errorf("outlets: %v", outletsOf(f))
	}
}

// A server that was behind the PDUs and declares feeds now moves: off the
// outlet cables the sync made and onto the feeds, in one run.
func TestFeedCablesTakeOverFromPDUs(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedPDU(f, c, "pdu-a", siteID, rack)
	seedPDU(f, c, "pdu-b", siteID, rack)
	seedRackedServer(f, c, "srv-01", siteID, rack)

	reconcileWithPDUs(t, c, pduDevice("srv-01", "pdu-a", "pdu-b"))
	if got := strings.Join(outletsOf(f), " "); got != "PSU1@pdu-a:1 PSU2@pdu-b:1" {
		t.Fatalf("on the PDUs: %s", got)
	}
	reconcileWithPDUs(t, c, fedDevice("srv-01", "A", "B"))
	if got := feedPorts(t, f); got["R01-A"] != "PSU1" || got["R01-B"] != "PSU2" {
		t.Errorf("not on the feeds: %v", got)
	}
	if got := outletsOf(f); len(got) != 0 {
		t.Errorf("still on outlets: %v", got)
	}
	if n := len(f.objects("dcim", "cables")); n != 2 {
		t.Errorf("expected the two feed cables only, got %d cables", n)
	}
}

// A port holding a cable with no far end gets rid of it, when the sync made
// it, and is cabled to its PDU; the run does not fail.
func TestPDUCablesDropCableWithoutPeer(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedPDU(f, c, "pdu-a", siteID, rack)
	srv := seedRackedServer(f, c, "srv-01", siteID, rack)
	port := f.seed("dcim", "power-ports", client.Object{"name": "PSU1", "device": srv})
	stub := f.seed("dcim", "cables", client.Object{"tags": managedTags(c),
		"b_terminations": []interface{}{map[string]interface{}{"object_type": typePowerPort, "object_id": float64(utils.GetIDFromObject(port))}},
	})
	stubID := utils.GetIDFromObject(stub)
	f.mu.Lock()
	f.findLocked("dcim/power-ports", utils.GetIDFromObject(port))["cable"] = map[string]interface{}{"id": float64(stubID)}
	f.mu.Unlock()

	reconcileWithPDUs(t, c, pduDevice("srv-01", "pdu-a"))
	if got := strings.Join(outletsOf(f), " "); !strings.Contains(got, "PSU1@pdu-a:1") {
		t.Errorf("PSU1 not cabled: %s", got)
	}
	for _, cable := range f.objects("dcim", "cables") {
		if utils.GetIDFromObject(cable) == stubID {
			t.Errorf("the cable with no far end is still there")
		}
	}
}

// A PDU's inlet loses the rating NetBox copied onto it, so NetBox adds up
// what is plugged into the outlets; a PDU whose YAML declares a draw keeps it.
func TestPDUInletDrawCleared(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	_, inlet := seedPDU(f, c, "pdu-a", siteID, rack)
	f.seed("dcim", "device-types", client.Object{"model": "Test PDU", "slug": pduType.Slug})

	pdu := testDevice("pdu-a", inRack("R01", 0))
	pdu.DeviceTypeSlug = pduType.Slug
	pdu.Power = &models.PowerDraw{Feeds: []string{"A"}}
	reconcileWithPDUs(t, c, pdu)
	port := f.findLocked("dcim/power-ports", inlet)
	if port["maximum_draw"] != nil || port["allocated_draw"] != nil {
		t.Errorf("inlet draw = %v / %v, want none", port["maximum_draw"], port["allocated_draw"])
	}
	if got := feedPorts(t, f); got["R01-A"] != "Input" {
		t.Errorf("the PDU's inlet is not on feed A: %v", got)
	}

	f.resetMutations()
	reconcileWithPDUs(t, c, pdu)
	for _, m := range f.mutationLog() {
		if strings.Contains(m.path, "power-ports") {
			t.Errorf("a converged run changed a power port: %s %s %v", m.method, m.path, m.body)
		}
	}

	measured := testDevice("pdu-a", inRack("R01", 0))
	measured.DeviceTypeSlug = pduType.Slug
	measured.Power = &models.PowerDraw{Feeds: []string{"A"}, AllocatedDraw: 900}
	reconcileWithPDUs(t, c, measured)
	if drawValue(f.findLocked("dcim/power-ports", inlet)["allocated_draw"]) != 900 {
		t.Errorf("a declared PDU draw was not set")
	}
}
