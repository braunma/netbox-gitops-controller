// SPDX-License-Identifier: Apache-2.0

package client

import "sync"

// ChangeAction classifies what a sync run did (or, in dry-run, would do) to
// a single object.
type ChangeAction string

const (
	ActionCreate    ChangeAction = "create"
	ActionUpdate    ChangeAction = "update"
	ActionDelete    ChangeAction = "delete"
	ActionUnchanged ChangeAction = "unchanged"
	// ActionKeep is a managed, undeclared object a prune did not delete
	// (D13): nobody decided in a merge request that it goes.
	ActionKeep ChangeAction = "keep"
)

// ChangeRecord describes a single planned or applied change.
type ChangeRecord struct {
	Action   ChangeAction `json:"action"`
	App      string       `json:"app"`
	Endpoint string       `json:"endpoint"`
	// Object is a human-readable identifier, e.g. "slug=berlin-dc" or "id=42".
	Object string `json:"object,omitempty"`
	// Fields holds the full payload for creates and only the changed fields
	// for updates.
	Fields map[string]interface{} `json:"fields,omitempty"`

	// Key and Reason are, for a kept object (ActionKeep), its key and why.
	Key    string `json:"key,omitempty"`
	Reason string `json:"reason,omitempty"`
	// ID is the object's ID in NetBox; 0 for one that does not exist yet.
	ID int `json:"id,omitempty"`

	// The rest says which object the record is about, for a reader that
	// has to find it again (the drift detector). None of it is part of the
	// plan's output.

	// Lookup is the identity the object was looked up under.
	Lookup map[string]interface{} `json:"-"`
	// Before holds, for an update, what NetBox has now in each of Fields.
	Before map[string]interface{} `json:"-"`
	// Subject is the declared object the change was made for: the model the
	// loader read, a device for its interfaces and addresses. Nil when the
	// change belongs to no single one (a cable between two devices).
	Subject interface{} `json:"-"`
}

// ChangeSummary holds per-action counts for a sync run.
type ChangeSummary struct {
	Create    int `json:"create"`
	Update    int `json:"update"`
	Delete    int `json:"delete"`
	Unchanged int `json:"unchanged"`
	// Keep counts the undeclared managed objects a prune kept (D13).
	Keep int `json:"keep"`
}

// HasChanges reports whether the run produced (or, in dry-run, would
// produce) any mutation, or kept an undeclared object (NetBox differs either
// way). --detailed-exitcode exits 2 on it, and says so in its help and in
// CONFIGURATION.md: a drift monitor flags a kept object until it is listed in
// deletions.yaml or declared again.
func (s ChangeSummary) HasChanges() bool {
	return s.Create > 0 || s.Update > 0 || s.Delete > 0 || s.Keep > 0
}

// ChangeRecorder collects the changes a client makes during a sync run so
// the CLI can print a plan summary and emit machine-readable output. Dry-run
// mode records the same entries without touching NetBox, which makes the
// records a plan of pending changes.
type ChangeRecorder struct {
	mu      sync.Mutex
	records []ChangeRecord
	subject interface{}
}

// SetSubject names the declared object the records that follow are made
// for, until it is set again; nil ends it. It returns what was set before,
// so a nested step can put it back.
func (r *ChangeRecorder) SetSubject(subject interface{}) (previous interface{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	previous, r.subject = r.subject, subject
	return previous
}

// NewChangeRecorder creates an empty recorder.
func NewChangeRecorder() *ChangeRecorder {
	return &ChangeRecorder{}
}

// Record appends a change record.
func (r *ChangeRecorder) Record(rec ChangeRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec.Subject == nil {
		rec.Subject = r.subject
	}
	r.records = append(r.records, rec)
}

// Records returns a copy of all collected records, including unchanged
// objects.
func (r *ChangeRecorder) Records() []ChangeRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]ChangeRecord, len(r.records))
	copy(out, r.records)
	return out
}

// Changes returns only the records that mutate NetBox (everything except
// unchanged objects and what a prune kept). The result is never nil so it
// serializes to a JSON array. Plan, what --output json lists, adds what a
// prune kept.
func (r *ChangeRecorder) Changes() []ChangeRecord { return r.list(false) }
func (r *ChangeRecorder) Plan() []ChangeRecord    { return r.list(true) }

func (r *ChangeRecorder) list(kept bool) []ChangeRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]ChangeRecord, 0, len(r.records))
	for _, rec := range r.records {
		if rec.Action != ActionUnchanged && (kept || rec.Action != ActionKeep) {
			out = append(out, rec)
		}
	}
	return out
}

// Summary aggregates the records into per-action counts.
func (r *ChangeRecorder) Summary() ChangeSummary {
	r.mu.Lock()
	defer r.mu.Unlock()
	var s ChangeSummary
	for _, rec := range r.records {
		switch rec.Action {
		case ActionCreate:
			s.Create++
		case ActionUpdate:
			s.Update++
		case ActionDelete:
			s.Delete++
		case ActionUnchanged:
			s.Unchanged++
		case ActionKeep:
			s.Keep++
		}
	}
	return s
}

// objectLabel derives a human-readable identifier from a payload for
// changes recorded outside Apply (which has a lookup to label with).
func objectLabel(data map[string]interface{}) string {
	for _, key := range []string{"name", "slug", "address", "model", "display"} {
		if v, ok := data[key].(string); ok && v != "" {
			return key + "=" + v
		}
	}
	return ""
}
