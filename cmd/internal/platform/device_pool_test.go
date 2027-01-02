package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// reuse lets a pool leave devices running without anything that stops them later.
var reuse = &Reuse{StartExpirer: func(string) error { return nil }}

func grantLease(t *testing.T, setPath, udid string, remaining time.Duration) {
	t.Helper()
	if err := (idleLeases{setPath: setPath}).grant(udid, time.Now().Add(remaining)); err != nil {
		t.Fatal(err)
	}
}

func writeLastUsed(t *testing.T, setPath, udid string, ago time.Duration) {
	t.Helper()
	meta := fmt.Sprintf(`{"lastUsed":%q,"autoCreated":true}`, time.Now().Add(-ago).Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(setPath, udid+".meta.json"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeMetaOfV0_0_17 writes what axe 0.0.17 recorded about a device, also if the user had added it.
func writeMetaOfV0_0_17(t *testing.T, setPath, udid string, ago time.Duration) {
	t.Helper()
	meta := fmt.Sprintf(`{"lastUsed":%q}`, time.Now().Add(-ago).Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(setPath, udid+".meta.json"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAcquire(t *testing.T) {
	t.Parallel()
	otherType, otherOS := device("OTHER", stateShutdown), device("OTHER", stateShutdown)
	otherType.DeviceTypeIdentifier, otherOS.RuntimeID = otherDeviceType, otherRuntime

	tests := []struct {
		name    string
		devices []simDevice
		leases  map[string]time.Duration
		locked  string
		fail    string
		reuse   *Reuse
		want    AcquiredDevice
		states  map[string]string // afterwards
	}{
		{
			name: "no device yet",
			want: AcquiredDevice{UDID: "NEW-0"}, states: map[string]string{"NEW-0": stateShutdown},
		},
		{
			name:    "one that is shut down",
			devices: []simDevice{device("A", stateShutdown)},
			want:    AcquiredDevice{UDID: "A"}, states: map[string]string{"A": stateShutdown},
		},
		{
			name:    "one left running before one that is shut down",
			devices: []simDevice{device("A", stateShutdown), device("B", stateBooted)},
			leases:  map[string]time.Duration{"B": time.Minute}, reuse: reuse,
			want: AcquiredDevice{UDID: "B", Running: true}, states: map[string]string{"A": stateShutdown, "B": stateBooted},
		},
		{
			name:    "one whose idle time is over",
			devices: []simDevice{device("A", stateBooted)},
			leases:  map[string]time.Duration{"A": -time.Minute}, reuse: reuse,
			want: AcquiredDevice{UDID: "A"}, states: map[string]string{"A": stateShutdown},
		},
		{
			name:    "one left running, for a session that wants a fresh one",
			devices: []simDevice{device("A", stateBooted)},
			leases:  map[string]time.Duration{"A": time.Minute},
			want:    AcquiredDevice{UDID: "A"}, states: map[string]string{"A": stateShutdown},
		},
		{
			name:    "the next one if the first cannot be shut down",
			devices: []simDevice{device("A", stateBooted), device("B", stateShutdown)},
			leases:  map[string]time.Duration{"A": -time.Minute}, fail: "Shutdown A",
			want: AcquiredDevice{UDID: "B"}, states: map[string]string{"A": stateBooted, "B": stateShutdown},
		},
		{
			name:    "a copy of one that runs without a lease",
			devices: []simDevice{device("A", stateBooted)}, reuse: reuse,
			want: AcquiredDevice{UDID: "CLONE-1"}, states: map[string]string{"A": stateBooted, "CLONE-1": stateShutdown},
		},
		{
			name:    "a copy of one that another process has locked",
			devices: []simDevice{device("A", stateShutdown)}, locked: "A",
			want: AcquiredDevice{UDID: "CLONE-1"}, states: map[string]string{"A": stateShutdown, "CLONE-1": stateShutdown},
		},
		{
			name:    "a new one if copying fails",
			devices: []simDevice{device("A", stateBooted)}, fail: "Clone",
			want: AcquiredDevice{UDID: "NEW-1"}, states: map[string]string{"A": stateBooted, "NEW-1": stateShutdown},
		},
		{
			name:    "not one of another device type",
			devices: []simDevice{otherType},
			want:    AcquiredDevice{UDID: "NEW-1"}, states: map[string]string{"OTHER": stateShutdown, "NEW-1": stateShutdown},
		},
		{
			name:    "not one with another runtime",
			devices: []simDevice{otherOS},
			want:    AcquiredDevice{UDID: "NEW-1"}, states: map[string]string{"OTHER": stateShutdown, "NEW-1": stateShutdown},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			simctl := newFakeSimctl(t, tt.devices...)
			simctl.fail[tt.fail] = true
			for udid, remaining := range tt.leases {
				grantLease(t, simctl.setPath, udid, remaining)
			}
			if tt.locked != "" {
				lockElsewhere(t, simctl.setPath, tt.locked)
			}
			pool := NewDevicePool(simctl, simctl.setPath, tt.reuse)

			got, err := pool.Acquire(t.Context(), testDeviceType, testRuntime)
			if err != nil || got != tt.want {
				t.Fatalf("Acquire() = %+v, %v, want %+v", got, err, tt.want)
			}
			simctl.wantStates(t, tt.states)
			created := simctl.devices[simctl.index(got.UDID)]
			if created.DeviceTypeIdentifier != testDeviceType || created.RuntimeID != testRuntime {
				t.Errorf("device = %+v, want the requested type and runtime", created)
			}

			for _, d := range simctl.devices {
				wantLocked(t, simctl.setPath, map[string]bool{d.UDID: d.UDID == got.UDID || d.UDID == tt.locked})
			}
			if _, leased := pool.leases.expiry(got.UDID); leased {
				t.Error("the device in use is still recorded as idle")
			}
			isNew := !slices.ContainsFunc(tt.devices, func(d simDevice) bool { return d.UDID == got.UDID })
			if meta, err := pool.readMetaFile(got.UDID); (err == nil) != isNew || isNew && (!meta.AutoCreated || time.Since(meta.LastUsed) > time.Minute) {
				t.Errorf("record = %+v, %v, want one for a new device and none for others", meta, err)
			}
		})
	}
}

func TestAcquire_NamesNewDevices(t *testing.T) {
	t.Parallel()
	first := device("A", stateBooted)
	first.Name = "axe iPhone 16 Pro (3)"
	simctl := newFakeSimctl(t, first)
	pool := NewDevicePool(simctl, simctl.setPath, nil)
	for _, deviceType := range []string{testDeviceType, otherDeviceType} {
		if _, err := pool.Acquire(t.Context(), deviceType, testRuntime); err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	for _, d := range simctl.devices[1:] {
		names = append(names, d.Name)
	}
	if want := []string{"axe iPhone 16 Pro (4)", "axe iPad Air M2 (1)"}; !slices.Equal(names, want) {
		t.Errorf("names = %q, want %q", names, want)
	}
}

func TestAcquire_SimctlFails(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"Create", "ListDevices"} {
		simctl := newFakeSimctl(t)
		simctl.fail[method] = true
		if got, err := NewDevicePool(simctl, simctl.setPath, nil).Acquire(t.Context(), testDeviceType, testRuntime); !errors.Is(err, errSimctl) {
			t.Errorf("%s fails: Acquire() = %+v, %v, want the error of simctl", method, got, err)
		}
		if len(simctl.devices) != 0 {
			t.Errorf("%s fails: created %+v", method, simctl.devices)
		}
	}
}

func TestAcquire_AnotherProcessIsFaster(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		devices []simDevice
		taken   []string
		want    string // "" for an error
	}{
		"takes the copy":          {[]simDevice{device("A", stateBooted)}, []string{"CLONE-1"}, "NEW-2"},
		"takes the new one":       {nil, []string{"NEW-0"}, "NEW-1"},
		"takes one after another": {nil, []string{"NEW-0", "NEW-1", "NEW-2", "NEW-3"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			simctl := newFakeSimctl(t, tt.devices...)
			take := func(udid string) {
				if slices.Contains(tt.taken, udid) {
					lockElsewhere(t, simctl.setPath, udid)
				}
			}
			simctl.after = map[string]func(string){"Clone": take, "Create": take}
			pool := NewDevicePool(simctl, simctl.setPath, nil)
			got, err := pool.Acquire(t.Context(), testDeviceType, testRuntime)
			if got.UDID != tt.want || (err != nil) != (tt.want == "") {
				t.Errorf("Acquire() = %+v, %v, want %q", got, err, tt.want)
			}
			for _, d := range simctl.devices[len(tt.devices):] {
				if meta, err := pool.readMetaFile(d.UDID); err != nil || !meta.AutoCreated {
					t.Errorf("%s would never be collected: %+v, %v", d.UDID, meta, err)
				}
			}
		})
	}
}

// Between listing and locking, a session of another process may have left the device running.
func TestAcquire_OutdatedListing(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t, device("A", stateShutdown))
	simctl.after = map[string]func(string){"ListDevices": func(string) {
		simctl.devices[0].State = stateBooted
		grantLease(t, simctl.setPath, "A", idleTime)
	}}
	got, err := NewDevicePool(simctl, simctl.setPath, nil).Acquire(t.Context(), testDeviceType, testRuntime)
	if want := (AcquiredDevice{UDID: "A"}); err != nil || got != want {
		t.Fatalf("Acquire() = %+v, %v, want %+v", got, err, want)
	}
	simctl.wantStates(t, map[string]string{"A": stateShutdown})
}

func TestAcquire_Concurrent(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t, device("A", stateShutdown), device("B", stateShutdown))
	// Two processes with five sessions each.
	pools := []*DevicePool{NewDevicePool(simctl, simctl.setPath, nil), NewDevicePool(simctl, simctl.setPath, nil)}
	var users sync.Map
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			got, err := pools[i%2].Acquire(t.Context(), testDeviceType, testRuntime)
			if err != nil {
				t.Errorf("session %d: %v", i, err)
				return
			}
			if other, taken := users.LoadOrStore(got.UDID, i); taken {
				t.Errorf("sessions %d and %d both got %s", other, i, got.UDID)
			}
		})
	}
	wg.Wait()
	runtime.KeepAlive(pools) // the garbage collector closes their lock files, which unlocks the simulators
}

