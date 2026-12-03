// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

const (
	racksPath = "/api/dcim/racks/"
	feedsPath = "/api/dcim/power-feeds/"
)

// rackMatchFixture is a fake NetBox with sites berlin-dc (the device test
// site) and hamburg, and the log of the client.
type rackMatchFixture struct {
	f       *fakeNetBox
	c       *client.NetBoxClient
	log     *bytes.Buffer
	berlin  int
	hamburg int
}

func newRackMatchFixture(t *testing.T) *rackMatchFixture {
	t.Helper()
	log := &bytes.Buffer{}
	previous := utils.DefaultOutput()
	utils.SetDefaultOutput(log)
	t.Cleanup(func() { utils.SetDefaultOutput(previous) })

	f, c := newFakeNetBox(t)
	hamburg := f.seed("dcim", "sites", client.Object{"name": "Hamburg", "slug": "hamburg"})
	f.seed("dcim", "sites", client.Object{"name": "Munich", "slug": "munich"})
	berlin, _, _ := seedDeviceFoundation(t, f, c)
	return &rackMatchFixture{f: f, c: c, log: log, berlin: berlin, hamburg: utils.GetIDFromObject(hamburg)}
}

func (m *rackMatchFixture) siteID(slug string) int {
	for _, s := range m.f.objects("dcim", "sites") {
		if s["slug"] == slug {
			return utils.GetIDFromObject(s)
		}
	}
	return 0
}

// seedRack seeds a rack at a site, managed or not.
func (m *rackMatchFixture) seedRack(name string, siteID int, managed bool) int {
	obj := client.Object{"name": name, "site": siteID, "status": "active"}
	if managed {
		obj["tags"] = managedTags(m.c)
	}
	return utils.GetIDFromObject(m.f.seed("dcim", "racks", obj))
}

// seedPoweredRack seeds a managed rack with a managed panel at its site and
// managed feeds <rack>-A and <rack>-B on it, as poweredRack declares them,
// and returns the IDs of the rack, the panel and the two feeds.
func (m *rackMatchFixture) seedPoweredRack(name string, siteID int, panel string) (rackID, panelID, feedA, feedB int) {
	rackID = m.seedRack(name, siteID, true)
	panelID = utils.GetIDFromObject(m.f.seed("dcim", "power-panels", client.Object{
		"name": panel, "site": siteID, "tags": managedTags(m.c)}))
	feed := func(label string) int {
		return utils.GetIDFromObject(m.f.seed("dcim", "power-feeds", client.Object{
			"name": models.FeedName(name, label), "power_panel": panelID, "rack": rackID,
			"voltage": 230, "amperage": 65, "max_utilization": 100, "phase": "single-phase", "supply": "ac",
			"status": "active", "tags": managedTags(m.c),
		}))
	}
	return rackID, panelID, feed("A"), feed("B")
}

func (m *rackMatchFixture) object(endpoint string, id int) client.Object {
	for _, obj := range m.f.objects("dcim", endpoint) {
		if utils.GetIDFromObject(obj) == id {
			return obj
		}
	}
	return nil
}

func (m *rackMatchFixture) reconcile(racks ...*models.Rack) error {
	return NewFoundationReconciler(m.c).ReconcileRacks(racks)
}

// rackAt is poweredRack at a site, under a name, fed from panel "main".
func rackAt(name, site string) *models.Rack {
	r := poweredRack()
	r.Name, r.Slug, r.SiteSlug = name, strings.ToLower(name), site
	r.Power.Panel = "main"
	return r
}

// bareRack is a rack without a power block.
func bareRack(name, site string) *models.Rack {
	return &models.Rack{Name: name, Slug: strings.ToLower(name), SiteSlug: site, Status: "active"}
}

func mutationsTo(muts []recordedRequest, method, path string) int {
	n := 0
	for _, mu := range muts {
		if mu.method == method && strings.HasPrefix(mu.path, path) {
			n++
		}
	}
	return n
}

