// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
)

func detectWithPlan(t *testing.T, nb *fakeNetBox, dir string, head, base *loader.Dataset, plan []client.ChangeRecord) *Report {
	t.Helper()
	rep, err := Detect(nb, Options{
		Head: head, Base: base, DataDir: dir, Now: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
		Plan: func() ([]client.ChangeRecord, error) { return plan, nil },
	})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	return rep
}

func deviceNamed(ds *loader.Dataset, name string) interface{} {
	for _, d := range ds.Devices {
		if d.Name == name {
			return d
		}
	}
	return nil
}

func TestThePlanSaysWhichDeclarationAnObjectBelongsTo(t *testing.T) {
	// The YAML moved srv-02 to Berlin (merged, not applied); NetBox still
	// has it in Frankfurt, where alice set a serial. By its identity in
	// NetBox ("fra1/srv-02") no declaration is found any more; the sync
	// knows which one it reconciled the device for.
	dir, nb, load := fixture(t)
	path := filepath.Join(dir, "inventory/hardware/active/fra1.yaml")
	moved := strings.Replace(fixtureDevices, "  - name: \"srv-02\"\n", "  - name: \"srv-02\"\n    site: \"ber1\"\n", 1)
	if err := os.WriteFile(path, []byte(moved), 0o644); err != nil {
		t.Fatal(err)
	}
	head := load()
	nb.set("dcim/devices", 2, "serial", "S2-NEW")
	nb.change("alice", "update", "dcim.device", 2, data{"serial": "S2", "name": "srv-02", "site": 1.0}, data{"serial": "S2-NEW", "name": "srv-02", "site": 1.0})

	plan := []client.ChangeRecord{{
		Action: client.ActionUpdate, App: "dcim", Endpoint: "devices", ID: 2,
		Fields: map[string]interface{}{"site": 2, "serial": "S2"}, Subject: deviceNamed(head, "srv-02"),
	}}
	rep := detectWithPlan(t, nb, dir, head, nil, plan)
	f := only(t, rep, Changed, "serial")
	if f.Object != "ber1/srv-02" || !f.AtStake() || !strings.HasSuffix(f.File, "fra1.yaml") {
		t.Errorf("got %+v (at stake %v)", f, f.AtStake())
	}
	// Without the plan the same change is taken for an object nobody
	// declares.
	if rep := detect(t, nb, dir, head, nil); len(rep.Findings) != 1 || rep.Findings[0].Class != Unmanaged {
		t.Errorf("without a plan: %+v", rep.Findings)
	}
}

func TestWhatASyncLeavesAloneIsNotAtStake(t *testing.T) {
	dir, nb, load := fixture(t)
	head := load()
	nb.set("dcim/devices", 2, "asset_tag", "A-7")
	nb.change("alice", "update", "dcim.device", 2, data{"asset_tag": nil, "name": "srv-02", "site": 1.0}, data{"asset_tag": "A-7", "name": "srv-02", "site": 1.0})
	plan := []client.ChangeRecord{{
		Action: client.ActionUnchanged, App: "dcim", Endpoint: "devices", ID: 2, Subject: deviceNamed(head, "srv-02"),
	}}
	rep := detectWithPlan(t, nb, dir, head, head, plan)
	f := only(t, rep, Changed, "asset_tag")
	if f.AtStake() || rep.AtStake() {
		t.Errorf("the YAML has no asset tag and a sync sets none: nothing is at stake, got %+v", f)
	}
}

