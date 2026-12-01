// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const editFixture = `# Kopfkommentar: bleibt erhalten
defaults:
  site: "fra1"
  status: "planned"   # alle geplant
  tags: ["prod"]

devices:
  - name: "sw-01"   # erster Switch
    position: 1
    tags: ["lab"] # eigene Tags
    interfaces:
      - name: "Eth1/{1-8}"   # Serverports
        description: "server"
        mode: "access"
      - { name: "mgmt0", description: "oob" }   # eine Zeile

  # zweiter Switch
  - name: "sw-02"
    position: 2
    custom_fields:
      owner: "netops"
    interfaces:
      Eth1/1: "10.0.0.1/24"
      Eth1/2: { description: "uplink" }
      Eth1/{3-4}:
        description: "pair"
`

func mustEdit(t *testing.T, text string, err error) string {
	t.Helper()
	if err != nil {
		t.Fatalf("edit failed: %v", err)
	}
	if _, _, err := fileItems("f.yaml", text); err != nil {
		t.Fatalf("the edited file does not parse: %v\n%s", err, text)
	}
	return text
}

// diffLines returns the lines only in a and only in b.
func diffLines(a, b string) (gone, added []string) {
	count := map[string]int{}
	for _, l := range strings.Split(a, "\n") {
		count[l]++
	}
	for _, l := range strings.Split(b, "\n") {
		if count[l] > 0 {
			count[l]--
		} else {
			added = append(added, l)
		}
	}
	count = map[string]int{}
	for _, l := range strings.Split(b, "\n") {
		count[l]++
	}
	for _, l := range strings.Split(a, "\n") {
		if count[l] > 0 {
			count[l]--
		} else {
			gone = append(gone, l)
		}
	}
	return gone, added
}

func wantDiff(t *testing.T, before, after string, gone, added []string) {
	t.Helper()
	g, a := diffLines(before, after)
	if strings.Join(g, "\n") != strings.Join(gone, "\n") || strings.Join(a, "\n") != strings.Join(added, "\n") {
		t.Errorf("unexpected diff\nremoved:\n%s\nadded:\n%s\nwant removed:\n%s\nwant added:\n%s",
			strings.Join(g, "\n"), strings.Join(a, "\n"), strings.Join(gone, "\n"), strings.Join(added, "\n"))
	}
}

func TestSetKeyReplacesAValueInPlace(t *testing.T) {
	out, err := setKey("f.yaml", editFixture, target{item: 0}, []string{"position"}, 7)
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, []string{"    position: 1"}, []string{"    position: 7"})
}

func TestSetKeyKeepsQuotesAndTheCommentBehindTheValue(t *testing.T) {
	out, err := setKey("f.yaml", editFixture, target{item: 0}, []string{"name"}, "sw-01a")
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, []string{`  - name: "sw-01"   # erster Switch`}, []string{`  - name: "sw-01a"   # erster Switch`})
}

func TestSetKeyAddsANewKeyAmongTheSimpleOnes(t *testing.T) {
	out, err := setKey("f.yaml", editFixture, target{item: 0}, []string{"status", "status_slug"}, "active")
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, nil, []string{`    status: "active"`})
	if !strings.Contains(out, "    tags: [\"lab\"] # eigene Tags\n    status: \"active\"\n    interfaces:") {
		t.Errorf("the new key is not after the last simple key:\n%s", out)
	}
}

func TestSetKeyFindsTheLongSpelling(t *testing.T) {
	text := strings.Replace(editFixture, "    position: 1\n", "    position: 1\n    site_slug: \"ber1\"\n", 1)
	out, err := setKey("f.yaml", text, target{item: 0}, []string{"site", "site_slug"}, "muc1")
	out = mustEdit(t, out, err)
	wantDiff(t, text, out, []string{`    site_slug: "ber1"`}, []string{`    site_slug: "muc1"`})
}

func TestSetKeyRemovesAKey(t *testing.T) {
	out, err := setKey("f.yaml", editFixture, target{item: 0}, []string{"position"}, nil)
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, []string{"    position: 1"}, nil)
}

func TestSetKeyChangesAOneLineListBetweenItsBrackets(t *testing.T) {
	out, err := setKey("f.yaml", editFixture, target{item: 0}, []string{"tags"}, []interface{}{"lab", "gpu"})
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, []string{`    tags: ["lab"] # eigene Tags`}, []string{`    tags: ["lab", "gpu"] # eigene Tags`})
}

func TestSetKeyInANestedMapping(t *testing.T) {
	out, err := setKey("f.yaml", editFixture, target{item: 1, sub: "custom_fields"}, []string{"owner"}, "storage")
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, []string{`      owner: "netops"`}, []string{`      owner: "storage"`})
}

