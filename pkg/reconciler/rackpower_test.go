// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

func poweredRack() *models.Rack {
	return &models.Rack{Name: "R01", Slug: "r01", SiteSlug: "berlin-dc",
		Power: &models.RackPower{Panel: "berlin-dc", Feeds: []string{"A", "B"}, Voltage: 230, Watts: 15000}}
}

// A rack's power block becomes one panel at its site and a feed per name,
// sized to the declared watts; a second run writes nothing.
func TestRackPowerCreatesPanelAndFeeds(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, _, _ := seedDeviceFoundation(t, f, c)
	fr := NewFoundationReconciler(c)
	second := poweredRack()
	second.Name, second.Slug = "R02", "r02"

	if err := fr.ReconcileRacks([]*models.Rack{poweredRack(), second}); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	panels := f.objects("dcim", "power-panels")
	if len(panels) != 1 || panels[0]["name"] != "berlin-dc" || utils.GetIDFromObject(panels[0]["site"]) != siteID {
		t.Fatalf("expected one panel berlin-dc at the site, got %v", panels)
	}
	var names []string
	for _, feed := range f.objects("dcim", "power-feeds") {
		names = append(names, feed["name"].(string))
		if got := drawValue(feed["amperage"]); got != 65 {
			t.Errorf("%s amperage = %d, want 65 (15000 W at 230 V)", feed["name"], got)
		}
		if got := drawValue(feed["max_utilization"]); got != 100 {
			t.Errorf("%s max_utilization = %d, want 100", feed["name"], got)
		}
		// Left out of the YAML, they are sent as what the docs say they
		// are, so a feed goes back to them once the field is removed.
		if feed["phase"] != "single-phase" || feed["supply"] != "ac" {
			t.Errorf("%s phase %v, supply %v; want single-phase and ac", feed["name"], feed["phase"], feed["supply"])
		}
	}
	sort.Strings(names)
	if got := strings.Join(names, " "); got != "R01-A R01-B R02-A R02-B" {
		t.Errorf("feeds = %s", got)
	}

	f.resetMutations()
	if err := fr.ReconcileRacks([]*models.Rack{poweredRack(), second}); err != nil {
		t.Fatalf("second ReconcileRacks() error = %v", err)
	}
	f.requireMutationCount(t, 0)
}

// A derated DC feed: the utilisation and the supply reach NetBox, and the
// watts are what the feed shows after the utilisation.
func TestRackPowerDeratedDCFeed(t *testing.T) {
	f, c := newFakeNetBox(t)
	seedDeviceFoundation(t, f, c)
	rack := poweredRack()
	rack.Power.Feeds = []string{"A"}
	rack.Power.Voltage, rack.Power.Watts, rack.Power.MaxUtilization, rack.Power.Supply = 48, 3840, 80, "dc"

	if err := NewFoundationReconciler(c).ReconcileRacks([]*models.Rack{rack}); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	feeds := f.objects("dcim", "power-feeds")
	if len(feeds) != 1 {
		t.Fatalf("feeds = %v", feeds)
	}
	feed := feeds[0]
	if drawValue(feed["max_utilization"]) != 80 || feed["supply"] != "dc" || drawValue(feed["amperage"]) != 100 {
		t.Errorf("feed = %v, want 80 %%, dc and 100 A (3840 W at 48 V and 80 %%)", feed)
	}
}

// seedFedRack seeds rack R01 with feeds A and B and returns their IDs.
func seedFedRack(t *testing.T, f *fakeNetBox, c *client.NetBoxClient) (siteID int, rack client.Object, feedA, feedB int) {
	t.Helper()
	siteID, _, _ = seedDeviceFoundation(t, f, c)
	rack = f.seed("dcim", "racks", client.Object{"name": "R01", "site": siteID})
	a := f.seed("dcim", "power-feeds", client.Object{"name": "R01-A", "rack": utils.GetIDFromObject(rack)})
	b := f.seed("dcim", "power-feeds", client.Object{"name": "R01-B", "rack": utils.GetIDFromObject(rack)})
	if err := c.Cache().LoadSite("berlin-dc"); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}
	return siteID, rack, utils.GetIDFromObject(a), utils.GetIDFromObject(b)
}

// seedRackedServer seeds a device in the rack, as NetBox returns it: with the
// rack as a nested object.
func seedRackedServer(f *fakeNetBox, c *client.NetBoxClient, name string, siteID int, rack client.Object) int {
	dev := f.seed("dcim", "devices", client.Object{"name": name, "site": siteID, "tags": managedTags(c),
		"rack": map[string]interface{}{"id": float64(utils.GetIDFromObject(rack)), "name": rack["name"]}})
	return utils.GetIDFromObject(dev)
}

func fedDevice(name string, feeds ...string) *models.DeviceConfig {
	d := testDevice(name, inRack("R01", 0))
	d.Power = &models.PowerDraw{Feeds: feeds}
	return d
}

