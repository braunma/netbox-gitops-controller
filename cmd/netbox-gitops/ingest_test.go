// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/braunma/netbox-gitops-controller/pkg/discovery"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// resetIngestFlags puts the package-level flag state back to its defaults, so
// one test's flags cannot leak into the next.
func resetIngestFlags(t *testing.T, dir string) {
	t.Helper()
	previous := dataDir
	t.Cleanup(func() {
		dataDir = previous
		ingestDryRun, ingestOutput, ingestDetailedExitcode = false, "text", false
		customFieldPrefix, collectorsConfig, collectSources = "hw_", "", nil
		exitCode = 0
	})
	dataDir = dir
	ingestDryRun, ingestOutput, ingestDetailedExitcode = false, "text", false
	customFieldPrefix, collectorsConfig, collectSources = "hw_", "", nil
	exitCode = 0
}

// captureOutput redirects the logger's output for the duration of a test, so
// the suite's own log stays readable.
func captureOutput(t *testing.T) {
	t.Helper()
	previous := utils.DefaultOutput()
	utils.SetDefaultOutput(&strings.Builder{})
	t.Cleanup(func() { utils.SetDefaultOutput(previous) })
}

func ingestRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	// resolveDataDir insists on a definitions/ folder, the same as a real run.
	if err := os.MkdirAll(filepath.Join(root, "definitions"), 0o750); err != nil {
		t.Fatal(err)
	}
	for rel, body := range files {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// A bad --output is refused before anything is read.
func TestCollectRejectsBadOutput(t *testing.T) {
	resetIngestFlags(t, t.TempDir())
	captureOutput(t)
	cmd := newCollectCommand()
	cmd.SetArgs([]string{"--output", "yaml"})
	cmd.SetOut(&strings.Builder{})
	cmd.SetErr(&strings.Builder{})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), `invalid --output format "yaml"`) {
		t.Errorf("error = %v, want the bad --output named", err)
	}
}

func TestResolveCollectorsConfig(t *testing.T) {
	resetIngestFlags(t, "/data")

	if got, want := resolveCollectorsConfig(), filepath.Join("/data", "collectors.yaml"); got != want {
		t.Errorf("default = %q, want %q", got, want)
	}

	t.Setenv("COLLECTORS_CONFIG", "/etc/sources.yaml")
	if got := resolveCollectorsConfig(); got != "/etc/sources.yaml" {
		t.Errorf("with COLLECTORS_CONFIG = %q, want the environment honoured", got)
	}

	collectorsConfig = "/flag/sources.yaml"
	if got := resolveCollectorsConfig(); got != "/flag/sources.yaml" {
		t.Errorf("with the flag set = %q, want the flag to win", got)
	}
}

// The collect command must say what is missing rather than scanning nothing.
func TestCollectWithoutAConfigurationSaysSo(t *testing.T) {
	root := ingestRepo(t, nil)
	resetIngestFlags(t, root)
	captureOutput(t)

	cmd := newCollectCommand()
	cmd.SetArgs(nil)
	cmd.SetOut(&strings.Builder{})
	cmd.SetErr(&strings.Builder{})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected an error when no collector configuration exists")
	}
	if !strings.Contains(err.Error(), "collectors.yaml.example") {
		t.Errorf("error = %q, want it to say where to start", err)
	}
}

// processSnapshot is the body of a collect run; an empty snapshot must
// be a quiet no-op rather than an error or a stray directory.
func TestProcessSnapshotWithNothingFound(t *testing.T) {
	root := ingestRepo(t, nil)
	resetIngestFlags(t, root)
	captureOutput(t)

	changed, err := processSnapshot(&discovery.Snapshot{Source: "pve-prod"}, nil, utils.NewLogger(false))
	if err != nil {
		t.Fatalf("processSnapshot: %v", err)
	}
	if changed {
		t.Error("an empty snapshot reported changes")
	}
	if _, err := os.Stat(filepath.Join(root, "inventory", "discovered")); !os.IsNotExist(err) {
		t.Error("an empty snapshot created the discovered directory")
	}
}

// The subcommands must not quietly shadow the root command's persistent flags.
func TestIngestCommandsShareTheRootFlags(t *testing.T) {
	for _, cmd := range []*cobra.Command{newCollectCommand()} {
		if cmd.Flags().Lookup("data-dir") != nil {
			t.Errorf("%s declares its own --data-dir, shadowing the root's persistent flag", cmd.Name())
		}
		for _, name := range []string{"dry-run", "output", "detailed-exitcode"} {
			if cmd.Flags().Lookup(name) == nil {
				t.Errorf("%s is missing --%s", cmd.Name(), name)
			}
		}
	}
}
