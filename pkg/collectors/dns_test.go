// SPDX-License-Identifier: Apache-2.0

package collectors

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/discovery"
)

const recordsInput = `zones:
  - name: example.com
    records:
      - { name: web01, type: A, value: 10.0.0.5 }
      - { name: "@", type: AAAA, value: "2001:db8::1" }
      - { name: absolute.example.net., type: A, value: 10.0.0.6 }
      - { name: www, type: CNAME, value: web01 }
      - { name: "@", type: MX, value: "10 mail" }
  - name: 0.0.10.in-addr.arpa
    records:
      - { name: "5", type: PTR, value: web01.example.com. }
  - name: 8.b.d.0.1.0.0.2.ip6.arpa
    records:
      - { name: "1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0", type: ptr, value: Example.com. }
`

func TestDNSCollectorReadsRecords(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "zones.yml"), []byte(recordsInput), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "collectors.yaml")
	if err := os.WriteFile(cfgPath, []byte("sources:\n  - name: dns\n    type: dns\n    path: zones.yml\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The relative path is read against the configuration's directory, not
	// against wherever the test happens to run.
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	collector, err := New(cfg.Sources[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := collector.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}

	want := []discovery.DNSRecord{
		{Name: "web01.example.com", Type: "A", Address: "10.0.0.5", Zone: "example.com"},
		{Name: "example.com", Type: "AAAA", Address: "2001:db8::1", Zone: "example.com"},
		{Name: "absolute.example.net", Type: "A", Address: "10.0.0.6", Zone: "example.com"},
		{Name: "web01.example.com", Type: "PTR", Address: "10.0.0.5", Zone: "0.0.10.in-addr.arpa"},
		{Name: "example.com", Type: "PTR", Address: "2001:db8::1", Zone: "8.b.d.0.1.0.0.2.ip6.arpa"},
	}
	if len(snap.DNSRecords) != len(want) {
		t.Fatalf("got %d records, want %d: %+v", len(snap.DNSRecords), len(want), snap.DNSRecords)
	}
	for i := range want {
		if snap.DNSRecords[i] != want[i] {
			t.Errorf("record %d = %+v, want %+v", i, snap.DNSRecords[i], want[i])
		}
	}
	if snap.Source != "dns" {
		t.Errorf("source = %q", snap.Source)
	}
}

func TestDNSCollectorRejectsBadRecords(t *testing.T) {
	cases := map[string]string{
		"not an address":      "{ name: web01, type: A, value: web02 }",
		"IPv6 in A":           `{ name: web01, type: A, value: "2001:db8::1" }`,
		"IPv4 in AAAA":        "{ name: web01, type: AAAA, value: 10.0.0.1 }",
		"short reverse":       "{ name: 0.0.10.in-addr.arpa., type: PTR, value: web01.example.com. }",
		"classless PTR":       "{ name: 5.0/26.0.0.10.in-addr.arpa., type: PTR, value: web01.example.com. }",
		"relative PTR target": "{ name: 5.0.0.10.in-addr.arpa., type: PTR, value: web01.example.com }",
		"forward PTR name":    "{ name: web01, type: PTR, value: web01.example.com. }",
	}
	for name, record := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "zones.yml")
			body := "zones:\n  - name: example.com\n    records:\n      - " + record + "\n"
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			collector, err := New(Source{Name: "dns", Type: TypeDNS, Path: path}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := collector.Collect(context.Background()); err == nil {
				t.Error("want an error naming the record")
			} else if !strings.Contains(err.Error(), "zone \"example.com\"") {
				t.Errorf("error %q does not name the zone", err)
			}
		})
	}
}

