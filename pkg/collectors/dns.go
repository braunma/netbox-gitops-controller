// SPDX-License-Identifier: Apache-2.0

package collectors

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/discovery"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// TypeDNS is the source type that reads DNS records from a file — the zone
// data an Ansible repository keeps for its BIND servers, for instance — and
// reports the names it gives to addresses.
const TypeDNS = "dns"

func init() { Register(TypeDNS, newDNSCollector) }

// DNSFormatRecords is the format of a plain record list. It is the default.
const DNSFormatRecords = "records"

// dnsFormats maps a source's `format:` to the parser for it. A new layout of
// zone data — another Ansible role's group_vars — is one entry here.
var dnsFormats = map[string]func(data []byte) ([]dnsInputRecord, error){
	DNSFormatRecords: parseRecordsFormat,
}

// DNSFormats returns the formats a dns source understands, sorted.
func DNSFormats() []string {
	names := make([]string, 0, len(dnsFormats))
	for name := range dnsFormats {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// DNSCollector reads a file of DNS records. Like every collector it is
// read-only: it opens one file and reports what is in it.
type DNSCollector struct {
	source Source
	logger *utils.Logger
	parse  func([]byte) ([]dnsInputRecord, error)
}

func newDNSCollector(src Source, logger *utils.Logger) (Collector, error) {
	if src.Path == "" {
		return nil, fmt.Errorf("source %q: path is required", src.Name)
	}
	parse, ok := dnsFormats[src.DNSFormat()]
	if !ok {
		return nil, fmt.Errorf("source %q: unknown format %q (known formats: %v)", src.Name, src.Format, DNSFormats())
	}
	return &DNSCollector{source: src, logger: logger, parse: parse}, nil
}

// Name implements Collector.
func (c *DNSCollector) Name() string { return c.source.Name }

// Collect implements Collector.
func (c *DNSCollector) Collect(_ context.Context) (*discovery.Snapshot, error) {
	data, err := os.ReadFile(c.source.Path) // #nosec G304 -- the path is operator-supplied configuration
	if err != nil {
		return nil, fmt.Errorf("source %q: %w", c.source.Name, err)
	}
	input, err := c.parse(data)
	if err != nil {
		return nil, fmt.Errorf("source %q: %s: %w", c.source.Name, c.source.Path, err)
	}

	snap := &discovery.Snapshot{Source: c.source.Name, CollectedAt: time.Now().UTC()}
	ignored := 0
	for _, in := range input {
		rec, ok, err := in.normalize()
		if err != nil {
			return nil, fmt.Errorf("source %q: %s: %w", c.source.Name, c.source.Path, err)
		}
		if !ok {
			ignored++
			continue
		}
		snap.DNSRecords = append(snap.DNSRecords, rec)
	}
	if c.logger != nil {
		c.logger.Info("Read %d address record(s) from %s (%d record(s) of other types ignored)",
			len(snap.DNSRecords), c.source.Path, ignored)
	}
	return snap, nil
}

// dnsInputRecord is a record as a format parser hands it over: an owner name
// and a value as they were written, relative to their zone or not.
type dnsInputRecord struct {
	Zone  string
	Name  string
	Type  string
	Value string
}

// normalize turns one input record into a DNSRecord. It returns false for a
// type that does not tie a name to an address, and an error for a record
// that should and cannot be read.
func (in dnsInputRecord) normalize() (discovery.DNSRecord, bool, error) {
	where := fmt.Sprintf("zone %q, record %q %s %q", in.Zone, in.Name, in.Type, in.Value)
	recordType := strings.ToUpper(strings.TrimSpace(in.Type))
	owner := qualify(in.Name, in.Zone)

	switch recordType {
	case discovery.DNSTypeA, discovery.DNSTypeAAAA:
		addr, err := netip.ParseAddr(strings.TrimSpace(in.Value))
		if err != nil {
			return discovery.DNSRecord{}, false, fmt.Errorf("%s: %q is not an IP address", where, in.Value)
		}
		if (recordType == discovery.DNSTypeA) != addr.Is4() {
			return discovery.DNSRecord{}, false, fmt.Errorf("%s: an %s record cannot hold %s", where, recordType, addr)
		}
		return discovery.DNSRecord{Name: owner, Type: recordType, Address: addr.String(), Zone: in.Zone}, true, nil

	case discovery.DNSTypePTR:
		addr, err := reverseAddress(owner)
		if err != nil {
			return discovery.DNSRecord{}, false, fmt.Errorf("%s: %w", where, err)
		}
		return discovery.DNSRecord{Name: qualify(in.Value, in.Zone), Type: recordType, Address: addr.String(), Zone: in.Zone}, true, nil
	}
	return discovery.DNSRecord{}, false, nil
}

// qualify resolves a name the way a zone file does: a name ending in a dot is
// absolute, "@" is the zone itself, anything else is relative to the zone.
// The result is lower case and has no trailing dot, which is how NetBox's
// dns_name spells a name.
func qualify(name, zone string) string {
	name = strings.TrimSpace(name)
	zone = strings.TrimSuffix(strings.TrimSpace(zone), ".")
	switch {
	case name == "" || name == "@":
		name = zone
	case strings.HasSuffix(name, "."):
		name = strings.TrimSuffix(name, ".")
	case zone != "":
		name = name + "." + zone
	}
	return strings.ToLower(name)
}

// reverseAddress decodes the owner name of a PTR record into the address it
// stands for: "5.0.0.10.in-addr.arpa" is 10.0.0.5, and the 32 nibbles before
// ".ip6.arpa" spell an IPv6 address backwards. Classless (RFC 2317) owner
// names such as "5.0/26.0.0.10.in-addr.arpa" are refused: the label that
// carries the delegation is not an octet.
func reverseAddress(owner string) (netip.Addr, error) {
	switch {
	case strings.HasSuffix(owner, ".in-addr.arpa"):
		labels := strings.Split(strings.TrimSuffix(owner, ".in-addr.arpa"), ".")
		if len(labels) != 4 {
			return netip.Addr{}, fmt.Errorf("reverse name %q does not spell a whole IPv4 address", owner)
		}
		var octets [4]byte
		for i, label := range labels {
			n, err := strconv.ParseUint(label, 10, 8)
			if err != nil {
				return netip.Addr{}, fmt.Errorf("reverse name %q: label %q is not an octet", owner, label)
			}
			octets[3-i] = byte(n)
		}
		return netip.AddrFrom4(octets), nil

	case strings.HasSuffix(owner, ".ip6.arpa"):
		labels := strings.Split(strings.TrimSuffix(owner, ".ip6.arpa"), ".")
		if len(labels) != 32 {
			return netip.Addr{}, fmt.Errorf("reverse name %q does not spell a whole IPv6 address", owner)
		}
		var bytes [16]byte
		for i, label := range labels {
			n, err := strconv.ParseUint(label, 16, 4)
			if err != nil || len(label) != 1 {
				return netip.Addr{}, fmt.Errorf("reverse name %q: label %q is not a nibble", owner, label)
			}
			pos := 31 - i
			if pos%2 == 0 {
				bytes[pos/2] |= byte(n) << 4
			} else {
				bytes[pos/2] |= byte(n)
			}
		}
		return netip.AddrFrom16(bytes), nil
	}
	return netip.Addr{}, fmt.Errorf("%q is not a reverse name under in-addr.arpa or ip6.arpa", owner)
}

// recordsFile is the "records" format: zones, each with a list of records
// written the way a zone file writes them.
//
//	zones:
//	  - name: example.com
//	    records:
//	      - { name: web01, type: A, value: 10.0.0.5 }
//	  - name: 0.0.10.in-addr.arpa
//	    records:
//	      - { name: "5", type: PTR, value: web01.example.com. }
type recordsFile struct {
	Zones []struct {
		Name    string `yaml:"name"`
		Records []struct {
			Name  string `yaml:"name"`
			Type  string `yaml:"type"`
			Value string `yaml:"value"`
			TTL   int    `yaml:"ttl"`
		} `yaml:"records"`
	} `yaml:"zones"`
}

func parseRecordsFormat(data []byte) ([]dnsInputRecord, error) {
	var file recordsFile
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil {
		return nil, err
	}

	var out []dnsInputRecord
	for i, zone := range file.Zones {
		if strings.TrimSpace(zone.Name) == "" {
			return nil, fmt.Errorf("zone %d: name is required", i+1)
		}
		for _, r := range zone.Records {
			out = append(out, dnsInputRecord{Zone: zone.Name, Name: r.Name, Type: r.Type, Value: r.Value})
		}
	}
	return out, nil
}
