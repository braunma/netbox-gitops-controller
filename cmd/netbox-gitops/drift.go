// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/braunma/netbox-gitops-controller/pkg/changeset"
	"github.com/braunma/netbox-gitops-controller/pkg/client"
	"github.com/braunma/netbox-gitops-controller/pkg/drift"
	"github.com/braunma/netbox-gitops-controller/pkg/export"
	"github.com/braunma/netbox-gitops-controller/pkg/gitrepo"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

var (
	driftWrite       bool
	driftSince       string
	driftControllers []string
	driftIgnoreUsers []string
	driftOutput      string
	driftSummary     string
	driftExitcode    bool
	driftVerbose     bool
)

func newDriftCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "drift",
		Short: "Find what was changed in NetBox by hand, and write it into the YAML",
		Long: `Reads NetBox's change log for what people (anyone but the controller's
account) changed, and reports every change the YAML does not hold yet.

A change counts when a person was the last to write the field, the value is
still different from where they started, and the YAML says something else. A
YAML change that is merged and not applied yet is therefore not drift: the
last one to write that field in NetBox was the controller.

With --write the changes are written into the files that declare the objects,
each value in place, and every edited file is loaded back and checked. Review
them as a merge request; nothing is ever written to NetBox.

The controller's account is found by itself (it is whoever writes the tag
` + "`gitops-state`" + ` at the end of a sync). Name it with --controller-user or
NETBOX_GITOPS_USER where that is not enough.`,
		SilenceUsage: true,
		RunE:         runDrift,
	}
	cmd.Flags().BoolVar(&driftWrite, "write", false, "Write the changes into the files of the data directory")
	cmd.Flags().StringVar(&driftSince, "since", "", "How far back to read the change log: a number of days (\"30d\") or a date (\"2026-11-01\"). Default: $NETBOX_DRIFT_SINCE, else everything NetBox kept")
	cmd.Flags().StringSliceVar(&driftControllers, "controller-user", nil, "NetBox account(s) the sync runs as (default: $NETBOX_GITOPS_USER, else whoever wrote the sync state tag)")
	cmd.Flags().StringSliceVar(&driftIgnoreUsers, "ignore-user", nil, "NetBox account(s) of other automation whose changes are not a person's (default: $NETBOX_DRIFT_IGNORE_USERS)")
	cmd.Flags().StringVar(&driftOutput, "output", "text", "Output format: 'text' or 'json'")
	cmd.Flags().StringVar(&driftSummary, "summary", "", "Also write the report as Markdown to this file (the description of the merge request)")
	cmd.Flags().BoolVar(&driftVerbose, "verbose", false, "Also print what is being read from NetBox")
	cmd.Flags().BoolVar(&driftExitcode, "detailed-exitcode", false, "Exit with code 2 when a full sync would undo something changed by hand; 0 means it would not")
	return cmd
}