func TestEnsureEntryTakesOnePortOutOfARange(t *testing.T) {
	tgt := target{item: 0, list: "interfaces", entry: "Eth1/3"}
	out, err := ensureEntry("f.yaml", editFixture, tgt)
	out = mustEdit(t, out, err)
	out, err = setKey("f.yaml", out, tgt, []string{"description"}, "server 3")
	out = mustEdit(t, out, err)
	for _, want := range []string{`- name: "Eth1/{1-2}"`, `- name: "Eth1/3"`, `description: "server 3"`, `- name: "Eth1/{4-8}"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, `mode: "access"`) != 3 {
		t.Errorf("each part of the split range must keep the range's fields:\n%s", out)
	}
	// Nothing outside the range's entry moved.
	if !strings.Contains(out, "      - { name: \"mgmt0\", description: \"oob\" }   # eine Zeile\n\n  # zweiter Switch\n") {
		t.Errorf("the lines after the range changed:\n%s", out)
	}
}

func TestEnsureEntryAtTheEdgesOfARange(t *testing.T) {
	out, err := ensureEntry("f.yaml", editFixture, target{item: 0, list: "interfaces", entry: "Eth1/1"})
	out = mustEdit(t, out, err)
	if !strings.Contains(out, `- name: "Eth1/1"`) || !strings.Contains(out, `- name: "Eth1/{2-8}"`) || strings.Contains(out, "{1-") {
		t.Errorf("first of the range:\n%s", out)
	}
	out, err = ensureEntry("f.yaml", editFixture, target{item: 0, list: "interfaces", entry: "Eth1/8"})
	out = mustEdit(t, out, err)
	if !strings.Contains(out, `- name: "Eth1/{1-7}"`) || !strings.Contains(out, `- name: "Eth1/8"`) {
		t.Errorf("last of the range:\n%s", out)
	}
}

func TestEnsureEntryAddsAnEntryForATemplatePort(t *testing.T) {
	tgt := target{item: 0, list: "interfaces", entry: "Eth1/20"}
	out, err := ensureEntry("f.yaml", editFixture, tgt)
	out = mustEdit(t, out, err)
	out, err = setKey("f.yaml", out, tgt, []string{"description"}, "by hand")
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, nil, []string{`      - name: "Eth1/20"`, `        description: "by hand"`})
}

func TestSetKeyInAOneLineEntry(t *testing.T) {
	out, err := setKey("f.yaml", editFixture, target{item: 0, list: "interfaces", entry: "mgmt0"}, []string{"description"}, "out of band")
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out,
		[]string{`      - { name: "mgmt0", description: "oob" }   # eine Zeile`},
		[]string{`      - { name: "mgmt0", description: "out of band" }   # eine Zeile`})
	out, err = setKey("f.yaml", editFixture, target{item: 0, list: "interfaces", entry: "mgmt0"}, []string{"mtu"}, 9000)
	out = mustEdit(t, out, err)
	if !strings.Contains(out, `mtu: 9000}   # eine Zeile`) && !strings.Contains(out, `mtu: 9000 }   # eine Zeile`) {
		t.Errorf("a key added to a one-line entry:\n%s", out)
	}
}

func TestShortFormInterfaces(t *testing.T) {
	// An address alone becomes a mapping that keeps the address.
	tgt := target{item: 1, list: "interfaces", entry: "Eth1/1"}
	out, err := ensureEntry("f.yaml", editFixture, tgt)
	out = mustEdit(t, out, err)
	out, err = setKey("f.yaml", out, tgt, []string{"description"}, "addr")
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, []string{`      Eth1/1: "10.0.0.1/24"`},
		[]string{"      Eth1/1:", `        description: "addr"`, `        ip: "10.0.0.1/24"`})
	// A range written as a key is split like one written as a name.
	tgt = target{item: 1, list: "interfaces", entry: "Eth1/4"}
	out, err = ensureEntry("f.yaml", editFixture, tgt)
	out = mustEdit(t, out, err)
	if !strings.Contains(out, "      Eth1/3:\n") || !strings.Contains(out, "      Eth1/4:\n") || strings.Contains(out, "{3-4}") {
		t.Errorf("range key split:\n%s", out)
	}
	// A port that is not listed gets a key.
	tgt = target{item: 1, list: "interfaces", entry: "Eth1/9"}
	out, err = ensureEntry("f.yaml", editFixture, tgt)
	out = mustEdit(t, out, err)
	out, err = setKey("f.yaml", out, tgt, []string{"mtu"}, 9000)
	out = mustEdit(t, out, err)
	if !strings.Contains(out, "      Eth1/9:\n        mtu: 9000\n") {
		t.Errorf("new key in the short form:\n%s", out)
	}
}

func TestRemoveEntry(t *testing.T) {
	out, err := removeEntry("f.yaml", editFixture, target{item: 0, list: "interfaces", entry: "mgmt0"})
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, []string{`      - { name: "mgmt0", description: "oob" }   # eine Zeile`}, nil)
	out, err = removeEntry("f.yaml", editFixture, target{item: 1, list: "interfaces", entry: "Eth1/2"})
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, []string{`      Eth1/2: { description: "uplink" }`}, nil)
}

