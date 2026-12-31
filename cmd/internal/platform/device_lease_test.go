package platform

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// newReusingPool returns a pool that leaves devices running, and the devices it started
// an expirer for. Pools with the same setPath stand for different axe processes.
func newReusingPool(runner *fakeSimctlRunner, setPath string) (*DevicePool, *[]string) {
	var expirers []string
	pool := NewDevicePool(runner, setPath, &Reuse{StartExpirer: func(udid string) error {
		expirers = append(expirers, udid)
		return nil
	}})
	return pool, &expirers
}

func (f *fakeSimctlRunner) state(udid string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.devices[udid].State
}

func (f *fakeSimctlRunner) setState(udid, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.devices[udid]
	d.State = state
	f.devices[udid] = d
}

// leaveIdle runs a session on the device that ends well.
func leaveIdle(t *testing.T, runner *fakeSimctlRunner, setPath, udid string) {
	t.Helper()
	pool, _ := newReusingPool(runner, setPath)
	if _, err := pool.AcquireUDID(t.Context(), udid); err != nil {
		t.Fatal(err)
	}
	runner.setState(udid, stateBooted)
	if err := pool.Release(t.Context(), udid, true); err != nil {
		t.Fatal(err)
	}
}

func TestReuse_NextProcessContinuesWithRunningDevice(t *testing.T) {
	acquire := map[string]func(*DevicePool) (AcquiredDevice, error){
		"by UDID": func(p *DevicePool) (AcquiredDevice, error) { return p.AcquireUDID(t.Context(), "B") },
		"by type": func(p *DevicePool) (AcquiredDevice, error) {
			return p.Acquire(t.Context(), testDeviceType, testRuntime)
		},
	}
	for name, acquire := range acquire {
		t.Run(name, func(t *testing.T) {
			runner, setPath := newFakeSimctlRunner(), t.TempDir()
			runner.addDevice("A", "axe iPhone 16 Pro (1)", testDeviceType, testRuntime, stateShutdown)
			runner.addDevice("B", "axe iPhone 16 Pro (2)", testDeviceType, testRuntime, stateShutdown)

			first, expirers := newReusingPool(runner, setPath)
			if device, err := first.AcquireUDID(t.Context(), "B"); err != nil || device.Running {
				t.Fatalf("AcquireUDID() = %+v, %v; want a device to boot", device, err)
			}
			runner.setState("B", stateBooted)
			if err := first.Release(t.Context(), "B", true); err != nil {
				t.Fatal(err)
			}
			if got := runner.state("B"); got != stateBooted {
				t.Fatalf("state after Release = %s, want %s", got, stateBooted)
			}
			if len(*expirers) != 1 || (*expirers)[0] != "B" {
				t.Errorf("expirers = %v, want one for B", *expirers)
			}

			second, _ := newReusingPool(runner, setPath)
			if err := second.CleanupOrphans(t.Context()); err != nil {
				t.Fatal(err)
			}
			device, err := acquire(second)
			if err != nil {
				t.Fatal(err)
			}
			if want := (AcquiredDevice{UDID: "B", Running: true}); device != want {
				t.Errorf("device = %+v, want %+v", device, want)
			}
			if runner.shutdownCalls != 0 {
				t.Errorf("shutdownCalls = %d, want 0", runner.shutdownCalls)
			}
		})
	}
}