// listFromEnv returns a flag's values, or the comma-separated values of an
// environment variable when the flag was not given.
func listFromEnv(flag []string, env string) []string {
	if len(flag) > 0 {
		return flag
	}
	var out []string
	for _, v := range strings.Split(os.Getenv(env), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// maxSinceDays is the longest window --since takes as a number of days.
const maxSinceDays = 36500

// parseSince reads --since: "30d", "30" (days) or a date.
func parseSince(value string, now time.Time) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, nil
	}
	if days, err := strconv.Atoi(strings.TrimSuffix(value, "d")); err == nil && days > 0 {
		if days > maxSinceDays {
			// "20261101" is a date somebody wrote without the dashes, not
			// fifty thousand years.
			return time.Time{}, fmt.Errorf("--since %q is too many days; write a date as \"2026-11-01\"", value)
		}
		return now.AddDate(0, 0, -days), nil
	}
	for _, layout := range []string{"2006-01-02", time.RFC3339} {
		if t, err := time.Parse(layout, value); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("--since %q is neither a number of days (\"30d\") nor a date (\"2026-11-01\")", value)
}

func runDrift(cmd *cobra.Command, args []string) error {
	if driftOutput != "text" && driftOutput != "json" {
		return fmt.Errorf("invalid --output format %q (supported: text, json)", driftOutput)
	}
	if driftOutput == "json" {
		utils.SetDefaultOutput(os.Stderr)
	}
	utils.SetVerbose(driftVerbose)
	logger := utils.NewLogger(false)

	if err := loadConfigFile(configFile, cmd.Flags().Changed("config"), logger); err != nil {
		logger.Error("Failed to read the configuration file", err)
		return err
	}
	now := time.Now().UTC()
	sinceValue := driftSince
	if sinceValue == "" {
		sinceValue = os.Getenv("NETBOX_DRIFT_SINCE")
	}
	since, err := parseSince(sinceValue, now)
	if err != nil {
		logger.Error("Invalid --since", err)
		return err
	}

	netboxURL := os.Getenv("NETBOX_URL")
	netboxToken := os.Getenv("NETBOX_TOKEN")
	if netboxURL == "" || netboxToken == "" {
		logger.Error(fmt.Sprintf(
			"NETBOX_URL and NETBOX_TOKEN must be set — export them, or put them in %s (copy .env.example)",
			configFile), nil)
		return fmt.Errorf("missing required configuration: NETBOX_URL and NETBOX_TOKEN")
	}

	load := func() (*loader.Dataset, error) {
		patterns, err := resolveIgnorePatterns()
		if err != nil {
			return nil, err
		}
		dl := loader.NewDataLoader(dataDir, utils.NewDiscardLogger())
		dl.SetIgnorePatterns(patterns)
		ds, err := dl.LoadDataset(loader.DatasetOptions{
			DeviceTypeLibrary: resolveDeviceTypeLibrary(),
			ModuleTypeLibrary: resolveModuleTypeLibrary(),
		})
		if err != nil {
			return nil, err
		}
		return &ds, nil
	}
	head, err := load()
	if err != nil {
		return reportLoadProblems(logger, err, "drift cannot be detected against YAML that does not load")
	}
	patterns, _ := resolveIgnorePatterns()

	// A dry-run client answers a write as if it had happened; a read-only
	// one refuses it. Detection must not be able to write at all.
	c, err := client.NewClient(netboxURL, netboxToken, true)
	if err != nil {
		logger.Error("Failed to initialize NetBox client", err)
		return err
	}
	c.SetReadOnly()
	if err := c.CheckVersion(); err != nil {
		logger.Error("Unsupported NetBox version", err)
		return err
	}

	base := driftBase(c, head, logger)
	gate := driftGate(c, head, logger)

	// The plan of a full sync, as the detector reads it: what a sync would
	// change is the truth about what is at stake, for every kind of object.
	var planned []client.ChangeRecord
	planRan := false
	plan := func() ([]client.ChangeRecord, error) {
		records, err := planFullSync(netboxURL, netboxToken, head, gate.Decide)
		planned, planRan = records, true
		return records, err
	}

	rep, err := drift.Detect(c, drift.Options{
		Plan: plan,
		Head: head, Base: base, DataDir: dataDir,
		Controllers:    listFromEnv(driftControllers, "NETBOX_GITOPS_USER"),
		IgnoreUsers:    listFromEnv(driftIgnoreUsers, "NETBOX_DRIFT_IGNORE_USERS"),
		Since:          since,
		Now:            now,
		IgnorePatterns: patterns,
		Progress:       logger.Debug,
	})
	if err != nil {
		// Nothing is reported from a read that failed part-way: a list
		// with holes would show objects as deleted that are only unread.
		if errors.Is(err, drift.ErrNoController) {
			logger.Error("Drift was not checked", err)
		} else {
			logger.Error("Drift was not checked: NetBox could not be read completely, and a partial result would be wrong", err)
		}
		return err
	}

	wrote := false
	if driftWrite && rep.Drift() {
		originals, err := snapshot(rep)
		if err != nil {
			return err
		}
		if err := drift.Write(rep, drift.WriteOptions{Reload: load}); err != nil {
			logger.Error("Nothing was written", err)
			return err
		}
		if err := proveWrite(rep, originals, planned, load, netboxURL, netboxToken, gate.Decide, logger); err != nil {
			return err
		}
		wrote = true
	}
	replan := func(ds *loader.Dataset) ([]client.ChangeRecord, error) {
		return planFullSync(netboxURL, netboxToken, ds, gate.Decide)
	}
	switch {
	case gate.NoBase != "":
		// Without a base the prune keeps every undeclared object, also one
		// a commit removed: proposing them would undo that commit.
		if driftWrite {
			logger.Info("What a prune would keep is not written into the YAML: what the commits removed is not known (%s)", gate.NoBase)
		}
	default:
		if wrote {
			// The findings changed the YAML: what is kept is planned and
			// exported against the YAML as it is now.
			if head, err = load(); err != nil {
				logger.Error("The kept objects were not proposed: the repository no longer loads", err)
				return err
			}
			planRan = false
		}
		if planned, err = keptPlan(planRan, planned, plan); err != nil {
			logger.Error("The kept objects were not proposed: planning a full sync failed", err)
			return err
		}
		if err := proposeKept(c, rep, head, planned, patterns, load, replan, logger); err != nil {
			return err
		}
	}

	if driftSummary != "" {
		if err := os.WriteFile(driftSummary, []byte(rep.Markdown(driftWrite)), 0o644); err != nil { // #nosec G306 -- a report
			return err
		}
	}
	if driftOutput == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep.JSON()); err != nil {
			return err
		}
	} else {
		fmt.Print(rep.Text(driftWrite))
		for _, w := range rep.Warnings {
			logger.Debug("export: %s", w)
		}
	}
	logger.Debug("NetBox API requests: %d", c.RequestCount())

	if driftExitcode && rep.AtStake() {
		exitCode = 2
	}
	return nil
}

