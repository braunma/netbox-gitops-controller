// SPDX-License-Identifier: Apache-2.0

package client

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// ChangelogCoreVersion is the release that moved the change log from
// /api/extras/object-changes/ to /api/core/object-changes/.
var ChangelogCoreVersion = NetBoxVersion{Major: 4, Minor: 1}

// ObjectChange is one entry of NetBox's change log: who changed which object,
// when, and what the object looked like before and after.
//
// Pre and Post are the object as NetBox serialises it for the log, which is
// not the REST form: a relation is the bare ID of what it points at, a choice
// is its plain value, tags are a list of tag names. Both sides of one entry
// are in the same form, so comparing them shows exactly the fields that
// change touched.
type ObjectChange struct {
	ID   int
	Time time.Time
	// User is the account name. It is kept by NetBox even after the account
	// is deleted.
	User string
	// Action is "create", "update" or "delete".
	Action string
	// ObjectType is the changed object's type as "app.model", e.g.
	// "dcim.interface".
	ObjectType string
	ObjectID   int
	// Repr is how NetBox named the object at the time.
	Repr string
	// Endpoint is where the object is listed ("dcim/interfaces"), read from
	// its URL; empty once the object is gone.
	Endpoint string
	Pre      map[string]interface{}
	Post     map[string]interface{}
}

// SetReadOnly makes the client refuse every request that is not a read. A
// dry run also sends no writes, but it answers them as if they had happened;
// a read-only client fails instead, so a code path that tries to write is a
// loud error rather than a silent no-op.
func (c *NetBoxClient) SetReadOnly() { c.readOnly = true }

func (c *NetBoxClient) changelogPath() string {
	if c.version.Major != 0 && !c.version.AtLeast(ChangelogCoreVersion) {
		return "/api/extras/object-changes/"
	}
	return "/api/core/object-changes/"
}

// ObjectChanges lists change log entries, oldest first. filters are NetBox's
// own (user, user__n, time_after, time_before, changed_object_type,
// changed_object_id, ...). An entry that cannot be read is an error: a
// change log with holes would make a change look like it never happened.
func (c *NetBoxClient) ObjectChanges(filters map[string]interface{}) ([]ObjectChange, error) {
	raw, err := c.List(c.changelogPath(), filters)
	if err != nil {
		return nil, fmt.Errorf("reading the change log: %w", err)
	}
	seen := make(map[int]bool, len(raw))
	out := make([]ObjectChange, 0, len(raw))
	for _, o := range raw {
		ch, err := decodeObjectChange(o)
		if err != nil {
			return nil, err
		}
		// A page boundary can repeat an entry when the log grows while it
		// is being read.
		if seen[ch.ID] {
			continue
		}
		seen[ch.ID] = true
		out = append(out, ch)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func decodeObjectChange(o Object) (ObjectChange, error) {
	ch := ObjectChange{ID: utils.GetIDFromObject(o["id"])}
	if ch.ID == 0 {
		return ch, fmt.Errorf("reading the change log: an entry has no id")
	}
	raw, _ := o["time"].(string)
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return ch, fmt.Errorf("reading the change log: entry %d has no readable time (%q)", ch.ID, raw)
	}
	ch.Time = t
	ch.User, _ = o["user_name"].(string)
	if ch.User == "" {
		if u, ok := o["user"].(map[string]interface{}); ok {
			ch.User, _ = u["username"].(string)
		}
	}
	switch a := o["action"].(type) {
	case string:
		ch.Action = a
	case map[string]interface{}:
		ch.Action, _ = a["value"].(string)
	}
	if ch.Action != "create" && ch.Action != "update" && ch.Action != "delete" {
		return ch, fmt.Errorf("reading the change log: entry %d has the unknown action %q", ch.ID, ch.Action)
	}
	ch.ObjectType, _ = o["changed_object_type"].(string)
	ch.ObjectID = utils.GetIDFromObject(o["changed_object_id"])
	ch.Repr, _ = o["object_repr"].(string)
	if obj, ok := o["changed_object"].(map[string]interface{}); ok {
		url, _ := obj["url"].(string)
		ch.Endpoint = endpointOfURL(url)
	}
	ch.Pre, _ = o["prechange_data"].(map[string]interface{})
	ch.Post, _ = o["postchange_data"].(map[string]interface{})
	// NetBox writes "no data" as null or as an empty mapping, depending on
	// the version: a delete's postchange_data is {} from 4.6 on.
	if len(ch.Pre) == 0 {
		ch.Pre = nil
	}
	if len(ch.Post) == 0 {
		ch.Post = nil
	}
	return ch, nil
}

// endpointOfURL returns "app/endpoint" from an object's API URL
// (".../api/dcim/interfaces/12/"), or "" when it is not one.
func endpointOfURL(url string) string {
	_, rest, ok := strings.Cut(url, "/api/")
	if !ok {
		return ""
	}
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "/" + parts[1]
}
