// SPDX-License-Identifier: Apache-2.0

package models

import (
	"strings"
	"testing"
)

func TestRackPowerValidate(t *testing.T) {
	full := func(change func(*RackPower)) *Rack {
		p := &RackPower{Panel: "berlin", Feeds: []string{"A", "B"}, Voltage: 230, Watts: 15000}
		change(p)
		return &Rack{Name: "r01", SiteSlug: "berlin", Power: p}
	}
	cases := []struct {
		name   string
		change func(*RackPower)
		want   string
	}{
		{"complete", func(*RackPower) {}, ""},
		{"amperage instead of watts", func(p *RackPower) { p.Watts, p.Amperage = 0, 32 }, ""},
		{"three phases", func(p *RackPower) { p.Phase = PhaseThree }, ""},
		{"no panel", func(p *RackPower) { p.Panel = "" }, "panel is required"},
		{"no feeds", func(p *RackPower) { p.Feeds = nil }, "feeds is required"},
		{"feed twice", func(p *RackPower) { p.Feeds = []string{"A", "A"} }, `names "A" twice`},
		{"no voltage", func(p *RackPower) { p.Voltage = 0 }, "voltage must be"},
		{"no capacity", func(p *RackPower) { p.Watts = 0 }, "set watts"},
		{"both capacities", func(p *RackPower) { p.Amperage = 32 }, "watts or amperage, not both"},
		{"unknown phase", func(p *RackPower) { p.Phase = "two-phase" }, "phase"},
		{"derated, dc", func(p *RackPower) { p.MaxUtilization, p.Supply = 80, "dc" }, ""},
		{"unknown supply", func(p *RackPower) { p.Supply = "battery" }, "supply"},
		{"three-phase dc", func(p *RackPower) { p.Supply, p.Phase = "dc", PhaseThree }, "single-phase"},
		{"utilisation over 100", func(p *RackPower) { p.MaxUtilization = 120 }, "max_utilization"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := full(tc.change).Validate()
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("Validate() = %v, want no error", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("Validate() = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestFeedAmperage(t *testing.T) {
	cases := []struct {
		power           RackPower
		amperage, watts int
	}{
		{RackPower{Voltage: 230, Watts: 15000}, 65, 14950},
		{RackPower{Voltage: 400, Phase: PhaseThree, Watts: 22000}, 32, 22170},
		{RackPower{Voltage: 230, Amperage: 16}, 16, 3680},
		{RackPower{Voltage: 230, Watts: 50}, 1, 230},
		// Derated: a 32 A breaker at 80 % delivers 5888 W, and 15000 W
		// at 80 % takes an 82 A circuit, which NetBox shows as 15088 W.
		{RackPower{Voltage: 230, Amperage: 32, MaxUtilization: 80}, 32, 5888},
		{RackPower{Voltage: 230, Watts: 15000, MaxUtilization: 80}, 82, 15088},
	}
	for _, tc := range cases {
		if got := tc.power.FeedAmperage(); got != tc.amperage {
			t.Errorf("%+v: FeedAmperage() = %d, want %d", tc.power, got, tc.amperage)
		}
		if got := tc.power.FeedWatts(); got != tc.watts {
			t.Errorf("%+v: FeedWatts() = %d, want %d", tc.power, got, tc.watts)
		}
	}
}

func TestDeviceFeedsValidate(t *testing.T) {
	d := &DeviceConfig{Name: "srv-01", SiteSlug: "berlin", DeviceTypeSlug: "r740", RoleSlug: "server",
		RackSlug: "r01", Power: &PowerDraw{Feeds: []string{"A", "B"}}}
	if err := d.Validate(); err != nil {
		t.Errorf("feeds alone: Validate() = %v", err)
	}
	d.RackSlug = ""
	if err := d.Validate(); err == nil || !strings.Contains(err.Error(), "has no rack") {
		t.Errorf("feeds without a rack: Validate() = %v", err)
	}
}

// Only a draw makes the YAML the owner of the power ports' draw; feeds alone
// leave it to the template and to `scan`.
func TestDeclaresDraw(t *testing.T) {
	cases := []struct {
		power *PowerDraw
		want  bool
	}{
		{nil, false},
		{&PowerDraw{Feeds: []string{"A", "B"}}, false},
		{&PowerDraw{MaximumDraw: 750}, true},
		{&PowerDraw{AllocatedDraw: 400, Feeds: []string{"A"}}, true},
	}
	for _, tc := range cases {
		if got := tc.power.DeclaresDraw(); got != tc.want {
			t.Errorf("%+v: DeclaresDraw() = %v, want %v", tc.power, got, tc.want)
		}
	}
}