// driftBase loads the YAML as it was at the commit NetBox was last synced
// to, which is what tells a field the YAML changed since from one it did
// not. Every reason it cannot be had ends in nil and a line saying why.
func driftBase(c *client.NetBoxClient, head *loader.Dataset, logger *utils.Logger) *loader.Dataset {
	repo, err := gitrepo.Open(dataDir)
	if err != nil {
		logger.Debug("No base: the data directory is not in a git repository this run can read (%s)", firstLine(err))
		return nil
	}
	state, err := c.ReadSyncState()
	if err != nil || state.Commit == "" {
		logger.Debug("No base: NetBox has no completed sync on record")
		return nil
	}
	if _, err := repo.Resolve(state.Commit); err != nil {
		logger.Warning("NetBox was last synced to commit %s, which this clone does not hold (a shallow clone? set GIT_DEPTH to 0); changes the YAML made since cannot be told apart", short(state.Commit))
		return nil
	}
	paths, _ := dataPaths(repo)
	if headCommit, err := repo.Resolve("HEAD"); err == nil && headCommit == state.Commit {
		if dirty, err := repo.Dirty(paths); err == nil && len(dirty) == 0 {
			return head
		}
	}
	ds, err := loadBase(repo, state.Commit, paths)
	if err != nil {
		logger.Warning("The YAML of commit %s (the last sync) does not load with this version: %s", short(state.Commit), firstLine(err))
		return nil
	}
	return &ds
}

// driftGate is what the planned sync's prune asks before deleting (D13).
func driftGate(c *client.NetBoxClient, head *loader.Dataset, logger *utils.Logger) *changeset.Gate {
	state, _ := c.ReadSyncState()
	repo, paths := (*gitrepo.Repo)(nil), []string(nil)
	if r, err := gitrepo.Open(dataDir); err == nil {
		repo = r
		paths, _ = dataPaths(r)
	}
	gate, _ := pruneGate(repo, paths, state, head, logger)
	return gate
}

// keptPlan is the plan proposeKept reads: the detector's (made only on edits in
// the change-log window), else, with --write, one made for the kept objects.
func keptPlan(ran bool, planned []client.ChangeRecord, plan func() ([]client.ChangeRecord, error)) ([]client.ChangeRecord, error) {
	if ran || !driftWrite {
		return planned, nil
	}
	return plan()
}

