// SPDX-License-Identifier: Apache-2.0

package client

import (
	"errors"
	"fmt"
	"strings"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// PruneTarget identifies a NetBox endpoint whose orphaned gitops-managed
// objects should be deleted. Targets are processed in the order they are
// given, so callers must pass them in reverse dependency order (children
// before parents) to satisfy NetBox foreign-key constraints.
type PruneTarget struct {
	App      string
	Endpoint string
	// KeepSlugs lists object slugs that must never be pruned even when they
	// look orphaned, e.g. the managed gitops tag itself.
	KeepSlugs []string
	// Also is a NetBox filter whose matches are pruned whether or not they
	// carry the managed tag, with AlsoReason saying why in the log. It is for
	// objects that cannot be anyone's: a cable with no terminations is what
	// NetBox leaves behind when a port or device is deleted, and nothing can
	// ever reach it again.
	Also       map[string]interface{}
	AlsoReason string
	// OnlyAlso skips the tag-based pass: the target exists for the Also
	// filter alone (a sweep at the end of a run for what the run's own
	// deletions left behind).
	OnlyAlso bool
}

// PruneDecision gives, per target and its managed objects, what decides on each
// undeclared, unreferenced one (D13): its key, and "" to delete or why it stays.
type PruneDecision func(app, endpoint string, managed []Object) func(Object) (key, kept string)

// PruneWithOwner is the reason a PruneDecision gives for a part (a port its
// device type gave a device, say) whose device or VM a commit removed: it
// goes with its owner, which is decided later in the same prune, so it is
// neither deleted on its own nor reported as kept.
const PruneWithOwner = "goes with its device or VM, which a commit removed"

// SetPruneDecision sets what Prune asks; without one it deletes nothing undeclared.
func (c *NetBoxClient) SetPruneDecision(d PruneDecision) { c.decide = d }

// PruneKept is told of each undeclared managed object Prune keeps before the
// PruneDecision is asked: one still referenced by an object reconciled this
// run.
type PruneKept func(app, endpoint string, obj Object)

// SetPruneKept sets what Prune tells of the objects it keeps for a reference.
func (c *NetBoxClient) SetPruneKept(k PruneKept) { c.pruneKept = k }

// Prune deletes the gitops-tagged objects at the given endpoints that were
// not reconciled during this run and that the PruneDecision lets go; the
// others are kept and recorded as ActionKeep. Because the query is scoped to
// the managed tag, manually created objects are never touched.
//
// In dry-run mode the deletions are recorded as a plan without issuing any
// destructive request.
func (c *NetBoxClient) Prune(targets []PruneTarget) error {
	total := 0
	var errs []error

	for _, t := range targets {
		// A failure at one endpoint does not make the others unsafe, and
		// stopping at the first one left the caller with deletions already
		// applied and no account of them. Keep going and report everything.
		n, err := c.pruneTarget(t)
		total += n
		if err != nil {
			c.logger.Error("Failed to prune %s/%s", err, t.App, t.Endpoint)
			errs = append(errs, fmt.Errorf("%s/%s: %w", t.App, t.Endpoint, err))
		}
	}

	switch {
	case total == 0:
		c.logger.Info("No orphaned objects to prune")
	case c.dryRun:
		c.logger.Info("Prune plan: %d orphaned object(s) would be deleted", total)
	default:
		c.logger.Success("Pruned %d orphaned object(s)", total)
	}

	if len(errs) > 0 {
		// Say plainly what was already deleted: pruning is not transactional,
		// so a partial run has to be visible to whoever cleans up.
		if total > 0 && !c.dryRun {
			c.logger.Warning("Prune finished with errors after deleting %d object(s); NetBox is partially pruned", total)
		}
		return fmt.Errorf("pruning failed at %d endpoint(s): %w", len(errs), errors.Join(errs...))
	}
	return nil
}

// pruneTarget deletes the orphaned objects for a single endpoint and returns
// the number deleted (or, in dry-run, the number that would be deleted).
func (c *NetBoxClient) pruneTarget(t PruneTarget) (int, error) {
	var objects []Object
	decide := func(Object) (string, string) { return "", "not removed by a commit; see drift" }
	if !t.OnlyAlso {
		// If reconciliation skipped a declared object at this endpoint, we
		// cannot safely tell orphans from declared-but-unreconciled objects,
		// so skip them. What the Also filter names is never declared, so that
		// pass still runs.
		if c.reconcileIncomplete(t.App, t.Endpoint) {
			c.logger.Warning("  ⚠ Skipping prune for %s/%s: reconciliation was incomplete; not deleting to avoid removing a declared object",
				t.App, t.Endpoint)
		} else if c.managedTagMissing {
			// A dry run against a NetBox the controller never wrote to: no
			// object carries a tag that does not exist, and NetBox answers a
			// filter on an unknown tag with a 400, not an empty list.
		} else {
			managed, err := c.filterLive(t.App, t.Endpoint, map[string]interface{}{
				"tag": constants.ManagedTagSlug,
			})
			if err != nil {
				return 0, err
			}
			objects = managed
			if c.decide != nil {
				decide = c.decide(t.App, t.Endpoint, managed)
			}
		}
	}
	// What Also names is swept, managed or not, with no decision (D13).
	reasons := map[int]string{}
	if len(t.Also) > 0 {
		extra, err := c.filterLive(t.App, t.Endpoint, t.Also)
		if err != nil {
			return 0, err
		}
		have := make(map[int]bool, len(objects))
		for _, obj := range objects {
			have[utils.GetIDFromObject(obj)] = true
		}
		for _, obj := range extra {
			id := utils.GetIDFromObject(obj)
			// NetBox's unterminated filter also returns a cable with one end
			// left; only one with no end at all is nobody's.
			if id == 0 || hasEnd(obj, "a_terminations") || hasEnd(obj, "b_terminations") {
				continue
			}
			if !have[id] {
				objects = append(objects, obj)
			}
			reasons[id] = t.AlsoReason
		}
	}

	keep := make(map[string]bool, len(t.KeepSlugs))
	for _, s := range t.KeepSlugs {
		keep[s] = true
	}

	seen := c.seenIDs(t.App, t.Endpoint)
	// What the run deleted (or, in a dry run, plans to delete) already, a
	// cable the power cabling took off, is not the prune's to decide again.
	for _, rec := range c.Recorder().Records() {
		if rec.Action == ActionDelete && rec.App == t.App && rec.Endpoint == t.Endpoint && rec.ID > 0 {
			if seen == nil {
				seen = map[int]bool{}
			}
			seen[rec.ID] = true
		}
	}

	deleted := 0
	var errs []error
	for _, obj := range objects {
		id := utils.GetIDFromObject(obj)
		if id == 0 || seen[id] {
			continue
		}
		if slug, ok := obj["slug"].(string); ok && keep[slug] {
			continue
		}
		// An object something else reconciled this run points at is in use,
		// whatever the YAML no longer says about it. Deleting it would either
		// be refused by NetBox (a protected foreign key) or silently unlink
		// the referring object (a nullable one) -- both worse than leaving it.
		if c.isReferenced(t.App, t.Endpoint, id) {
			c.logger.Warning("  ⚠ Keeping %s %s (ID: %d): no longer declared, but still referenced by an object reconciled this run",
				t.Endpoint, pruneLabel(obj), id)
			if c.pruneKept != nil {
				c.pruneKept(t.App, t.Endpoint, obj)
			}
			continue
		}

		label := pruneLabel(obj)
		if reasons[id] == "" {
			if key, why := decide(obj); why == PruneWithOwner {
				c.logger.Debug("  %s %s (ID %d) %s", t.Endpoint, key, id, why)
				continue
			} else if why != "" {
				if key == "" {
					key = label
				}
				c.logger.Warning("  ⚠ not deleted: %s %s (%s; ID %d)", t.Endpoint, key, why, id)
				c.Recorder().Record(ChangeRecord{Action: ActionKeep, App: t.App, Endpoint: t.Endpoint, Object: label, ID: id, Key: key, Reason: why})
				continue
			}
		}
		verb := "Pruning"
		if c.dryRun {
			verb = "Would prune"
		}
		if reason := reasons[id]; reason != "" {
			c.logger.Warning("  ✗ %s %s: %s (ID: %d): %s", verb, t.Endpoint, label, id, reason)
		} else {
			c.logger.Warning("  ✗ %s orphaned %s: %s (ID: %d)", verb, t.Endpoint, label, id)
		}

		path := fmt.Sprintf("/api/%s/%s/%d/", t.App, t.Endpoint, id)
		if _, err := c.Request("DELETE", path, nil); err != nil {
			// Keep going: one undeletable object should not hide the rest.
			c.logger.Error("Failed to delete %s (ID: %d)", err, label, id)
			errs = append(errs, fmt.Errorf("%s (ID: %d): %w", label, id, err))
			continue
		}
		c.Recorder().Record(ChangeRecord{
			Action: ActionDelete, App: t.App, Endpoint: t.Endpoint,
			Object: label, ID: id,
		})
		deleted++
	}

	return deleted, errors.Join(errs...)
}

func hasEnd(cable Object, key string) bool {
	list, _ := cable[key].([]interface{})
	return len(list) > 0
}

// cableLabel renders a cable as its two ends, "sw-01[Eth1/1] <-> pp-01[1]",
// from the terminations NetBox returns; empty when it has none left.
func cableLabel(cable Object) string {
	end := func(key string) string {
		list, _ := cable[key].([]interface{})
		var parts []string
		for _, t := range list {
			term, _ := t.(map[string]interface{})
			obj, _ := term["object"].(map[string]interface{})
			if obj == nil {
				continue
			}
			device := ""
			if d, ok := obj["device"].(map[string]interface{}); ok {
				device, _ = d["name"].(string)
			}
			name, _ := obj["name"].(string)
			parts = append(parts, device+"["+name+"]")
		}
		return strings.Join(parts, "+")
	}
	a, b := end("a_terminations"), end("b_terminations")
	if a == "" && b == "" {
		return ""
	}
	return a + " <-> " + b
}

// pruneLabel derives a human-readable identifier from a fetched object for
// logging and the change plan.
func pruneLabel(obj Object) string {
	// A cable has no name and its display is just "#12"; say what it joins.
	if _, isCable := obj["a_terminations"]; isCable {
		if label := cableLabel(obj); label != "" {
			return label
		}
	}
	for _, key := range []string{"name", "model", "slug", "prefix", "address", "display"} {
		if v, ok := obj[key].(string); ok && v != "" {
			return key + "=" + v
		}
	}
	return fmt.Sprintf("id=%d", utils.GetIDFromObject(obj))
}