func TestAcquireUDID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		device  simDevice
		lease   time.Duration
		reuse   *Reuse
		running bool
	}{
		{"shut down", device("A", stateShutdown), 0, reuse, false},
		{"left running", device("A", stateBooted), time.Minute, reuse, true},
		{"left running, for a session that wants a fresh one", device("A", stateBooted), time.Minute, nil, false},
		{"idle time is over", device("A", stateBooted), -time.Minute, reuse, false},
		{"left by a process that crashed", device("A", stateBooted), 0, reuse, false},
		{"left running, but the Mac was restarted", device("A", stateShutdown), time.Minute, reuse, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			simctl := newFakeSimctl(t, device("FIRST", stateShutdown), tt.device)
			if tt.lease != 0 {
				grantLease(t, simctl.setPath, "A", tt.lease)
			}
			pool := NewDevicePool(simctl, simctl.setPath, tt.reuse)

			got, err := pool.AcquireUDID(t.Context(), "A")
			if want := (AcquiredDevice{UDID: "A", Running: tt.running}); err != nil || got != want {
				t.Fatalf("AcquireUDID() = %+v, %v, want %+v", got, err, want)
			}
			state := map[bool]string{true: stateBooted, false: stateShutdown}[tt.running]
			simctl.wantStates(t, map[string]string{"FIRST": stateShutdown, "A": state})
			wantLocked(t, simctl.setPath, map[string]bool{"A": true})
			if _, leased := pool.leases.expiry("A"); leased {
				t.Error("the device in use is still recorded as idle")
			}
		})
	}
}

