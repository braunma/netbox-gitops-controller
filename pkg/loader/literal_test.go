// SPDX-License-Identifier: Apache-2.0

package loader

import (
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// TestUnquotedNumberKeepsItsDigits covers `color: 009688`: decoded through a
// generic map it became 9688 and the role was sent with a blank colour. A
// string field keeps the text as written; a number field still gets the number.
func TestUnquotedNumberKeepsItsDigits(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "roles", "roles.yaml", `
- name: Storage Switch
  slug: storage-switch
  color: 009688
- name: Black
  slug: black
  color: 000000
- name: Plain
  slug: plain
  color: 795548
`)
	roles, err := NewDataLoader(dir, utils.NewLogger(false)).LoadRoles("roles")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"009688", "000000", "795548"}
	for i, r := range roles {
		if r.Color != want[i] {
			t.Errorf("role %s: colour %q, want %q", r.Name, r.Color, want[i])
		}
	}

}

// TestBadColourFailsTheLoad: a colour the sync cannot send is an error when
// the file loads (yamlcheck, validate, dry run), not a 400 at apply time.
func TestBadColourFailsTheLoad(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "roles", "roles.yaml", `
- name: Odd
  slug: odd
  color: 12345
`)
	_, err := NewDataLoader(dir, utils.NewLogger(false)).LoadRoles("roles")
	if err == nil || !strings.Contains(err.Error(), `color "12345"`) {
		t.Fatalf("want a colour error, got %v", err)
	}
}