// A rack whose site changed in the YAML is the same rack: one update of it,
// the feeds move to the new site's panel by an update (so their cables
// stay), the device in the rack keeps it, and a second run changes nothing.
func TestRackMatchSiteChangeIsOneUpdate(t *testing.T) {
	m := newRackMatchFixture(t)
	rackID, oldPanel, feedA, feedB := m.seedPoweredRack("R01", m.berlin, "main")
	dev := seedRackedServer(m.f, m.c, "srv-01", m.berlin, m.object("racks", rackID))

	if err := m.reconcile(rackAt("R01", "hamburg")); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	muts := m.f.mutationLog()
	if got := mutationsTo(muts, "PATCH", racksPath); got != 1 {
		t.Errorf("rack PATCHes = %d, want 1: %+v", got, muts)
	}
	if got := mutationsTo(muts, "POST", racksPath) + mutationsTo(muts, "POST", feedsPath); got != 0 {
		t.Errorf("rack and feed creates = %d, want 0: %+v", got, muts)
	}
	if n := len(m.f.objects("dcim", "racks")); n != 1 {
		t.Fatalf("racks = %d, want 1", n)
	}
	if site := utils.GetIDFromObject(m.object("racks", rackID)["site"]); site != m.hamburg {
		t.Errorf("rack site = %d, want hamburg %d", site, m.hamburg)
	}
	var newPanel int
	for _, p := range m.f.objects("dcim", "power-panels") {
		if utils.GetIDFromObject(p["site"]) == m.hamburg {
			newPanel = utils.GetIDFromObject(p)
		}
	}
	if newPanel == 0 || newPanel == oldPanel {
		t.Fatalf("no panel at hamburg: %v", m.f.objects("dcim", "power-panels"))
	}
	if n := len(m.f.objects("dcim", "power-feeds")); n != 2 {
		t.Errorf("feeds = %d, want the 2 moved ones", n)
	}
	for _, id := range []int{feedA, feedB} {
		feed := m.object("power-feeds", id)
		if utils.GetIDFromObject(feed["power_panel"]) != newPanel || utils.GetIDFromObject(feed["rack"]) != rackID {
			t.Errorf("feed %d = %v, want it on panel %d, rack %d", id, feed, newPanel, rackID)
		}
	}
	if !strings.Contains(m.log.String(), fmt.Sprintf("Moving rack R01 (ID: %d) from site", rackID)) {
		t.Errorf("log does not say the rack moved:\n%s", m.log.String())
	}

	// The device phase: the device declared at the new site, in the rack.
	if err := m.c.Cache().LoadSite("hamburg"); err != nil {
		t.Fatalf("LoadSite() error = %v", err)
	}
	d := testDevice("srv-01", inRack("r01", 0))
	d.SiteSlug, d.Face = "hamburg", ""
	if err := NewDeviceReconciler(m.c).ReconcileDevices([]*models.DeviceConfig{d}); err != nil {
		t.Fatalf("ReconcileDevices() error = %v", err)
	}
	stored := m.object("devices", dev)
	if utils.GetIDFromObject(stored["rack"]) != rackID || utils.GetIDFromObject(stored["site"]) != m.hamburg {
		t.Errorf("device = %v, want it in rack %d at hamburg", stored, rackID)
	}
	if n := len(m.f.objects("dcim", "devices")); n != 1 {
		t.Errorf("devices = %d, want 1", n)
	}

	m.f.resetMutations()
	if err := m.reconcile(rackAt("R01", "hamburg")); err != nil {
		t.Fatalf("second ReconcileRacks() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
}

// rename_from renames the rack at its site, and its feeds with it: they are
// found on the rack under their old names and renamed, not created.
func TestRackMatchRenameFromRenamesFeeds(t *testing.T) {
	m := newRackMatchFixture(t)
	rackID, _, feedA, feedB := m.seedPoweredRack("R01", m.berlin, "main")

	r := rackAt("R02", "berlin-dc")
	r.RenameFrom = "R01"
	if err := m.reconcile(r); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	muts := m.f.mutationLog()
	if got := mutationsTo(muts, "POST", "/api/dcim/"); got != 0 {
		t.Errorf("creates = %d, want 0: %+v", got, muts)
	}
	if got := m.object("racks", rackID)["name"]; got != "R02" {
		t.Errorf("rack name = %v, want R02", got)
	}
	if a, b := m.object("power-feeds", feedA)["name"], m.object("power-feeds", feedB)["name"]; a != "R02-A" || b != "R02-B" {
		t.Errorf("feeds = %v, %v; want R02-A, R02-B", a, b)
	}
	if !strings.Contains(m.log.String(), "Renaming power feed R01-A → R02-A") {
		t.Errorf("log does not name the feed rename:\n%s", m.log.String())
	}

	m.f.resetMutations()
	if err := m.reconcile(r); err != nil {
		t.Fatalf("second ReconcileRacks() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
}

// A rename and a site change in the same run are one update of the rack.
func TestRackMatchRenameAndMoveIsOneUpdate(t *testing.T) {
	m := newRackMatchFixture(t)
	rackID := m.seedRack("R01", m.berlin, true)

	r := bareRack("R02", "hamburg")
	r.RenameFrom = "R01"
	if err := m.reconcile(r); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("%s%d/", racksPath, rackID) {
		t.Errorf("mutation = %+v, want one PATCH of rack %d", muts[0], rackID)
	}
	rack := m.object("racks", rackID)
	if rack["name"] != "R02" || utils.GetIDFromObject(rack["site"]) != m.hamburg {
		t.Errorf("rack = %v, want R02 at hamburg", rack)
	}

	m.f.resetMutations()
	if err := m.reconcile(r); err != nil {
		t.Fatalf("second ReconcileRacks() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
}

// Two managed racks of the declared name at other sites, neither declared:
// it is not clear which one moved, so the run stops before any write.
func TestRackMatchTwoUnclaimedPredecessorsStopTheRun(t *testing.T) {
	m := newRackMatchFixture(t)
	first := m.seedRack("R01", m.berlin, true)
	second := m.seedRack("R01", m.siteID("munich"), true)

	err := m.reconcile(bareRack("R01", "hamburg"), bareRack("R09", "hamburg"))
	if err == nil {
		t.Fatal("ReconcileRacks() error = nil, want an error")
	}
	for _, want := range []string{fmt.Sprintf("ID %d", first), fmt.Sprintf("ID %d", second), "nothing was changed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	m.f.requireMutationCount(t, 0)
}

// Two declared racks that both could be one unclaimed managed rack stop the
// run before any write.
func TestRackMatchTwoDeclaredRacksNamingOneStopTheRun(t *testing.T) {
	m := newRackMatchFixture(t)
	id := m.seedRack("R01", m.siteID("munich"), true)

	err := m.reconcile(bareRack("R01", "hamburg"), bareRack("R01", "berlin-dc"))
	if err == nil {
		t.Fatal("ReconcileRacks() error = nil, want an error")
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("ID %d", id)) || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("error = %q", err)
	}
	m.f.requireMutationCount(t, 0)
}

// Two managed racks with one site and name stop the run before any write.
func TestRackMatchDuplicatesStopTheRun(t *testing.T) {
	m := newRackMatchFixture(t)
	a := m.seedRack("R01", m.berlin, true)
	b := m.seedRack("R01", m.berlin, true)

	err := m.reconcile(bareRack("R01", "berlin-dc"), bareRack("R02", "berlin-dc"))
	if err == nil {
		t.Fatal("ReconcileRacks() error = nil, want an error")
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("ID %d", a)) || !strings.Contains(err.Error(), fmt.Sprintf("ID %d", b)) {
		t.Errorf("error = %q, want both IDs", err)
	}
	m.f.requireMutationCount(t, 0)
}

// Racks of one name at two sites are two racks: the existing one is matched
// at its site, the other is created, and neither is moved.
func TestRackMatchSameNameAtTwoSites(t *testing.T) {
	m := newRackMatchFixture(t)
	existing := m.seedRack("R01", m.berlin, true)

	racks := []*models.Rack{bareRack("R01", "berlin-dc"), bareRack("R01", "hamburg")}
	if err := m.reconcile(racks...); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	stored := m.f.objects("dcim", "racks")
	if len(stored) != 2 {
		t.Fatalf("racks = %d, want 2: %v", len(stored), stored)
	}
	if site := utils.GetIDFromObject(m.object("racks", existing)["site"]); site != m.berlin {
		t.Errorf("existing rack moved to site %d", site)
	}

	m.f.resetMutations()
	if err := m.reconcile(racks...); err != nil {
		t.Fatalf("second ReconcileRacks() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
}

// An untagged rack at the declared site is adopted, not created twice; an
// untagged rack of the name at another site is left alone.
func TestRackMatchAdoptsUntaggedRack(t *testing.T) {
	m := newRackMatchFixture(t)
	here := m.seedRack("R01", m.berlin, false)
	elsewhere := m.seedRack("R02", m.siteID("munich"), false)

	if err := m.reconcile(bareRack("R01", "berlin-dc"), bareRack("R02", "hamburg")); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	if n := len(m.f.objects("dcim", "racks")); n != 3 {
		t.Errorf("racks = %d, want 3 (R01 adopted, R02 created at hamburg)", n)
	}
	if !m.c.HasManagedTag(m.object("racks", here)) {
		t.Errorf("R01 was not adopted: %v", m.object("racks", here))
	}
	other := m.object("racks", elsewhere)
	if m.c.HasManagedTag(other) || utils.GetIDFromObject(other["site"]) != m.siteID("munich") {
		t.Errorf("the untagged R02 at munich was touched: %v", other)
	}
}

// rename_from naming an untagged rack at the declared site stays an error.
func TestRackMatchRenameFromUntaggedRackStopsTheRun(t *testing.T) {
	m := newRackMatchFixture(t)
	m.seedRack("R01", m.berlin, false)

	r := bareRack("R02", "berlin-dc")
	r.RenameFrom = "R01"
	err := m.reconcile(r)
	if err == nil || !strings.Contains(err.Error(), "not managed") {
		t.Fatalf("ReconcileRacks() error = %v, want a not-managed error", err)
	}
	m.f.requireMutationCount(t, 0)
}

// A managed rack whose name a rack skipped for its unknown site holds is not
// moved to another declaration of that name: it may be the skipped one's.
func TestRackMatchDoesNotTakeTheRackOfASkippedDeclaration(t *testing.T) {
	m := newRackMatchFixture(t)
	id := m.seedRack("R01", m.siteID("munich"), true)

	if err := m.reconcile(bareRack("R01", "no-such-site"), bareRack("R01", "hamburg")); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	if site := utils.GetIDFromObject(m.object("racks", id)["site"]); site != m.siteID("munich") {
		t.Errorf("the rack was moved to site %d", site)
	}
	if n := len(m.f.objects("dcim", "racks")); n != 2 {
		t.Errorf("racks = %d, want 2", n)
	}
}

// In --dry-run a moved rack is planned as an update and nothing is written.
func TestRackMatchMoveIsPlannedInDryRun(t *testing.T) {
	m := newRackMatchFixture(t)
	rackID := m.seedRack("R01", m.berlin, true)

	m.c.SetDryRun(true)
	if err := m.reconcile(bareRack("R01", "hamburg")); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	var updates int
	for _, ch := range m.c.Recorder().Changes() {
		if ch.Endpoint == "racks" {
			if ch.Action != client.ActionUpdate || ch.ID != rackID || ch.Object != "name=R01" {
				t.Errorf("change = %+v, want an update of rack %d named name=R01", ch, rackID)
			}
			updates++
		}
	}
	if updates != 1 {
		t.Errorf("planned rack updates = %d, want 1", updates)
	}
}

// A run that changes nothing lists the managed racks once and the feeds of
// all racks in one batch, and reads no rack or feed one by one. Before this
// step the same run looked up each rack and each feed: 3 racks with 2 feeds
// each on one panel made 3 + 1 + 6 = 10 requests (3 rack lookups, 1 panel
// lookup, 6 feed lookups; measured on 03699fb, see the Report of work order
// 12); now 1 + 1 + 1.
func TestRackMatchConvergedRunRequests(t *testing.T) {
	m := newRackMatchFixture(t)
	racks := []*models.Rack{rackAt("R01", "berlin-dc"), rackAt("R02", "berlin-dc"), rackAt("R03", "berlin-dc")}
	if err := m.reconcile(racks...); err != nil {
		t.Fatalf("first ReconcileRacks() error = %v", err)
	}

	m.f.resetMutations()
	before := m.c.RequestCount()
	if err := m.reconcile(racks...); err != nil {
		t.Fatalf("second ReconcileRacks() error = %v", err)
	}
	got := m.c.RequestCount() - before
	m.f.requireMutationCount(t, 0)
	if n := m.f.listCount(racksPath); n != 1 {
		t.Errorf("rack listings = %d, want 1: %v", n, m.f.listQueries(racksPath))
	}
	if n := m.f.listCount(feedsPath); n != 1 {
		t.Errorf("feed listings = %d, want 1: %v", n, m.f.listQueries(feedsPath))
	}
	if n := m.f.getCount("dcim", "racks") + m.f.getCount("dcim", "power-feeds"); n != 0 {
		t.Errorf("reads by ID = %d, want 0", n)
	}
	// One rack listing, one panel lookup, one feed listing.
	if got != 3 {
		t.Errorf("requests = %d, want 3", got)
	}
}

// seedFeed seeds a managed feed of a rack on a panel, as rackAt declares it.
func (m *rackMatchFixture) seedFeed(name string, panelID, rackID int) int {
	return utils.GetIDFromObject(m.f.seed("dcim", "power-feeds", client.Object{
		"name": name, "power_panel": panelID, "rack": rackID,
		"voltage": 230, "amperage": 65, "max_utilization": 100, "phase": "single-phase", "supply": "ac",
		"status": "active", "tags": managedTags(m.c),
	}))
}

func (m *rackMatchFixture) seedPanel(name string, siteID int) int {
	return utils.GetIDFromObject(m.f.seed("dcim", "power-panels", client.Object{
		"name": name, "site": siteID, "tags": managedTags(m.c)}))
}

// seedRackInLocation seeds a managed rack with a location set by hand.
func (m *rackMatchFixture) seedRackInLocation(name string, siteID int) int {
	return utils.GetIDFromObject(m.f.seed("dcim", "racks", client.Object{
		"name": name, "site": siteID, "status": "active", "tags": managedTags(m.c),
		"location": map[string]interface{}{"id": float64(7), "name": "Room 1"},
	}))
}

// A rack moved to another site loses a location set by hand in the same
// PATCH (NetBox refuses a location of another site); a rack that stays keeps
// it, and its payload says nothing about it.
func TestRackMatchMoveClearsTheLocation(t *testing.T) {
	m := newRackMatchFixture(t)
	moved := m.seedRackInLocation("R01", m.berlin)
	staying := m.seedRackInLocation("R02", m.berlin)

	stay := bareRack("R02", "berlin-dc")
	stay.Description = "changed"
	if err := m.reconcile(bareRack("R01", "hamburg"), stay); err != nil {
		t.Fatalf("ReconcileRacks() error = %v", err)
	}
	muts := m.f.requireMutationCount(t, 2)
	for _, mu := range muts {
		switch mu.path {
		case fmt.Sprintf("%s%d/", racksPath, moved):
			loc, has := mu.body["location"]
			if utils.GetIDFromObject(mu.body["site"]) != m.hamburg || !has || loc != nil {
				t.Errorf("PATCH of the moved rack = %v, want site %d and location null", mu.body, m.hamburg)
			}
		case fmt.Sprintf("%s%d/", racksPath, staying):
			if _, has := mu.body["location"]; has {
				t.Errorf("PATCH of the staying rack = %v, want no location", mu.body)
			}
		default:
			t.Errorf("unexpected mutation %+v", mu)
		}
	}
	if loc := utils.GetIDFromObject(m.object("racks", staying)["location"]); loc != 7 {
		t.Errorf("staying rack location = %v, want 7", m.object("racks", staying)["location"])
	}

	m.f.resetMutations()
	if err := m.reconcile(bareRack("R01", "hamburg"), stay); err != nil {
		t.Fatalf("second ReconcileRacks() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
}

// Earlier versions left a second feed of one name on a rack whose panel
// changed. Of several managed feeds with the declared name on the rack, the
// one on the declared panel is the feed; the others stay for --prune. Where
// none or several are on the declared panel, the run stops before any write.
func TestRackMatchFeedPairsOnOneRack(t *testing.T) {
	t.Run("one on the declared panel", func(t *testing.T) {
		m := newRackMatchFixture(t)
		rackID := m.seedRack("R01", m.berlin, true)
		main, old := m.seedPanel("main", m.berlin), m.seedPanel("old", m.berlin)
		stale := m.seedFeed("R01-A", old, rackID)
		m.seedFeed("R01-A", main, rackID)
		m.seedFeed("R01-B", main, rackID)

		// A changed voltage shows which feeds the run takes as the declared ones.
		r := rackAt("R01", "berlin-dc")
		r.Power.Voltage = 400
		if err := m.reconcile(r); err != nil {
			t.Fatalf("ReconcileRacks() error = %v", err)
		}
		muts := m.f.mutationLog()
		if got := mutationsTo(muts, "POST", feedsPath); got != 0 {
			t.Errorf("feed creates = %d, want 0: %+v", got, muts)
		}
		if got := mutationsTo(muts, "PATCH", fmt.Sprintf("%s%d/", feedsPath, stale)); got != 0 {
			t.Errorf("the stale feed was written: %+v", muts)
		}
		if got := mutationsTo(muts, "PATCH", feedsPath); got != 2 {
			t.Errorf("feed PATCHes = %d, want 2 (the declared A and B): %+v", got, muts)
		}
		if p := utils.GetIDFromObject(m.object("power-feeds", stale)["power_panel"]); p != old {
			t.Errorf("the stale feed moved to panel %d", p)
		}

		m.f.resetMutations()
		if err := m.reconcile(r); err != nil {
			t.Fatalf("second ReconcileRacks() error = %v", err)
		}
		m.f.requireMutationCount(t, 0)
	})
	for _, tc := range []struct {
		name   string
		panels []string
	}{
		{"none on the declared panel", []string{"old", "older"}},
		{"several on the declared panel", []string{"main", "main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newRackMatchFixture(t)
			rackID := m.seedRack("R01", m.berlin, true)
			panelIDs := map[string]int{"main": m.seedPanel("main", m.berlin)}
			var ids []int
			for _, name := range tc.panels {
				if panelIDs[name] == 0 {
					panelIDs[name] = m.seedPanel(name, m.berlin)
				}
				ids = append(ids, m.seedFeed("R01-A", panelIDs[name], rackID))
			}

			err := m.reconcile(rackAt("R01", "berlin-dc"))
			if err == nil {
				t.Fatal("ReconcileRacks() error = nil, want an error")
			}
			for _, id := range ids {
				if !strings.Contains(err.Error(), fmt.Sprintf("ID %d", id)) {
					t.Errorf("error %q does not name feed %d", err, id)
				}
			}
			m.f.requireMutationCount(t, 0)
		})
	}
}