func TestAcquire_UnreadableLease(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t, device("A", stateBooted))
	if err := os.WriteFile(filepath.Join(simctl.setPath, "A.idle"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := NewDevicePool(simctl, simctl.setPath, reuse).Acquire(t.Context(), testDeviceType, testRuntime)
	if want := (AcquiredDevice{UDID: "A"}); err != nil || got != want {
		t.Errorf("Acquire() = %+v, %v, want %+v", got, err, want)
	}
}

func TestAcquireUDID_FailsWithoutKeepingTheLock(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, udid, fail string }{
		{"not in the set", "MISSING", ""},
		{"list fails", "A", "ListDevices"},
		{"shutdown fails", "A", "Shutdown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			simctl := newFakeSimctl(t, device("A", stateBooted))
			simctl.fail[tt.fail] = true
			if got, err := NewDevicePool(simctl, simctl.setPath, nil).AcquireUDID(t.Context(), tt.udid); err == nil {
				t.Errorf("AcquireUDID() = %+v, want an error", got)
			}
			wantLocked(t, simctl.setPath, map[string]bool{tt.udid: false})
		})
	}
}

func TestAcquireUDID_WaitsForOtherProcesses(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		unlock    time.Duration
		limit     time.Duration
		wantErr   bool
		wantAfter time.Duration // at most
	}{
		{"one that shuts the device down", time.Second, time.Minute, false, 2 * time.Second},
		{"one that uses the device", time.Hour, time.Minute, true, 6 * time.Second},
		{"canceled", time.Hour, time.Second, true, time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			simctl := newFakeSimctl(t, device("A", stateShutdown))
			synctest.Test(t, func(t *testing.T) {
				unlock := lockElsewhere(t, simctl.setPath, "A")
				timer := time.AfterFunc(tt.unlock, unlock)
				defer timer.Stop()
				ctx, cancel := context.WithTimeout(t.Context(), tt.limit)
				defer cancel()
				started := time.Now()

				_, err := NewDevicePool(simctl, simctl.setPath, nil).AcquireUDID(ctx, "A")
				if (err != nil) != tt.wantErr {
					t.Errorf("error = %v, want one: %v", err, tt.wantErr)
				}
				if inUse := tt.wantErr && ctx.Err() == nil; errors.Is(err, ErrDeviceUnavailable) != inUse {
					t.Errorf("error = %v, want one about the device: %v", err, inUse)
				}
				if took := time.Since(started); took > tt.wantAfter {
					t.Errorf("returned after %v, want at most %v", took, tt.wantAfter)
				}
			})
		})
	}
}

