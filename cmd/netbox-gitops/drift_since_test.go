// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"
	"time"
)

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for value, want := range map[string]time.Time{
		"":           {},
		"30":         now.AddDate(0, 0, -30),
		"30d":        now.AddDate(0, 0, -30),
		"2026-11-01": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
	} {
		if got, err := parseSince(value, now); err != nil || !got.Equal(want) {
			t.Errorf("--since %q = %v, %v; want %v", value, got, err, want)
		}
	}
	// A date without its dashes is not a number of days.
	for _, value := range []string{"20261101", "yesterday", "-3"} {
		if got, err := parseSince(value, now); err == nil {
			t.Errorf("--since %q = %v, want an error", value, got)
		}
	}
}
