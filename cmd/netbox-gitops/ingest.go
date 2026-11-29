// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/braunma/netbox-gitops-controller/pkg/collectors"
	"github.com/braunma/netbox-gitops-controller/pkg/discovery"
	"github.com/braunma/netbox-gitops-controller/pkg/ingest"
	"github.com/braunma/netbox-gitops-controller/pkg/loader"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// Flags of `collect`.
var (
	ingestDryRun           bool
	ingestOutput           string
	ingestDetailedExitcode bool

	collectorsConfig string
	collectSources   []string
)

// newCollectCommand builds the `collect` subcommand.
func newCollectCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "collect",
		Short: "Read the configured sources and write what they report into the YAML",
		Long: `Read the configured sources and write what they report into the YAML.

Each source in collectors.yaml is scanned read-only, and what it reports is
resolved against the inventory this repository declares:

  - a machine the repository already declares has its facts written into the
    file that declares it, at its own block, touching only the keys a collector
    owns;
  - a virtual machine the repository has never heard of is written as new,
    appliable YAML under ` + ingest.DiscoveredVMDir + `/<source>/;
  - a dns source names the addresses the repository declares.

Hardware is not read here: ` + "`scan`" + ` reads the BMCs and writes to NetBox.

Nothing here writes to NetBox. The changes land in this repository, are
reviewed as a merge request diff, and become NetBox truth through a normal
sync — the same route every hand-written line takes.

Exit codes: 0 on success, 1 on error, and with --detailed-exitcode, 2 when the
repository would change.`,
		RunE:         runCollect,
		SilenceUsage: true,
	}

	addIngestFlags(cmd)
	cmd.Flags().StringVar(&collectorsConfig, "collectors-config", "",
		fmt.Sprintf("Path to the collector source configuration (default: $COLLECTORS_CONFIG, else <data-dir>/%s)", collectors.DefaultConfigFile))
	cmd.Flags().StringSliceVar(&collectSources, "source", nil,
		"Restrict the run to named sources (comma-separated or repeated); default is every configured source")
	return cmd
}

// addIngestFlags registers the flags of `collect` that are not about its sources.
func addIngestFlags(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&ingestDryRun, "dry-run", false,
		"Print the file diffs and write nothing")
	cmd.Flags().StringVar(&ingestOutput, "output", "text",
		"Output format: 'text' or 'json' (json prints the change list to stdout and moves logs to stderr)")
	cmd.Flags().BoolVar(&ingestDetailedExitcode, "detailed-exitcode", false,
		"Exit with code 2 when the repository would change, so CI can decide to open a merge request")
}

