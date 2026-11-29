// SPDX-License-Identifier: Apache-2.0

package discovery

import "testing"

func TestGPUSummary(t *testing.T) {
	cases := []struct {
		name string
		gpus []GPU
		want string
	}{
		{"none", nil, ""},
		{"memory not reported", []GPU{{Model: "Tesla T4"}, {Model: "Tesla T4"}, {Model: "Tesla T4"}}, "3× Tesla T4"},
		{"memory reported", []GPU{{Model: "NVIDIA A100", MemoryGB: 80}}, "1× NVIDIA A100 (80 GB)"},
		{
			"mixed, in the order reported",
			[]GPU{{Model: "NVIDIA H100"}, {Model: "NVIDIA A30"}, {Model: "NVIDIA H100"}, {Model: "NVIDIA A30"}},
			"2× NVIDIA H100, 2× NVIDIA A30",
		},
	}
	for _, c := range cases {
		if got := GPUSummary(c.gpus); got != c.want {
			t.Errorf("%s: GPUSummary = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestPortDraw(t *testing.T) {
	cases := []struct {
		name          string
		hw            HardwareFacts
		wantMax, want int
	}{
		{"nothing reported", HardwareFacts{}, 0, 0},
		{"1+1: each port carries the whole server, rounded up to 10 W",
			HardwareFacts{PSUCount: 2, PSUCapacityWatts: 1400, PowerPeakWatts: 655}, 1400, 660},
		{"3+3: each port carries a third",
			HardwareFacts{PSUCount: 6, PSUCapacityWatts: 2800, PowerPeakWatts: 7001}, 2800, 2340},
		{"one PSU", HardwareFacts{PSUCount: 1, PSUCapacityWatts: 750, PowerPeakWatts: 300}, 750, 300},
		{"no peak: the current draw stands in",
			HardwareFacts{PSUCount: 2, PSUCapacityWatts: 1100, PowerConsumedWatts: 412}, 1100, 420},
		{"2+1: no value is right for both feeds, so none is derived",
			HardwareFacts{PSUCount: 3, PSUCapacityWatts: 1400, PowerPeakWatts: 900}, 1400, 0},
		{"no PSU data: allocated only", HardwareFacts{PowerPeakWatts: 500}, 0, 500},
		{"never above the rating",
			HardwareFacts{PSUCount: 2, PSUCapacityWatts: 750, PowerPeakWatts: 900}, 750, 750},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotMax, got := tc.hw.PortDraw()
			if gotMax != tc.wantMax || got != tc.want {
				t.Errorf("PortDraw() = %d, %d; want %d, %d", gotMax, got, tc.wantMax, tc.want)
			}
		})
	}
}
