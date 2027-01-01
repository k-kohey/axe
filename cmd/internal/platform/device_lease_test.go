package platform

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestExpireIdleDevice(t *testing.T) {
	t.Parallel()
	canceled := func(simctl *fakeSimctl) error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return ExpireIdleDevice(ctx, simctl, simctl.setPath, "A")
	}
	tests := []struct {
		name     string
		lease    time.Duration
		meantime func(t *testing.T, simctl *fakeSimctl) // after 4 minutes
		run      func(*fakeSimctl) error
		state    string
		after    time.Duration // at most
		wantErr  error
	}{
		{name: "nobody takes it", lease: idleTime, state: stateShutdown, after: idleTime},
		{name: "the time was over before", lease: -time.Second, state: stateShutdown},
		{name: "no lease", state: stateBooted},
		{
			name: "a session takes it", lease: idleTime,
			meantime: func(t *testing.T, simctl *fakeSimctl) {
				if _, err := NewDevicePool(simctl, simctl.setPath, reuse).AcquireUDID(t.Context(), "A"); err != nil {
					t.Error(err)
				}
			},
			state: stateBooted, after: 5 * time.Minute,
		},
		{
			name: "left running again with an expirer of its own", lease: idleTime,
			meantime: func(t *testing.T, simctl *fakeSimctl) { grantLease(t, simctl.setPath, "A", idleTime) },
			state:    stateBooted, after: 5 * time.Minute,
		},
		{
			name: "canceled", lease: idleTime, run: canceled,
			state: stateBooted, after: time.Minute, wantErr: context.DeadlineExceeded,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			simctl := newFakeSimctl(t, device("A", stateBooted))
			synctest.Test(t, func(t *testing.T) {
				if tt.lease != 0 {
					grantLease(t, simctl.setPath, "A", tt.lease)
				}
				if tt.meantime != nil {
					time.AfterFunc(4*time.Minute, func() { tt.meantime(t, simctl) })
				}
				run := tt.run
				if run == nil {
					run = func(simctl *fakeSimctl) error { return ExpireIdleDevice(t.Context(), simctl, simctl.setPath, "A") }
				}
				started := time.Now()

				if err := run(simctl); !errors.Is(err, tt.wantErr) {
					t.Errorf("error = %v, want %v", err, tt.wantErr)
				}
				if took := time.Since(started); took > tt.after {
					t.Errorf("returned after %v, want at most %v", took, tt.after)
				}
				simctl.wantStates(t, map[string]string{"A": tt.state})
				if _, leased := (idleLeases{setPath: simctl.setPath}).expiry("A"); leased && tt.state == stateShutdown {
					t.Error("the device is still recorded as idle")
				}
			})
		})
	}
}

func TestExpireIdleDevice_ShutdownFails(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t, device("A", stateBooted))
	simctl.fail["Shutdown"] = true
	grantLease(t, simctl.setPath, "A", -time.Second)
	if err := ExpireIdleDevice(t.Context(), simctl, simctl.setPath, "A"); !errors.Is(err, errSimctl) {
		t.Errorf("error = %v, want that of simctl", err)
	}
	wantLocked(t, simctl.setPath, map[string]bool{"A": false})
}

func TestExpireIdleDevice_NotBeforeItsTime(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t, device("A", stateBooted))
	synctest.Test(t, func(t *testing.T) {
		grantLease(t, simctl.setPath, "A", idleTime)
		time.AfterFunc(idleTime-time.Second, func() { simctl.wantStates(t, map[string]string{"A": stateBooted}) })
		if err := ExpireIdleDevice(t.Context(), simctl, simctl.setPath, "A"); err != nil {
			t.Fatal(err)
		}
	})
}