func TestSingleObjectFile(t *testing.T) {
	text := "name: Frankfurt\nslug: fra1\nstatus: active # live\n"
	out, err := setKey("f.yaml", text, target{item: 0}, []string{"status"}, "planned")
	out = mustEdit(t, out, err)
	if out != "name: Frankfurt\nslug: fra1\nstatus: planned # live\n" {
		t.Errorf("got:\n%s", out)
	}
	out, err = setKey("f.yaml", text, target{item: 0}, []string{"description"}, "main site")
	out = mustEdit(t, out, err)
	if out != "name: Frankfurt\nslug: fra1\nstatus: active # live\ndescription: main site\n" {
		t.Errorf("got:\n%s", out)
	}
}

func TestApplyAddresses(t *testing.T) {
	base := `- name: "srv"
  interfaces:
    - name: "eth0"
      ip: "10.0.0.5/24"   # primär
      address_role: primary
    - name: "eth1"
`
	// A second address turns ip into ips and moves the primary mark onto
	// the address it belongs to.
	out, err := applyAddresses("f.yaml", base, target{item: 0, list: "interfaces", entry: "eth0"}, []addrOp{
		{op: "add", address: "2001:db8::5/64", entry: map[string]interface{}{"address": "2001:db8::5/64", "dns_name": "srv.example.com"}},
	})
	out = mustEdit(t, out, err)
	for _, want := range []string{"ips:", `address: "10.0.0.5/24"`, `address_role: "primary"`, `address: "2001:db8::5/64"`, `dns_name: "srv.example.com"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "      ip:") || strings.Contains(out, "\n      address_role: primary") {
		t.Errorf("ip and the interface's own primary mark must be gone:\n%s", out)
	}

	// The first address on an interface that had none: the short form.
	out, err = applyAddresses("f.yaml", base, target{item: 0, list: "interfaces", entry: "eth1"}, []addrOp{
		{op: "add", address: "10.0.1.5/24", entry: map[string]interface{}{"address": "10.0.1.5/24"}},
	})
	out = mustEdit(t, out, err)
	wantDiff(t, base, out, nil, []string{`      ip: "10.0.1.5/24"`})

	// A name on an address written in the short form.
	out, err = applyAddresses("f.yaml", base, target{item: 0, list: "interfaces", entry: "eth0"}, []addrOp{
		{op: "set", address: "10.0.0.5/24", fields: map[string]interface{}{"dns_name": "srv.example.com"}},
	})
	out = mustEdit(t, out, err)
	if !strings.Contains(out, "      ip:\n        address: \"10.0.0.5/24\"\n        dns_name: \"srv.example.com\"\n      address_role: primary\n") {
		t.Errorf("a field on a short-form address:\n%s", out)
	}

	// The only address removed.
	out, err = applyAddresses("f.yaml", base, target{item: 0, list: "interfaces", entry: "eth0"}, []addrOp{
		{op: "remove", address: "10.0.0.5/24"},
	})
	out = mustEdit(t, out, err)
	wantDiff(t, base, out, []string{`      ip: "10.0.0.5/24"   # primär`, "      address_role: primary"}, nil)

	// An address the entry does not write cannot be removed from it.
	if _, err := applyAddresses("f.yaml", base, target{item: 0, list: "interfaces", entry: "eth1"}, []addrOp{
		{op: "remove", address: "10.9.9.9/24"},
	}); err == nil {
		t.Errorf("removing an address that is not written must fail")
	}
}

func TestApplyNamesKeepsDefaultsOut(t *testing.T) {
	e := &edit{keys: []string{"tags"}, key: "tags", added: []string{"gpu"}}
	out, err := applyEdit("f.yaml", editFixture, 0, e, map[string]*yaml.Node{"tags": {}})
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, []string{`    tags: ["lab"] # eigene Tags`}, []string{`    tags: ["lab", "gpu"] # eigene Tags`})

	// A tag that comes from the defaults cannot be removed on one entry.
	e = &edit{keys: []string{"tags"}, key: "tags", removed: []string{"prod"}}
	if _, err := applyEdit("f.yaml", editFixture, 0, e, map[string]*yaml.Node{"tags": {}}); err == nil {
		t.Errorf("removing a tag of the defaults must fail with a reason")
	}

	// An entry without a list of its own gets one with only the new name.
	e = &edit{keys: []string{"tags"}, key: "tags", added: []string{"gpu"}}
	out, err = applyEdit("f.yaml", editFixture, 1, e, map[string]*yaml.Node{"tags": {}})
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, nil, []string{`    tags: ["gpu"]`})
}

func TestEmptyValueOverridesADefault(t *testing.T) {
	// status comes from the defaults; clearing it on one device must say so
	// on the device, because removing nothing would change nothing.
	e := &edit{keys: []string{"rack"}, key: "rack", value: nil}
	out, err := applyEdit("f.yaml", editFixture, 0, e, map[string]*yaml.Node{"rack": {}})
	out = mustEdit(t, out, err)
	wantDiff(t, editFixture, out, nil, []string{`    rack: ""`})
}
