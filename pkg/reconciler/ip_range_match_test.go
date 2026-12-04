// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/models"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

const rangesPath = "/api/ipam/ip-ranges/"

// rangeMatchFixture is a NetBox with two VRFs, "Prod" and "Lab".
type rangeMatchFixture struct {
	f                *fakeNetBox
	c                *client.NetBoxClient
	prod, lab        int
	log              *bytes.Buffer
	reportUndeclared bool
}

func newRangeMatchFixture(t *testing.T) *rangeMatchFixture {
	t.Helper()
	log := &bytes.Buffer{}
	previous := utils.DefaultOutput()
	utils.SetDefaultOutput(log)
	t.Cleanup(func() { utils.SetDefaultOutput(previous) })

	f, c := newFakeNetBox(t)
	prod := f.seed("ipam", "vrfs", client.Object{"name": "Prod"})
	lab := f.seed("ipam", "vrfs", client.Object{"name": "Lab"})
	if err := c.Cache().LoadGlobal(); err != nil {
		t.Fatalf("LoadGlobal() error = %v", err)
	}
	return &rangeMatchFixture{f: f, c: c, log: log, prod: utils.GetIDFromObject(prod), lab: utils.GetIDFromObject(lab)}
}

// seedRange puts a range into a VRF (0 for the global table), rendered as
// NetBox renders its references, and returns its ID.
func (m *rangeMatchFixture) seedRange(start, end string, vrfID int, managed bool) int {
	tags := []interface{}{}
	if managed {
		tags = append(tags, map[string]interface{}{"id": m.c.ManagedTagID(), "slug": constants.ManagedTagSlug})
	}
	obj := client.Object{"start_address": start, "end_address": end, "status": "active", "tags": tags}
	switch vrfID {
	case 0:
	case m.prod:
		obj["vrf"] = map[string]interface{}{"id": vrfID, "name": "Prod"}
	default:
		obj["vrf"] = map[string]interface{}{"id": vrfID, "name": "Lab"}
	}
	return utils.GetIDFromObject(m.f.seed("ipam", "ip-ranges", obj))
}

func (m *rangeMatchFixture) rangeByID(id int) client.Object {
	for _, r := range m.f.objects("ipam", "ip-ranges") {
		if utils.GetIDFromObject(r) == id {
			return r
		}
	}
	return nil
}

func (m *rangeMatchFixture) reconcile(ranges ...*models.IPRange) error {
	nr := NewNetworkReconciler(m.c)
	nr.ReportUndeclared(m.reportUndeclared)
	return nr.ReconcileIPRanges(ranges)
}

func testRange(start, end, vrf string) *models.IPRange {
	return &models.IPRange{StartAddress: start, EndAddress: end, VRF: vrf}
}

func countMethod(muts []recordedRequest, method string) int {
	n := 0
	for _, m := range muts {
		if m.method == method {
			n++
		}
	}
	return n
}

// 1. A managed range whose end address changed is the same range: one
// update, no create.
func TestIPRangeMatchEndAddressChangedIsOneUpdate(t *testing.T) {
	m := newRangeMatchFixture(t)
	id := m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.prod, true)

	if err := m.reconcile(testRange("10.0.0.10/24", "10.0.0.60/24", "Prod")); err != nil {
		t.Fatalf("ReconcileIPRanges() error = %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("%s%d/", rangesPath, id) {
		t.Errorf("mutation = %+v, want one PATCH of range %d", muts[0], id)
	}
	if n := len(m.f.objects("ipam", "ip-ranges")); n != 1 {
		t.Errorf("got %d ranges, want 1", n)
	}
	if r := m.rangeByID(id); r["end_address"] != "10.0.0.60/24" {
		t.Errorf("range = %v, want it to end at .60", r)
	}
	if !strings.Contains(m.log.String(), fmt.Sprintf("Moving IP range 10.0.0.10/24-10.0.0.50/24 to 10.0.0.10/24-10.0.0.60/24 (ID: %d)", id)) {
		t.Errorf("no move line in the log:\n%s", m.log.String())
	}
}