func TestTheSafetyNetReportsWhatASyncWouldUndoOnAnyKind(t *testing.T) {
	dir, nb, load := fixture(t)
	head := load()
	subject := deviceNamed(head, "srv-01")
	// A cable: no table of the detector knows it.
	nb.change("alice", "update", "dcim.cable", 5, data{"color": "", "label": ""}, data{"color": "ff0000", "label": "x"})
	// And one a person pulled, whose ends the log keeps.
	nb.change("alice", "delete", "dcim.cabletermination", 61, data{"cable": 6.0, "termination_type": 7.0, "termination_id": 11.0}, nil)
	nb.change("alice", "delete", "dcim.cable", 6, data{"label": ""}, nil)
	plan := []client.ChangeRecord{
		{Action: client.ActionUpdate, App: "dcim", Endpoint: "cables", ID: 5,
			Fields: map[string]interface{}{"color": "00ff00"}, Subject: subject},
		{Action: client.ActionCreate, App: "dcim", Endpoint: "cables", Object: "srv-01[eth0] <-> sw[1]", Subject: subject,
			Fields: map[string]interface{}{"a_terminations": []map[string]interface{}{{"object_type": "dcim.interface", "object_id": 11}}}},
	}
	rep := detectWithPlan(t, nb, dir, head, head, plan)
	if len(rep.Findings) != 2 {
		t.Fatalf("got %+v", rep.Findings)
	}
	byClass := map[Class]Finding{}
	for _, f := range rep.Findings {
		byClass[f.Class] = f
	}
	changed, deleted := byClass[Unsupported], byClass[Deleted]
	if !changed.AtStake() || !strings.Contains(changed.Note, "color") || strings.Contains(changed.Note, "label") ||
		!strings.HasSuffix(changed.File, "fra1.yaml") {
		t.Errorf("the changed cable: %+v", changed)
	}
	if !deleted.AtStake() || deleted.Object != "srv-01[eth0] <-> sw[1]" || !strings.HasSuffix(deleted.File, "fra1.yaml") {
		t.Errorf("the deleted cable: %+v", deleted)
	}

	// The same edits on a cable the sync would leave as it is: listed, and
	// nothing is at stake.
	rep = detectWithPlan(t, nb, dir, head, head, nil)
	if rep.AtStake() || len(rep.Findings) != 0 || len(rep.NotCarried) != 1 {
		t.Errorf("with a plan that changes nothing: findings %+v, not carried %v", rep.Findings, rep.NotCarried)
	}
}

func TestAPendingDeletionInTheYAMLDoesNotHoldUpTheSync(t *testing.T) {
	dir, nb, load := fixture(t)
	base := load()
	path := filepath.Join(dir, "inventory/hardware/active/fra1.yaml")
	without := strings.Split(fixtureDevices, "  - name: \"srv-02\"")[0]
	if err := os.WriteFile(path, []byte(without), 0o644); err != nil {
		t.Fatal(err)
	}
	head := load()
	nb.set("dcim/devices", 2, "serial", "S2-NEW")
	nb.change("alice", "update", "dcim.device", 2, data{"serial": "S2", "name": "srv-02", "site": 1.0}, data{"serial": "S2-NEW", "name": "srv-02", "site": 1.0})
	plan := []client.ChangeRecord{{Action: client.ActionDelete, App: "dcim", Endpoint: "devices", ID: 2}}
	rep := detectWithPlan(t, nb, dir, head, base, plan)
	if len(rep.Findings) != 1 || rep.Findings[0].Class != Unmanaged || rep.AtStake() {
		t.Errorf("got %+v (at stake %v)", rep.Findings, rep.AtStake())
	}
}

func TestProve(t *testing.T) {
	update := func(id int, fields ...string) client.ChangeRecord {
		m := map[string]interface{}{}
		for _, f := range fields {
			m[f] = "x"
		}
		return client.ChangeRecord{Action: client.ActionUpdate, App: "dcim", Endpoint: "devices", ID: id, Object: "name=d", Fields: m}
	}
	rep := &Report{Findings: []Finding{{
		Class: Changed, Written: true, refs: []planRef{{ep: "dcim/devices", id: 1, fields: []string{"serial"}}},
	}}}
	before := []client.ChangeRecord{update(1, "serial", "status")}

	if v := Prove(rep, before, []client.ChangeRecord{update(1, "status")}); len(v) != 0 {
		t.Errorf("a plan that only lost the written field must pass: %v", v)
	}
	if v := Prove(rep, before, []client.ChangeRecord{update(1, "serial", "status")}); len(v) != 1 || !strings.Contains(v[0].Reason, "still set serial back") {
		t.Errorf("a written field the sync would still set back: %v", v)
	}
	if v := Prove(rep, before, []client.ChangeRecord{update(1, "status", "rack")}); len(v) != 1 || !strings.Contains(v[0].Reason, "rack") {
		t.Errorf("a field the write added to the plan: %v", v)
	}
	gone := client.ChangeRecord{Action: client.ActionDelete, App: "dcim", Endpoint: "devices", ID: 2, Object: "d2"}
	if v := Prove(rep, before, []client.ChangeRecord{gone}); len(v) != 1 || !strings.Contains(v[0].Reason, "delete") {
		t.Errorf("an object the write made the sync delete: %v", v)
	}
}