func runCollect(cmd *cobra.Command, args []string) error {
	logger, err := prepareIngestRun(cmd)
	if err != nil {
		return err
	}

	cfg, err := collectors.LoadConfig(resolveCollectorsConfig())
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("no collector configuration at %s — copy collectors.yaml.example and name your sources there",
				resolveCollectorsConfig())
		}
		logger.Error("Failed to read the collector configuration", err)
		return err
	}

	sources, err := cfg.Select(collectSources)
	if err != nil {
		logger.Error("Unknown source", err)
		return err
	}
	// Scan sources belong to `scan`, which writes to NetBox; nothing in this
	// command does. One named explicitly is a mistake worth stopping for; one
	// swept up by "every source" is simply not this command's.
	collectable := sources[:0:0]
	for _, src := range sources {
		switch {
		case !src.IsScan():
			collectable = append(collectable, src)
		case len(collectSources) > 0:
			err := fmt.Errorf("source %q is of type %q, which `scan` reads, not `collect`", src.Name, src.Type)
			logger.Error("Unusable --source", err)
			return err
		default:
			logger.Info("Skipping %s: a source of type %s is read by `netbox-gitops scan`", src.Name, src.Type)
		}
	}
	sources = collectable
	if len(sources) == 0 {
		logger.Warning("The collector configuration declares no source for collect; nothing to do")
		return nil
	}

	// Each source is planned and applied on its own, so one unreachable
	// source's failure does not discard what the others found. The exit code
	// still reports the failure.
	//
	// One tracker spans every snapshot of the run: when a later source writes
	// a different value to a key an earlier source already wrote, the later
	// one wins — configuration order is the precedence — but the override is
	// warned about rather than silent.
	tracker := ingest.NewConflictTracker()
	var runErrs []error
	changed := false
	for _, src := range sources {
		collector, err := collectors.New(src, logger)
		if err != nil {
			logger.Error("Failed to build collector "+src.Name, err)
			runErrs = append(runErrs, err)
			continue
		}

		from := src.URL
		if src.IsFile() {
			from = src.Path
		}
		logger.Info("Collecting from %s (%s)...", src.Name, from)
		snap, err := collector.Collect(cmd.Context())
		if err != nil {
			logger.Error("Failed to collect from "+src.Name, err)
			runErrs = append(runErrs, err)
			continue
		}

		didChange, err := processSnapshot(snap, tracker, logger)
		if err != nil {
			logger.Error("Failed to write what "+src.Name+" reported", err)
			runErrs = append(runErrs, err)
			continue
		}
		changed = changed || didChange
	}

	if len(runErrs) > 0 {
		return fmt.Errorf("%d of %d source(s) failed; see the errors above", len(runErrs), len(sources))
	}
	if ingestDetailedExitcode && changed {
		exitCode = 2
	}
	return nil
}

// prepareIngestRun does what a run needs before it touches anything:
// validate the shared flags, read the config file, resolve the data directory
// and build a logger.
func prepareIngestRun(cmd *cobra.Command) (*utils.Logger, error) {
	if ingestOutput != "text" && ingestOutput != "json" {
		return nil, fmt.Errorf("invalid --output format %q (supported: text, json)", ingestOutput)
	}
	if ingestOutput == "json" {
		// Reserve stdout for the change list.
		utils.SetDefaultOutput(os.Stderr)
	}

	logger := utils.NewLogger(ingestDryRun)

	if err := loadConfigFile(configFile, cmd.Flags().Changed("config"), logger); err != nil {
		logger.Error("Failed to read the configuration file", err)
		return nil, err
	}

	resolvedDir, err := resolveDataDir(dataDir, cmd.Flags().Changed("data-dir"), logger)
	if err != nil {
		logger.Error("Failed to resolve data directory", err)
		return nil, err
	}
	dataDir = resolvedDir

	return logger, nil
}

// processSnapshot resolves one snapshot against the declared inventory, prints
// what it would do and, unless this is a dry run, writes it. A non-nil tracker
// carries the cross-source bookkeeping from one snapshot of a run to the next.
func processSnapshot(snap *discovery.Snapshot, tracker *ingest.ConflictTracker, logger *utils.Logger) (bool, error) {
	dl := loader.NewDataLoader(dataDir, logger)
	patterns, err := resolveIgnorePatterns()
	if err != nil {
		return false, err
	}
	dl.SetIgnorePatterns(patterns)

	// Parked files are loaded here on purpose: an object declared in one is
	// still declared, and generating a second copy of it would be worse than
	// useless. LoadInventoryWithProvenance handles that itself.
	inv, err := dl.LoadInventoryWithProvenance()
	if err != nil {
		return false, reportLoadProblems(logger, err, "no file was written")
	}

	plan, err := ingest.BuildPlan(snap, inv, ingest.Options{
		DataDir:   dataDir,
		Conflicts: tracker,
	})
	if err != nil {
		return false, err
	}

	for _, c := range plan.Conflicts {
		logger.Warning("CROSS-SOURCE CONFLICT: %s (%s): %s wrote %s=%q, %s overrides it with %q — the later source wins because configuration order is precedence",
			c.Object, c.File, c.EarlierSource, c.Key, c.EarlierValue, c.LaterSource, c.LaterValue)
	}

	if ingestDryRun {
		for _, change := range plan.Changes {
			fmt.Fprint(utils.DefaultOutput(), change.Diff())
		}
	} else if err := ingest.Apply(plan); err != nil {
		return false, err
	}

	reportIngestPlan(plan, logger)

	if ingestOutput == "json" {
		if err := writeIngestJSON(os.Stdout, snap, plan, ingestDryRun); err != nil {
			return false, err
		}
	}

	return plan.Summary.HasChanges(), nil
}