// proposeKept writes, with --write, what the planned prune keeps (D13) into
// the YAML, and checks it as proveWrite checks the findings: the repository
// must still load, and the plan of a sync after the write may only be
// smaller. Otherwise every file is put back as it was.
func proposeKept(c *client.NetBoxClient, rep *drift.Report, head *loader.Dataset, planned []client.ChangeRecord, patterns []string,
	load func() (*loader.Dataset, error), replan func(*loader.Dataset) ([]client.ChangeRecord, error), logger *utils.Logger) error {
	ids, kept, proposed := map[string]bool{}, false, map[string]bool{}
	for _, r := range planned {
		ids[r.App+"/"+r.Endpoint+"#"+strconv.Itoa(r.ID)] = r.Action != client.ActionDelete
		kept = kept || r.Action == client.ActionKeep
		if r.Action == client.ActionKeep {
			proposed[r.App+"/"+r.Endpoint+"#"+strconv.Itoa(r.ID)] = true
		}
	}
	if !driftWrite || !kept {
		return nil
	}
	res, err := export.Export(plannedOnly{c, ids}, export.Options{Declared: head, DataDir: dataDir, IgnorePatterns: patterns,
		Note: "undeclared in NetBox; keep it, or move it to deletions.yaml to delete it"})
	if err != nil {
		return err
	}
	files, err := planExport(dataDir, dataDir, res, false, false)
	if err != nil {
		return err
	}
	originals := map[string][]byte{} // nil for a file the write creates
	for _, f := range files {
		p := filepath.Join(dataDir, f.path)
		content, err := os.ReadFile(p) // #nosec G304 -- a path of the export under the data directory
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		originals[p] = content
	}
	restore := func() error {
		var errs []error
		for p, content := range originals {
			if content == nil {
				if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
					errs = append(errs, err)
				}
			} else {
				errs = append(errs, os.WriteFile(p, content, 0o644)) // #nosec G306 -- repository file
			}
		}
		return errors.Join(errs...)
	}
	if err := writeExport(os.Stderr, dataDir, dataDir, res, false, false, false); err != nil {
		// A write that stopped part way leaves no file half proposed either.
		return errors.Join(err, restore())
	}
	var again []client.ChangeRecord
	after, err := load()
	if err == nil {
		again, err = replan(after)
	}
	// Declaring an object nobody declared takes it under management: the
	// sync then adds the gitops tag to it and to what NetBox made for it
	// (a device's console and power ports). That is what was asked for.
	again = withoutManagedTagUpdates(again, managedTagID(c))
	why := ""
	if v := drift.Prove(&drift.Report{}, planned, again); err != nil {
		why = err.Error()
	} else if len(v) > 0 {
		why = v[0].String()
	} else {
		if rep != nil {
			rep.MarkWritten(proposed)
		}
		return nil
	}
	logger.Warning("What the prune keeps was not written into the YAML, every file was put back: %s", why)
	return restore()
}

// managedTagID is the ID of the gitops tag. The drift client is a dry-run
// one, which does not ensure the tag and so holds no ID until it reads it.
func managedTagID(c *client.NetBoxClient) int {
	if c.ManagedTagID() == 0 {
		_ = c.ResolveManagedTagForPlan()
	}
	return c.ManagedTagID()
}

