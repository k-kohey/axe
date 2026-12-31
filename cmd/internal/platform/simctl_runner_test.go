package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRealSimctlRunner_Create_FirstSimulator(t *testing.T) {
	// Like simctl, this fails if the device set does not exist.
	bin := t.TempDir()
	script := `#!/bin/sh
[ -d "$3" ] || { echo "Provided set path does not exist: $3"; exit 1; }
echo UDID-1
`
	if err := os.WriteFile(filepath.Join(bin, "xcrun"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	setPath := filepath.Join(t.TempDir(), "axe", "Simulator Devices")
	udid, err := (&RealSimctlRunner{}).Create(t.Context(), "axe iPhone 16 Pro (1)", testDeviceType, testRuntime, setPath)
	if err != nil {
		t.Fatal(err)
	}
	if udid != "UDID-1" {
		t.Errorf("Create() = %q, want UDID-1", udid)
	}
}