func TestSameLookup(t *testing.T) {
	logged := data{"site": 3.0, "name": "sw-01", "vid": 480.0}
	for key, want := range map[string]interface{}{"site_id": 3, "name": "sw-01", "vid": 480} {
		if !sameLookup(logged, key, want) {
			t.Errorf("%s=%v must match %v", key, want, logged)
		}
	}
	if sameLookup(logged, "site_id", 4) || sameLookup(logged, "name", "sw-02") || sameLookup(logged, "tenant_id", 1) {
		t.Errorf("a different value or a missing key must not match")
	}
}

// Every endpoint the sync writes has to be known here by the name the
// change log gives its objects: without it an object of that kind that a
// person deleted could not be matched to what the sync would create again.
func TestEveryEndpointOfTheSyncIsKnown(t *testing.T) {
	known := map[string]bool{}
	for _, k := range kinds {
		known[k.endpoint] = true
	}
	for _, p := range parts {
		known[p.endpoint] = true
	}
	for _, ep := range otherEndpoints {
		known[ep] = true
	}
	// Written as part of what holds them, and never on their own account:
	// templates with their type, a MAC with its interface, and so on.
	within := map[string]bool{
		"dcim/interface-templates": true, "dcim/front-port-templates": true, "dcim/rear-port-templates": true,
		"dcim/module-bay-templates": true, "dcim/device-bay-templates": true, "dcim/console-port-templates": true,
		"dcim/console-server-port-templates": true, "dcim/power-port-templates": true, "dcim/power-outlet-templates": true,
		"dcim/mac-addresses": true, "virtualization/virtual-disks": true, "dcim/virtual-chassis": true,
		"dcim/locations": true, "dcim/regions": true,
	}
	call := regexp.MustCompile(`\b(?:ensure|Apply|Create|Update|Delete)\((?:[a-zA-Z.]+, )?"([a-z]+)", "([a-z-]+)"`)
	files, err := filepath.Glob("../reconciler/*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no reconciler sources found: %v", err)
	}
	missing := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range call.FindAllStringSubmatch(string(src), -1) {
			if ep := m[1] + "/" + m[2]; !known[ep] && !within[ep] {
				missing[ep] = true
			}
		}
	}
	if len(missing) > 0 {
		var list []string
		for ep := range missing {
			list = append(list, ep)
		}
		sort.Strings(list)
		t.Errorf("the sync writes endpoints the drift detector has no name for: %s; add them to otherEndpoints (or a kind)", strings.Join(list, ", "))
	}
}