// feedPorts returns the names "<device ID>/<port>" on each feed's cable.
func feedPorts(t *testing.T, f *fakeNetBox) map[string]string {
	t.Helper()
	portNames := map[int]string{}
	for _, p := range f.objects("dcim", "power-ports") {
		portNames[utils.GetIDFromObject(p)] = p["name"].(string)
	}
	out := map[string]string{}
	for _, feed := range f.objects("dcim", "power-feeds") {
		var names []string
		for _, p := range f.objects("dcim", "power-ports") {
			peers, _ := p["link_peers"].([]interface{})
			if len(peers) == 1 && utils.GetIDFromObject(peers[0]) == utils.GetIDFromObject(feed) {
				names = append(names, portNames[utils.GetIDFromObject(p)])
			}
		}
		sort.Strings(names)
		out[feed["name"].(string)] = strings.Join(names, ",")
	}
	return out
}

func reconcileFed(t *testing.T, c *client.NetBoxClient, devices ...*models.DeviceConfig) {
	t.Helper()
	dr := NewDeviceReconciler(c)
	dr.SetDeviceTypes([]*models.DeviceType{psuType})
	if err := dr.ReconcileDevices(devices); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
}

// The ports go to the declared feeds in turn, every server of the rack on
// the same two cables; a second run writes nothing; a changed list moves
// the ports.
func TestFeedCables(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedRackedServer(f, c, "srv-01", siteID, rack)
	seedRackedServer(f, c, "srv-02", siteID, rack)

	reconcileFed(t, c, fedDevice("srv-01", "A", "B"))
	if got := feedPorts(t, f); got["R01-A"] != "PSU1" || got["R01-B"] != "PSU2" {
		t.Fatalf("after srv-01: %v", got)
	}
	if n := len(f.objects("dcim", "cables")); n != 2 {
		t.Fatalf("expected one cable per feed, got %d", n)
	}
	for _, cable := range f.objects("dcim", "cables") {
		if !cableHasTag(cable, c.ManagedTagID()) {
			t.Errorf("cable %v does not carry the managed tag", cable["id"])
		}
	}

	// A second server joins the same cables.
	reconcileFed(t, c, fedDevice("srv-02", "A", "B"))
	if got := feedPorts(t, f); got["R01-A"] != "PSU1,PSU1" || got["R01-B"] != "PSU2,PSU2" {
		t.Fatalf("after srv-02: %v", got)
	}
	if n := len(f.objects("dcim", "cables")); n != 2 {
		t.Fatalf("expected the two cables to be extended, got %d cables", n)
	}

	f.resetMutations()
	reconcileFed(t, c, fedDevice("srv-01", "A", "B"), fedDevice("srv-02", "A", "B"))
	for _, m := range f.mutationLog() {
		if strings.Contains(m.path, "cables") {
			t.Errorf("unchanged run wrote a cable: %+v", m)
		}
	}

	// srv-01 turned around; srv-02, not reconciled in this run, stays.
	reconcileFed(t, c, fedDevice("srv-01", "B", "A"))
	if got := feedPorts(t, f); got["R01-A"] != "PSU1,PSU2" || got["R01-B"] != "PSU1,PSU2" {
		t.Fatalf("after turning srv-01: %v", got)
	}

	// Both on one feed: the other cable has nothing left and goes.
	reconcileFed(t, c, fedDevice("srv-01", "A"), fedDevice("srv-02", "A"))
	if got := feedPorts(t, f); got["R01-A"] != "PSU1,PSU1,PSU2,PSU2" || got["R01-B"] != "" {
		t.Fatalf("after moving all to A: %v", got)
	}
	if n := len(f.objects("dcim", "cables")); n != 1 {
		t.Fatalf("expected the empty cable of feed B to be removed, got %d cables", n)
	}
}

// The YAML decides for every device the run reconciles: one that no longer
// lists a feed comes off it, though another device keeps the cable in use.
// A device the run does not reconcile stays where it is.
func TestFeedCablesTakeOffWhatTheYAMLDropped(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedRackedServer(f, c, "srv-01", siteID, rack)
	seedRackedServer(f, c, "srv-02", siteID, rack)
	seedRackedServer(f, c, "srv-03", siteID, rack)
	reconcileFed(t, c, fedDevice("srv-01", "A"), fedDevice("srv-02", "A"), fedDevice("srv-03", "A"))
	if got := feedPorts(t, f); got["R01-A"] != "PSU1,PSU1,PSU1,PSU2,PSU2,PSU2" {
		t.Fatalf("setup: %v", got)
	}

	// srv-02 drops its feeds; srv-03 is not in this run.
	reconcileFed(t, c, fedDevice("srv-01", "A"), testDevice("srv-02", inRack("R01", 0)))
	if got := feedPorts(t, f); got["R01-A"] != "PSU1,PSU1,PSU2,PSU2" {
		t.Fatalf("srv-02's ports should be off feed A and srv-03's still on it, got %v", got)
	}
	for _, p := range f.objects("dcim", "power-ports") {
		dev := utils.GetIDFromObject(p["device"])
		on := p["link_peers_type"] == "dcim.powerfeed"
		if name, _ := f.findLocked("dcim/devices", dev)["name"].(string); name == "srv-02" && on {
			t.Errorf("srv-02 %s is still on a feed", p["name"])
		}
	}
}