// 2. The same addresses in two VRFs are two ranges; each declaration
// matches its own, and that is no duplicate.
func TestIPRangeMatchSameAddressesInTwoVRFs(t *testing.T) {
	m := newRangeMatchFixture(t)
	prod := m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.prod, true)
	lab := m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.lab, true)

	inProd := testRange("10.0.0.10/24", "10.0.0.50/24", "Prod")
	inProd.Description = "prod"
	inLab := testRange("10.0.0.10/24", "10.0.0.50/24", "Lab")
	inLab.Description = "lab"
	if err := m.reconcile(inProd, inLab); err != nil {
		t.Fatalf("ReconcileIPRanges() error = %v", err)
	}
	if n := countMethod(m.f.mutationLog(), "POST"); n != 0 {
		t.Errorf("%d range(s) created, want none", n)
	}
	if n := len(m.f.objects("ipam", "ip-ranges")); n != 2 {
		t.Errorf("got %d ranges, want 2", n)
	}
	if d := m.rangeByID(prod)["description"]; d != "prod" {
		t.Errorf("range in Prod has description %v, want prod", d)
	}
	if d := m.rangeByID(lab)["description"]; d != "lab" {
		t.Errorf("range in Lab has description %v, want lab", d)
	}
}

// Two managed ranges with one key stop the run before a range is written.
func TestIPRangeMatchTwoManagedRangesWithOneKeyStopTheRun(t *testing.T) {
	m := newRangeMatchFixture(t)
	a := m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.prod, true)
	b := m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.prod, true)

	err := m.reconcile(testRange("10.0.0.10/24", "10.0.0.50/24", "Prod"), testRange("10.0.1.10/24", "10.0.1.50/24", ""))
	if err == nil {
		t.Fatal("ReconcileIPRanges() succeeded, want the duplicate error")
	}
	m.f.requireMutationCount(t, 0)
	for _, want := range []string{
		"10.0.0.10/24-10.0.0.50/24 in VRF Prod",
		fmt.Sprintf("(ID %d, VRF Prod)", a),
		fmt.Sprintf("(ID %d, VRF Prod)", b),
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

// 3. Two declared ranges overlapping one managed range that neither has
// under its key: it is not clear which one it became, so nothing is written.
func TestIPRangeMatchTwoDeclaredRangesOverlappingOneStopTheRun(t *testing.T) {
	m := newRangeMatchFixture(t)
	id := m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.prod, true)

	err := m.reconcile(
		testRange("10.0.0.5/24", "10.0.0.15/24", "Prod"),
		testRange("10.0.0.40/24", "10.0.0.60/24", "Prod"),
	)
	if err == nil {
		t.Fatal("ReconcileIPRanges() succeeded, want an error")
	}
	m.f.requireMutationCount(t, 0)
	for _, want := range []string{"10.0.0.5/24-10.0.0.15/24", "10.0.0.40/24-10.0.0.60/24", fmt.Sprintf("(ID %d, VRF Prod)", id)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

// 4. One declared range overlapping two managed ranges that no declaration
// has under its key: it is not clear which one it was, and NetBox would
// refuse it next to the other, so nothing is written.
func TestIPRangeMatchOneDeclaredRangeOverlappingTwoStopsTheRun(t *testing.T) {
	m := newRangeMatchFixture(t)
	a := m.seedRange("10.0.0.10/24", "10.0.0.20/24", m.prod, true)
	b := m.seedRange("10.0.0.30/24", "10.0.0.40/24", m.prod, true)

	err := m.reconcile(
		testRange("10.0.0.15/24", "10.0.0.35/24", "Prod"),
		testRange("10.0.9.10/24", "10.0.9.50/24", "Prod"), // would be created
	)
	if err == nil {
		t.Fatal("ReconcileIPRanges() succeeded, want an error")
	}
	m.f.requireMutationCount(t, 0)
	for _, want := range []string{
		"IP range 10.0.0.15/24-10.0.0.35/24",
		fmt.Sprintf("(ID %d, VRF Prod)", a),
		fmt.Sprintf("(ID %d, VRF Prod)", b),
		"Delete or shrink",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

// An overlapping managed range in another VRF is no predecessor: NetBox
// lets the two coexist.
func TestIPRangeMatchOverlapStaysInItsVRF(t *testing.T) {
	m := newRangeMatchFixture(t)
	lab := m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.lab, true)

	if err := m.reconcile(testRange("10.0.0.20/24", "10.0.0.60/24", "Prod")); err != nil {
		t.Fatalf("ReconcileIPRanges() error = %v", err)
	}
	if n := countMethod(m.f.mutationLog(), "POST"); n != 1 {
		t.Errorf("%d range(s) created, want 1", n)
	}
	if r := m.rangeByID(lab); r["end_address"] != "10.0.0.50/24" {
		t.Errorf("the range in Lab was changed: %v", r)
	}
}

// 5. An untagged range with the declared addresses in the declared VRF is
// adopted: it gets the tag, and no second range is created.
func TestIPRangeMatchAdoptsUntaggedRangeWithDeclaredAddresses(t *testing.T) {
	m := newRangeMatchFixture(t)
	id := m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.prod, false)

	if err := m.reconcile(testRange("10.0.0.10/24", "10.0.0.50/24", "Prod")); err != nil {
		t.Fatalf("ReconcileIPRanges() error = %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if muts[0].method != "PATCH" || muts[0].path != fmt.Sprintf("%s%d/", rangesPath, id) {
		t.Errorf("mutation = %+v, want one PATCH of range %d", muts[0], id)
	}
	if !m.c.HasManagedTag(m.rangeByID(id)) {
		t.Errorf("the adopted range is not tagged: %v", m.rangeByID(id))
	}
}

// 6. An untagged range that overlaps the declared one is not moved: the
// tool does not manage it. The declared range is created; NetBox refuses
// that create ("Defined addresses overlap"), which the fake does not model,
// so the test checks that the create is what is sent.
func TestIPRangeMatchDoesNotMoveUntaggedOverlappingRange(t *testing.T) {
	m := newRangeMatchFixture(t)
	id := m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.prod, false)

	if err := m.reconcile(testRange("10.0.0.20/24", "10.0.0.60/24", "Prod")); err != nil {
		t.Fatalf("ReconcileIPRanges() error = %v", err)
	}
	muts := m.f.requireMutationCount(t, 1)
	if muts[0].method != "POST" || muts[0].body["start_address"] != "10.0.0.20/24" {
		t.Errorf("mutation = %+v, want the create of the declared range", muts[0])
	}
	if r := m.rangeByID(id); r["start_address"] != "10.0.0.10/24" || m.c.HasManagedTag(r) {
		t.Errorf("the untagged range was changed: %v", r)
	}
}

// 7. A second run over what the first one wrote changes nothing.
func TestIPRangeMatchSecondRunRecordsNoChanges(t *testing.T) {
	m := newRangeMatchFixture(t)
	m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.prod, true)  // moved
	m.seedRange("10.0.1.10/24", "10.0.1.50/24", m.prod, false) // adopted
	m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.lab, true)   // same addresses, other VRF

	ranges := func() []*models.IPRange {
		return []*models.IPRange{
			testRange("10.0.0.10/24", "10.0.0.80/24", "Prod"),
			testRange("10.0.1.10/24", "10.0.1.50/24", "Prod"),
			testRange("10.0.0.10/24", "10.0.0.50/24", "Lab"),
			testRange("10.0.2.10/24", "10.0.2.50/24", ""), // new
		}
	}
	if err := m.reconcile(ranges()...); err != nil {
		t.Fatalf("first ReconcileIPRanges() error = %v", err)
	}
	if n := len(m.f.objects("ipam", "ip-ranges")); n != 4 {
		t.Fatalf("got %d ranges after the first run, want 4", n)
	}

	m.f.resetMutations()
	before := len(m.c.Recorder().Records())
	if err := m.reconcile(ranges()...); err != nil {
		t.Fatalf("second ReconcileIPRanges() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	for _, r := range m.c.Recorder().Records()[before:] {
		if r.Action != client.ActionUnchanged {
			t.Errorf("second run recorded %s %s %s", r.Action, r.Endpoint, r.Object)
		}
	}
	if n := len(m.f.objects("ipam", "ip-ranges")); n != 4 {
		t.Errorf("got %d ranges after the second run, want 4", n)
	}
}

// 8. A full sync lists the ranges once, whatever their number; each range
// is then read by its ID only. Before, every range listed its VRF.
func TestIPRangeMatchListsTheRangesOnce(t *testing.T) {
	m := newRangeMatchFixture(t)
	var ranges []*models.IPRange
	const n = 5
	for i := 0; i < n; i++ {
		start, end := fmt.Sprintf("10.0.%d.10/24", i), fmt.Sprintf("10.0.%d.50/24", i)
		m.seedRange(start, end, m.prod, true)
		ranges = append(ranges, testRange(start, end, "Prod"))
	}
	if err := m.reconcile(ranges...); err != nil { // converge
		t.Fatalf("first ReconcileIPRanges() error = %v", err)
	}

	m.f.resetMutations()
	if err := m.reconcile(ranges...); err != nil {
		t.Fatalf("second ReconcileIPRanges() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	var listings, byID int
	for _, q := range m.f.listQueries(rangesPath) {
		if strings.HasPrefix(q, "id=") || strings.Contains(q, "&id=") {
			byID++
		} else {
			listings++
		}
	}
	// The ranges applied by ID are answered from the listing.
	if listings != 1 || byID != 0 {
		t.Errorf("ranges listed %d time(s) and read by ID %d time(s), want 1 and 0: %v",
			listings, byID, m.f.listQueries(rangesPath))
	}
}

// 9. A managed range the YAML does not declare is named only by a run over
// every declared range, and never deleted.
func TestIPRangeMatchReportsUndeclaredRangesOnlyWhenAsked(t *testing.T) {
	for _, report := range []bool{false, true} {
		t.Run(fmt.Sprintf("report=%v", report), func(t *testing.T) {
			m := newRangeMatchFixture(t)
			gone := m.seedRange("10.9.0.10/24", "10.9.0.50/24", m.prod, true)
			m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.prod, true)
			m.reportUndeclared = report

			if err := m.reconcile(testRange("10.0.0.10/24", "10.0.0.50/24", "Prod")); err != nil {
				t.Fatalf("ReconcileIPRanges() error = %v", err)
			}
			named := strings.Contains(m.log.String(), fmt.Sprintf("10.9.0.10/24-10.9.0.50/24 (ID %d, VRF Prod)", gone))
			if named != report {
				t.Errorf("undeclared range named = %v, want %v:\n%s", named, report, m.log.String())
			}
			if n := countMethod(m.f.mutationLog(), "DELETE"); n != 0 {
				t.Errorf("%d range(s) deleted", n)
			}
		})
	}
}

// A moved range is declared, under addresses it does not have yet: it is
// not reported as undeclared.
func TestIPRangeMatchMovedRangeIsNotUndeclared(t *testing.T) {
	m := newRangeMatchFixture(t)
	m.seedRange("10.0.0.10/24", "10.0.0.50/24", m.prod, true)
	m.reportUndeclared = true

	if err := m.reconcile(testRange("10.0.0.10/24", "10.0.0.60/24", "Prod")); err != nil {
		t.Fatalf("ReconcileIPRanges() error = %v", err)
	}
	if strings.Contains(m.log.String(), "not declared in the YAML") {
		t.Errorf("the moved range is reported as undeclared:\n%s", m.log.String())
	}
}

// In a --dry-run, a range in a VRF only planned (ID 0) is new; nothing is
// looked up for it beyond the one listing.
func TestIPRangeMatchPlannedVRFIsNew(t *testing.T) {
	m := newRangeMatchFixture(t)
	m.c.SetDryRun(true)
	m.c.Cache().Register("vrfs", 0, "Planned")

	if err := m.reconcile(testRange("10.0.0.10/24", "10.0.0.50/24", "Planned")); err != nil {
		t.Fatalf("ReconcileIPRanges() error = %v", err)
	}
	m.f.requireMutationCount(t, 0)
	if q := m.f.listQueries(rangesPath); len(q) != 1 {
		t.Errorf("range requests = %v, want only the listing", q)
	}
	var changes []client.ChangeRecord
	for _, r := range m.c.Recorder().Changes() {
		if r.Endpoint == "ip-ranges" {
			changes = append(changes, r)
		}
	}
	if len(changes) != 1 || changes[0].Action != client.ActionCreate {
		t.Errorf("plan = %+v, want one create", changes)
	}
}
