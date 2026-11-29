// SPDX-License-Identifier: Apache-2.0

package discovery

import (
	"fmt"
	"sort"
	"strings"
)

// StorageSummary groups drives by whole-GB capacity, e.g. "2x745GB,
// 16x14306GB". Every source that reports drives renders them through this, so
// a device documented by any of them reads the same in NetBox.
func StorageSummary(capacitiesGB []int) string {
	groups := make(map[int]int, len(capacitiesGB))
	for _, c := range capacitiesGB {
		groups[c]++
	}
	capacities := make([]int, 0, len(groups))
	for c := range groups {
		capacities = append(capacities, c)
	}
	sort.Ints(capacities)

	parts := make([]string, 0, len(capacities))
	for _, c := range capacities {
		parts = append(parts, fmt.Sprintf("%dx%dGB", groups[c], c))
	}
	return strings.Join(parts, ", ")
}

// GPU is one graphics card or accelerator as a controller reports it.
type GPU struct {
	Model    string
	MemoryGB int
}

// GPUSummary groups cards by model and memory in the order they were
// reported, e.g. "4× NVIDIA A100 (80 GB)" or "2× NVIDIA H100, 2× NVIDIA A30".
// The memory is left out where the controller did not report it.
func GPUSummary(gpus []GPU) string {
	counts := make(map[GPU]int, len(gpus))
	var order []GPU
	for _, g := range gpus {
		if counts[g] == 0 {
			order = append(order, g)
		}
		counts[g]++
	}

	parts := make([]string, 0, len(order))
	for _, g := range order {
		entry := fmt.Sprintf("%d× %s", counts[g], g.Model)
		if g.MemoryGB > 0 {
			entry += fmt.Sprintf(" (%d GB)", g.MemoryGB)
		}
		parts = append(parts, entry)
	}
	return strings.Join(parts, ", ")
}

// PortDraw derives the draw of one power port (one PSU) from what the
// controller reported, in watts, for NetBox's maximum_draw and allocated_draw.
// A value it cannot derive is 0.
//
//   - maximum is the rating of one supply: the most that port can ever draw.
//   - allocated is the highest draw the controller recorded, split over the
//     supplies of one feed and rounded up to 10 W. The supplies are assumed
//     to be split evenly over two feeds (N+N, the usual Dell layout): with two
//     PSUs each port carries the whole server, with six each carries a third.
//     That is the load each feed must be able to take when the other fails.
//
// An odd number of supplies above one (2+1, 3+2) does not split evenly, and
// every port gets the same value, so no single value is right for both
// feeds: allocated is then 0 and the caller says so.
//
// Without a recorded peak the current draw stands in for it. The allocated
// draw never exceeds the maximum, which NetBox would refuse.
func (h HardwareFacts) PortDraw() (maximum, allocated int) {
	maximum = h.PSUCapacityWatts

	load := h.PowerPeakWatts
	if load == 0 {
		load = h.PowerConsumedWatts
	}
	if load > 0 && !(h.PSUCount > 2 && h.PSUCount%2 == 1) {
		perFeed := h.PSUCount / 2
		if perFeed < 1 {
			perFeed = 1
		}
		share := (load + perFeed - 1) / perFeed
		allocated = (share + 9) / 10 * 10
	}
	if maximum > 0 && allocated > maximum {
		allocated = maximum
	}
	return maximum, allocated
}
