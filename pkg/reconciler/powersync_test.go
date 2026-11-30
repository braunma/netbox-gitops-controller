// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// A supply and a phase removed from the YAML go back to AC and single-phase.
func TestRackPowerSupplyRemovedGoesBackToAC(t *testing.T) {
	f, c := newFakeNetBox(t)
	seedDeviceFoundation(t, f, c)
	rack := poweredRack()
	rack.Power.Supply = "dc"
	fr := NewFoundationReconciler(c)
	if err := fr.ReconcileRacks([]*models.Rack{rack}); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	if err := fr.ReconcileRacks([]*models.Rack{poweredRack()}); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	for _, feed := range f.objects("dcim", "power-feeds") {
		if feed["supply"] != "ac" {
			t.Errorf("%s supply = %v after the YAML dropped dc, want ac", feed["name"], feed["supply"])
		}
	}
}

// A declared cable that could not be made leaves the run incomplete, so it
// is not recorded as synced and the next sync is a full one that tries again.
func TestPDUCablesFullPDUIsIncomplete(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedPDU(f, c, "pdu-a", siteID, rack)
	seedRackedServer(f, c, "srv-01", siteID, rack)
	seedRackedServer(f, c, "srv-02", siteID, rack)

	reconcileWithPDUs(t, c, pduDevice("srv-01", "pdu-a"))
	if c.ReconcileIncomplete() {
		t.Fatalf("a run that cabled everything is incomplete")
	}
	// srv-01 holds two of the three outlets; srv-02 needs two.
	reconcileWithPDUs(t, c, pduDevice("srv-02", "pdu-a"))
	if !c.ReconcileIncomplete() {
		t.Errorf("a port without an outlet did not mark the run incomplete")
	}
}

// Outlets added to a PDU's device type after the PDU was created reach it,
// fed from the inlet the template names.
func TestPowerOutletsAddedToTheTypeLater(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	_, inlet := seedPDU(f, c, "pdu-a", siteID, rack)
	f.seed("dcim", "device-types", client.Object{"model": "Test PDU", "slug": pduType.Slug})
	bigger := *pduType
	bigger.PowerOutlets = append(append([]models.PowerOutletTemplate{}, pduType.PowerOutlets...),
		models.PowerOutletTemplate{Name: "11", Type: "iec-60320-c13", PowerPort: "Input"})

	pdu := testDevice("pdu-a", inRack("R01", 0))
	pdu.DeviceTypeSlug = pduType.Slug
	run := func() {
		dr := NewDeviceReconciler(c)
		dr.SetDeviceTypes([]*models.DeviceType{psuType, &bigger})
		if err := dr.ReconcileDevices([]*models.DeviceConfig{pdu}); err != nil {
			t.Fatalf("ReconcileDevices() error = %v", err)
		}
	}
	run()
	var added client.Object
	for _, o := range f.objects("dcim", "power-outlets") {
		if o["name"] == "11" {
			added = o
		}
	}
	if added == nil {
		t.Fatalf("outlet 11 was not created: %v", f.objects("dcim", "power-outlets"))
	}
	if utils.GetIDFromObject(added["power_port"]) != inlet || added["type"] != "iec-60320-c13" {
		t.Errorf("outlet 11 = %v, want it fed from inlet %d", added, inlet)
	}
	f.resetMutations()
	run()
	for _, m := range f.mutationLog() {
		if strings.Contains(m.path, "power-outlets") {
			t.Errorf("a second run wrote an outlet again: %s %s", m.method, m.path)
		}
	}
}

