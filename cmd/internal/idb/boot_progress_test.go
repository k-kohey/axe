package idb

import (
	"testing"
	"time"
)

// The lines come from a real boot.
func TestBootProgress_Phases(t *testing.T) {
	p := newBootProgress()
	long := time.Now().Add(-time.Hour)
	tests := []struct {
		name, written, phase string
		progress             bool
	}{
		{"other output", "Booting ABCD-1234 with verification\n", "starting", false},
		{"first status", "[ABCD-1234] Boot Status Changed: Booting | Elapsed 1.000000\n", "Booting", true},
		{"incomplete line", "[ABCD-1234] Boot Status Changed: WaitingOnDataMigration | Elapsed 2.000000 | Migration Ph", "Booting", false},
		{"rest of the line", "ase 'Running plugin com.apple.locationd.migrator (CoreLocationMigrator.migrator)' | Migration Elapsed 0.2\n",
			"WaitingOnDataMigration Running plugin com.apple.locationd.migrator (CoreLocationMigrator.migrator)", true},
		{"only the time goes on", "[ABCD-1234] Boot Status Changed: WaitingOnDataMigration | Elapsed 3.000000 | Migration Phase 'Running plugin com.apple.locationd.migrator (CoreLocationMigrator.migrator)' | Migration Elapsed 1.2\n",
			"WaitingOnDataMigration Running plugin com.apple.locationd.migrator (CoreLocationMigrator.migrator)", false},
		{"no change", "[ABCD-1234] Boot Status has not changed from 'WaitingOnBackboard | Elapsed 234.000000' for 3.647663 seconds\n",
			"WaitingOnDataMigration Running plugin com.apple.locationd.migrator (CoreLocationMigrator.migrator)", false},
		{"two lines at once", "[ABCD-1234] Boot Status Changed: WaitingOnBackboard | Elapsed 4.000000\n[ABCD-1234] Boot Status Changed: WaitingOnSystemApp | Elapsed 5.000000\n",
			"WaitingOnSystemApp", true},
		{"back to an earlier phase", "[ABCD-1234] Boot Status Changed: WaitingOnBackboard | Elapsed 6.000000\n", "WaitingOnBackboard", false},
	}
	for _, tt := range tests {
		p.since = long
		if n, err := p.Write([]byte(tt.written)); n != len(tt.written) || err != nil {
			t.Fatalf("%s: Write() = %d, %v", tt.name, n, err)
		}
		phase, since := p.current()
		if phase != tt.phase || since.After(long) != tt.progress {
			t.Errorf("%s: phase %q, progress %v, want %q, %v", tt.name, phase, since.After(long), tt.phase, tt.progress)
		}
	}
}