// A preview that does not build gives its simulator back while that is still booting.
func TestAcquireUDID_WaitsLongerForThisProcess(t *testing.T) {
	t.Parallel()
	for name, inXcode := range map[string]bool{"axe": false, "Xcode": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			simctl := newFakeSimctl(t, device("A", stateShutdown))
			setPath := simctl.setPath
			if inXcode {
				setPath = ""
			}
			synctest.Test(t, func(t *testing.T) {
				pool := NewDevicePool(simctl, setPath, nil)
				if _, err := pool.AcquireUDID(t.Context(), "A"); err != nil {
					t.Fatal(err)
				}
				started := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if _, err := pool.AcquireUDID(ctx, "A"); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("error of a second session = %v, want that it has waited", err)
				}
				time.AfterFunc(20*time.Second, func() {
					if err := pool.Release(t.Context(), "A", false); err != nil {
						t.Error(err)
					}
				})
				if _, err := pool.AcquireUDID(t.Context(), "A"); err != nil || time.Since(started) < 20*time.Second {
					t.Errorf("after %v: %v, want the device once the other session has released it", time.Since(started), err)
				}
			})
		})
	}
}

func TestRelease(t *testing.T) {
	t.Parallel()
	noExpirer := &Reuse{StartExpirer: func(string) error { return errors.New("no executable") }}
	tests := []struct {
		name    string
		reuse   *Reuse
		keep    bool
		fail    string
		running bool
		wantErr bool
	}{
		{name: "left for the next session", reuse: reuse, keep: true, running: true},
		{name: "no reuse", keep: true},
		{name: "broken device", reuse: reuse},
		{name: "nobody would shut it down later", reuse: noExpirer, keep: true},
		{name: "shutdown fails", fail: "Shutdown", running: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			simctl := newFakeSimctl(t, device("A", stateShutdown))
			pool := NewDevicePool(simctl, simctl.setPath, tt.reuse)
			if _, err := pool.AcquireUDID(t.Context(), "A"); err != nil {
				t.Fatal(err)
			}
			simctl.setState("A", stateBooted)
			simctl.fail[tt.fail] = true

			if err := pool.Release(t.Context(), "A", tt.keep); (err != nil) != tt.wantErr {
				t.Fatalf("Release() = %v, want an error: %v", err, tt.wantErr)
			}

			simctl.wantStates(t, map[string]string{"A": map[bool]string{true: stateBooted, false: stateShutdown}[tt.running]})
			if left := pool.leases.isValid("A"); left != (tt.running && !tt.wantErr) {
				t.Errorf("recorded as left running: %v", left)
			}
			wantLocked(t, simctl.setPath, map[string]bool{"A": false})
			if err := pool.Release(t.Context(), "A", tt.keep); err == nil {
				t.Error("no error for a device that was given back already")
			}
		})
	}
}