// A server that no longer declares power.pdus comes off the outlets the
// sync put it on, in the same run, and the next server takes them. A cable
// made by hand stays.
func TestPDUCablesRemovedWhenNoLongerDeclared(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedPDU(f, c, "pdu-a", siteID, rack)
	seedRackedServer(f, c, "srv-01", siteID, rack)
	seedRackedServer(f, c, "srv-02", siteID, rack)
	reconcileWithPDUs(t, c, pduDevice("srv-01", "pdu-a"))
	if got := strings.Join(outletsOf(f), " "); got != "PSU1@pdu-a:1 PSU2@pdu-a:2" {
		t.Fatalf("setup: %s", got)
	}

	// srv-01 without power, srv-02 new behind the PDU: it gets srv-01's
	// outlets, which this run frees.
	reconcileWithPDUs(t, c, testDevice("srv-01", inRack("R01", 0)), pduDevice("srv-02", "pdu-a"))
	srv2 := 0
	for _, d := range f.objects("dcim", "devices") {
		if d["name"] == "srv-02" {
			srv2 = utils.GetIDFromObject(d)
		}
	}
	for _, p := range f.objects("dcim", "power-ports") {
		if p["link_peers_type"] == typePowerOutlet && utils.GetIDFromObject(p["device"]) != srv2 {
			t.Errorf("a port of srv-01 is still on an outlet: %v", p["name"])
		}
	}
	if got := strings.Join(outletsOf(f), " "); got != "PSU1@pdu-a:1 PSU2@pdu-a:2" {
		t.Errorf("srv-02 should hold outlets 1 and 2 now, got %s", got)
	}
	if c.ReconcileIncomplete() {
		t.Errorf("the run is incomplete although every port found an outlet")
	}
}

func TestPDUCablesHandCableStaysWhenNotDeclared(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedPDU(f, c, "pdu-a", siteID, rack)
	srv := seedRackedServer(f, c, "srv-01", siteID, rack)
	port := f.seed("dcim", "power-ports", client.Object{"name": "PSU1", "device": srv})
	outlet := f.objects("dcim", "power-outlets")[0]
	f.seed("dcim", "cables", client.Object{
		"a_terminations": []interface{}{map[string]interface{}{"object_type": typePowerOutlet, "object_id": float64(utils.GetIDFromObject(outlet))}},
		"b_terminations": []interface{}{map[string]interface{}{"object_type": typePowerPort, "object_id": float64(utils.GetIDFromObject(port))}},
	})
	f.mu.Lock()
	f.refreshPowerPeersLocked()
	f.mu.Unlock()

	reconcileWithPDUs(t, c, testDevice("srv-01", inRack("R01", 0)))
	if n := len(f.objects("dcim", "cables")); n != 1 {
		t.Errorf("the cable made by hand was removed: %d cables", n)
	}
}

// Two servers that swap PDUs both move, although every outlet is taken:
// the outlets this run frees count as free.
func TestPDUCablesSwapOnFullPDUs(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	small := &models.DeviceType{Slug: "small-pdu", PowerPorts: pduType.PowerPorts,
		PowerOutlets: []models.PowerOutletTemplate{{Name: "1", PowerPort: "Input"}, {Name: "2", PowerPort: "Input"}}}
	for _, name := range []string{"pdu-a", "pdu-b"} {
		id := seedRackedServer(f, c, name, siteID, rack)
		dev := f.findLocked("dcim/devices", id)
		dev["site"] = map[string]interface{}{"id": float64(siteID), "slug": testSiteSlug, "name": testSiteSlug}
		for _, o := range small.PowerOutlets {
			f.seed("dcim", "power-outlets", client.Object{"name": o.Name, "device": map[string]interface{}{"id": float64(id), "name": name}})
		}
	}
	seedRackedServer(f, c, "srv-01", siteID, rack)
	seedRackedServer(f, c, "srv-02", siteID, rack)
	run := func(devices ...*models.DeviceConfig) *client.NetBoxClient {
		dr := NewDeviceReconciler(c)
		dr.SetDeviceTypes([]*models.DeviceType{psuType, small})
		if err := dr.ReconcileDevices(devices); err != nil {
			t.Fatalf("ReconcileDevices() error = %v", err)
		}
		return c
	}
	run(pduDevice("srv-01", "pdu-a"), pduDevice("srv-02", "pdu-b"))
	if got := strings.Join(outletsOf(f), " "); got != "PSU1@pdu-a:1 PSU2@pdu-a:2 PSU1@pdu-b:1 PSU2@pdu-b:2" {
		t.Fatalf("setup: %s", got)
	}
	run(pduDevice("srv-01", "pdu-b"), pduDevice("srv-02", "pdu-a"))
	got := map[string]int{}
	devices := map[int]string{}
	for _, d := range f.objects("dcim", "devices") {
		devices[utils.GetIDFromObject(d)] = d["name"].(string)
	}
	for _, p := range f.objects("dcim", "power-ports") {
		if p["link_peers_type"] != typePowerOutlet {
			continue
		}
		peer := p["link_peers"].([]interface{})[0].(map[string]interface{})
		got[devices[utils.GetIDFromObject(p["device"])]+"@"+devices[utils.GetIDFromObject(peer["device"])]]++
	}
	if got["srv-01@pdu-b"] != 2 || got["srv-02@pdu-a"] != 2 || len(got) != 2 {
		t.Errorf("after the swap: %v", got)
	}
	if c.ReconcileIncomplete() {
		t.Errorf("the swap left the run incomplete")
	}
}

