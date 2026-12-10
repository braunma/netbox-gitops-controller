// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// Apply never guesses: a lookup that two objects match is an error that
// names the endpoint, the object, the lookup and both IDs, and nothing is
// written or recorded.
func TestApplyAmbiguousLookupIsAnError(t *testing.T) {
	ats := newApplyTestServer(t, []Object{
		{"id": 3, "prefix": "10.0.0.0/24"},
		{"id": 7, "prefix": "10.0.0.0/24"},
	})
	c := newApplyTestClient(ats.srv, 1)

	obj, err := c.Apply("ipam", "prefixes",
		map[string]interface{}{"prefix": "10.0.0.0/24", "vrf_id": 4},
		map[string]interface{}{"prefix": "10.0.0.0/24", "status": "active"})
	if err == nil {
		t.Fatalf("Apply() = %v, want an error for two matching objects", obj)
	}
	for _, want := range []string{"prefixes", "prefix=10.0.0.0/24 vrf_id=4", "IDs 3, 7"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
	if len(ats.mutations) != 0 {
		t.Errorf("expected no write, got %+v", ats.mutations)
	}
	if records := c.Recorder().Records(); len(records) != 0 {
		t.Errorf("expected nothing recorded, got %+v", records)
	}
}

// CreateNew sends no lookup, and plans and records exactly what Apply's
// create did for the same lookup and payload: label, fields, lookup, log
// line. In a --dry-run as in a real run.
func TestCreateNewRecordsWhatApplyCreateRecorded(t *testing.T) {
	lookup := func() map[string]interface{} {
		return map[string]interface{}{"name": "sw-01", "site_id": 4}
	}
	payload := func() map[string]interface{} {
		return map[string]interface{}{"name": " sw-01 ", "site": 4, "status": "active"}
	}
	for _, dryRun := range []bool{false, true} {
		run := func(create func(c *NetBoxClient) error) (ChangeRecord, string, int) {
			t.Helper()
			log := captureLog(t)
			var c *NetBoxClient
			gets := new(int)
			if dryRun {
				s, n := newDryRunServer(t, nil)
				c, gets = newDryRunClient(s), n
			} else {
				c = newApplyTestClient(newApplyTestServer(t, nil).srv, 0)
			}
			c.managedTagID = 7
			if err := create(c); err != nil {
				t.Fatalf("create error = %v", err)
			}
			records := c.Recorder().Records()
			if len(records) != 1 {
				t.Fatalf("expected 1 record, got %+v", records)
			}
			return records[0], log.String(), *gets
		}
		viaApply, applyLog, _ := run(func(c *NetBoxClient) error {
			_, err := c.Apply("dcim", "devices", lookup(), payload())
			return err
		})
		viaNew, newLog, gets := run(func(c *NetBoxClient) error {
			_, err := c.CreateNew("dcim", "devices", lookup(), payload())
			return err
		})
		if dryRun && gets != 0 {
			t.Errorf("dry-run: CreateNew sent %d lookup(s), want none", gets)
		}
		if !reflect.DeepEqual(viaApply, viaNew) {
			t.Errorf("dryRun=%v: CreateNew record = %+v, Apply's create recorded %+v", dryRun, viaNew, viaApply)
		}
		if viaNew.Action != ActionCreate || viaNew.Object != "name=sw-01" || viaNew.Fields["name"] != "sw-01" {
			t.Errorf("dryRun=%v: record = %+v, want a create of name=sw-01 with the trimmed payload", dryRun, viaNew)
		}
		if !strings.Contains(newLog, "Creating devices: name=sw-01") || !strings.Contains(applyLog, "Creating devices: name=sw-01") {
			t.Errorf("dryRun=%v: create log lines differ:\nApply: %s\nCreateNew: %s", dryRun, applyLog, newLog)
		}
	}
}

// CreateNew never asks NetBox first: one request, the POST.
func TestCreateNewSendsNoLookup(t *testing.T) {
	ats := newApplyTestServer(t, []Object{{"id": 3, "name": "sw-01"}})
	c := newApplyTestClient(ats.srv, 7)

	obj, err := c.CreateNew("dcim", "devices",
		map[string]interface{}{"name": "sw-01", "site_id": 4},
		map[string]interface{}{"name": "sw-01", "site": 4})
	if err != nil {
		t.Fatalf("CreateNew() error = %v", err)
	}
	if got := c.RequestCount(); got != 1 {
		t.Errorf("requests = %d, want 1 (the POST)", got)
	}
	if len(ats.mutations) != 1 || ats.mutations[0].method != "POST" {
		t.Errorf("expected one POST, got %+v", ats.mutations)
	}
	if id := utils.GetIDFromObject(obj); id != 999 || !c.IsSeen("dcim", "devices", 999) {
		t.Errorf("created object %d, seen = %v; want 999 marked seen", id, c.IsSeen("dcim", "devices", 999))
	}
}

// ApplyByID names the object by the label the caller gives, in the plan and
// the update log line; without one, by the payload's name.
func TestApplyByIDLabel(t *testing.T) {
	existing := Object{"id": 12, "start_address": "10.0.0.10/24", "end_address": "10.0.0.40/24"}
	for _, tc := range []struct{ label, want string }{
		{"10.0.0.10/24-10.0.0.50/24", "10.0.0.10/24-10.0.0.50/24"},
		{"", "id=12"},
	} {
		ats := newApplyTestServer(t, []Object{existing})
		log := captureLog(t)
		c := newApplyTestClient(ats.srv, 0)

		if _, err := c.ApplyByID("ipam", "ip-ranges", 12, tc.label,
			map[string]interface{}{"start_address": "10.0.0.10/24", "end_address": "10.0.0.50/24"}); err != nil {
			t.Fatalf("ApplyByID() error = %v", err)
		}
		records := c.Recorder().Records()
		if len(records) != 1 || records[0].Action != ActionUpdate || records[0].Object != tc.want || records[0].ID != 12 {
			t.Errorf("label %q: records = %+v, want one update of %s", tc.label, records, tc.want)
		}
		if want := "Updating ip-ranges (ID: 12): " + tc.want; !strings.Contains(log.String(), want) {
			t.Errorf("log does not contain %q:\n%s", want, log.String())
		}
	}
}

// captureLog sends the output of the loggers made after it to a buffer, for
// the rest of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	log := &bytes.Buffer{}
	previous := utils.DefaultOutput()
	utils.SetDefaultOutput(log)
	t.Cleanup(func() { utils.SetDefaultOutput(previous) })
	return log
}
