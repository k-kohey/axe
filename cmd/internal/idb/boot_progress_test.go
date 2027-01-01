package idb

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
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

func TestBootProgress_Watch(t *testing.T) {
	const minutes = 60
	tests := []struct {
		name  string
		phase func(minute int) string
		want  string // phase in which the boot is stopped
	}{
		{"goes on slowly", func(minute int) string { return fmt.Sprintf("Hoge%d", minute/4) }, ""},
		{"hangs in a phase", func(minute int) string { return fmt.Sprintf("Hoge%d", min(minute, 20)) }, "Hoge20"},
		{"goes back and forth", func(minute int) string { return fmt.Sprintf("Hoge%d", minute%3) }, "Hoge"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var log bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			defer slog.SetDefault(previous)

			synctest.Test(t, func(t *testing.T) {
				p := newBootProgress()
				ctx, stop := context.WithCancelCause(t.Context())
				defer stop(nil)
				go p.watch(ctx, "ABCD-1234", defaultBootLimits, stop)
				minute := 0
				for ; minute < minutes && ctx.Err() == nil; minute++ {
					if _, err := fmt.Fprintf(p, "[ABCD-1234] Boot Status Changed: %s | Elapsed %d.0\n", tt.phase(minute), minute*60); err != nil {
						t.Fatal(err)
					}
					time.Sleep(time.Minute)
				}
				if tt.want == "" {
					if ctx.Err() != nil {
						t.Errorf("stopped after %d minutes: %v", minute, context.Cause(ctx))
					}
				} else if cause := context.Cause(ctx); cause == nil || !strings.Contains(cause.Error(), tt.want) {
					t.Errorf("after %d minutes: %v, want it stopped in %s", minute, cause, tt.want)
				}
			})
			if reports := strings.Count(log.String(), "\n"); reports < 2 || reports > minutes || !strings.Contains(log.String(), "Hoge1") {
				t.Errorf("%d reports for the user, want about one a minute with the phase:\n%s", reports, &log)
			}
		})
	}
}