// A device that drops power.feeds comes off its feed although no device of
// the run declares feeds any more.
func TestFeedCablesTakenOffWhenNoDeviceDeclaresFeeds(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedRackedServer(f, c, "srv-01", siteID, rack)
	reconcileFed(t, c, fedDevice("srv-01", "A", "B"))
	if got := feedPorts(t, f); got["R01-A"] != "PSU1" {
		t.Fatalf("setup: %v", got)
	}
	reconcileFed(t, c, testDevice("srv-01", inRack("R01", 0)))
	if got := feedPorts(t, f); got["R01-A"] != "" || got["R01-B"] != "" {
		t.Errorf("srv-01 is still on its feeds: %v", got)
	}
}

// The power ports and cables of many devices are listed together: a run
// with nothing to change does not ask NetBox once per device and cable.
func TestPowerListsAreBatched(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	big := &models.DeviceType{Slug: "big-pdu", PowerPorts: pduType.PowerPorts}
	for i := 1; i <= 40; i++ {
		big.PowerOutlets = append(big.PowerOutlets, models.PowerOutletTemplate{Name: fmt.Sprint(i), PowerPort: "Input"})
	}
	for _, name := range []string{"pdu-a", "pdu-b"} {
		id := seedRackedServer(f, c, name, siteID, rack)
		dev := f.findLocked("dcim/devices", id)
		dev["site"] = map[string]interface{}{"id": float64(siteID), "slug": testSiteSlug, "name": testSiteSlug}
		for _, o := range big.PowerOutlets {
			f.seed("dcim", "power-outlets", client.Object{"name": o.Name, "device": map[string]interface{}{"id": float64(id), "name": name}})
		}
	}
	var devices []*models.DeviceConfig
	for i := 1; i <= 30; i++ {
		name := fmt.Sprintf("srv-%02d", i)
		seedRackedServer(f, c, name, siteID, rack)
		devices = append(devices, pduDevice(name, "pdu-a", "pdu-b"))
	}
	run := func() {
		dr := NewDeviceReconciler(c)
		dr.SetDeviceTypes([]*models.DeviceType{psuType, big})
		if err := dr.ReconcileDevices(devices); err != nil {
			t.Fatalf("ReconcileDevices() error = %v", err)
		}
	}
	run()
	if n := len(outletsOf(f)); n != 60 {
		t.Fatalf("expected 60 ports on outlets, got %d", n)
	}
	f.resetMutations()
	run()
	f.requireMutationCount(t, 0)
	if n := f.listCount("/api/dcim/power-ports/"); n > 3 {
		t.Errorf("power ports were listed %d times for 30 devices, want one listing per 50 devices (and one for untagged ones)", n)
	}
	if n := f.listCount("/api/dcim/cables/"); n > 2 {
		t.Errorf("cables were listed %d times for 60 cables, want one per 50", n)
	}
}