func TestDNSSourceValidation(t *testing.T) {
	cases := map[string]struct {
		body string
		want string // substring of the error; empty means valid
	}{
		"valid":          {"type: dns\n    path: zones.yml", ""},
		"no path":        {"type: dns", "path is required"},
		"unknown format": {"type: dns\n    path: zones.yml\n    format: tinydns", `unknown format "tinydns"`},
		"api keys":       {"type: dns\n    path: zones.yml\n    url: https://x\n    token_env: T", "url does not apply"},
		"path on proxmox": {"type: proxmox\n    url: https://pve\n    token_env: T\n    path: zones.yml",
			"path does not apply"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := LoadConfig(writeConfig(t, "sources:\n  - name: s\n    "+tc.body+"\n"))
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("want valid, got %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("want an error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestDNSSourcePathFromEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DNS_SOURCE_FILE", filepath.Join(dir, "checkout", "zones.yml"))
	cfg, err := LoadConfig(writeConfig(t, "sources:\n  - name: dns\n    type: dns\n    path: ${DNS_SOURCE_FILE}\n"))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := cfg.Sources[0].Path; got != filepath.Join(dir, "checkout", "zones.yml") {
		t.Errorf("path = %q, want the variable's value", got)
	}

	t.Setenv("DNS_SOURCE_FILE", "")
	// An unset variable must not stop the configuration from loading: `scan`
	// and a collect of another source read the same file and never open
	// this one. The source itself refuses to be built, naming the variable.
	cfg, err = LoadConfig(writeConfig(t, "sources:\n  - name: dns\n    type: dns\n    path: $DNS_SOURCE_FILE\n"))
	if err != nil {
		t.Fatalf("LoadConfig with the variable unset: %v", err)
	}
	_, err = New(cfg.Sources[0], nil)
	if err == nil || !strings.Contains(err.Error(), "DNS_SOURCE_FILE") {
		t.Errorf("want an error naming the unset variable, got %v", err)
	}
}

// The bind_zones format is an Ansible variables file of another project: the
// host names are relative to their zone, an address is one value or a list,
// and everything else in the file is not ours to read.
func TestDNSCollectorReadsBindZones(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dns.yml")
	body := `---
bind_listen_ipv4: ["any"]
some_other_role:
  hosts: "not a list of hosts"
bind_zones:
  - name: example.com
    primaries: [10.0.0.2]
    networks: ["10.0"]
    name_servers: [ns1.example.com.]
    hosts:
      # Web
      - name: web01
        ip: 10.0.0.5
      - name: registry
        ip: [10.0.0.6, 10.0.0.7]
        ipv6: "2001:db8::6"
        aliases: ['*.registry']
      - name: '@'
        ip: 10.0.0.8
      # A name with a dot in it is still relative to the zone.
      - name: mgmt.lab
        ip: 10.0.0.9
      - name: '*.apps.lab'
        ip: 10.0.0.10
      - name: alias-only
        aliases: [www]
  - name: lab.example.org
    hosts:
      - { name: db01, ip: 10.0.1.5 }
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	collector, err := New(Source{Name: "dns", Type: TypeDNS, Path: path, Format: DNSFormatBindZones}, nil)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := collector.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	want := []discovery.DNSRecord{
		{Name: "web01.example.com", Type: "A", Address: "10.0.0.5", Zone: "example.com"},
		{Name: "registry.example.com", Type: "A", Address: "10.0.0.6", Zone: "example.com"},
		{Name: "registry.example.com", Type: "A", Address: "10.0.0.7", Zone: "example.com"},
		{Name: "registry.example.com", Type: "AAAA", Address: "2001:db8::6", Zone: "example.com"},
		{Name: "example.com", Type: "A", Address: "10.0.0.8", Zone: "example.com"},
		{Name: "mgmt.lab.example.com", Type: "A", Address: "10.0.0.9", Zone: "example.com"},
		{Name: "*.apps.lab.example.com", Type: "A", Address: "10.0.0.10", Zone: "example.com"},
		{Name: "db01.lab.example.org", Type: "A", Address: "10.0.1.5", Zone: "lab.example.org"},
	}
	if !reflect.DeepEqual(snap.DNSRecords, want) {
		t.Errorf("records =\n%+v\nwant\n%+v", snap.DNSRecords, want)
	}
}

func TestDNSCollectorRejectsBadBindZones(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"another file":   {"bind_listen_ipv4: [any]\n", "no bind_zones key"},
		"records format": {"zones:\n  - name: example.com\n", "no bind_zones key"},
		"unnamed zone":   {"bind_zones:\n  - hosts: []\n", "name is required"},
		"unnamed host":   {"bind_zones:\n  - name: example.com\n    hosts:\n      - ip: 10.0.0.5\n", "hosts entry 1"},
		"not an address": {"bind_zones:\n  - name: example.com\n    hosts:\n      - { name: web01, ip: \"{{ web_ip }}\" }\n", "is not an IP address"},
		"nested address": {"bind_zones:\n  - name: example.com\n    hosts:\n      - { name: web01, ip: [[10.0.0.5]] }\n", "nested value"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "dns.yml")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			collector, err := New(Source{Name: "dns", Type: TypeDNS, Path: path, Format: DNSFormatBindZones}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := collector.Collect(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want an error containing %q, got %v", tc.want, err)
			}
		})
	}
}
