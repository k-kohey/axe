package simruntime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSimulatorApp(t *testing.T) {
	developerDir := t.TempDir()
	if got := simulatorApp(developerDir); got != "" {
		t.Errorf("simulatorApp() = %q without a Simulator app, want none", got)
	}

	want := filepath.Join(developerDir, "Applications/Simulator.app/Contents/MacOS/Simulator")
	if err := os.MkdirAll(filepath.Dir(want), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := simulatorApp(developerDir); got != want {
		t.Errorf("simulatorApp() = %q, want %q", got, want)
	}
}