// withoutManagedTagUpdates drops the planned updates that only add the
// gitops tag (managed) to an object: what taking a kept object under
// management does to it and to what NetBox made for it.
func withoutManagedTagUpdates(records []client.ChangeRecord, managed int) []client.ChangeRecord {
	out := records[:0:0]
	for _, r := range records {
		if r.Action == client.ActionUpdate && len(r.Fields) == 1 && addsOnly(r.Before["tags"], r.Fields["tags"], managed) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// addsOnly reports whether the tag list after is the one before plus tag.
func addsOnly(before, after interface{}, tag int) bool {
	ids := func(v interface{}) map[int]bool {
		out := map[int]bool{}
		switch list := v.(type) {
		case []int:
			for _, id := range list {
				out[id] = true
			}
		case []interface{}:
			for _, item := range list {
				out[utils.GetIDFromObject(item)] = true
			}
		}
		return out
	}
	was, now := ids(before), ids(after)
	if tag == 0 || !now[tag] || was[tag] || len(now) != len(was)+1 {
		return false
	}
	for id := range was {
		if !now[id] {
			return false
		}
	}
	return true
}

// plannedOnly hides what the plan deletes and what is neither planned nor
// managed (a hand-made tag, say), so the export adds what is kept, no more.
type plannedOnly struct {
	*client.NetBoxClient
	ids map[string]bool
}

func (p plannedOnly) List(path string, filters map[string]interface{}) ([]client.Object, error) {
	objs, err := p.NetBoxClient.List(path, filters)
	ep, out := strings.Trim(strings.TrimPrefix(path, "/api/"), "/"), []client.Object{}
	for _, o := range objs {
		if shown, planned := p.ids[ep+"#"+strconv.Itoa(utils.GetIDFromObject(o))]; shown || !planned && p.HasManagedTag(o) {
			out = append(out, o)
		}
	}
	return out, err
}

// planFullSync runs a full sync with pruning as a dry run and returns every
// record of it, the unchanged objects included. The client plans its writes
// and refuses to send any.
func planFullSync(url, token string, ds *loader.Dataset, decide client.PruneDecision) ([]client.ChangeRecord, error) {
	// A plan prints a line for everything it would do; here it is read, not
	// shown. Loggers take their output when they are created.
	out := utils.DefaultOutput()
	utils.SetDefaultOutput(io.Discard)
	defer utils.SetDefaultOutput(out)
	logger := utils.NewLogger(true)

	c, err := client.NewClient(url, token, true)
	if err != nil {
		return nil, err
	}
	c.SetReadOnly()
	if err := c.CheckVersion(); err != nil {
		return nil, err
	}
	if err := c.ResolveManagedTagForPlan(); err != nil {
		return nil, err
	}
	if err := c.Cache().LoadGlobal(); err != nil {
		return nil, err
	}
	phases, err := parseOnly(nil)
	if err != nil {
		return nil, err
	}
	runFoundationQuietly := func(c *client.NetBoxClient, ds loader.Dataset, logger *utils.Logger) error {
		return runFoundation(c, ds, false, logger)
	}
	runNetworkQuietly := func(c *client.NetBoxClient, ds loader.Dataset, logger *utils.Logger) error {
		return runNetwork(c, ds, false, logger)
	}
	for _, run := range []func(*client.NetBoxClient, loader.Dataset, *utils.Logger) error{
		runFoundationQuietly, runNetworkQuietly, runDeviceTypes,
	} {
		if err := run(c, *ds, logger); err != nil {
			return nil, err
		}
	}
	laterClusters, err := runDevices(c, *ds, ds.Devices, false, logger)
	if err != nil {
		return nil, err
	}
	if err := runVirtualization(c, *ds, ds.VMs, laterClusters, false, logger); err != nil {
		return nil, err
	}
	c.SetPruneDecision(decide)
	if err := c.Prune(pruneTargets(phases)); err != nil {
		return nil, err
	}
	return c.Recorder().Records(), nil
}

// snapshot reads the files the findings point at, as they are before
// anything is written.
func snapshot(rep *drift.Report) (map[string][]byte, error) {
	files := map[string][]byte{}
	for _, f := range rep.Findings {
		if f.File == "" {
			continue
		}
		if _, done := files[f.File]; done {
			continue
		}
		content, err := os.ReadFile(f.File) // #nosec G304 -- a file of the data directory
		if err != nil {
			return nil, err
		}
		files[f.File] = content
	}
	return files, nil
}

// proveWrite plans a full sync again after the findings were written. The
// write may only have made the plan smaller. If the second plan holds a
// change the first did not, or would still set back a value that was
// written, the write did not do what it says: every file is put back and
// the findings are reported as not written.
func proveWrite(rep *drift.Report, originals map[string][]byte, before []client.ChangeRecord,
	load func() (*loader.Dataset, error), url, token string, decide client.PruneDecision, logger *utils.Logger) error {
	written := false
	for _, f := range rep.Findings {
		written = written || f.Written
	}
	if !written || before == nil {
		return nil
	}
	restore := func(reason string) error {
		for file, content := range originals {
			if err := os.WriteFile(file, content, 0o644); err != nil { // #nosec G306 -- repository file
				return err
			}
		}
		rep.Withdraw(reason)
		return nil
	}
	head, err := load()
	if err != nil {
		return restore("with the changes written the repository no longer loads; every file was put back")
	}
	after, err := planFullSync(url, token, head, decide)
	if err != nil {
		logger.Error("The check after the write could not be made; every file was put back", err)
		return restore("the plan after the write could not be made (" + err.Error() + "); every file was put back")
	}
	violations := drift.Prove(rep, before, after)
	if len(violations) == 0 {
		return nil
	}
	lines := make([]string, 0, len(violations))
	for _, v := range violations {
		lines = append(lines, v.String())
	}
	logger.Warning("The plan after the write holds what the plan before it did not; every file was put back:\n  %s", strings.Join(lines, "\n  "))
	return restore("the plan of a sync after the write differs from what the write should give (" + lines[0] + "); every file was put back")
}