func TestProveLetsTheSyncAdoptWhatWasWritten(t *testing.T) {
	// A person added an address; nobody declared it, so the first plan did
	// not look at it. Written into the YAML, the sync takes it under
	// management, which adds the tag. Setting back the name the person
	// gave it would not be that.
	rep := &Report{Findings: []Finding{{
		Class: Changed, Written: true,
		refs: []planRef{{ep: "ipam/ip-addresses", id: 46, owned: []string{"address", "dns_name", "tags"}, fresh: true}},
	}}}
	adopt := client.ChangeRecord{Action: client.ActionUpdate, App: "ipam", Endpoint: "ip-addresses", ID: 46,
		Fields: map[string]interface{}{"tags": []int{1}}}
	if v := Prove(rep, nil, []client.ChangeRecord{adopt}); len(v) != 0 {
		t.Errorf("adoption must pass: %v", v)
	}
	adopt.Fields["dns_name"] = ""
	if v := Prove(rep, nil, []client.ChangeRecord{adopt}); len(v) != 1 || !strings.Contains(v[0].Reason, "dns_name") {
		t.Errorf("setting back what the person wrote must not pass: %v", v)
	}
	// An object the sync already managed does not get to lose a tag a
	// person put on it either.
	rep.Findings[0].refs[0].fresh = false
	delete(adopt.Fields, "dns_name")
	if v := Prove(rep, nil, []client.ChangeRecord{adopt}); len(v) != 1 || !strings.Contains(v[0].Reason, "tags") {
		t.Errorf("tags of a managed object: %v", v)
	}
}

func TestPartsOfARenamedDeviceGoWithIt(t *testing.T) {
	dir, nb, load := fixture(t)
	head := load()
	// alice edited a port (the YAML holds it) and renamed the device. The
	// sync, which finds the device by name, would create it anew and prune
	// the old one with its ports.
	nb.change("alice", "update", "dcim.interface", 21, data{"description": "", "name": "eth0", "device": 2.0}, data{"description": "", "name": "eth0", "device": 2.0, "label": "x"})
	nb.set("dcim/devices", 2, "name", "srv-02-new")
	nb.change("alice", "update", "dcim.device", 2, data{"name": "srv-02", "site": 1.0}, data{"name": "srv-02-new", "site": 1.0})
	plan := []client.ChangeRecord{
		{Action: client.ActionCreate, App: "dcim", Endpoint: "devices", Object: "name=srv-02", Subject: deviceNamed(head, "srv-02"),
			Lookup: map[string]interface{}{"name": "srv-02", "site_id": 1}},
		{Action: client.ActionDelete, App: "dcim", Endpoint: "devices", ID: 2},
		{Action: client.ActionDelete, App: "dcim", Endpoint: "interfaces", ID: 21},
	}
	rep := detectWithPlan(t, nb, dir, head, head, plan)
	f := only(t, rep, Changed, "name")
	if f.Object != "fra1/srv-02" || !f.AtStake() {
		t.Errorf("got %+v", f)
	}
}

func TestAHandMadeObjectTheYAMLDeclaresSinceIsNoDrift(t *testing.T) {
	// alice patched a cable by hand; the YAML declares it since. The sync
	// looks at the cable and keeps it, so there is nothing left to report.
	dir, nb, load := fixture(t)
	made := data{"type": "cat6", "label": "", "tags": []interface{}{}}
	nb.change("alice", "create", "dcim.cable", 5, nil, made)

	rep := detectWithPlan(t, nb, dir, load(), nil, nil)
	if f := only(t, rep, Unsupported, ""); f.AtStake() {
		t.Errorf("nobody declares it and no sync touches it: %+v", f)
	}

	kept := []client.ChangeRecord{{Action: client.ActionUnchanged, App: "dcim", Endpoint: "cables", ID: 5}}
	rep = detectWithPlan(t, nb, dir, load(), nil, kept)
	if len(rep.Findings) != 0 || rep.Recorded != 1 {
		t.Errorf("declared and kept: findings %+v, recorded %d", rep.Findings, rep.Recorded)
	}

	// Taking it under management adds the gitops tag: no setting back.
	adopted := []client.ChangeRecord{{
		Action: client.ActionUpdate, App: "dcim", Endpoint: "cables", ID: 5,
		Fields: map[string]interface{}{"tags": []int{1}},
	}}
	rep = detectWithPlan(t, nb, dir, load(), nil, adopted)
	if len(rep.Findings) != 0 {
		t.Errorf("adopted: %+v", rep.Findings)
	}

	// What a sync would write over is still reported.
	undone := []client.ChangeRecord{{
		Action: client.ActionUpdate, App: "dcim", Endpoint: "cables", ID: 5,
		Fields: map[string]interface{}{"type": "cat6a"},
	}}
	rep = detectWithPlan(t, nb, dir, load(), nil, undone)
	if f := only(t, rep, Unsupported, ""); !f.AtStake() || !strings.Contains(f.Note, "type") {
		t.Errorf("got %+v", f)
	}

	// In the way of a declared cable: the sync deletes it.
	deleted := []client.ChangeRecord{{Action: client.ActionDelete, App: "dcim", Endpoint: "cables", ID: 5}}
	rep = detectWithPlan(t, nb, dir, load(), nil, deleted)
	if f := only(t, rep, Unsupported, ""); !f.AtStake() {
		t.Errorf("got %+v", f)
	}
}