// reportIngestPlan prints the run summary in the same shape as the sync's plan
// line, so both commands read the same way in a pipeline log.
func reportIngestPlan(plan *ingest.Plan, logger *utils.Logger) {
	s := plan.Summary

	logger.Info("═══════════════════════════════════════════════════════")
	if ingestDryRun {
		logger.Warning("DRY RUN COMPLETE: No files written")
	} else if s.HasChanges() {
		logger.Success("COLLECT COMPLETE: %d file(s) written", len(plan.Changes))
	} else {
		logger.Success("COLLECT COMPLETE: the repository already says what the sources report")
	}
	logger.Info("Facts: %d updated, %d new VMs, %d unchanged",
		s.FactsUpdated, s.NewVMs, s.Unchanged)
	if s.CrossSourceConflicts > 0 {
		logger.Warning("%d cross-source conflict(s): an earlier source of this run wrote different values; see the warnings above", s.CrossSourceConflicts)
	}
	if s.Adopted > 0 {
		logger.Info("Adopted: %d object(s) removed from a generated file because you now declare them yourself", s.Adopted)
	}
	if s.DNSNamesUnmatched > 0 || s.DNSNamesSkipped > 0 {
		logger.Info("DNS: %d named address(es) not declared here, %d left alone", s.DNSNamesUnmatched, s.DNSNamesSkipped)
	}
	logger.Info("═══════════════════════════════════════════════════════")

	// An address DNS names that was not written is listed with the reason,
	// because the fix is in the zone or in the inventory, never here.
	for _, line := range plan.DNSSkipped {
		logger.Warning("DNS name not written: %s", line)
	}
	if n := len(plan.DNSUnmatched); n > 0 {
		logger.Info("%d address(es) have a name in DNS but are not declared on any interface here; nothing is created for them:", n)
		const shown = 20
		for i, line := range plan.DNSUnmatched {
			if i == shown {
				logger.Info("  ... and %d more (--output json lists all of them)", n-shown)
				break
			}
			logger.Info("  %s", line)
		}
	}

	if !ingestDryRun && s.HasChanges() {
		logger.Info("Commit these files and open a merge request; the sync applies them once it is merged.")
	}
}

// writeIngestJSON emits the change list for a pipeline to act on.
func writeIngestJSON(w io.Writer, snap *discovery.Snapshot, plan *ingest.Plan, dryRun bool) error {
	out := struct {
		DryRun       bool              `json:"dry_run"`
		Source       string            `json:"source"`
		Summary      ingest.Summary    `json:"summary"`
		Changes      []ingest.Change   `json:"changes"`
		DNSUnmatched []string          `json:"dns_unmatched,omitempty"`
		DNSSkipped   []string          `json:"dns_skipped,omitempty"`
		Conflicts    []ingest.Conflict `json:"conflicts,omitempty"`
	}{dryRun, snap.Source, plan.Summary, plan.Changes, plan.DNSUnmatched, plan.DNSSkipped, plan.Conflicts}

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// resolveCollectorsConfig returns the collector configuration path: the
// --collectors-config flag, else COLLECTORS_CONFIG, else the conventional path
// inside the data directory.
func resolveCollectorsConfig() string {
	if collectorsConfig != "" {
		return collectorsConfig
	}
	if env := os.Getenv("COLLECTORS_CONFIG"); env != "" {
		return env
	}
	return filepath.Join(dataDir, collectors.DefaultConfigFile)
}
