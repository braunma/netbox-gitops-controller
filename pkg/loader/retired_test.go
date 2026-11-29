// SPDX-License-Identifier: Apache-2.0

package loader

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// The folder is no longer loaded, so a device left in it would be undeclared
// in silence; the load fails instead. A parked file there is left alone.
func TestLoadDatasetRefusesTheRetiredDeviceFolder(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, RetiredDeviceFolder)
	if err := os.MkdirAll(folder, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "_skeleton.yaml"), []byte("- name: half\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dl := NewDataLoader(dir, utils.NewDiscardLogger())
	if _, err := dl.LoadDataset(DatasetOptions{}); err != nil {
		t.Fatalf("a parked file alone failed the load: %v", err)
	}

	if err := os.WriteFile(filepath.Join(folder, "srv.yaml"), []byte("- name: srv-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := dl.LoadDataset(DatasetOptions{})
	if err == nil || !strings.Contains(err.Error(), RetiredDeviceFolder) || !strings.Contains(err.Error(), "srv.yaml") {
		t.Fatalf("LoadDataset() error = %v; want it to name the folder and the file", err)
	}
	// A sync of other phases does not read the device folders.
	if _, err := dl.LoadDataset(DatasetOptions{Phases: map[string]bool{PhaseFoundation: true}}); err != nil {
		t.Errorf("a load without the devices phase failed: %v", err)
	}
}