func TestRelease_StartsAnExpirerForTheDevice(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t, device("A", stateShutdown))
	var expirers []string
	pool := NewDevicePool(simctl, simctl.setPath, &Reuse{StartExpirer: func(udid string) error {
		expirers = append(expirers, udid)
		return nil
	}})
	for _, keep := range []bool{false, true} {
		if _, err := pool.AcquireUDID(t.Context(), "A"); err != nil {
			t.Fatal(err)
		}
		if err := pool.Release(t.Context(), "A", keep); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(expirers, []string{"A"}) {
		t.Errorf("expirers = %v, want one for the device that was left running", expirers)
	}
}

func TestRelease_KeepsOnlyOneIdleDevice(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t, device("IDLE-1", stateBooted), device("IDLE-2", stateBooted),
		device("IN-USE", stateBooted), device("NEW", stateShutdown))
	for _, udid := range []string{"IDLE-1", "IDLE-2"} {
		grantLease(t, simctl.setPath, udid, time.Minute)
	}
	simctl.fail["Shutdown IDLE-1"] = true // which must not keep the others running
	lockElsewhere(t, simctl.setPath, "IN-USE")
	pool := NewDevicePool(simctl, simctl.setPath, reuse)
	if _, err := pool.AcquireUDID(t.Context(), "NEW"); err != nil {
		t.Fatal(err)
	}
	simctl.setState("NEW", stateBooted)
	if err := pool.Release(t.Context(), "NEW", true); err != nil {
		t.Fatal(err)
	}

	simctl.wantStates(t, map[string]string{
		"IDLE-1": stateBooted, "IDLE-2": stateShutdown, "IN-USE": stateBooted, "NEW": stateBooted,
	})
	if got := pool.leases.udids(); !slices.Equal(got, []string{"IDLE-1", "NEW"}) {
		t.Errorf("leases = %v", got)
	}
	wantLocked(t, simctl.setPath, map[string]bool{"IDLE-1": false, "IDLE-2": false, "IN-USE": true, "NEW": false})
}

func TestShutdownAll(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t, device("A", stateShutdown), device("BROKEN", stateShutdown), device("RELEASED", stateShutdown))
	pool := NewDevicePool(simctl, simctl.setPath, nil)
	for _, d := range slices.Clone(simctl.devices) {
		if _, err := pool.AcquireUDID(t.Context(), d.UDID); err != nil {
			t.Fatal(err)
		}
	}
	if err := pool.Release(t.Context(), "RELEASED", false); err != nil {
		t.Fatal(err)
	}
	for _, udid := range []string{"A", "BROKEN", "RELEASED"} {
		simctl.setState(udid, stateBooted) // the last one by another process
	}
	simctl.fail["Shutdown BROKEN"] = true

	pool.ShutdownAll(t.Context())
	simctl.wantStates(t, map[string]string{"A": stateShutdown, "BROKEN": stateBooted, "RELEASED": stateBooted})
	wantLocked(t, simctl.setPath, map[string]bool{"A": false, "BROKEN": false, "RELEASED": false})

	// Another process uses the device now.
	simctl.setState("A", stateBooted)
	pool.ShutdownAll(t.Context())
	simctl.wantStates(t, map[string]string{"A": stateBooted, "BROKEN": stateBooted, "RELEASED": stateBooted})
}