func TestProveTakesAnUpdateForTheDeleteItReplaces(t *testing.T) {
	// alice renamed a device. The sync, which finds it by name, would have
	// created it anew and pruned the old one with its ports. With the rename
	// written, the device is found again, and a difference the YAML had on
	// one of its ports all along is an update of that port now: less than
	// the first plan did to it, and nothing the write brought about.
	rep := &Report{Findings: []Finding{{
		Class: Changed, Written: true, Field: "name",
		refs: []planRef{{ep: "dcim/devices", id: 2, owned: []string{"name"}}},
	}}}
	before := []client.ChangeRecord{
		{Action: client.ActionCreate, App: "dcim", Endpoint: "devices", Object: "name=srv-02"},
		{Action: client.ActionDelete, App: "dcim", Endpoint: "devices", ID: 2},
		{Action: client.ActionDelete, App: "dcim", Endpoint: "interfaces", ID: 21},
	}
	port := client.ChangeRecord{Action: client.ActionUpdate, App: "dcim", Endpoint: "interfaces", ID: 21,
		Fields: map[string]interface{}{"description": "uplink"}}
	if v := Prove(rep, before, []client.ChangeRecord{port}); len(v) != 0 {
		t.Errorf("an update in place of a delete must pass: %v", v)
	}
	// The device itself must still not lose the name that was written.
	device := client.ChangeRecord{Action: client.ActionUpdate, App: "dcim", Endpoint: "devices", ID: 2,
		Fields: map[string]interface{}{"name": "srv-02", "serial": "S2"}}
	if v := Prove(rep, before, []client.ChangeRecord{device}); len(v) != 1 || !strings.Contains(v[0].Reason, "set name back") {
		t.Errorf("setting back what was written must not pass: %v", v)
	}
	// An update of something the first plan left alone is still the write's doing.
	other := port
	other.ID = 22
	if v := Prove(rep, before, []client.ChangeRecord{other}); len(v) != 1 {
		t.Errorf("a new update must not pass: %v", v)
	}
}

func TestAFieldWithoutAKeyThatASyncWritesIsReported(t *testing.T) {
	dir, nb, load := fixture(t)
	head := load()
	nb.change("alice", "update", "dcim.device", 2,
		data{"primary_ip4": nil, "name": "srv-02", "site": 1.0}, data{"primary_ip4": 100.0, "name": "srv-02", "site": 1.0})

	// A sync that does not write it leaves it alone, and the report says so.
	rep := detectWithPlan(t, nb, dir, head, nil, nil)
	if len(rep.Findings) != 0 || len(rep.NotCarried) != 1 {
		t.Fatalf("findings %+v, not carried %v", rep.Findings, rep.NotCarried)
	}
	// One that does would undo what alice did.
	plan := []client.ChangeRecord{{
		Action: client.ActionUpdate, App: "dcim", Endpoint: "devices", ID: 2,
		Fields: map[string]interface{}{"primary_ip4": nil}, Subject: deviceNamed(head, "srv-02"),
	}}
	rep = detectWithPlan(t, nb, dir, head, nil, plan)
	if f := only(t, rep, Unsupported, "primary_ip4"); !f.AtStake() || len(rep.NotCarried) != 0 {
		t.Errorf("got %+v, not carried %v", f, rep.NotCarried)
	}
}
