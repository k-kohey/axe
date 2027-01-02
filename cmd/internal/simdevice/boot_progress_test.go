package simdevice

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
		{"other output", "Monitoring boot status for Hoge (ABCD-1234).\n", "starting", false},
		{"first status", "[2027-01-02 01:14:33 +0000] Status=1, isTerminal=NO, Elapsed=00:04.\n\tWaiting on BackBoard\n\n", "Waiting on BackBoard", true},
		{"incomplete line", "[2027-01-02 01:14:35 +0000] Status=2, isTerminal=NO, Elapsed=00:06.\n\tWaiting on Data Mig", "Waiting on BackBoard", false},
		{"rest of the line", "ration\n", "Waiting on Data Migration", true},
		{"without a reason", "\t\tReason:(null)\n\t\tMigration Elapsed:00:01 seconds\n", "Waiting on Data Migration", false},
		{"with a reason", "\tWaiting on Data Migration\n\t\tReason:Running plugin com.apple.locationd.migrator (CoreLocationMigrator.migrator)\n\t\tMigration Elapsed:00:02 seconds\n",
			"Waiting on Data Migration: Running plugin com.apple.locationd.migrator (CoreLocationMigrator.migrator)", true},
		{"only the time goes on", "[2027-01-02 01:14:36 +0000] Status=2, isTerminal=NO, Elapsed=00:07.\n\tWaiting on Data Migration\n\t\tReason:Running plugin com.apple.locationd.migrator (CoreLocationMigrator.migrator)\n\t\tMigration Elapsed:00:03 seconds\n",
			"Waiting on Data Migration: Running plugin com.apple.locationd.migrator (CoreLocationMigrator.migrator)", false},
		{"two phases at once", "\tWaiting on System App\n\n\tWaiting on Hoge\n", "Waiting on Hoge", true},
		{"back to an earlier phase", "\tWaiting on System App\n", "Waiting on System App", false},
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
				go p.watch(ctx, "ABCD-1234", defaultBootLimits, func(context.Context) bool { return false }, stop)
				minute := 0
				for ; minute < minutes && ctx.Err() == nil; minute++ {
					if _, err := fmt.Fprintf(p, "[2027-01-02 01:14:33 +0000] Status=2, isTerminal=NO, Elapsed=%d:00.\n\tWaiting on %s\n", minute, tt.phase(minute)); err != nil {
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