func TestCleanupOrphans(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t,
		device("BROKEN", stateBooted), // must not keep the others running
		device("CRASHED", stateBooted),
		device("IDLE", stateBooted),
		device("IDLE-TOO-LONG", stateBooted),
		device("IN-USE", stateBooted),
	)
	simctl.fail["Shutdown BROKEN"] = true
	grantLease(t, simctl.setPath, "IDLE", time.Minute)
	grantLease(t, simctl.setPath, "IDLE-TOO-LONG", -time.Minute)
	lockElsewhere(t, simctl.setPath, "IN-USE")
	pool := NewDevicePool(simctl, simctl.setPath, nil)

	if err := pool.CleanupOrphans(t.Context()); err != nil {
		t.Fatal(err)
	}
	simctl.wantStates(t, map[string]string{
		"BROKEN": stateBooted, "CRASHED": stateShutdown, "IDLE": stateBooted,
		"IDLE-TOO-LONG": stateShutdown, "IN-USE": stateBooted,
	})
	if got := pool.leases.udids(); !slices.Equal(got, []string{"IDLE"}) {
		t.Errorf("leases = %v, want only IDLE", got)
	}
	wantLocked(t, simctl.setPath, map[string]bool{"BROKEN": false, "CRASHED": false, "IDLE": false, "IN-USE": true})

	simctl.fail["ListDevices"] = true
	if err := pool.CleanupOrphans(t.Context()); !errors.Is(err, errSimctl) {
		t.Errorf("error = %v, want that of simctl", err)
	}
}

func TestCleanupOrphans_ForgetsDeletedDevices(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t, device("IDLE", stateBooted))
	for _, udid := range []string{"CREATED-SINCE", "DELETED", "IDLE"} {
		grantLease(t, simctl.setPath, udid, time.Minute)
	}
	lockElsewhere(t, simctl.setPath, "CREATED-SINCE")
	pool := NewDevicePool(simctl, simctl.setPath, nil)
	if err := pool.CleanupOrphans(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := pool.leases.udids(); !slices.Equal(got, []string{"CREATED-SINCE", "IDLE"}) {
		t.Errorf("leases = %v, want all but DELETED", got)
	}
	wantLocked(t, simctl.setPath, map[string]bool{"DELETED": false})
}

func TestGarbageCollect(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	simctl := newFakeSimctl(t,
		device("OLD", stateShutdown), device("RECENT", stateShutdown), device("OLD-IN-USE", stateBooted),
		device("ADDED-BY-USER", stateShutdown), device("BROKEN-FILE", stateShutdown), device("OLD-TOO", stateShutdown),
		device("PERHAPS-ADDED-BY-USER", stateShutdown),
	)
	set := simctl.setPath
	for udid, ago := range map[string]time.Duration{
		"OLD": 15 * day, "RECENT": 13 * day, "OLD-IN-USE": 15 * day, "OLD-TOO": 15 * day,
	} {
		writeLastUsed(t, set, udid, ago)
	}
	if err := os.WriteFile(filepath.Join(set, "BROKEN-FILE.meta.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeMetaOfV0_0_17(t, set, "PERHAPS-ADDED-BY-USER", 15*day)
	lockElsewhere(t, set, "OLD-IN-USE")
	grantLease(t, set, "OLD", -day)
	pool := NewDevicePool(simctl, set, nil)

	pool.GarbageCollect(t.Context())

	simctl.wantStates(t, map[string]string{
		"RECENT": stateShutdown, "OLD-IN-USE": stateBooted, "ADDED-BY-USER": stateShutdown, "BROKEN-FILE": stateShutdown,
		"PERHAPS-ADDED-BY-USER": stateShutdown,
	})
	if left, err := filepath.Glob(filepath.Join(set, "OLD.*")); err != nil || len(left) != 0 {
		t.Errorf("files of a deleted device: %v, %v", left, err)
	}
	if _, err := pool.readMetaFile("OLD-IN-USE"); err != nil {
		t.Errorf("the device in use was forgotten: %v", err)
	}
}

// A preview server runs as long as the editor is open.
func TestGarbageCollect_AfterALongSession(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*DevicePool) error{
		"left running": func(p *DevicePool) error { return p.Release(t.Context(), "A", true) },
		"shut down":    func(p *DevicePool) error { return p.Release(t.Context(), "A", false) },
		"at exit": func(p *DevicePool) error {
			p.ShutdownAll(t.Context())
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			simctl := newFakeSimctl(t, device("A", stateShutdown))
			pool := NewDevicePool(simctl, simctl.setPath, reuse)
			if _, err := pool.Acquire(t.Context(), testDeviceType, testRuntime); err != nil {
				t.Fatal(err)
			}
			writeLastUsed(t, simctl.setPath, "A", 15*24*time.Hour) // when the session began
			if err := end(pool); err != nil {
				t.Fatal(err)
			}
			pool.GarbageCollect(t.Context())
			if len(simctl.devices) != 1 {
				t.Error("the device that was just used is gone")
			}
		})
	}
}