func TestReuse_ShutsDownDeviceThatCannotBeTrusted(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(t *testing.T, runner *fakeSimctlRunner, setPath string)
		reuse   bool
	}{
		{
			name:    "session wants a fresh device",
			prepare: func(*testing.T, *fakeSimctlRunner, string) {},
			reuse:   false,
		},
		{
			name: "idle time is over",
			prepare: func(t *testing.T, _ *fakeSimctlRunner, setPath string) {
				if err := (idleLeases{setPath: setPath}).grant("A", time.Now().Add(-time.Second)); err != nil {
					t.Fatal(err)
				}
			},
			reuse: true,
		},
		{
			name: "process that took it over crashed",
			prepare: func(t *testing.T, runner *fakeSimctlRunner, setPath string) {
				crashed, _ := newReusingPool(runner, setPath)
				if _, err := crashed.AcquireUDID(t.Context(), "A"); err != nil {
					t.Fatal(err)
				}
				crashed.locks.Unlock("A") // as the OS does
			},
			reuse: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner, setPath := newFakeSimctlRunner(), t.TempDir()
			runner.addDevice("A", "axe iPhone 16 Pro (1)", testDeviceType, testRuntime, stateShutdown)
			leaveIdle(t, runner, setPath, "A")
			tt.prepare(t, runner, setPath)

			pool, _ := newReusingPool(runner, setPath)
			if !tt.reuse {
				pool = NewDevicePool(runner, setPath, nil)
			}
			device, err := pool.AcquireUDID(t.Context(), "A")
			if err != nil {
				t.Fatal(err)
			}
			if device.Running || runner.state("A") != stateShutdown {
				t.Errorf("device = %+v in state %s, want it shut down", device, runner.state("A"))
			}
		})
	}
}

func TestRelease_ShutsDown(t *testing.T) {
	tests := []struct {
		name  string
		reuse *Reuse
		works bool
	}{
		{"no reuse", nil, true},
		{"broken device", &Reuse{StartExpirer: func(string) error { return nil }}, false},
		{"nobody would shut it down later", &Reuse{StartExpirer: func(string) error { return errors.New("no executable") }}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner, setPath := newFakeSimctlRunner(), t.TempDir()
			runner.addDevice("A", "axe iPhone 16 Pro (1)", testDeviceType, testRuntime, stateShutdown)
			pool := NewDevicePool(runner, setPath, tt.reuse)
			if _, err := pool.AcquireUDID(t.Context(), "A"); err != nil {
				t.Fatal(err)
			}
			runner.setState("A", stateBooted)

			if err := pool.Release(t.Context(), "A", tt.works); err != nil {
				t.Fatal(err)
			}
			if got := runner.state("A"); got != stateShutdown {
				t.Errorf("state = %s, want %s", got, stateShutdown)
			}
			if _, ok := pool.leases.expiry("A"); ok {
				t.Error("the device is recorded as idle")
			}
			if pool.locks.IsHeld("A") {
				t.Error("the device is still locked")
			}
		})
	}
}

func TestRelease_KeepsOnlyOneIdleDevice(t *testing.T) {
	runner, setPath := newFakeSimctlRunner(), t.TempDir()
	for _, udid := range []string{"OLD", "IN-USE", "NEW"} {
		runner.addDevice(udid, "axe "+udid+" (1)", testDeviceType, testRuntime, stateShutdown)
	}
	leaveIdle(t, runner, setPath, "OLD")
	other, _ := newReusingPool(runner, setPath)
	if _, err := other.AcquireUDID(t.Context(), "IN-USE"); err != nil {
		t.Fatal(err)
	}
	runner.setState("IN-USE", stateBooted)

	leaveIdle(t, runner, setPath, "NEW")

	want := map[string]string{"OLD": stateShutdown, "IN-USE": stateBooted, "NEW": stateBooted}
	for udid, state := range want {
		if got := runner.state(udid); got != state {
			t.Errorf("state of %s = %s, want %s", udid, got, state)
		}
	}
}