// A port somebody cabled to a PDU outlet is more exact than a feed list, and
// is left where it is.
func TestFeedCablesLeaveOutletsAlone(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	devID := seedRackedServer(f, c, "srv-01", siteID, rack)
	f.seed("dcim", "power-ports", client.Object{"name": "PSU1", "device": devID,
		"cable":           map[string]interface{}{"id": float64(900)},
		"link_peers_type": "dcim.poweroutlet",
		"link_peers":      []interface{}{map[string]interface{}{"id": float64(77), "name": "Outlet 3"}}})

	reconcileFed(t, c, fedDevice("srv-01", "A", "B"))
	got := feedPorts(t, f)
	if got["R01-A"] != "" || got["R01-B"] != "PSU2" {
		t.Fatalf("PSU1 must stay on its outlet and PSU2 go to B, got %v", got)
	}
}

// 15e A6: a feed's cable without the managed tag was made by hand and is
// never changed or deleted by the sync. A device that declares the feed
// stops the phase before any cable is written, naming the feed, the cable
// and the device it reaches.
func TestFeedCablesStopAtAHandMadeCable(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, rack, _, _ := seedFedRack(t, f, c)
	seedRackedServer(f, c, "srv-01", siteID, rack)
	seedRackedServer(f, c, "srv-02", siteID, rack)
	reconcileFed(t, c, fedDevice("srv-02", "A"))
	cables := f.objects("dcim", "cables")
	if len(cables) != 1 {
		t.Fatalf("setup: %d cables, want 1", len(cables))
	}
	handMade := utils.GetIDFromObject(cables[0])
	f.edit("dcim", "cables", handMade, func(obj client.Object) { obj["tags"] = []interface{}{} })

	f.resetMutations()
	dr := NewDeviceReconciler(c)
	dr.SetDeviceTypes([]*models.DeviceType{psuType})
	err := dr.ReconcileDevices([]*models.DeviceConfig{fedDevice("srv-01", "A"), testDevice("srv-02", inRack("R01", 0))})
	if err == nil || !strings.Contains(err.Error(), "R01-A") || !strings.Contains(err.Error(), "srv-02") ||
		!strings.Contains(err.Error(), fmt.Sprint(handMade)) {
		t.Fatalf("error = %v, want one naming feed R01-A, its cable %d and srv-02", err, handMade)
	}
	for _, m := range f.mutationLog() {
		if strings.Contains(m.path, "cables") {
			t.Errorf("a cable was written: %+v", m)
		}
	}
	if f.findLockedCopy("dcim", "cables", handMade) == nil {
		t.Errorf("the hand-made cable was deleted")
	}
}

// Without the rack's feeds in NetBox nothing is cabled and nothing fails.
func TestFeedCablesWithoutFeeds(t *testing.T) {
	f, c := newFakeNetBox(t)
	siteID, _, _ := seedDeviceFoundation(t, f, c)
	rack := f.seed("dcim", "racks", client.Object{"name": "R01", "site": siteID})
	if err := c.Cache().LoadSite("berlin-dc"); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}
	seedRackedServer(f, c, "srv-01", siteID, rack)

	reconcileFed(t, c, fedDevice("srv-01", "A", "B"))
	if n := len(f.objects("dcim", "cables")); n != 0 {
		t.Fatalf("expected no cable, got %d", n)
	}
}

func TestNaturalLess(t *testing.T) {
	names := []string{"PSU-10", "PSU-2", "PSU-1", "PSU1", "AC"}
	sort.Slice(names, func(i, j int) bool { return naturalLess(names[i], names[j]) })
	if got := strings.Join(names, " "); got != "AC PSU1 PSU-1 PSU-2 PSU-10" {
		t.Errorf("order = %s", got)
	}
}

// In a dry run every new site has ID 0; each still gets its own panel in the
// plan, as the apply will create one per site.
func TestRackPowerPlansAPanelPerNewSite(t *testing.T) {
	_, c := newFakeNetBox(t)
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	c.SetDryRun(true)
	fr := NewFoundationReconciler(c)
	if err := fr.ReconcileSites([]*models.Site{{Name: "Bonn", Slug: "bonn"}, {Name: "Bremen", Slug: "bremen"}}); err != nil {
		t.Fatalf("ReconcileSites() error = %v", err)
	}
	r1 := poweredRack()
	r1.SiteSlug, r1.Power.Panel = "bonn", "main"
	r2 := poweredRack()
	r2.Name, r2.Slug, r2.SiteSlug, r2.Power.Panel = "R02", "r02", "bremen", "main"
	if err := fr.ReconcileRacks([]*models.Rack{r1, r2}); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	panels := 0
	for _, ch := range c.Recorder().Changes() {
		if ch.Endpoint == "power-panels" && ch.Action == client.ActionCreate {
			panels++
		}
	}
	if panels != 2 {
		t.Errorf("planned %d power panel creates, want 2 (one per new site)", panels)
	}
}