func TestGarbageCollect_DeletingFails(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t, device("A", stateShutdown))
	writeLastUsed(t, simctl.setPath, "A", 15*24*time.Hour)
	pool := NewDevicePool(simctl, simctl.setPath, nil)

	simctl.fail["Delete"] = true
	pool.GarbageCollect(t.Context())
	wantLocked(t, simctl.setPath, map[string]bool{"A": false})

	// The next run tries again.
	simctl.fail["Delete"] = false
	pool.GarbageCollect(t.Context())
	simctl.wantStates(t, map[string]string{})
}

func TestGarbageCollect_UsedInTheMeantime(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t, device("A", stateShutdown), device("B", stateShutdown))
	for _, udid := range []string{"A", "B"} {
		writeLastUsed(t, simctl.setPath, udid, 15*24*time.Hour)
	}
	// Deleting takes a while, in which another process uses the other device.
	simctl.after = map[string]func(string){"Delete": func(string) {
		writeLastUsed(t, simctl.setPath, simctl.devices[0].UDID, 0)
	}}
	NewDevicePool(simctl, simctl.setPath, nil).GarbageCollect(t.Context())
	if len(simctl.devices) != 1 {
		t.Errorf("simulators = %v, want the one that was used", simctl.devices)
	}
	wantLocked(t, simctl.setPath, map[string]bool{"A": false, "B": false})
}

func TestGarbageCollect_AfterUse(t *testing.T) {
	t.Parallel()
	for name, acquire := range map[string]func(ctx context.Context, pool *DevicePool, udid string) (AcquiredDevice, error){
		"oneshot and watch": func(ctx context.Context, pool *DevicePool, udid string) (AcquiredDevice, error) {
			return pool.AcquireUDID(ctx, udid)
		},
		"serve and a report with several simulators": func(ctx context.Context, pool *DevicePool, _ string) (AcquiredDevice, error) {
			return pool.Acquire(ctx, testDeviceType, testRuntime)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			simctl := newFakeSimctl(t, device("OLD", stateShutdown), device("ADDED-BY-USER", stateShutdown), device("PERHAPS-ADDED-BY-USER", stateShutdown))
			writeLastUsed(t, simctl.setPath, "OLD", 15*24*time.Hour)
			writeMetaOfV0_0_17(t, simctl.setPath, "PERHAPS-ADDED-BY-USER", 15*24*time.Hour)
			pool := NewDevicePool(simctl, simctl.setPath, nil)
			udids := []string{"OLD", "ADDED-BY-USER", "PERHAPS-ADDED-BY-USER"}
			for _, udid := range udids {
				if got, err := acquire(t.Context(), pool, udid); err != nil || got.UDID != udid {
					t.Fatalf("acquired %+v, %v, want %s", got, err, udid)
				}
			}
			for _, udid := range udids {
				pool.locks.Unlock(udid) // as the OS does if the session crashes
			}

			pool.GarbageCollect(t.Context())

			simctl.wantStates(t, map[string]string{"OLD": stateShutdown, "ADDED-BY-USER": stateShutdown, "PERHAPS-ADDED-BY-USER": stateShutdown})
			for _, udid := range udids {
				meta, err := pool.readMetaFile(udid)
				if collected := err == nil && meta.AutoCreated; collected != (udid == "OLD") {
					t.Errorf("%s would be collected one day: %v", udid, collected)
				}
			}
		})
	}
}

func TestXcodeDeviceSet_IsLeftAlone(t *testing.T) {
	t.Parallel()
	simctl := newFakeSimctl(t) // whose device set is another one, so every call would fail
	pool := NewDevicePool(simctl, "", &Reuse{StartExpirer: func(string) error {
		t.Error("the device would be shut down later")
		return nil
	}})
	got, err := pool.AcquireUDID(t.Context(), "XCODE-1")
	if want := (AcquiredDevice{UDID: "XCODE-1"}); err != nil || got != want {
		t.Fatalf("AcquireUDID() = %+v, %v, want %+v", got, err, want)
	}
	for _, keep := range []bool{true, false} {
		if err := pool.Release(t.Context(), "XCODE-1", keep); err != nil {
			t.Errorf("Release: %v", err)
		}
	}
	pool.ShutdownAll(t.Context())
}