func TestCleanupOrphans_ForgetsDeletedDevices(t *testing.T) {
	runner, setPath := newFakeSimctlRunner(), t.TempDir()
	runner.addDevice("IDLE", "axe iPhone 16 Pro (1)", testDeviceType, testRuntime, stateBooted)
	leases := idleLeases{setPath: setPath}
	for _, udid := range []string{"IDLE", "DELETED"} {
		if err := leases.grant(udid, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	pool, _ := newReusingPool(runner, setPath)
	if err := pool.CleanupOrphans(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := leases.udids(); !slices.Equal(got, []string{"IDLE"}) {
		t.Errorf("leases = %v, want only IDLE", got)
	}
}

func TestAcquireUDID_WaitsForShortLock(t *testing.T) {
	runner, setPath := newFakeSimctlRunner(), t.TempDir()
	runner.addDevice("A", "axe iPhone 16 Pro (1)", testDeviceType, testRuntime, stateShutdown)
	expirer := NewDeviceLocks(setPath)
	if err := expirer.Lock("A"); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(200*time.Millisecond, func() { expirer.Unlock("A") })

	if _, err := NewDevicePool(runner, setPath, nil).AcquireUDID(t.Context(), "A"); err != nil {
		t.Errorf("AcquireUDID: %v", err)
	}
}

func TestAcquireUDID_UnknownDevice(t *testing.T) {
	pool := NewDevicePool(newFakeSimctlRunner(), t.TempDir(), nil)
	if _, err := pool.AcquireUDID(t.Context(), "MISSING"); err == nil {
		t.Error("expected an error")
	}
	if pool.locks.IsHeld("MISSING") {
		t.Error("the lock is still held")
	}
}

func TestXcodeDeviceSet_IsLeftAlone(t *testing.T) {
	runner := newFakeSimctlRunner()
	runner.addDevice("XCODE-1", "iPhone 16 Pro", testDeviceType, testRuntime, stateBooted)
	pool, expirers := newReusingPool(runner, "")

	if _, err := pool.AcquireUDID(t.Context(), "XCODE-1"); err != nil {
		t.Fatal(err)
	}
	if err := pool.Release(t.Context(), "XCODE-1", true); err != nil {
		t.Fatal(err)
	}
	if runner.shutdownCalls != 0 || len(*expirers) != 0 {
		t.Errorf("shutdownCalls = %d, expirers = %v; want none", runner.shutdownCalls, *expirers)
	}
}

func TestExpireIdleDevice(t *testing.T) {
	setup := func(t *testing.T, idle time.Duration) (*fakeSimctlRunner, string, idleLeases) {
		runner, setPath := newFakeSimctlRunner(), t.TempDir()
		runner.addDevice("A", "axe iPhone 16 Pro (1)", testDeviceType, testRuntime, stateBooted)
		leases := idleLeases{setPath: setPath}
		if err := leases.grant("A", time.Now().Add(idle)); err != nil {
			t.Fatal(err)
		}
		return runner, setPath, leases
	}

	t.Run("shuts down after the idle time", func(t *testing.T) {
		runner, setPath, leases := setup(t, 100*time.Millisecond)
		if err := ExpireIdleDevice(t.Context(), runner, setPath, "A"); err != nil {
			t.Fatal(err)
		}
		if got := runner.state("A"); got != stateShutdown {
			t.Errorf("state = %s, want %s", got, stateShutdown)
		}
		if _, ok := leases.expiry("A"); ok {
			t.Error("the lease still exists")
		}
	})

	t.Run("leaves a device in use alone", func(t *testing.T) {
		runner, setPath, _ := setup(t, 200*time.Millisecond)
		session, _ := newReusingPool(runner, setPath)
		if _, err := session.AcquireUDID(t.Context(), "A"); err != nil {
			t.Fatal(err)
		}
		if err := ExpireIdleDevice(t.Context(), runner, setPath, "A"); err != nil {
			t.Fatal(err)
		}
		if got := runner.state("A"); got != stateBooted {
			t.Errorf("state = %s, want %s", got, stateBooted)
		}
	})

	t.Run("leaves a device with a newer lease alone", func(t *testing.T) {
		runner, setPath, leases := setup(t, 200*time.Millisecond)
		time.AfterFunc(50*time.Millisecond, func() { _ = leases.grant("A", time.Now().Add(time.Hour)) })
		if err := ExpireIdleDevice(t.Context(), runner, setPath, "A"); err != nil {
			t.Fatal(err)
		}
		if got := runner.state("A"); got != stateBooted {
			t.Errorf("state = %s, want %s", got, stateBooted)
		}
	})

	t.Run("stops when canceled", func(t *testing.T) {
		runner, setPath, _ := setup(t, time.Hour)
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		if err := ExpireIdleDevice(ctx, runner, setPath, "A"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error = %v, want %v", err, context.DeadlineExceeded)
		}
	})
}
